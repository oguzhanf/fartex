package ledger_test

import (
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestReachRegistryGuards(t *testing.T) {
	roles := ledgertest.OpenRoles(t)
	ctx := t.Context()
	admin, otherAdmin, investigator, approver, disabled := ledger.NewID(), ledger.NewID(), ledger.NewID(), ledger.NewID(), ledger.NewID()
	mustExec(t, roles.Owner, `INSERT INTO operators (id,name) VALUES
		($1,'fixture registrar'),($2,'fixture second registrar'),($3,'fixture investigator'),($4,'fixture approver'),($5,'fixture disabled')`,
		admin, otherAdmin, investigator, approver, disabled)
	c, err := roles.API.CreateCase(ctx, admin, "fixture registrar", "Registry test")
	if err != nil {
		t.Fatal(err)
	}
	otherCase, err := roles.API.CreateCase(ctx, admin, "fixture registrar", "Other registry case")
	if err != nil {
		t.Fatal(err)
	}
	const registerCase = `SELECT reach_register_case($1,$2)`
	const registerTarget = `SELECT reach_register_target($1,$2,$3,NULL)`
	const grant = `SELECT reach_grant_membership($1,$2,$3,$4,$5,$6)`
	refusedWith(t, roles.API, "non-admin actor", "FX001", registerCase, c.ID, investigator)
	mustExec(t, roles.Owner, `UPDATE operators SET investigator=true,approver=true,reach_admin=true WHERE id IN ($1,$2)`, admin, otherAdmin)
	mustExec(t, roles.Owner, `UPDATE operators SET investigator=false,approver=true WHERE id=$1`, approver)
	mustExec(t, roles.Owner, `UPDATE operators SET investigator=true,approver=false WHERE id=$1`, investigator)
	mustExec(t, roles.Owner, `UPDATE operators SET approver=true,reach_admin=true,disabled_at=now() WHERE id=$1`, disabled)
	refusedWith(t, roles.API, "disabled admin", "FX001", registerCase, c.ID, disabled)
	refused(t, roles.Agents, "agent register case as admin", registerCase, c.ID, admin)
	mustExec(t, roles.API, registerCase, c.ID, admin)
	mustExec(t, roles.API, registerCase, otherCase.ID, admin)
	refusedWith(t, roles.API, "duplicate case registration", "23505", registerCase, c.ID, admin)

	at := time.Now().UTC().Truncate(time.Second)
	authority := reach.Authority{Scope: reach.Scope{
		Target:      reach.Target{ID: "fixture-target", Revision: 1, ProfileID: "brokered:logs", ProfileRevision: 1, Operation: "read-logs", Purpose: "investigate", Destination: "fixture.example", Peer: "fixture-peer", Source: "fixture logs", Boundary: "fixture stream", CredentialBinding: "fixture-binding", CredentialRevision: 1},
		WindowStart: at.Add(-time.Hour), WindowEnd: at, ExpiresAt: at.Add(time.Hour),
		Limits: reach.Limits{Requests: 3, Pages: 3, Objects: 3, Bytes: 4096, Deadline: time.Second, Concurrent: 1},
	}, Owner: "fixture owner", Record: "fixture authority", IdentityVerified: true, Retention: 24 * time.Hour, ExpectedCoverage: "fixture logs"}
	for _, tc := range []struct {
		name, code string
		change     func(*reach.Authority)
	}{
		{"foreign case", "FX003", func(a *reach.Authority) { a.Scope.CaseID = otherCase.ID }},
		{"foreign tenant", "FX003", func(a *reach.Authority) { a.Scope.TenantID = "foreign" }},
		{"wrong policy", "FX003", func(a *reach.Authority) { a.Scope.PolicyRevision = 2 }},
		{"unverified identity", "FX003", func(a *reach.Authority) { a.IdentityVerified = false }},
		{"empty authority record", "FX003", func(a *reach.Authority) { a.Record = "" }},
		{"unsafe identifier", "FX003", func(a *reach.Authority) { a.Scope.Target.ID = "foo/bar" }},
		{"reserved import profile", "FX003", func(a *reach.Authority) { a.Scope.Target.ProfileID = "brokered:import-native-export" }},
		{"zero credential revision", "FX003", func(a *reach.Authority) { a.Scope.Target.CredentialRevision = 0 }},
		{"zero budget", "FX003", func(a *reach.Authority) { a.Scope.Limits.Bytes = 0 }},
		{"expired authority", "FX008", func(a *reach.Authority) {
			a.Scope.ExpiresAt = at.Add(-time.Minute)
			a.Scope.WindowEnd = at.Add(-time.Minute)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := authority
			tc.change(&bad)
			refusedWith(t, roles.API, tc.name, tc.code, registerTarget, c.ID, admin, bad)
		})
	}
	refused(t, roles.Agents, "agent register target as admin", registerTarget, c.ID, admin, authority)
	mustExec(t, roles.API, registerTarget, c.ID, admin, authority)
	otherProfile := authority
	otherProfile.Scope.Target.ProfileID = "brokered:other-logs"
	mustExec(t, roles.API, registerTarget, c.ID, admin, otherProfile)
	refusedWith(t, roles.API, "duplicate target registration", "23505", registerTarget, c.ID, admin, authority)
	var storedCase, storedTenant string
	var policy int
	if err := roles.Owner.QueryRow(ctx, `SELECT authority->'scope'->>'case_id',authority->'scope'->>'tenant_id',
		(authority->'scope'->>'policy_revision')::integer FROM reach_targets WHERE case_id=$1 AND profile_id=$2`, c.ID, authority.Scope.Target.ProfileID).
		Scan(&storedCase, &storedTenant, &policy); err != nil || storedCase != c.ID || storedTenant != "kit" || policy != 1 {
		t.Fatalf("derived case, tenant, policy = %q, %q, %d, %v", storedCase, storedTenant, policy, err)
	}

	target, profile := authority.Scope.Target.ID, authority.Scope.Target.ProfileID
	refused(t, roles.Agents, "agent grant membership as admin", grant, c.ID, admin, approver, target, profile, "approve")
	refusedWith(t, roles.API, "non-admin grant", "FX001", grant, c.ID, investigator, approver, target, profile, "approve")
	refusedWith(t, roles.API, "cross-case grant", "FX004", grant, otherCase.ID, admin, approver, target, profile, "approve")
	refusedWith(t, roles.API, "disabled recipient", "FX005", grant, c.ID, admin, disabled, target, profile, "approve")
	refusedWith(t, roles.API, "recipient needs approver role", "FX005", grant, c.ID, admin, investigator, target, profile, "approve")
	refusedWith(t, roles.API, "recipient needs investigator role", "FX005", grant, c.ID, admin, approver, target, profile, "request")
	mustExec(t, roles.API, grant, c.ID, admin, approver, target, profile, "approve")
	mustExec(t, roles.API, grant, c.ID, admin, approver, target, profile, "approve") // Idempotent retry.
	mustExec(t, roles.API, grant, c.ID, admin, admin, target, profile, "request")
	refusedWith(t, roles.API, "self-grant with request", "FX006", grant, c.ID, admin, admin, target, profile, "approve")
	refusedWith(t, roles.API, "self-grant with request on another profile", "FX006", grant, c.ID, admin, admin, target, otherProfile.Scope.Target.ProfileID, "approve")
	mustExec(t, roles.API, grant, c.ID, otherAdmin, admin, target, profile, "approve")
	mustExec(t, roles.API, grant, c.ID, otherAdmin, otherAdmin, target, profile, "approve")
	refusedWith(t, roles.API, "reverse self-grant", "FX006", grant, c.ID, otherAdmin, otherAdmin, target, profile, "request")
	if n := count(t, roles.Owner, `SELECT count(*) FROM reach_memberships WHERE case_id=$1 AND actor_id=$2
		AND can_request AND can_approve AND revision=2 AND operation='read-logs'`, c.ID, admin); n != 1 {
		t.Errorf("confirmed membership = %d, want 1", n)
	}
	for action, want := range map[string]int{"reach.case_registered": 1, "reach.target_registered": 2, "reach.membership_granted": 4} {
		if got := count(t, roles.Owner, `SELECT count(*) FROM audit_log WHERE action=$1 AND detail->>'case_id'=$2`, action, c.ID); got != want {
			t.Errorf("%s audit records = %d, want %d", action, got, want)
		}
		if got := count(t, roles.Owner, `SELECT count(*) FROM case_events WHERE type=$1 AND case_id=$2`, action, c.ID); got != want {
			t.Errorf("%s case events = %d, want %d", action, got, want)
		}
	}
}
