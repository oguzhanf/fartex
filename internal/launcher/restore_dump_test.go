package launcher

import "testing"

func TestM2BackupDumpObjects(t *testing.T) {
	// Definition tags from pg_restore --list name input types, without the SQL
	// parameter names. The types include PostgreSQL's expanded spellings.
	for _, object := range []string{
		"FUNCTION public reach_immutable() fartex",
		"FUNCTION public reach_current(jsonb, uuid, uuid, uuid, text, integer) fartex",
		"FUNCTION public brokered_operate(uuid, uuid, uuid, text, integer, text, timestamp with time zone, bigint, bigint, bigint, bigint) fartex",
		"FUNCTION public reach_evidence_visible(uuid, uuid[]) fartex",
		"FUNCTION public reach_import_source(uuid, uuid, text, text[], timestamp with time zone, timestamp with time zone, bigint) fartex",
		"FUNCTION public reach_register_import(uuid, uuid, jsonb, jsonb, jsonb) fartex",
		"FUNCTION public reach_import_memberships(uuid, uuid) fartex",
		"FUNCTION public reach_resolve_import(uuid, uuid, text) fartex",
		"FUNCTION public reach_import_is_expired(uuid, uuid, text) fartex",
		"FUNCTION public reach_expired_imports(text[]) fartex",
		"FUNCTION public brokered_import_receipt(uuid, uuid, text, integer) fartex",
		"FUNCTION public brokered_read_download(uuid, uuid, uuid, boolean) fartex",
		"VIEW public agent_model_evidence fartex",
	} {
		if err := validateDumpList("1; 1259 100 " + object + "\n"); err != nil {
			t.Errorf("backup rejected %q: %v", object, err)
		}
	}

	for _, object := range []string{
		"FUNCTION public reach_unknown() fartex",
		"FUNCTION public reach_current(jsonb, uuid, uuid, uuid, text, bigint) fartex",
		"FUNCTION public reach_immutable() other_owner",
		"FUNCTION public brokered_read_download(uuid, uuid, uuid, text) fartex",
		"FUNCTION public brokered_import_receipt(uuid, uuid, text, bigint) fartex",
		"FUNCTION other_schema reach_immutable() fartex",
		"VIEW public agent_model_unknown fartex",
		"VIEW public agent_model_evidence other_owner",
		"VIEW other_schema agent_model_evidence fartex",
	} {
		if err := validateDumpList("1; 1259 100 " + object + "\n"); err == nil {
			t.Errorf("backup accepted unexpected object %q", object)
		}
	}
}
