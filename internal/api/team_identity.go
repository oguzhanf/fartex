package api

import (
	"errors"
	"slices"
)

var errIdentityUnavailable = errors.New("identity provider unavailable")
var errTeamAccess = errors.New("team access denied")

type teamClaims struct {
	Issuer, Subject string
	Active          bool
	Groups          []string
}
type teamGrant struct {
	Issuer, Subject, Group, CaseID, Role string
	Revision                             uint64
}

// Fixture only. validate must independently verify signature, audience and
// expiry and return fresh claims. current supplies a local authorization.
type teamIdentity struct {
	validate      func() (teamClaims, error)
	current       func() teamGrant
	localRecovery func() bool
}

func (p teamIdentity) login() (teamGrant, error) {
	if p.validate == nil || p.current == nil {
		return teamGrant{}, errTeamAccess
	}
	c, err := p.validate()
	if err != nil || !c.Active {
		return teamGrant{}, errTeamAccess
	}
	g := p.current()
	if g.Issuer == "" || g.Subject == "" || g.Issuer != c.Issuer || g.Subject != c.Subject ||
		g.Group == "" || !slices.Contains(c.Groups, g.Group) || g.Revision == 0 || g.CaseID == "" || g.Role != "analyst" {
		return teamGrant{}, errTeamAccess
	}
	return g, nil
}

func (p teamIdentity) allowed(session teamGrant, caseID, op string) bool {
	current, err := p.login()
	return err == nil && current == session && caseID == current.CaseID && (op == "lookup" || op == "count" || op == "snippet")
}

// Recovery allows access to the portal repair flow only. No grant is issued.
func (p teamIdentity) recoverPortal() error {
	if p.validate != nil && p.localRecovery != nil {
		if _, err := p.validate(); errors.Is(err, errIdentityUnavailable) && p.localRecovery() {
			return nil
		}
	}
	return errTeamAccess
}
