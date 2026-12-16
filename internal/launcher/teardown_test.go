package launcher

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/evidence/caseexport"
)

func teardownSample() teardownFixture {
	scope := caseexport.Scope{
		Deployment: "d1", CaseID: "c1", Checkpoint: "p1", Watermark: 2, Cutoff: time.Unix(10, 0),
		OperatorID: "a1", ReviewerID: "a2", ReleaseManifestDigest: strings.Repeat("a", 64), GrantDigest: strings.Repeat("b", 64),
	}
	export := caseexport.ExportReceipt{Scope: scope, ManifestDigest: strings.Repeat("c", 64), Retain: true}
	return teardownFixture{
		current: scope, export: export, external: true, verified: true,
		restore: caseexport.RestoreReceipt{ExportReceipt: export, Target: "d2", Files: 4, Rows: 2, QueryMatches: 1, Audits: 1},
		inventory: []teardownAsset{
			{"compute", "d1", "v1", "d1"},
			{"archive", "custody", "v2", ""},
			{"sentinel", "other", "v3", "d1"},
		},
		remove: []string{"compute"}, archiveID: "archive",
	}
}

func TestM8TeardownRequiresIndependentCurrentRestore(t *testing.T) {
	for name, change := range map[string]func(*teardownFixture){
		"missing":          func(f *teardownFixture) { f.restore = caseexport.RestoreReceipt{} },
		"wrong manifest":   func(f *teardownFixture) { f.restore.ManifestDigest = strings.Repeat("d", 64) },
		"new checkpoint":   func(f *teardownFixture) { f.current.Checkpoint = "p2" },
		"wrong case":       func(f *teardownFixture) { f.restore.CaseID = "c2" },
		"stale watermark":  func(f *teardownFixture) { f.export.Watermark-- },
		"same target":      func(f *teardownFixture) { f.restore.Target = f.current.Deployment },
		"inside boundary":  func(f *teardownFixture) { f.external = false },
		"unverified bytes": func(f *teardownFixture) { f.verified = false },
		"partial":          func(f *teardownFixture) { f.restore.Files = 0 },
		"retention lost":   func(f *teardownFixture) { f.export.Retain, f.restore.Retain = false, false },
	} {
		t.Run(name, func(t *testing.T) {
			f := teardownSample()
			change(&f)
			if _, err := planFixtureTeardown(f); err == nil {
				t.Fatal("accepted incomplete custody")
			}
		})
	}
}

func TestM8TeardownPreservesForeignAndHeldAssets(t *testing.T) {
	for name, change := range map[string]func(*teardownFixture){
		"copied label": func(f *teardownFixture) { f.remove = []string{"sentinel"} },
		"unknown":      func(f *teardownFixture) { f.remove = []string{"unknown"} },
		"duplicate":    func(f *teardownFixture) { f.inventory = append(f.inventory, f.inventory[0]) },
		"unowned":      func(f *teardownFixture) { f.inventory[0].owner = "" },
		"archive":      func(f *teardownFixture) { f.archiveID = "compute" },
		"hold":         func(f *teardownFixture) { f.current.Holds, f.export.Holds, f.restore.Holds = true, true, true },
		"recovery": func(f *teardownFixture) {
			f.current.PendingRecovery, f.export.PendingRecovery, f.restore.PendingRecovery = true, true, true
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := teardownSample()
			change(&f)
			if _, err := planFixtureTeardown(f); err == nil {
				t.Fatal("accepted unsafe inventory")
			}
		})
	}
}

func TestM8TeardownResumesAndProvesAbsence(t *testing.T) {
	f := teardownSample()
	p, err := planFixtureTeardown(f)
	if err != nil {
		t.Fatal(err)
	}
	// A restart can lose the journal update. Only fresh observations count.
	after := func() teardownSurvey {
		return teardownSurvey{assets: slices.Clone(f.inventory[1:]), complete: true, independent: true, recovered: true, clear: true}
	}
	for name, change := range map[string]func(*teardownSurvey){
		"failed inventory": func(s *teardownSurvey) { s.complete = false },
		"empty":            func(s *teardownSurvey) { s.assets = nil },
		"same observer":    func(s *teardownSurvey) { s.independent = false },
		"new hold":         func(s *teardownSurvey) { s.clear = false },
		"unreadable":       func(s *teardownSurvey) { s.recovered = false },
		"finalizer":        func(s *teardownSurvey) { s.assets = append(s.assets, f.inventory[0]) },
		"extra":            func(s *teardownSurvey) { s.assets = append(s.assets, teardownAsset{"extra", "d1", "v4", ""}) },
		"changed owner":    func(s *teardownSurvey) { s.assets[1].owner = "d1" },
		"changed ID":       func(s *teardownSurvey) { s.assets[1].id = "replacement" },
		"changed version":  func(s *teardownSurvey) { s.assets[0].version = "v5" },
		"duplicate":        func(s *teardownSurvey) { s.assets[1] = s.assets[0] },
	} {
		t.Run(name, func(t *testing.T) {
			s := after()
			change(&s)
			if ids, err := p.readback(s); err == nil || len(ids) != 0 {
				t.Fatal("claimed absence without complete readback")
			}
		})
	}
	s := after()
	slices.Reverse(s.assets)
	f.inventory[1].version = "mutated"
	f.remove[0] = "sentinel"
	for range 2 {
		if ids, err := p.readback(s); err != nil || !slices.Equal(ids, []string{"compute"}) {
			t.Fatalf("restart readback = %v, %v", ids, err)
		}
	}
	f = teardownSample()
	f.remove = nil
	p, err = planFixtureTeardown(f)
	if err != nil {
		t.Fatal(err)
	}
	s.assets = f.inventory
	if ids, err := p.readback(s); err != nil || len(ids) != 0 {
		t.Fatal("scoped no-op claimed absence")
	}
}
