// Package normalize turns what an event log says into bounded, comparable
// entities and relations. Everything here treats its input as hostile text: it
// is cut to a bound, made valid UTF-8, and never used as a path, a command or a
// query. The rules are written in docs/decisions/M1c-entity-rules.md.
package normalize

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/safetext"
)

// Bounds. They are named so a test and the documentation can refer to them.
const (
	// MaxFieldBytes is the most that is kept of one event field.
	MaxFieldBytes = 4 << 10
	// MaxFieldsBytes is the most that is kept of the fields of one event.
	MaxFieldsBytes = 64 << 10
	// MaxKeyBytes bounds an entity key. A longer key keeps its start and ends in
	// a hash of the whole, so two different long names never share a key.
	MaxKeyBytes = 512
	// MaxDisplayBytes bounds the text that names an entity.
	MaxDisplayBytes = 512
)

// separator joins the host and the path in the key of a process or a file. The
// text of a key never contains it: control characters are written out.
const separator = "\x1f"

// AllowedFields is the allow-list of event fields that leave the detection
// service. Only these names are kept, in this order. Nothing else of an event is
// stored or served: there is no raw event dump.
var AllowedFields = []string{
	"SubjectUserName", "SubjectDomainName", "TargetUserName", "TargetDomainName",
	"LogonType", "IpAddress", "WorkstationName",
	"NewProcessName", "ParentProcessName", "Image", "ParentImage", "ProcessGuid", "ParentProcessGuid",
	"CommandLine", "ParentCommandLine", "User",
	"TargetFilename", "DestinationIp", "DestinationPort", "SourceIp", "Initiated",
	"ServiceName", "ImagePath", "AccountName", "TaskName", "ScriptBlockText",
}

var allowed = func() map[string]bool {
	m := make(map[string]bool, len(AllowedFields))
	for _, name := range AllowedFields {
		m[name] = true
	}
	return m
}()

// Allowed reports whether an event field is in the allow-list.
func Allowed(name string) bool { return allowed[name] }

// Clean makes text safe to store: valid UTF-8, no NUL (PostgreSQL cannot hold
// it), at most max bytes, cut at a character boundary. Nothing else changes: the
// text stays data.
func Clean(s string, max int) string { return safetext.Clean(s, max) }

func cut(s string, max int) string { return safetext.Cut(s, max) }

// SelectFields keeps the allow-listed fields of an event as text. Numbers and
// booleans are written as text; null, objects and lists are dropped. Each value
// is cut to MaxFieldBytes and the whole map to MaxFieldsBytes.
func SelectFields(data map[string]any) map[string]string {
	out := map[string]string{}
	total := 0
	for _, name := range AllowedFields {
		value, present := data[name]
		if !present {
			continue
		}
		text, ok := fieldText(value)
		if !ok {
			continue
		}
		text = Clean(text, MaxFieldBytes)
		if total+len(name)+len(text) > MaxFieldsBytes {
			continue
		}
		total += len(name) + len(text)
		out[name] = text
	}
	return out
}

func fieldText(v any) (string, bool) {
	switch value := v.(type) {
	case string:
		return value, true
	case bool:
		if value {
			return "true", true
		}
		return "false", true
	case float64:
		if value == float64(int64(value)) {
			return fmt.Sprintf("%d", int64(value)), true
		}
		return fmt.Sprintf("%g", value), true
	case interface{ String() string }: // json.Number
		return value.String(), true
	}
	return "", false
}

// prep makes a value ready to compare: NUL removed, valid UTF-8, trimmed.
func prep(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	return strings.TrimSpace(s)
}

// isPlaceholder is true for the values that mean "nothing here".
func isPlaceholder(s string) bool {
	switch strings.ToLower(s) {
	case "", "-", "--", "(null)", "null", "n/a":
		return true
	}
	return false
}

// escape writes control characters as visible text (see internal/safetext).
func escape(s string, bidi bool) string { return safetext.Escape(s, bidi) }

