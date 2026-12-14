package normalize

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// Event is what an extractor reads: the facts of one matched event.
type Event struct {
	Channel  string
	EventID  int
	Computer string
	RecordID uint64
	// DirectoryID identifies the account of this event only when supplied
	// with a verified directory authority. Neither is read from Fields.
	DirectoryID, DirectoryAuthority string
	// Fields are the allow-listed fields (see SelectFields).
	Fields map[string]string
}

// Result is what one event says about hosts, accounts, programs, files and
// addresses. Host is the computer that wrote the event. Links are the other
// entities of the event, each with its role. Edges name entities by reference;
// every reference is the host or one of the links.
type Result struct {
	Host  *ledger.EntityInput
	Links []ledger.EntityLink
	Edges []ledger.EdgeInput
}

const (
	channelSysmon     = "microsoft-windows-sysmon/operational"
	channelPowerShell = "microsoft-windows-powershell/operational"
)

// Extract applies the extractor of the event's family. An event of a family
// that has no extractor still gives its host.
func Extract(ev Event) Result {
	return ExtractWithScope(ev, ledger.IdentityScope{})
}

func ExtractWithScope(ev Event, scope ledger.IdentityScope) Result {
	var r Result
	// Without a lease interval an address is a claim for this record only.
	addressScope := scope
	if scope.ObservationScope != "" {
		addressScope.ObservationScope = fmt.Sprintf("%q:%q:%d", scope.ObservationScope, ev.Channel, ev.RecordID)
	}
	if host, ok := HostWithScope(ev.Computer, scope); ok {
		if host.Attrs["form"] == "address" {
			host, _ = HostWithScope(ev.Computer, addressScope)
		}
		r.Host = &host
	}
	channel := strings.ToLower(ev.Channel)
	b := builder{res: &r, fields: ev.Fields, sysmon: channel == channelSysmon, addressScope: addressScope,
		directoryID: ev.DirectoryID, directoryAuthority: ev.DirectoryAuthority}
	switch {
	case channel == "security" && ev.EventID == 4624:
		b.logon()
	case channel == "security" && ev.EventID == 4625:
		b.failedLogon()
	case channel == "security" && ev.EventID == 4688:
		b.processCreated4688()
	case channel == channelSysmon && ev.EventID == 1:
		b.processCreatedSysmon()
	case channel == channelSysmon && ev.EventID == 3:
		b.network()
	case channel == channelSysmon && ev.EventID == 11:
		b.fileCreated()
	case channel == "system" && ev.EventID == 7045:
		b.serviceInstalled()
	case channel == "security" && ev.EventID == 4698:
		b.taskCreated()
	case channel == channelPowerShell && ev.EventID == 4104:
		// The host is all that the script block names; its text stays a field.
	}
	return r
}

type builder struct {
	res                             *Result
	fields                          map[string]string
	sysmon                          bool
	addressScope                    ledger.IdentityScope
	directoryID, directoryAuthority string
}

func (b *builder) field(name string) string { return b.fields[name] }

func (b *builder) link(role string, e ledger.EntityInput) ledger.EntityRef {
	switch e.Kind {
	case ledger.EntityAccount:
		if !isPlaceholder(strings.TrimSpace(b.directoryAuthority)) && !isPlaceholder(strings.TrimSpace(b.directoryID)) {
			e.Key = fmt.Sprintf("v2:directory:%x", sha256.Sum256([]byte(fmt.Sprintf("%q:%q", b.directoryAuthority, b.directoryID))))
			e.Attrs["alias"] = e.Display
			e.Attrs["directory_authority"] = b.directoryAuthority
		}
	case ledger.EntityAddress:
		if b.addressScope != (ledger.IdentityScope{}) {
			h, _ := HostWithScope(e.Display, b.addressScope)
			e.Key = h.Key
		}
	}
	for _, l := range b.res.Links {
		if l.Entity.Kind == e.Kind && l.Entity.Key == e.Key {
			return ref(e)
		}
	}
	b.res.Links = append(b.res.Links, ledger.EntityLink{Entity: e, Role: role})
	return ref(e)
}

// edge records a relation. An edge that names a process or a file is made from
// a path, not from a process instance, so it is inferred; the others (an account
// logged on to a host, an address connected from a host) are observed.
func (b *builder) edge(src, dst ledger.EntityRef, kind string) {
	for _, e := range b.res.Edges {
		if e.Src == src && e.Dst == dst && e.Kind == kind {
			return
		}
	}
	certainty := "observed"
	if byPath(src) || byPath(dst) {
		certainty = "inferred"
	}
	b.res.Edges = append(b.res.Edges, ledger.EdgeInput{Src: src, Dst: dst, Kind: kind, Certainty: certainty})
}

func byPath(e ledger.EntityRef) bool {
	return e.Kind == ledger.EntityFile || e.Kind == ledger.EntityProcess && !strings.HasPrefix(e.Key, "v2:instance:")
}

func (b *builder) hostRef() (ledger.EntityRef, bool) {
	if b.res.Host == nil {
		return ledger.EntityRef{}, false
	}
	return ref(*b.res.Host), true
}

