package directory

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
	"github.com/oguzhanf/fartex/internal/broker"
	c "github.com/oguzhanf/fartex/internal/containment"
)

var errAD = errors.New("directory dispatch unavailable")

// AD is a one-operation capability. Only the recording registry supplies a
// peer. The broker verifies the signed grant and consumes the start once.
type AD struct{ handle broker.ContainmentHandle }

var _ broker.ContainmentHandle = (*AD)(nil)

func nilADCapability(v any) bool {
	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Slice, reflect.Chan, reflect.Interface, reflect.UnsafePointer:
		return rv.IsNil()
	}
	return false
}

func adDefinition(ref c.DefinitionRef) bool {
	return ref.Platform == c.ADDS && ref.Kind == c.DisableAccount && ref.Version == 1
}

func validADIntent(i c.Intent) bool {
	p := i.Grant.Preview
	ref := p.Input.Proposal.Definition
	if !adDefinition(ref) ||
		i.EndpointNonce != [32]byte{} || i.AdmissionEpoch <= 0 || i.AdmissionEpoch != int64(i.Execution.LeaseGeneration) {
		return false
	}
	digest, err := p.Digest()
	if err != nil || i.OperationID != c.OperationID(digest) || i.Grant.OperationID != i.OperationID || i.Execution.OperationID != i.OperationID {
		return false
	}
	target, effect := c.IntentDigests(p, digest)
	return i.TargetDigest == target && i.EffectDigest == effect
}

func (a *AD) Dispatch(ctx context.Context, i c.Intent) (c.DispatchReceipt, error) {
	if a == nil || nilADCapability(a.handle) || !boundedContext(ctx) || !validADIntent(i) {
		return c.DispatchReceipt{}, errAD
	}
	r, err := a.handle.Dispatch(ctx, i)
	if errors.Is(err, c.ErrDispatchUnresolved) {
		return c.DispatchReceipt{}, c.ErrDispatchUnresolved
	}
	if err != nil || c.ValidateDispatchReceipt(i, r) != nil {
		return c.DispatchReceipt{}, errAD
	}
	return r, nil
}

func (a *AD) Close() error {
	if a == nil || nilADCapability(a.handle) || a.handle.Close() != nil {
		return errAD
	}
	return nil
}

// adScope is the recorded peer's fresh evidence, independent of the caller.
// The base GUID identifies the enrolled OU. The credential's effective
// permission and fencing of changes to scope at write time are fixture
// assumptions. There is no live dialer, bind or credential fallback.
type adScope struct {
	now, admittedAt time.Time
	operation       string
	definition      c.DefinitionRef
	qualification   [32]byte
	inventory       c.Protection

	transport                                        adTransport
	replica, permission                              string
	writable, fenced                                 bool
	referral, continuation                           bool
	domainGUID, domainSID, objectGUID, sid, baseGUID string
	groups                                           [32]byte
	uac                                              uint32
	replicas                                         map[string]uint32

	parent            c.ParentOperation
	postState         [32]byte
	unchanged, noHold bool
}

// Commit the complete bitmask and the independently observed group snapshot.
// The signed identity and protection digest bind the rest of the user scope.
func (s adScope) stateDigest() [32]byte {
	b := binary.BigEndian.AppendUint32([]byte("fartex/containment/ad-state/v1\x00"), s.uac)
	return sha256.Sum256(append(b, s.groups[:]...))
}

func (s adScope) pinned(id c.Identity, revision int64) bool {
	return s.replica == id.PeerID && s.transport.pinned(id.PeerID, revision)
}

func (s adScope) converged(ids []string) bool {
	if len(s.replicas) != len(ids) {
		return false
	}
	if _, ok := s.replicas[s.replica]; !ok {
		return false
	}
	for _, id := range ids {
		if uac, ok := s.replicas[id]; !ok || uac != s.uac {
			return false
		}
	}
	return true
}

// The generic ScopeID also accepts opaque identifiers. This AD profile
// specifically pins an enrolled OU by canonical, nonzero object GUID.
var adBaseGUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validADBase(base string) bool {
	return adBaseGUID.MatchString(base) && base != "00000000-0000-0000-0000-000000000000"
}

// MS-ADTS 3.1.1.3.1.2.4 binary GUID form. MS-DTYP 2.3.4 stores the
// first three fields little endian and leaves Data4 in display order.
func adGUIDDN(objectGUID string) (string, error) {
	if !validADBase(objectGUID) {
		return "", errAD
	}
	b, err := hex.DecodeString(strings.ReplaceAll(objectGUID, "-", ""))
	if err != nil {
		return "", errAD
	}
	binary.LittleEndian.PutUint32(b[:4], binary.BigEndian.Uint32(b[:4]))
	binary.LittleEndian.PutUint16(b[4:6], binary.BigEndian.Uint16(b[4:6]))
	binary.LittleEndian.PutUint16(b[6:8], binary.BigEndian.Uint16(b[6:8]))
	return "<GUID=" + hex.EncodeToString(b) + ">", nil
}

