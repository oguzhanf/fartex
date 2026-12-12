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
	"NewProcessName", "ParentProcessName", "Image", "ParentImage",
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

// Host names a computer. The key is the lower-case first label of a name, or the
// canonical text of an IP address. HOST1 and host1.corp.example are one host;
// the full name is kept as the display of the first form seen. A name made only
// of digits and dots that is not an IP address (10.1.1) is one name: it is not
// cut at the first dot, and it says so (attribute form: dotted_numeric).
func Host(name string) (ledger.EntityInput, bool) {
	name = strings.TrimLeft(prep(name), `\`)
	name = strings.TrimRight(name, ".")
	if isPlaceholder(name) {
		return ledger.EntityInput{}, false
	}
	if ip, ok := parseIP(name); ok {
		return entity(ledger.EntityHost, ip, ip, nil), true
	}
	if dottedNumeric(name) {
		return entity(ledger.EntityHost, name, name, map[string]any{"form": "dotted_numeric"}), true
	}
	label := name
	if i := strings.IndexByte(name, '.'); i >= 0 {
		label = name[:i]
	}
	if label == "" {
		return ledger.EntityInput{}, false
	}
	return entity(ledger.EntityHost, escape(strings.ToLower(label), false), name, nil), true
}

// HostKey is the key that Host gives a computer name, or "" when the name gives
// no host. The detection worker uses it to compare the computer in an event with
// the endpoint that the evidence was collected from.
func HostKey(name string) string {
	h, ok := Host(name)
	if !ok {
		return ""
	}
	return h.Key
}

// dottedNumeric is true for text made only of digits and dots, with a dot in it.
func dottedNumeric(name string) bool {
	dots := 0
	for i := 0; i < len(name); i++ {
		switch c := name[i]; {
		case c == '.':
			dots++
		case c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return dots > 0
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
