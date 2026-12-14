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
		"FUNCTION public kit_issue_operator_link(uuid, bytea, timestamp with time zone, timestamp with time zone) fartex",
		"FUNCTION public kit_add_operator(uuid, text, boolean, boolean, boolean, bytea, timestamp with time zone, timestamp with time zone) fartex",
		"FUNCTION public kit_redeem_operator_link(bytea, bytea, uuid, timestamp with time zone, timestamp with time zone) fartex",
		"FUNCTION public kit_disable_operator(uuid, timestamp with time zone) fartex",
		"FUNCTION public reach_require_registry_admin(uuid) fartex",
		"FUNCTION public reach_log_registry_change(uuid, uuid, text, text, text, jsonb) fartex",
		"FUNCTION public reach_register_case(uuid, uuid) fartex",
		"FUNCTION public reach_register_target(uuid, uuid, jsonb, uuid) fartex",
		"FUNCTION public reach_grant_membership(uuid, uuid, uuid, text, text, text) fartex",
		"FUNCTION public credential_broker_open_authority(uuid, uuid, text, integer, text) fartex",
		"FUNCTION public credential_broker_incarnation() fartex",
		"FUNCTION public analysis_protect_job() fartex",
		"FUNCTION public analysis_protect_scope() fartex",
		"FUNCTION public analysis_scope_live(uuid, uuid, bigint) fartex",
		"FUNCTION public analysis_dirty(uuid, uuid) fartex",
		"FUNCTION public analysis_dispatch(text) fartex",
		"FUNCTION public analysis_live(uuid, uuid, uuid, text, text, text, bigint) fartex",
		"FUNCTION public analysis_check_intake(uuid, bigint, bigint, bigint, boolean) fartex",
		"FUNCTION public analysis_admit(uuid, uuid, text, text, bigint) fartex",
		"FUNCTION public analysis_claim(text, text, bigint, bigint, boolean) fartex",
		"FUNCTION public analysis_renew(uuid, uuid, uuid, text, text, text, bigint) fartex",
		"FUNCTION public analysis_finish(uuid, uuid, uuid, text, text, text, bigint, text, text, timestamp with time zone) fartex",
		"FUNCTION public analysis_progress(uuid, uuid) fartex",
		"VIEW public agent_model_evidence fartex",
		"FUNCTION public lake_publish_segment(uuid, uuid, uuid, text, text, text, bigint, jsonb, jsonb) fartex",
		"FUNCTION public lake_pending_generation(uuid, uuid, uuid, text, text, text, bigint, text, jsonb) fartex",
		"FUNCTION public lake_activate_generation(uuid, uuid, uuid, text, text, text, bigint, text, jsonb, text) fartex",
		"FUNCTION public lake_read_generation(uuid, uuid, uuid, text) fartex",
		"FUNCTION public lake_invalidate_generation() fartex",
		"FUNCTION public lake_valid_coverage(jsonb) fartex",
		"FUNCTION public lake_require_activation() fartex",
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
		"FUNCTION public reach_register_target(uuid, uuid, text, uuid) fartex",
		"FUNCTION public credential_broker_open_authority(uuid, uuid, text, bigint, text) fartex",
		"FUNCTION public credential_broker_incarnation(text) fartex",
		"FUNCTION public analysis_renew(uuid, uuid, uuid, text, text, text, integer) fartex",
		"FUNCTION public analysis_unknown() fartex",
		"FUNCTION public lake_activate_generation(uuid, uuid, uuid, text, text, text, integer, text, jsonb, text) fartex",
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
