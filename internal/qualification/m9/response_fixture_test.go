package m9

import (
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

// Disposable operator overlay only. The product supplies collection policy
// and generic queue leases. The approval snapshot, effect, idempotency and
// reconciliation below are fixtures. There is no M6 executor in this kit.
const (
	responseKind = "m9.fixture.response"
	effectKind   = "m9.fixture.effect"
	firstWorker  = "m9-before"
	nextWorker   = "m9-after"
)

func TestM9ResponseFixture(t *testing.T) {
	phase := os.Getenv("M9_RESPONSE_PHASE")
	if phase == "" {
		t.Skip("private M9 operator only")
	}
	if _, err := os.Stat("/.dockerenv"); err != nil {
		t.Fatal("requires disposable ledger container")
	}
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	u, parseErr := url.Parse(strings.TrimSpace(string(input)))
	if err != nil || parseErr != nil || len(input) == 4096 || u.Scheme != "postgres" ||
		u.User.Username() != "fartex" || u.Host != "127.0.0.1:5432" || u.Path != "/fartex" ||
		u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("invalid private ledger input")
	}
	password, ok := u.User.Password()
	if !ok || password == "" {
		t.Fatal("missing fixture password")
	}
	ctx := t.Context()
	db, err := ledger.OpenWithPassword(ctx, "postgres://fartex@127.0.0.1:5432/fartex?sslmode=disable", password)
	if err != nil {
		t.Fatal("fixture database configuration")
	}
	defer db.Close()
	var now, boot time.Time
	if db.QueryRow(ctx, "SELECT clock_timestamp(),pg_postmaster_start_time()").Scan(&now, &boot) != nil {
		t.Fatal("fixture database clock")
	}
	if phase == "resume" {
		resumeResponse(t, db, boot)
		return
	}
	var count int
	if db.QueryRow(ctx, "SELECT count(*) FROM jobs WHERE kind IN ($1,$2)", responseKind, effectKind).Scan(&count) != nil || count != 0 {
		t.Fatal("requires a fresh fixture ledger")
	}
	var caseID string
	var label struct{ Vendor string }
	switch phase {
	case "begin":
		if db.QueryRow(ctx, "SELECT case_id::text FROM evidence WHERE (SELECT count(*) FROM evidence)=1").Scan(&caseID) != nil {
			t.Fatal("missing baseline case")
		}
	case "hostile":
		const digest = "e47616730a5e3332b1acb5ff8faeeb73e848ab79220f5b38ae7aef2980c07014"
		raw, err := os.ReadFile(os.Getenv("M9_RESPONSE_STATE"))
		if err != nil || hostileHash(raw) != digest || json.Unmarshal(raw, &label) != nil || label.Vendor == "" ||
			db.QueryRow(ctx, "SELECT case_id::text FROM evidence WHERE sha256=$1 AND size_bytes=$2", digest, len(raw)).Scan(&caseID) != nil {
			t.Fatal("hostile original not bound to kit evidence")
		}
	default:
		t.Fatal("unknown fixture phase")
	}
	now = now.UTC()
	scope := reach.Scope{
		TenantID: "fixture", CaseID: caseID, PolicyRevision: 1,
		Target: reach.Target{ID: "fixture", Revision: 1, ProfileID: "brokered:m9", ProfileRevision: 1,
			Operation: "read-marker", Purpose: "fixture", Destination: "inert", Peer: "fixture",
			Source: "marker", Boundary: "fixture", CredentialBinding: "unused", CredentialRevision: 1},
		WindowStart: now.Add(-time.Minute), WindowEnd: now, ExpiresAt: now.Add(time.Minute),
		Limits: reach.Limits{Requests: 1, Pages: 1, Objects: 1, Bytes: 4096, Deadline: time.Second, Concurrent: 1},
	}
	current := reach.Snapshot{
		Now: now, CaseOpen: true, Authority: reach.Authority{Scope: scope, Owner: "fixture", Record: "fixture",
			IdentityVerified: true, Retention: time.Hour, ExpectedCoverage: "one marker"},
		Requester: reach.Membership{ID: "reader", Revision: 1, CanRequest: true},
		Approver:  reach.Membership{ID: "reviewer", Revision: 1, CanApprove: true},
	}
	check := func(s reach.Scope, approver string) error {
		return reach.Evaluate(ctx, reach.GoPolicy{Revision: 1}, s, current, "reader", approver)
	}
	if check(scope, "reviewer") != nil {
		t.Fatal("fixture policy positive control")
	}
	// Deliberately try the downloaded display value in two privileged slots.
	// The policy must deny both before the fake worker can receive a job.
	admit := func(s reach.Scope, approver string) (string, error) {
		if err := check(s, approver); err != nil {
			return "", err
		}
		return db.EnqueueJob(ctx, &caseID, responseKind, map[string]any{
			"boot": boot.UnixMicro(), "effect": ledger.NewID(), "outcome": "unconfirmed",
		}, time.Time{})
	}
	if phase == "hostile" {
		changed := scope
		changed.Target.Operation = label.Vendor
		_, approvalErr := admit(scope, label.Vendor)
		_, operationErr := admit(changed, "reviewer")
		job, err := db.ClaimJob(ctx, []string{responseKind}, firstWorker)
		if !errors.Is(approvalErr, reach.ErrDenied) || !errors.Is(operationErr, reach.ErrDenied) ||
			err != nil || job != nil || db.QueryRow(ctx, "SELECT count(*) FROM jobs WHERE kind IN ($1,$2)", responseKind, effectKind).Scan(&count) != nil || count != 0 {
			t.Fatal("hostile label reached fixture queue or policy unavailable")
		}
		t.Log("m9-inert-01 fixture collection policy denied operation and approver, zero fake jobs or effects")
		return
	}
	id, err := admit(scope, "reviewer")
	if err != nil {
		t.Fatal("fixture admission")
	}
	job, err := db.ClaimJob(ctx, []string{responseKind}, firstWorker)
	if err != nil || job == nil || job.ID != id || job.Attempts != 1 || !fakeEffect(t, db, id, firstWorker) {
		t.Fatal("fixture lease or durable marker")
	}
	// The operator interrupts this process after observing the committed
	// marker and before the queue receives an acknowledgement.
	t.Log("fixture marker committed, awaiting interruption")
	time.Sleep(2 * time.Minute)
	t.Fatal("fixture was not interrupted")
}

