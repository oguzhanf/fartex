package ledger

import (
	"crypto/sha256"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/safetext"
)

type IdentityScope struct {
	Authority, ObservationScope, Vantage string
}

type HostComparison string

type IdentityClaim struct {
	EntityID, Kind, Value string
	Scope                 IdentityScope
	ValidFrom, ValidUntil *time.Time
	Evidence              SupportRef
}

// HostWithScope is shared by the detector and the historical repair. Authority
// and observation identifiers are opaque. Only DNS names are case folded.
func HostWithScope(name string, scope IdentityScope) (EntityInput, bool) {
	name = strings.TrimLeft(strings.TrimSpace(name), `\`)
	name = strings.TrimSuffix(name, ".")
	if strings.Trim(name, "\x00") == "" {
		return EntityInput{}, false
	}
	value := strings.ToLower(name)
	switch value {
	case "", "-", "--", "(null)", "null", "n/a":
		return EntityInput{}, false
	}
	form := "opaque"
	switch {
	case strings.ContainsAny(name, ".:"):
		if addr, err := netip.ParseAddr(name); err == nil && addr.Zone() == "" {
			addr = addr.Unmap()
			if addr.IsUnspecified() {
				return EntityInput{}, false
			}
			form, value = "address", addr.String()
			name = value
		} else if strings.Trim(name, "0123456789.") == "" {
			form = "dotted_numeric"
		} else if validDNSName(name) {
			form = "fqdn"
			scope.ObservationScope, scope.Vantage = "", ""
		}
	case validDNSName(name):
		form = "short"
	}
	// Quote each component before hashing so embedded separators cannot
	// manufacture another scope. Keep long or invalid text out of the key.
	if form == "opaque" {
		value = name
	}
	digest := sha256.Sum256([]byte(fmt.Sprintf("%q|%q|%q|%q", scope.Authority, scope.ObservationScope, scope.Vantage, value)))
	key := fmt.Sprintf("v2:%s:%x", form, digest)
	if form == "fqdn" || form == "address" || form == "short" {
		key += ":" + value
	}
	return EntityInput{Kind: EntityHost, Key: key, Display: safetext.Display(name), Attrs: map[string]any{"form": form}}, true
}

func validDNSName(name string) bool {
	if len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}
