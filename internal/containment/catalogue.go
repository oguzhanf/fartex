package containment

import (
	"crypto/sha256"
	"encoding/json"
	"time"
)

// Return fresh values so that no caller can change the registered catalogue.
// The v1 invitation and completion limits are provisional, awaiting owner.
// The ledger derives both deadlines from these signed catalogue durations.
func catalogue() []Definition {
	var rows []Definition
	pair := func(d Definition, restored, recoveryImpact, recoveryCheck string) {
		d.Ref.Version = 1
		d.Ref.Direction = Apply
		d.Effect = string(d.Ref.Kind)
		d.MaxAdmission = 10 * time.Second
		d.MaxCompletion = time.Minute
		d.QualificationProfile = string(d.Ref.Platform) + "_" + d.Effect + "_v1"
		d.AdapterID = string(d.Ref.Platform) + "_" + d.Effect
		checks := []string{"independent_effect", "residual_access", "management_survival", "evidence_collection"}
		d.Verification = append(checks, d.Verification...)
		d.RecoveryConditions = "owner_clearance_and_separate_approval_" + d.RecoveryConditions
		rows = append(rows, d)
		d.Ref.Direction = Recover
		switch d.Ref.Kind {
		case RevokeSessions:
			d.BlastRadius = "one_principal_fresh_authentication_old_sessions_unchanged"
		case StopProcess:
			d.BlastRadius = "one_registered_workload_new_instance"
		}
		d.Effect = d.RecoveryKind
		d.AdapterID = string(d.Ref.Platform) + "_" + d.Effect
		d.Before, d.After = d.After, restored
		d.Disruption = recoveryImpact
		d.Verification = append(checks, recoveryCheck, "unrelated_state_preserved")
		rows = append(rows, d)
	}
	pair(Definition{
		Ref: DefinitionRef{Kind: IsolateHost, Platform: Windows}, TargetKind: Endpoint,
		Before: "path_reachable", After: "owned_isolation", BlastRadius: "one_enrolled_endpoint",
		Disruption: "ordinary_network_traffic_blocked", Dependencies: "frontend_dns_dhcp_and_independent_recovery",
		Survivals:    []string{"local_execution", "stored_data", "management", "dns", "dhcp", "alternate_network_paths"},
		RecoveryKind: "release_isolation", RecoveryConditions: "owned_policy_only_no_conflict",
		Verification: []string{"named_path_denied", "agent_check_in"},
	}, "path_reachable", "ordinary_network_traffic_resumes", "owned_policy_absent_connectivity_restored")
	pair(Definition{
		Ref: DefinitionRef{Kind: DisableAccount, Platform: ADDS}, TargetKind: Directory,
		Before: "account_enabled", After: "owned_disable", BlastRadius: "one_directory_object",
		Disruption: "new_authentication_denied_after_replication", Dependencies: "approved_replicas_and_relying_services",
		Survivals:    []string{"existing_logons", "issued_tickets", "service_sessions", "cached_logons"},
		RecoveryKind: "reenable_account", RecoveryConditions: "owned_disable_unchanged_no_hold",
		Verification: []string{"disabled_bit_only", "replication", "new_sign_in_denied"},
	}, "account_enabled", "new_authentication_permitted", "replication_and_clean_sign_in")
	pair(Definition{
		Ref: DefinitionRef{Kind: RevokeSessions, Platform: Entra}, TargetKind: Directory,
		Before: "prior_sessions_valid", After: "prior_sessions_revoked", BlastRadius: "all_issuer_sessions_one_principal",
		Disruption: "refresh_and_browser_sessions_lost_after_propagation", Dependencies: "issuer_and_relying_applications",
		Survivals:    []string{"access_tokens", "application_sessions", "other_issuers", "fresh_sign_in"},
		RecoveryKind: "fresh_authentication", RecoveryConditions: "old_sessions_irrecoverable",
		Verification: []string{"issuer_cutoff_advanced", "old_sessions_rejected", "application_access"},
	}, "new_authentication_only", "fresh_sign_in_required_no_session_restore", "new_sign_in_and_old_sessions_rejected")
	pair(Definition{
		Ref: DefinitionRef{Kind: StopProcess, Platform: Windows}, TargetKind: Process,
		Before: "instance_running", After: "instance_exited", BlastRadius: "one_process_instance",
		Disruption: "volatile_state_and_pending_io_lost", Dependencies: "registered_workload_and_unchanged_dependencies",
		Survivals:    []string{"children", "relaunch", "persistent_files", "other_processes", "services"},
		RecoveryKind: "clean_restart", RecoveryConditions: "clean_registered_workload_runtime_state_irrecoverable",
		Verification: []string{"exact_instance_exit", "continuing_activity"},
	}, "healthy_new_instance", "new_instance_without_old_runtime_state", "new_instance_identity_and_health")
	return rows
}

// Lookup enumerates disabled candidates, including fixture-only Entra revocation.
func Lookup(ref DefinitionRef) (Definition, bool) {
	for _, d := range catalogue() {
		if d.Ref == ref {
			return d, true
		}
	}
	return Definition{}, false
}

// hashV1 accepts only the fixed, map-free value contracts below.
func hashV1(domain string, value any) ([32]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(append([]byte("fartex/containment/"+domain+"/v1\x00"), raw...)), nil
}

func CatalogueDigest() [32]byte {
	// Definitions contain only strings, integers and string slices.
	digest, err := hashV1("catalogue", catalogue())
	if err != nil {
		panic(err)
	}
	return digest
}