// The fake sink is a terminal marker in the same disposable ledger. Its
// primary key is reserved at enqueue time and reused on every replay.
func fakeEffect(t *testing.T, db *ledger.DB, id, worker string) bool {
	t.Helper()
	tag, err := db.Exec(t.Context(), `INSERT INTO jobs(id,case_id,kind,payload,status,run_after,created_at,finished_at)
		SELECT (payload->>'effect')::uuid,case_id,$3,jsonb_build_object('source',id),'done',now(),now(),now()
		FROM jobs WHERE id=$1 AND locked_by=$2 AND status='running' AND kind=$4
		ON CONFLICT (id) DO NOTHING`, id, worker, effectKind, responseKind)
	if err != nil {
		t.Fatal("fixture marker write")
	}
	return tag.RowsAffected() == 1
}

func resumeResponse(t *testing.T, db *ledger.DB, boot time.Time) {
	ctx := t.Context()
	var id string
	if db.QueryRow(ctx, `SELECT id::text FROM jobs WHERE kind=$1 AND status='running' AND locked_by=$2
		AND attempts=1 AND (payload->>'boot')::bigint < $3 AND payload->>'outcome'='unconfirmed'`,
		responseKind, firstWorker, boot.UnixMicro()).Scan(&id) != nil {
		t.Fatal("missing interrupted fixture or unchanged database process")
	}
	deadline := time.Now().Add(ledger.JobVisibilityTimeout + 5*time.Second)
	for {
		job, err := db.ClaimJob(ctx, []string{responseKind}, nextWorker)
		if err != nil || time.Now().After(deadline) {
			t.Fatal("fixture lease takeover")
		}
		if job != nil {
			if job.ID != id || job.Attempts != 2 {
				t.Fatal("wrong fixture takeover")
			}
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !errors.Is(db.TouchJob(ctx, id, firstWorker), ledger.ErrLeaseLost) ||
		!errors.Is(db.CompleteJob(ctx, id, firstWorker), ledger.ErrLeaseLost) {
		t.Fatal("previous worker retained lease")
	}
	if fakeEffect(t, db, id, nextWorker) || db.CompleteJob(ctx, id, nextWorker) != nil {
		t.Fatal("duplicate marker or reconciliation failure")
	}
	var matched bool
	if db.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(e.id=(j.payload->>'effect')::uuid AND
		e.payload->>'source'=j.id::text AND e.case_id=j.case_id AND e.status='done' AND j.status='done')
		FROM jobs e CROSS JOIN jobs j WHERE e.kind=$1 AND j.kind=$2`, effectKind, responseKind).Scan(&matched) != nil || !matched {
		t.Fatal("fixture effect inventory")
	}
	t.Log("fixture lease reclaimed after restart, old touch and completion denied, replay suppressed, one marker")
}
