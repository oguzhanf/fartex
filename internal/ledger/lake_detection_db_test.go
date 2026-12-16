package ledger_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/parquet"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func TestM3DetectionLineage(t *testing.T) {
	t.Run("upgrade_preserves_native_projection", func(t *testing.T) {
		ctx := t.Context()
		upgraded := ledgertest.OpenUnmigrated(t)
		if n, err := ledger.MigrateTo(ctx, upgraded.Pool, 22); err != nil || n != 22 {
			t.Fatalf("migration baseline = %d %v", n, err)
		}
		removeWriters := fixtureAppendFunctions(t, upgraded)
		c, item := seedLog(t, upgraded)
		removeWriters()
		run := begin(t, upgraded, item.ID)
		m := match("prior-native-rule", 9, "FS01")
		add(t, upgraded, run.ID, m)
		if n, err := ledger.MigrateTo(ctx, upgraded.Pool, 23); err != nil || n != 1 {
			t.Fatalf("detection upgrade = %d %v", n, err)
		}
		api := ledgertest.RolesFor(t, upgraded).API
		legacy, _, err := api.Timeline(ctx, c.ID, ledger.TimelineQuery{Limit: 5})
		if err != nil || len(legacy) != 1 || legacy[0].Channel != "Security" || legacy[0].RecordID != 9 || legacy[0].EvidenceID != item.ID {
			t.Fatalf("upgrade changed old occurrence: %+v %v", legacy, err)
		}
		if replay := add(t, upgraded, run.ID, m); replay.NewMatches != 0 || replay.SkippedKnown != 1 {
			t.Fatalf("upgrade changed native retry identity: %+v", replay)
		}
	})

	f := newLakeFixture(t)
	ctx := t.Context()
	owner, api := f.roles.Owner, f.roles.API
	scanner := lakeRole(t, f.roles, ledger.RoleScanner)
	const revision, generation, equivalent = "fixture-scan", "fixture-map", "fixture-detector"
	const sharedLocator = "offset:1"
	normalization := f.start(t, "fixture-ingest")
	spec := f.spec(normalization, generation, 0)
	spec.SourceFormat = "evtx"
	segment := f.seal(t, spec, sharedLocator)
	coverage := analysis.Coverage{Parsed: 1, Unknown: true}
	if err := f.normalizer.PublishSegment(f.ctx(t), normalization, segment, coverage); err != nil {
		t.Fatal(err)
	}
	secondSpec := spec
	secondSpec.Ordinal = 1
	secondSegment := f.seal(t, secondSpec, "offset:2")
	if err := f.normalizer.PublishSegment(f.ctx(t), normalization, secondSegment, coverage); err != nil {
		t.Fatal(err)
	}
	rangeSpec := spec
	rangeSpec.Ordinal = 2
	rangeWriter, err := parquet.OpenWriter(f.ctx(t), f.root, rangeSpec)
	if err != nil {
		t.Fatal(err)
	}
	defer rangeWriter.Abort()
	for _, locator := range []string{"record:a#1", "record:z#1"} {
		rangeRef := analysis.RawRef{CaseID: f.caseID, EvidenceID: f.evidenceID, SHA256: f.sha, Format: "evtx", Locator: locator, Size: f.size}
		if err := rangeWriter.Append(ctx, []analysis.Event{{Ref: rangeRef, ID: analysis.EventID(rangeRef), SourceID: "fixture",
			ClassUID: 6003, ParserVersion: spec.ParserVersion, SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion}}); err != nil {
			t.Fatal(err)
		}
	}
	rangeSegment, err := rangeWriter.Seal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.normalizer.PublishSegment(f.ctx(t), normalization, rangeSegment, analysis.Coverage{Parsed: 2, Unknown: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.normalizer.ActivateLakeGeneration(f.ctx(t), normalization, generation, analysis.Coverage{Parsed: 4, Unknown: true}); err != nil {
		t.Fatal(err)
	}

	// Use the unchanged M1 writer, including one graph assertion. A reviewed
	// bridge binds its logical record to the exact physical EVTX locator.
	legacyRun := begin(t, f.roles.Detect, f.evidenceID)
	legacy := match("fixture-legacy", 73, "FS01")
	legacy.Links = []ledger.EntityLink{{Entity: account("fixture-user"), Role: "account"}}
	legacy.Edges = []ledger.EdgeInput{{Src: ledger.EntityRef{Kind: ledger.EntityAccount, Key: "fixture-user"},
		Dst: ledger.EntityRef{Kind: ledger.EntityHost, Key: "fs01"}, Kind: ledger.EdgeLoggedOnTo}}
	add(t, f.roles.Detect, legacyRun.ID, legacy)
	add(t, f.roles.Detect, legacyRun.ID, legacy)
	if err := f.roles.Detect.FinishDetection(ctx, legacyRun.ID, ledger.RunDone, "", nil); err != nil {
		t.Fatal(err)
	}
	var legacyOccurrence int64
	if err := owner.QueryRow(ctx, `SELECT id FROM finding_occurrences WHERE case_id=$1`, f.caseID).Scan(&legacyOccurrence); err != nil {
		t.Fatal(err)
	}
	legacyDigest := hashOf("reviewed synthetic Chainsaw rule")
	sigmaDigest := hashOf("reviewed synthetic Sigma rule")
	unknownDigest := hashOf("unrelated synthetic Sigma rule")
	packDigest := hashOf("reviewed synthetic Sigma pack")
	const insertRule = `INSERT INTO lake_detection_rules(scan_revision,engine,engine_version,rule_id,rule_version,rule_digest,
	                      canonical_detector_id,authors,pack_digest,compiler_version,field_map_version) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`
	mustExec(t, owner, insertRule, revision, analysis.EngineChainsaw, testEngineV, legacy.RuleID, testRules, legacyDigest, equivalent, legacy.Authors, "", "", "")
	mustExec(t, owner, insertRule, revision, analysis.EngineSigma, analysis.SigmaEngineVersion, "fixture-sigma", "v1", sigmaDigest, equivalent,
		[]string{"Sigma Author"}, packDigest, analysis.SigmaCompilerVersion, "fields-v1")
	mustExec(t, owner, insertRule, revision, analysis.EngineSigma, analysis.SigmaEngineVersion, "fixture-unknown", "v1", unknownDigest, "",
		[]string{"Other Author"}, packDigest, analysis.SigmaCompilerVersion, "fields-v1")
	fileDigest := hashOf("reviewed synthetic file rule")
	mustExec(t, owner, insertRule, revision, analysis.EngineYARA, "1.25.0", "fixture-file-range", "1", fileDigest, "",
		[]string{"File Author"}, "", "", "")
	mustExec(t, owner, `INSERT INTO lake_detection_legacy_refs(occurrence_id,locator,source_format) VALUES ($1,$2,'evtx')`, legacyOccurrence, sharedLocator)

	a, err := api.AdmitAnalysis(ctx, analysis.WorkSpec{CaseID: f.caseID, EvidenceID: f.evidenceID, Kind: analysis.KindScan,
		Revision: revision, EstimatedBytes: f.size})
	if err != nil || a.State != "admitted" {
		t.Fatalf("admit scan = %+v %v", a, err)
	}
	claim := func() analysis.Lease {
		t.Helper()
		lease, err := scanner.ClaimAnalysis(ctx, analysis.KindScan, "fixture-scanner", lakeHealthy(ctx))
		if err != nil || lease == nil {
			t.Fatalf("claim scan = %+v %v", lease, err)
		}
		return *lease
	}
	lease := claim()
	ref := analysis.RawRef{CaseID: f.caseID, EvidenceID: f.evidenceID, SHA256: f.sha, Format: "evtx", Locator: sharedLocator, Size: f.size}
	sigma := analysis.FindingMatch{RuleID: "fixture-sigma", RuleDigest: sigmaDigest, RuleVersion: "v1", Engine: analysis.EngineSigma, GenerationID: generation, SegmentID: segment.ID,
		EngineVersion: analysis.SigmaEngineVersion, ParserVersion: spec.ParserVersion, SchemaVersion: spec.SchemaVersion, MappingVersion: spec.MappingVersion,
		PackDigest: packDigest, CompilerVersion: analysis.SigmaCompilerVersion, FieldMapVersion: "fields-v1",
		CanonicalDetectorID: equivalent, EventID: analysis.EventID(ref), Ref: ref, Authors: []string{"Sigma Author"}}
	unknown := sigma
	unknown.RuleID, unknown.RuleDigest, unknown.CanonicalDetectorID, unknown.Authors = "fixture-unknown", unknownDigest, "", []string{"Other Author"}
	otherLocator := sigma
	otherLocator.Ref.Locator = "offset:2"
	otherLocator.EventID = analysis.EventID(otherLocator.Ref)
	otherLocator.SegmentID = secondSegment.ID
	estimate := t0.Add(3 * time.Hour)
	otherLocator.Time = analysis.EventTime{BestUTC: &estimate, Claimed: "2021-06-11T00:00:00Z", Basis: "fixture_clock"}

	t.Run("reject_unverified_batch", func(t *testing.T) {
		for name, change := range map[string]func(*analysis.FindingMatch){
			"case":     func(m *analysis.FindingMatch) { m.Ref.CaseID = ledger.NewID(); m.EventID = analysis.EventID(m.Ref) },
			"evidence": func(m *analysis.FindingMatch) { m.Ref.EvidenceID = ledger.NewID(); m.EventID = analysis.EventID(m.Ref) },
			"source_digest": func(m *analysis.FindingMatch) {
				m.Ref.SHA256 = hashOf("other bytes")
				m.EventID = analysis.EventID(m.Ref)
			},
			"source_size":    func(m *analysis.FindingMatch) { m.Ref.Size++ },
			"locator":        func(m *analysis.FindingMatch) { m.Ref.Locator = "offset:9999"; m.EventID = analysis.EventID(m.Ref) },
			"event_identity": func(m *analysis.FindingMatch) { m.EventID = hashOf("other record") },
			"mapping":        func(m *analysis.FindingMatch) { m.MappingVersion = "older-map" },
			"parser":         func(m *analysis.FindingMatch) { m.ParserVersion = "older-parser" },
			"schema":         func(m *analysis.FindingMatch) { m.SchemaVersion = "older-schema" },
			"generation":     func(m *analysis.FindingMatch) { m.GenerationID = "older-generation" },
			"segment":        func(m *analysis.FindingMatch) { m.SegmentID = hashOf("other segment") },
			"segment_range":  func(m *analysis.FindingMatch) { m.Ref.Locator = "offset:0"; m.EventID = analysis.EventID(m.Ref) },
			"rule_digest":    func(m *analysis.FindingMatch) { m.RuleDigest = hashOf("unreviewed rule") },
			"rule_version":   func(m *analysis.FindingMatch) { m.RuleVersion = "v2" },
			"engine_version": func(m *analysis.FindingMatch) { m.EngineVersion = "other" },
			"pack_digest":    func(m *analysis.FindingMatch) { m.PackDigest = hashOf("unreviewed pack") },
			"compiler":       func(m *analysis.FindingMatch) { m.CompilerVersion = "other-compiler" },
			"field_map":      func(m *analysis.FindingMatch) { m.FieldMapVersion = "other-fields" },
			"canonical_id":   func(m *analysis.FindingMatch) { m.CanonicalDetectorID = "unreviewed-detector" },
			"author":         func(m *analysis.FindingMatch) { m.Authors = []string{"Wrong Author"} },
		} {
			t.Run(name, func(t *testing.T) {
				bad := sigma
				change(&bad)
				if err := scanner.AddLakeMatches(ctx, lease, []analysis.FindingMatch{unknown, bad}); err == nil {
					t.Fatal("unverified batch was accepted")
				}
				if got := count(t, owner, `SELECT count(*) FROM lake_detection_receipts`); got != 0 {
					t.Fatalf("unverified batch was partially committed: %d receipts", got)
				}
			})
		}
	})
	t.Run("stale_lease", func(t *testing.T) {
		mustExec(t, owner, `UPDATE jobs SET analysis_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, lease.JobID)
		if err := scanner.AddLakeMatches(ctx, lease, []analysis.FindingMatch{sigma}); !errors.Is(err, ledger.ErrLeaseLost) {
			t.Fatalf("expired lease result = %v", err)
		}
		previous := lease
		lease = claim()
		if lease.Generation <= previous.Generation || lease.JobID != previous.JobID {
			t.Fatalf("unexpected retry lease: %+v after %+v", lease, previous)
		}
		if err := scanner.AddLakeMatches(ctx, previous, []analysis.FindingMatch{sigma}); !errors.Is(err, ledger.ErrLeaseLost) {
			t.Fatalf("superseded lease result = %v", err)
		}
	})
	t.Run("lane_and_table_privileges", func(t *testing.T) {
		refused(t, scanner, "scanner reads receipts directly", `SELECT occurrence_id FROM lake_detection_receipts`)
		refused(t, scanner, "scanner edits the review registry", `DELETE FROM lake_detection_rules`)
		refused(t, scanner, "scanner edits the legacy bridge", `DELETE FROM lake_detection_legacy_refs`)
		refused(t, api, "API executes scan writer", `SELECT lake_add_matches($1,$2,$3,$4,$5,$6,$7,'[]')`,
			lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker, lease.Revision, lease.Generation)
	})
	t.Run("direct_scanner_input", func(t *testing.T) {
		encoded, err := json.Marshal(sigma)
		if err != nil {
			t.Fatal(err)
		}
		const call = `SELECT lake_add_matches($1,$2,$3,$4,$5,$6,$7,$8)`
		for name, path := range map[string][]string{
			"best_time": {"Time", "BestUTC"}, "bounds": {"Time", "EarliestUTC"}, "locator": {"Ref", "Locator"},
		} {
			t.Run(name, func(t *testing.T) {
				var payload string
				value := "infinity"
				if name == "bounds" {
					value = "2026-12-13T12:00:00Z"
				}
				if err := owner.QueryRow(ctx, `SELECT jsonb_build_array(jsonb_set($1::jsonb,$2,to_jsonb($3::text)))::text`,
					string(encoded), path, value).Scan(&payload); err != nil {
					t.Fatal(err)
				}
				var accepted bool
				if err := scanner.QueryRow(ctx, call, lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker,
					lease.Revision, lease.Generation, payload).Scan(&accepted); err == nil || accepted {
					t.Fatalf("database accepted unverified scanner input: accepted=%t err=%v", accepted, err)
				}
			})
		}
		for _, locator := range []string{"record:m/../event#1", "record:m%2Fevent#1", "record:m%2fevent#1", "record:m%41#1", "record:m%00#1", "record:m%C2%85#1"} {
			t.Run(locator, func(t *testing.T) {
				var payload string
				if err := owner.QueryRow(ctx, `SELECT jsonb_build_array(jsonb_set($1::jsonb,'{Ref,Locator}',to_jsonb($2::text)) ||
					jsonb_build_object('SegmentID',$3::text,'EventID',lake_match_event_id($4,$5,$6,$2)))::text`,
					string(encoded), locator, rangeSegment.ID, f.caseID, f.evidenceID, f.sha).Scan(&payload); err != nil {
					t.Fatal(err)
				}
				var accepted bool
				if err := scanner.QueryRow(ctx, call, lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker,
					lease.Revision, lease.Generation, payload).Scan(&accepted); err == nil || accepted {
					t.Fatalf("database accepted a noncanonical in-range locator: accepted=%t err=%v", accepted, err)
				}
			})
		}
		t.Run("canonical_locator_parity", func(t *testing.T) {
			for _, locator := range []string{"offset:0", "record:folder/member+%23%C3%A9%3B#18446744073709551615",
				"offset:archive/member%25#999", "record:folder/C:local#1", "record:C:local#1", "record:folder//member#1",
				"record:folder/%FF#1", "record:folder/member#01", "record:folder/member#18446744073709551616"} {
				raw := ref
				raw.Locator = locator
				var allowed bool
				if err := owner.QueryRow(ctx, `SELECT lake_valid_match_locator($1,$2)`, locator, raw.Size).Scan(&allowed); err != nil || allowed != (raw.Validate() == nil) {
					t.Fatalf("SQL/Go locator validation disagreed on %q: SQL=%t err=%v Go=%v", locator, allowed, err, raw.Validate())
				}
			}
		})
		fileRef := ref
		fileRef.Locator = "offset:0"
		for name, positions := range map[string][]analysis.FileMatchOffset{
			"unordered_file_ranges": {{Offset: 4, Length: 1}, {Offset: 3, Length: 2}},
			"duplicate_file_ranges": {{Offset: 4, Length: 1}, {Offset: 4, Length: 1}},
		} {
			t.Run(name, func(t *testing.T) {
				payload, err := json.Marshal([]analysis.FindingMatch{{RuleID: "fixture-file-range", RuleVersion: "1", RuleDigest: fileDigest,
					Engine: analysis.EngineYARA, EngineVersion: "1.25.0", Authors: []string{"File Author"}, Ref: fileRef,
					EventID: analysis.EventID(fileRef), FileOffsets: positions}})
				if err != nil {
					t.Fatal(err)
				}
				var accepted bool
				if err := scanner.QueryRow(ctx, call, lease.JobID, lease.CaseID, lease.EvidenceID, lease.Kind, lease.Worker,
					lease.Revision, lease.Generation, string(payload)).Scan(&accepted); err == nil || accepted {
					t.Fatalf("database accepted unsorted or duplicate byte offsets: accepted=%t err=%v", accepted, err)
				}
			})
		}
	})

	for range 2 {
		if err := scanner.AddLakeMatches(ctx, lease, []analysis.FindingMatch{sigma, unknown, otherLocator}); err != nil {
			t.Fatalf("write/replay: %v", err)
		}
	}
	t.Run("equivalent_and_unknown", func(t *testing.T) {
		timeline, more, err := owner.Timeline(ctx, f.caseID, ledger.TimelineQuery{Limit: 10})
		if err != nil || more || len(timeline) != 3 || timeline[0].ID != legacyOccurrence {
			t.Fatalf("timeline = %+v; more=%v; err=%v", timeline, more, err)
		}
		verified, err := api.ReadLakeMatchReceipts(ctx, f.caseID, f.evidenceID, f.actorID, legacyOccurrence)
		if err != nil || len(verified) != 2 {
			t.Fatalf("equivalent occurrence receipts = %+v %v", verified, err)
		}
		for i, want := range []analysis.FindingMatch{{Engine: analysis.EngineChainsaw, RuleDigest: legacyDigest, Authors: legacy.Authors}, sigma} {
			got := verified[i].FindingMatch
			if got.Engine != want.Engine || got.RuleDigest != want.RuleDigest || got.EventID != sigma.EventID || got.Ref != ref ||
				got.CanonicalDetectorID != equivalent || !reflect.DeepEqual(got.Authors, want.Authors) {
				t.Fatalf("receipt %d lost exact provenance: %+v", i, got)
			}
		}
		unverified, err := api.ReadLakeMatchReceipts(ctx, f.caseID, f.evidenceID, f.actorID, timeline[1].ID)
		if err != nil || len(unverified) != 1 || unverified[0].CanonicalDetectorID != "" || unverified[0].RuleID != unknown.RuleID {
			t.Fatalf("unknown equivalence was merged or treated as corroboration: %+v %v", unverified, err)
		}
		separate, err := api.ReadLakeMatchReceipts(ctx, f.caseID, f.evidenceID, f.actorID, timeline[2].ID)
		if err != nil || len(separate) != 1 || separate[0].Ref != otherLocator.Ref || separate[0].CanonicalDetectorID != equivalent ||
			separate[0].Time.BestUTC == nil || !separate[0].Time.BestUTC.Equal(estimate) {
			t.Fatalf("reviewed rule at a different locator was merged: %+v %v", separate, err)
		}
		if timeline[2].HappenedAt != nil || timeline[2].TimeAsClaimed == nil || *timeline[2].TimeAsClaimed != otherLocator.Time.Claimed {
			t.Fatalf("compatibility timeline treated the unbounded estimate as exact: %+v", timeline[2])
		}
		for i, want := range [][]string{legacy.Authors, unknown.Authors, sigma.Authors} {
			fnd, err := owner.GetFindingDetail(ctx, timeline[i].FindingID)
			if err != nil || fnd.OccurrenceCount != 1 || fnd.EvidenceItem == nil || fnd.EvidenceItem.ID != f.evidenceID ||
				len(fnd.Evidence) != 1 || fnd.Evidence[0].EvidenceID != f.evidenceID || !reflect.DeepEqual(fnd.RuleAuthors, want) {
				t.Fatalf("finding %d lost occurrence, author, or evidence link: %+v %v", i, fnd, err)
			}
		}
		graph, err := api.Graph(ctx, f.caseID, 100)
		if err != nil {
			t.Fatal(err)
		}
		var edges int
		for _, edge := range graph.Edges {
			if edge.Kind == ledger.EdgeLoggedOnTo && edge.Count != nil {
				edges += int(*edge.Count)
			}
		}
		if edges != 1 {
			t.Fatalf("M1 graph edge count = %d", edges)
		}
		legacyTimeline, _, err := api.Timeline(ctx, f.caseID, ledger.TimelineQuery{Limit: 10})
		if err != nil || len(legacyTimeline) != 1 || legacyTimeline[0].ID != legacyOccurrence {
			t.Fatalf("unscoped API timeline exposed new projections or lost legacy rows: %+v %v", legacyTimeline, err)
		}
		run, _, err := api.StartInvestigation(ctx, f.caseID, "fixture")
		if err != nil {
			t.Fatal(err)
		}
		if _, started, err := f.roles.Agents.BeginAgentRun(ctx, run.ID); err != nil || !started {
			t.Fatalf("start legacy investigation: %v", err)
		}
		if got := count(t, f.roles.Agents, `SELECT count(*) FROM legacy_findings($1) WHERE case_id=$2`, run.ID, f.caseID); got != 1 {
			t.Fatalf("run-bound model finding count = %d, want one legacy row", got)
		}
		t.Run("scoped_discovery_keyset", func(t *testing.T) {
			wide, next, err := api.FindLakeOccurrences(ctx, f.caseID, f.evidenceID, f.actorID, 0, 10)
			if err != nil || len(wide) != len(timeline) || next != 0 {
				t.Fatalf("wide discovery page = %+v, next=%d, err=%v", wide, next, err)
			}
			for i, item := range wide {
				if item.OccurrenceID != timeline[i].ID || item.FindingID != timeline[i].FindingID {
					t.Fatalf("wide discovery page differs from the distinct ordered timeline: %+v", wide)
				}
			}
			first, next, err := api.FindLakeOccurrences(ctx, f.caseID, f.evidenceID, f.actorID, 0, 1)
			if err != nil || len(first) != 1 || first[0].OccurrenceID != legacyOccurrence || first[0].FindingID != timeline[0].FindingID || next != legacyOccurrence {
				t.Fatalf("first discovery page = %+v, next=%d, err=%v", first, next, err)
			}
			second, next, err := api.FindLakeOccurrences(ctx, f.caseID, f.evidenceID, f.actorID, next, 2)
			if err != nil || len(second) != 2 || second[0].OccurrenceID != timeline[1].ID || second[0].FindingID != timeline[1].FindingID ||
				second[1].OccurrenceID != timeline[2].ID || second[1].FindingID != timeline[2].FindingID || next != 0 {
				t.Fatalf("terminal discovery page = %+v, next=%d, err=%v", second, next, err)
			}
			got, err := api.ReadLakeMatchReceipts(ctx, f.caseID, f.evidenceID, f.actorID, second[0].OccurrenceID)
			if err != nil || len(got) != 1 || got[0].CanonicalDetectorID != "" || got[0].RuleID != unknown.RuleID {
				t.Fatalf("discovered occurrence did not retain unknown equivalence: %+v %v", got, err)
			}
			if items, next, err := api.FindLakeOccurrences(ctx, f.caseID, f.evidenceID, f.actorID, second[1].OccurrenceID, 1); err != nil || len(items) != 0 || next != 0 {
				t.Fatalf("end of discovery = %+v, next=%d, err=%v", items, next, err)
			}
			if _, _, err := api.FindLakeOccurrences(ctx, f.caseID, f.evidenceID, f.actorID, 0, 201); err == nil {
				t.Fatal("discovery accepted a page beyond its limit")
			}
		})
	})
	t.Run("actor_and_revocation", func(t *testing.T) {
		_, outsider := queueCase(t, owner, "unrelated-investigator")
		if got, err := api.ReadLakeMatchReceipts(ctx, f.caseID, f.evidenceID, outsider, legacyOccurrence); len(got) != 0 || !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("outsider could read lineage: %+v %v", got, err)
		}
		if got, next, err := api.FindLakeOccurrences(ctx, f.caseID, f.evidenceID, outsider, 0, 1); len(got) != 0 || next != 0 || !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("outsider discovered an occurrence: %+v %d %v", got, next, err)
		}
		mustExec(t, owner, `UPDATE analysis_sources SET enabled=false WHERE case_id=$1 AND evidence_id=$2`, f.caseID, f.evidenceID)
		if got, err := api.ReadLakeMatchReceipts(ctx, f.caseID, f.evidenceID, f.actorID, legacyOccurrence); len(got) != 0 || !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("revoked source showed lineage: %+v %v", got, err)
		}
		if got, next, err := api.FindLakeOccurrences(ctx, f.caseID, f.evidenceID, f.actorID, 0, 1); len(got) != 0 || next != 0 || !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("revoked source showed discovery: %+v %d %v", got, next, err)
		}
		if err := scanner.AddLakeMatches(ctx, lease, []analysis.FindingMatch{sigma}); !errors.Is(err, ledger.ErrLeaseLost) {
			t.Fatalf("revoked lease result = %v", err)
		}
		mustExec(t, owner, `UPDATE analysis_sources SET enabled=true WHERE case_id=$1 AND evidence_id=$2`, f.caseID, f.evidenceID)
		if err := scanner.AddLakeMatches(ctx, lease, []analysis.FindingMatch{sigma}); !errors.Is(err, ledger.ErrLeaseLost) {
			t.Fatalf("restoring permission revived old lease: %v", err)
		}
	})
	t.Run("immutable", func(t *testing.T) {
		for _, sql := range []string{`UPDATE lake_detection_receipts SET locator='offset:0'`, `DELETE FROM lake_detection_receipts`, `TRUNCATE lake_detection_receipts`} {
			if _, err := owner.Exec(ctx, sql); err == nil || strings.Contains(err.Error(), "does not exist") {
				t.Fatalf("receipt mutation was not refused by its guard: %s: %v", sql, err)
			}
		}
	})
}
