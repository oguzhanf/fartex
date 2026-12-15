package ledger_test

import "testing"

func TestM7DraftProviderPayloadAllowlist(t *testing.T) {
	f := m5Fixture(t)
	for _, name := range []string{
		"agent_model_cases", "agent_model_evidence", "agent_model_findings", "agent_model_occurrences",
		"agent_model_entities", "agent_model_edges", "agent_model_analyses", "agent_model_collections",
		"analysis_originals", "brief_sources", "brief_claims", "brief_records", "brief_previews", "brief_releases",
	} {
		if _, err := f.db.Exec(t.Context(), "SELECT * FROM "+name+" LIMIT 0"); !isBriefPermission(err) {
			t.Fatalf("draft identity must be denied direct reads of %s: %v", name, err)
		}
	}
	if count(t, f.admin, `SELECT count(*) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
		AND proname LIKE 'brief_%' AND has_function_privilege('fartex_gateway',oid,'EXECUTE')`) != 0 {
		t.Fatal("draft identity can execute brief commands")
	}
}