func display(s string) string { return safetext.Display(s) }

// bound keeps a key within MaxKeyBytes. A long key becomes its start, a hash
// mark and a hash of the whole key.
func bound(key string) string {
	if len(key) <= MaxKeyBytes {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return cut(key, MaxKeyBytes-20) + "#" + hex.EncodeToString(sum[:8])
}

func entity(kind, key, shown string, attrs map[string]any) ledger.EntityInput {
	return ledger.EntityInput{Kind: kind, Key: bound(key), Display: display(shown), Attrs: attrs}
}

// Host and HostKey are for callers without source context. Ingestion uses
// HostWithScope to keep weak observations local to their source.
func Host(name string) (ledger.EntityInput, bool) {
	return HostWithScope(name, ledger.IdentityScope{})
}

func HostWithScope(name string, scope ledger.IdentityScope) (ledger.EntityInput, bool) {
	return ledger.HostWithScope(name, scope)
}

func HostKey(name string) string {
	h, _ := Host(name)
	return h.Key
}

// CompareHostClaims compares names, not physical machines. Even a matching
// address at a common vantage is insufficient to establish host identity.
func CompareHostClaims(left, right ledger.IdentityClaim) ledger.HostComparison {
	a, okA := HostWithScope(left.Value, left.Scope)
	b, okB := HostWithScope(right.Value, right.Scope)
	if !okA || !okB || left.Scope.Authority != right.Scope.Authority {
		return "unknown"
	}
	for _, claim := range []ledger.IdentityClaim{left, right} {
		if claim.ValidFrom != nil && claim.ValidUntil != nil && !claim.ValidFrom.Before(*claim.ValidUntil) {
			return "unknown"
		}
	}
	if left.ValidUntil != nil && right.ValidFrom != nil && !right.ValidFrom.Before(*left.ValidUntil) ||
		right.ValidUntil != nil && left.ValidFrom != nil && !left.ValidFrom.Before(*right.ValidUntil) {
		return "unknown"
	}
	form := a.Attrs["form"]
	if form != b.Attrs["form"] || left.Kind != "" && left.Kind != form || right.Kind != "" && right.Kind != form {
		return "unknown"
	}
	switch form {
	case "fqdn":
	case "short":
		if left.Scope.ObservationScope == "" || left.Scope != right.Scope {
			return "unknown"
		}
	default:
		return "unknown"
	}
	if a.Key == b.Key {
		return "same"
	}
	return "different"
}

// TrustedHostBinding must come from a verified authority. The detector has
// no such source and never constructs this from event fields or entity IDs.
type TrustedHostBinding struct {
	Short, Qualified      string
	Scope                 ledger.IdentityScope
	ValidFrom, ValidUntil time.Time
	Evidence              ledger.SupportRef
}

func CompareBoundHosts(short, qualified ledger.IdentityClaim, binding TrustedHostBinding, at time.Time) ledger.HostComparison {
	ref := binding.Evidence
	if binding.Scope.Authority == "" || binding.Scope.ObservationScope == "" ||
		short.Scope != binding.Scope || qualified.Scope != binding.Scope ||
		ref.Kind == "" || ref.ObjectID == "" || ref.EvidenceID == "" || ref.Locator == "" ||
		binding.ValidFrom.IsZero() || at.Before(binding.ValidFrom) || !at.Before(binding.ValidUntil) {
		return "unknown"
	}
	for _, c := range []ledger.IdentityClaim{short, qualified} {
		if c.ValidFrom != nil && at.Before(*c.ValidFrom) || c.ValidUntil != nil && !at.Before(*c.ValidUntil) {
			return "unknown"
		}
	}
	if CompareHostClaims(short, ledger.IdentityClaim{Kind: "short", Value: binding.Short, Scope: binding.Scope}) == "same" &&
		CompareHostClaims(qualified, ledger.IdentityClaim{Kind: "fqdn", Value: binding.Qualified, Scope: binding.Scope}) == "same" {
		return "same"
	}
	return "unknown"
}

func parseIP(text string) (string, bool) {
	addr, err := netip.ParseAddr(text)
	if err != nil {
		return "", false
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() {
		return "", false
	}
	return strings.ToLower(addr.String()), true
}

// Address names a network peer by the canonical text of its IP address.
func Address(text string) (ledger.EntityInput, bool) {
	text = prep(text)
	if isPlaceholder(text) {
		return ledger.EntityInput{}, false
	}
	ip, ok := parseIP(text)
	if !ok {
		return ledger.EntityInput{}, false
	}
	return entity(ledger.EntityAddress, ip, ip, nil), true
}

var builtinDomains = map[string]bool{
	"nt authority": true, "nt service": true, "window manager": true, "font driver host": true,
	"iis apppool": true, "nt virtual machine": true, "builtin": true,
}

var builtinNames = map[string]bool{
	"system": true, "localsystem": true, "local service": true, "localservice": true,
	"network service": true, "networkservice": true, "anonymous logon": true,
}

// ParseAccount reads one account text that may hold the domain: DOMAIN\name or
// a bare name or a user principal name.
func ParseAccount(text string) (ledger.EntityInput, bool) { return Account("", text) }

// Account names an account. With a domain, the key is the lower-case
// domain\name. Without one, the name is its own entity and says so (attribute
// domain_unknown): it is never merged with a domain account by guess. A user
// principal name (name@domain) is its own entity as well, because the DNS name
// of a domain does not prove which NetBIOS name it has.
func Account(domain, name string) (ledger.EntityInput, bool) {
	domain, name = prep(domain), prep(name)
	if isPlaceholder(domain) {
		domain = ""
	}
	if domain == "" {
		if i := strings.IndexByte(name, '\\'); i > 0 && i < len(name)-1 {
			domain, name = prep(name[:i]), prep(name[i+1:])
			if isPlaceholder(domain) {
				domain = ""
			}
		}
	}
	if isPlaceholder(name) {
		return ledger.EntityInput{}, false
	}
	lowerName := strings.ToLower(name)
	attrs := map[string]any{}
	if strings.HasSuffix(name, "$") {
		attrs["machine"] = true
	}
	var key, shown string
	switch {
	case domain != "":
		key, shown = escape(strings.ToLower(domain), false)+`\`+escape(lowerName, false), domain+`\`+name
		if builtinDomains[strings.ToLower(domain)] {
			attrs["builtin"] = true
		}
	case strings.Count(name, "@") == 1 && !strings.HasPrefix(name, "@") && !strings.HasSuffix(name, "@"):
		key, shown = escape(lowerName, false), name
		attrs["form"] = "upn"
	default:
		key, shown = escape(lowerName, false), name
		attrs["domain_unknown"] = true
		if builtinNames[lowerName] {
			attrs["builtin"] = true
		}
	}
	return entity(ledger.EntityAccount, key, shown, attrs), true
}

// Process names a program image on a host: the key is the host key and the
// lower-case image path. The text is never opened as a path.
func Process(host ledger.EntityInput, image string) (ledger.EntityInput, bool) {
	return onHost(ledger.EntityProcess, host, image)
}

// File names a file on a host in the same way.
func File(host ledger.EntityInput, path string) (ledger.EntityInput, bool) {
	return onHost(ledger.EntityFile, host, path)
}

func onHost(kind string, host ledger.EntityInput, path string) (ledger.EntityInput, bool) {
	path = prep(path)
	if isPlaceholder(path) || host.Key == "" {
		return ledger.EntityInput{}, false
	}
	return entity(kind, host.Key+separator+escape(strings.ToLower(path), false), path, nil), true
}

// ref returns the reference of an entity.
func ref(e ledger.EntityInput) ledger.EntityRef { return ledger.EntityRef{Kind: e.Kind, Key: e.Key} }
