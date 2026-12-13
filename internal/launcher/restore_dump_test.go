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
