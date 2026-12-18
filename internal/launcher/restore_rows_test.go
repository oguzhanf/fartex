package launcher

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
)

func fakeDumpRows(value string) string {
	var rows strings.Builder
	for _, name := range strings.Fields(restoreTables) {
		switch name {
		case "schema_migrations":
			rows.WriteString("COPY public.schema_migrations (version, applied_at) FROM stdin;\n")
			for i := 1; i <= restoreSchemaVersion; i++ {
				fmt.Fprintf(&rows, "%d\t2000-01-01 00:00:00+00\n", i)
			}
		case "ledger_meta":
			fmt.Fprintf(&rows, "COPY public.ledger_meta (key, value) FROM stdin;\nfixture\t%s\n", value)
		default:
			fmt.Fprintf(&rows, "COPY public.%s (id) FROM stdin;\n", name)
		}
		rows.WriteString("\\.\n")
	}
	return rows.String()
}

func TestRestoreRequiresContainmentTables(t *testing.T) {
	if restoreSchemaVersion < 53 {
		t.Error("restore schema predates containment audit")
	}
	dump := fakeDumpRows("value")
	for _, name := range strings.Fields(`
		containment_observers containment_observation_evidence containment_observations
		containment_dispatches containment_dispatch_receipts
		containment_endpoints containment_recovery_receipts containment_clearance_audit containment_audit
		containment_audit_head containment_refusal_counts
		containment_release_proofs containment_release_proposals
		containment_admission_profiles containment_admissions containment_rearms containment_reviews
		containment_stop_events containment_stop_operators containment_stop_state
		containment_clearances containment_control containment_decisions containment_delegations
		containment_grants containment_inventory containment_jobs containment_members containment_parents
		containment_requests containment_targets`) {
		block := "COPY public." + name + " (id) FROM stdin;\n\\.\n"
		without := strings.Replace(dump, block, "", 1)
		if without == dump || readDumpRows(strings.NewReader(without), nil, io.Discard) == nil {
			t.Errorf("missing %s must invalidate restore", name)
		}
	}
}

func TestRestoreRowsRejectsMalformedDataBeforeStoppingServices(t *testing.T) {
	const header = "COPY public.ledger_meta (key, value) FROM stdin;"
	last := fmt.Sprintf("%d\t2000-01-01 00:00:00+00\n", restoreSchemaVersion)
	for _, tt := range []struct {
		name, old, replacement string
	}{
		{"older", last, ""},
		{"newer", last, last + "999\t2000-01-01 00:00:00+00\n"},
		{"missing version", last, "missing\t2000-01-01 00:00:00+00\n"},
		{"duplicate version", last, last + last},
		{"unknown table", header, "COPY public.other (key, value) FROM stdin;"},
		{"new table before version", header, "COPY public.future (id) FROM stdin;\n\\.\n" + header},
		{"duplicate data", header, header + "\n\\.\n" + header},
		{"program", header, "COPY public.ledger_meta (key, value) FROM PROGRAM 'false';"},
		{"early end", "fixture\tvalue", "\\.\rfixture\tvalue"},
		{"psql command", "fixture\tvalue", "fixture\t\\!false"},
		{"nul", "fixture\tvalue", "fixture\t\x00value"},
		{"trailing escape", "fixture\tvalue", "fixture\tvalue\\"},
		{"wrong field count", "fixture\tvalue", "fixture"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := dataFixture(t)
			file := t.TempDir() + "/backup.fxbak"
			if f.run("backup", "--out", file) != 0 {
				t.Fatal("fixture backup failed")
			}
			f.engine.dumpRows = strings.Replace(fakeDumpRows("value"), tt.old, tt.replacement, 1)
			before := len(f.engine.calls)
			f.out.Reset()
			if f.run("restore", file, "--yes") == 0 {
				t.Fatal("restore accepted invalid data")
			}
			if !strings.Contains(f.out.String(), "The database was not replaced") {
				t.Fatal("preflight refusal should make clear that the original database is intact")
			}
			if strings.Contains(tt.name, "version") || tt.name == "older" || tt.name == "newer" {
				if !strings.Contains(f.out.String(), "schema version") {
					t.Fatal("missing schema version refusal")
				}
			}
			for _, call := range f.engine.calls[before:] {
				if hasSeq(call, []string{"psql"}) || hasSeq(call, []string{"stop"}) {
					t.Fatal("services stopped or database touched before preflight completed")
				}
			}
		})
	}
}

func TestRestoreRowsRequiresCompleteShippedColumns(t *testing.T) {
	f := dataFixture(t)
	file := t.TempDir() + "/backup.fxbak"
	if f.run("backup", "--out", file) != 0 {
		t.Fatal("fixture backup failed")
	}
	f.engine.dumpRows = strings.Replace(fakeDumpRows("value"), "COPY public.reach_requests (id)", "COPY public.reach_requests (other)", 1)
	if f.run("restore", file, "--yes") == 0 || bytes.Contains(f.engine.restoreScript, []byte("COMMIT;")) {
		t.Fatal("a different column set was allowed to commit")
	}
}

func TestRestoreOnlyEmitsTrustedCopyAndPlainRows(t *testing.T) {
	f := dataFixture(t)
	file := t.TempDir() + "/backup.fxbak"
	if f.run("backup", "--out", file) != 0 {
		t.Fatal("fixture backup failed")
	}
	const value = "text;\\\\.\\t\\n\\\\!literal"
	f.engine.dumpRows = "SELECT pg_catalog.setval('public.case_ref_seq', 99999, true);\n" + fakeDumpRows(value)
	if f.run("restore", file, "--yes") != 0 {
		t.Fatal(f.out)
	}
	script := f.engine.restoreScript
	check := bytes.Index(script, []byte("IF public.containment_audit_valid() IS NOT TRUE THEN"))
	if check < 0 || check > bytes.Index(script, []byte("SELECT public.cancel_restored_approvals()")) {
		t.Fatal("restore must verify the imported audit chain before appending cancellations")
	}
	if !bytes.Contains(script, []byte("fixture\t"+value+"\n")) ||
		bytes.Contains(script, []byte("99999")) || bytes.Contains(script, []byte("COPY public.schema_migrations")) ||
		!bytes.Contains(script, []byte("SELECT public.cancel_restored_approvals()")) ||
		!bytes.HasSuffix(script, []byte("COMMIT;\n")) {
		t.Fatal("unexpected data load or cancellation sequence")
	}
}