func (b *builder) logon() {
	host, haveHost := b.hostRef()
	if account, ok := Account(b.field("TargetDomainName"), b.field("TargetUserName")); ok {
		a := b.link("account", account)
		if haveHost {
			b.edge(a, host, ledger.EdgeLoggedOnTo)
		}
	}
	if address, ok := Address(b.field("IpAddress")); ok {
		a := b.link("address", address)
		if haveHost {
			b.edge(a, host, ledger.EdgeConnectedFrom)
		}
	}
}

// failedLogon names the account that was tried. A failed logon logged nobody on,
// so it has no edge.
func (b *builder) failedLogon() {
	if account, ok := Account(b.field("TargetDomainName"), b.field("TargetUserName")); ok {
		b.link("account", account)
	}
	if address, ok := Address(b.field("IpAddress")); ok {
		b.link("address", address)
	}
}

func (b *builder) process(role string, image string) (ledger.EntityRef, bool) {
	if b.res.Host == nil {
		return ledger.EntityRef{}, false
	}
	p, ok := Process(*b.res.Host, image)
	if b.sysmon {
		guid := b.field("ProcessGuid")
		if role == "parent" {
			guid = b.field("ParentProcessGuid")
		}
		if len(guid) == 38 && guid[0] == '{' && guid[37] == '}' {
			guid = guid[1:37]
		}
		guid = strings.ToLower(guid)
		if ledger.ValidID(guid) && guid != "00000000-0000-0000-0000-000000000000" {
			if !ok {
				image = guid
			}
			p = entity(ledger.EntityProcess, "v2:instance:"+b.res.Host.Key+separator+guid, image, map[string]any{"instance": guid})
			ok = true
		}
	}
	if !ok {
		return ledger.EntityRef{}, false
	}
	r := b.link(role, p)
	b.edge(r, ref(*b.res.Host), ledger.EdgeRanOn)
	return r, true
}

func (b *builder) processTree(image, parent string, account ledger.EntityInput, haveAccount bool) {
	child, ok := b.process("process", image)
	if !ok {
		return
	}
	if p, ok := b.process("parent", parent); ok {
		b.edge(p, child, ledger.EdgeStarted)
	}
	if haveAccount {
		b.edge(child, b.link("account", account), ledger.EdgeRanAs)
	}
}

func (b *builder) processCreated4688() {
	// Target is the account the new process runs as; when it is absent, the
	// creator is the best statement the event makes.
	account, ok := Account(b.field("TargetDomainName"), b.field("TargetUserName"))
	if !ok {
		account, ok = Account(b.field("SubjectDomainName"), b.field("SubjectUserName"))
	}
	b.processTree(b.field("NewProcessName"), b.field("ParentProcessName"), account, ok)
}

func (b *builder) processCreatedSysmon() {
	account, ok := ParseAccount(b.field("User"))
	b.processTree(b.field("Image"), b.field("ParentImage"), account, ok)
}

func (b *builder) network() {
	proc, ok := b.process("process", b.field("Image"))
	if !ok {
		return
	}
	address, ok := Address(b.field("DestinationIp"))
	if !ok {
		return
	}
	a := b.link("address", address)
	switch strings.ToLower(b.field("Initiated")) {
	case "true":
		b.edge(proc, a, ledger.EdgeConnectedTo)
	case "false":
		b.edge(a, proc, ledger.EdgeConnectedFrom)
	}
	if account, ok := ParseAccount(b.field("User")); ok {
		b.edge(proc, b.link("account", account), ledger.EdgeRanAs)
	}
}

func (b *builder) fileCreated() {
	proc, ok := b.process("process", b.field("Image"))
	if !ok || b.res.Host == nil {
		return
	}
	if file, ok := File(*b.res.Host, b.field("TargetFilename")); ok {
		b.edge(proc, b.link("file", file), ledger.EdgeWrote)
	}
}

// serviceInstalled links the program and the account of a new service to the
// finding. The event says that a service was installed, not that it ran, so it
// has no edge.
func (b *builder) serviceInstalled() {
	if b.res.Host != nil {
		if file, ok := File(*b.res.Host, executableOf(b.field("ImagePath"))); ok {
			b.link("file", file)
		}
	}
	if account, ok := ParseAccount(b.field("AccountName")); ok {
		b.link("account", account)
	}
}

func (b *builder) taskCreated() {
	if account, ok := Account(b.field("SubjectDomainName"), b.field("SubjectUserName")); ok {
		b.link("account", account)
	}
}

// executableOf reads the program out of a command line, for display and for the
// graph only. It is never run and never opened.
func executableOf(command string) string {
	command = strings.TrimSpace(command)
	if strings.HasPrefix(command, `"`) {
		if end := strings.IndexByte(command[1:], '"'); end >= 0 {
			return command[1 : 1+end]
		}
		return strings.Trim(command, `"`)
	}
	if i := strings.Index(strings.ToLower(command), ".exe"); i >= 0 {
		return command[:i+4]
	}
	if i := strings.IndexAny(command, " \t"); i > 0 {
		return command[:i]
	}
	return command
}
