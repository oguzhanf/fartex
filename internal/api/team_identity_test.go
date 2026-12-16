package api

import (
	"errors"
	"testing"
)

func TestM8TeamOIDCScopesAndRecovers(t *testing.T) {
	claims := teamClaims{Issuer: "issuer", Subject: "sub", Active: true, Groups: []string{"read"}}
	grant := teamGrant{Issuer: "issuer", Subject: "sub", Group: "read", CaseID: "c1", Role: "analyst", Revision: 1}
	var unavailable bool
	provider := teamIdentity{
		validate: func() (teamClaims, error) {
			if unavailable {
				return teamClaims{}, errIdentityUnavailable
			}
			return claims, nil
		},
		current: func() teamGrant { return grant },
	}
	session, err := provider.login()
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"lookup", "count", "snippet"} {
		if !provider.allowed(session, "c1", op) || provider.allowed(session, "c2", op) {
			t.Fatal(op)
		}
		grant.Revision++
		if provider.allowed(session, "c1", op) {
			t.Fatal("stale", op)
		}
		grant.Revision--
	}
	for _, mode := range []string{"issuer", "subject", "inactive", "group", "unsigned", "role"} {
		t.Run(mode, func(t *testing.T) {
			old, oldGrant, p := claims, grant, provider
			defer func() { claims, grant = old, oldGrant }()
			switch mode {
			case "issuer":
				claims.Issuer = "other"
			case "subject":
				claims.Subject = "other"
			case "inactive":
				claims.Active = false
			case "group":
				claims.Groups = nil
			case "unsigned":
				p.validate = func() (teamClaims, error) { return claims, errors.New("signature refused") }
			case "role":
				grant.Role = "unknown"
			}
			if _, err := p.login(); err == nil || p.allowed(session, "c1", "lookup") {
				t.Fatal("unauthorized identity")
			}
		})
	}
	unavailable = true
	if _, err := provider.login(); err == nil || provider.allowed(session, "c1", "count") {
		t.Fatal("outage allowed evidence")
	}
	if provider.recoverPortal() == nil {
		t.Fatal("unapproved recovery")
	}
	provider.localRecovery = func() bool { return true }
	if provider.recoverPortal() != nil || provider.allowed(session, "c1", "snippet") {
		t.Fatal("portal recovery must remain isolated")
	}
	unavailable = false
	if _, err := provider.login(); err != nil {
		t.Fatal(err)
	}
}