func ordinaryADAccount(uac uint32) bool {
	const normalAccount uint32 = 0x200
	const trustAccounts uint32 = 0x800 | 0x1000 | 0x2000
	// The only eligible bits are NORMAL_ACCOUNT, ACCOUNTDISABLE,
	// DONT_EXPIRE_PASSWORD and NOT_DELEGATED (0x00110202). Recognize
	// the three trust account classes separately and always refuse them.
	const recognized uint32 = 0x00110202 | trustAccounts
	return uac&normalAccount != 0 && uac&trustAccounts == 0 && uac&^recognized == 0
}

func matchesADDomain(domainSID, userSID string) bool {
	rid := strings.LastIndexByte(userSID, '-')
	return rid > 0 && domainSID == userSID[:rid]
}

func (s adScope) matches(i c.Intent) bool {
	in := i.Grant.Preview.Input
	o := in.Observed
	id := o.Identity.Directory
	// ValidFor requires a lowercase canonical GUID and a canonical user SID
	// with RID >= 1000. Compare the entire domain component, not a prefix.
	return s.operation == i.OperationID && s.definition == in.Proposal.Definition &&
		s.qualification == in.QualificationDigest &&
		!s.admittedAt.Before(in.CreatedAt) && !s.now.Before(s.admittedAt) &&
		s.now.Before(in.DispatchExpiresAt) && s.now.Before(i.SourceDeadline) && s.now.Before(i.Grant.ExpiresAt) &&
		s.pinned(o.Identity, in.CredentialRevision) && s.writable && s.fenced && ordinaryADAccount(s.uac) &&
		s.permission == "userAccountControl" && !s.referral && !s.continuation &&
		o.Identity.ValidFor(s.definition, o.Target) &&
		s.domainGUID == id.DomainGUID && matchesADDomain(s.domainSID, id.SID) &&
		s.objectGUID == id.ObjectID && s.sid == id.SID && validADBase(s.baseGUID) && s.baseGUID == id.ScopeID &&
		s.groups != [32]byte{} && s.stateDigest() == o.StateDigest && s.converged(o.ReplicaIDs) &&
		(graphScope{inventory: s.inventory, now: s.now}).ordinaryMember(in)
}

func (s adScope) ownsDisable(in c.PreviewInput) bool {
	p := s.parent
	return s.now.Before(in.Clearance.ExpiresAt) && s.noHold && s.unchanged && s.postState == in.Observed.StateDigest &&
		p.Applied && p.TenantID == in.TenantID && p.CaseID == in.CaseID &&
		p.OperationID == in.Clearance.ParentOperationID && p.EffectDigest == in.Clearance.ParentEffectDigest &&
		p.Target == in.Observed.Target && p.Identity == in.Observed.Identity &&
		p.Definition == (c.DefinitionRef{Kind: c.DisableAccount, Platform: c.ADDS, Version: 1, Direction: c.Apply})
}

// A broker-authenticated connection makes one attempt on the pinned peer.
// errAD denotes a known refusal. Other failures may follow a write.
type adConnection interface {
	Modify(context.Context, *ldap.ModifyRequest) error
}

// dispatchAD is broker-only. Its caller must already have verified the
// signed grant, consumed the admission and authenticated this peer.
// validADIntent checks structure and digests, never the signature.
func dispatchAD(ctx context.Context, i c.Intent, s adScope, conn adConnection) (c.DispatchReceipt, error) {
	if !boundedContext(ctx) || nilADCapability(conn) || !validADIntent(i) || !s.matches(i) {
		return c.DispatchReceipt{}, errAD
	}
	const accountDisable uint32 = 0x2
	switch s.definition.Direction {
	case c.Apply:
		if s.uac&accountDisable != 0 {
			return c.DispatchReceipt{}, errAD
		}
	case c.Recover:
		if s.uac&accountDisable == 0 || !s.ownsDisable(i.Grant.Preview.Input) {
			return c.DispatchReceipt{}, errAD
		}
	default:
		return c.DispatchReceipt{}, errAD
	}
	// GUID addressing avoids all caller DNs and LDAP search filters. No
	// permissive modify control. A mismatch must fail the entire operation.
	dn, err := adGUIDDN(s.objectGUID)
	if err != nil {
		return c.DispatchReceipt{}, errAD
	}
	req := ldap.NewModifyRequest(dn, nil)
	req.Delete("userAccountControl", []string{strconv.FormatUint(uint64(s.uac), 10)})
	req.Add("userAccountControl", []string{strconv.FormatUint(uint64(s.uac^accountDisable), 10)})
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return c.DispatchReceipt{}, errAD
	}
	err = conn.Modify(ctx, req)
	if err == errAD {
		return c.DispatchReceipt{}, errAD
	}
	if err != nil || ctx.Err() != nil {
		return c.DispatchReceipt{}, c.ErrDispatchUnresolved
	}
	return c.DispatchReceipt{OperationID: i.OperationID, SourceTime: s.now, Status: c.ReceiptAcknowledged,
		PeerID: s.replica, AdmissionEpoch: i.AdmissionEpoch, TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest,
		ProviderRef: "ad_ds_modify", EvidenceRef: i.OperationID}, nil
}
