package directory

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"io"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
	c "github.com/oguzhanf/fartex/internal/containment"
)

// The recording registry supplies only trust metadata and a credential
// revision. The broker lends its writer proof separately, after Dial checks
// the selected peer. No credential bytes or alternate binds are accepted.
type adBrokerHandle struct {
	fqdn     string
	roots    *x509.CertPool
	certPin  [32]byte
	revision int64
}

type adBindMode uint8

const adBrokerProof adBindMode = 1

type adTransport struct {
	endpoint        string
	tls             *tls.Config
	handle          *adBrokerHandle
	bind            adBindMode
	followReferrals bool
}

var adHostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func (h *adBrokerHandle) valid() bool {
	if h == nil || h.roots == nil || h.certPin == [32]byte{} || h.revision <= 0 ||
		len(h.fqdn) > 253 || !strings.Contains(h.fqdn, ".") || net.ParseIP(h.fqdn) != nil {
		return false
	}
	for _, label := range strings.Split(h.fqdn, ".") {
		if !adHostLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// This is a fixture profile, not a dialer. Only canonical implicit TLS on
// provisional port 636 is representable. No URL parsing or StartTLS fallback.
func newADTransport(h *adBrokerHandle) (adTransport, error) {
	if !h.valid() {
		return adTransport{}, errAD
	}
	pin := h.certPin
	conf := &tls.Config{
		MinVersion: tls.VersionTLS12, ServerName: h.fqdn, RootCAs: h.roots,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 || state.PeerCertificates[0] == nil ||
				sha256.Sum256(state.PeerCertificates[0].Raw) != pin {
				return errAD
			}
			return nil
		},
	}
	return adTransport{endpoint: "ldaps://" + h.fqdn + ":636", tls: conf, handle: h, bind: adBrokerProof}, nil
}

func (p adTransport) pinned(peerID string, revision int64) bool {
	h := p.handle
	if !h.valid() || h.revision != revision || p.endpoint != "ldaps://"+h.fqdn+":636" ||
		p.tls == nil || p.tls.MinVersion < tls.VersionTLS12 || p.tls.ServerName != h.fqdn ||
		p.tls.RootCAs != h.roots || p.tls.InsecureSkipVerify || p.tls.VerifyConnection == nil ||
		p.bind != adBrokerProof || p.followReferrals {
		return false
	}
	// PeerID must fit the opaque ASCII identity field in the signed grant.
	prefix := []byte("fartex/containment/ad-peer/v1\x00" + p.endpoint + "\x00")
	sum := sha256.Sum256(append(prefix, h.certPin[:]...))
	return peerID == hex.EncodeToString(sum[:])
}

// Rebuild after checking the signed peer binding. A substituted callback
// on the recorded config must never be able to approve a different leaf.
func (p adTransport) verifyPeer(state tls.ConnectionState) error {
	trusted, err := newADTransport(p.handle)
	if err != nil {
		return errAD
	}
	return trusted.tls.VerifyConnection(state)
}

type adLDAPClient interface {
	SetTimeout(time.Duration)
	Modify(*ldap.ModifyRequest) error
	Close() error
}

var _ adLDAPClient = (*ldap.Conn)(nil)

// The fixture supplies go-ldap on an in-memory stream. Closing the stream
// first also releases a blocked Write before go-ldap shuts down its reader.
type adLDAPConn struct {
	client adLDAPClient
	stream io.Closer
}

func (conn adLDAPConn) Modify(ctx context.Context, req *ldap.ModifyRequest) error {
	if !boundedContext(ctx) || req == nil || nilADCapability(conn.client) || nilADCapability(conn.stream) {
		return errAD
	}
	conn.client.SetTimeout(10 * time.Second)
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(closed)
		conn.stream.Close()
		conn.client.Close()
	})
	defer func() {
		if !stop() {
			<-closed
		}
	}()
	if ctx.Err() != nil {
		return errAD
	}
	// Once handed to go-ldap the request may have been sent. Only an
	// explicit failed comparison proves that no change was applied.
	err := conn.client.Modify(req)
	if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchAttribute) {
		return errAD
	}
	if err != nil || ctx.Err() != nil {
		return c.ErrDispatchUnresolved
	}
	return nil
}
