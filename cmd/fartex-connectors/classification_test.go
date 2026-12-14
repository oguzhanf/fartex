package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/collector/brokered/ssh"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestBrokeredSSHClassification(t *testing.T) {
	hash := strings.Repeat("a", 64)
	var cfg serviceConfig
	if err := json.Unmarshal([]byte(`{"ssh_ordinary_sha256":{"endpoint":{"journal":"`+hash+`","audit":"`+hash+`","state":"`+hash+`"}}}`), &cfg); err != nil {
		t.Fatal(err)
	}
	profile := cfg.sshCustody()
	if profile.ID != ssh.LinuxProfileID || profile.Revision != ssh.ProfileRevision {
		t.Fatal("ordinary policy must apply only to the fixed Linux SSH profile")
	}
	for _, test := range []struct {
		source, key, name, digest string
		ordinary                  bool
	}{
		{"endpoint", "journal", "journal.export", hash, true},
		{"endpoint", "audit", "audit.log", hash, true},
		{"endpoint", "journal", "audit.log", hash, false},
		{"endpoint", "journal", "journal.export", strings.Repeat("b", 64), false},
		{"other", "journal", "journal.export", hash, false},
		{"endpoint", "state", "live-state.tsv", hash, false},
		{"other", "audit", "audit.log", "", false},
	} {
		item := reach.Item{Source: test.source, ObjectKey: test.key, OriginalName: test.name, SHA256: test.digest}
		if got := profile.Classify(item) == reach.Ordinary; got != test.ordinary {
			t.Errorf("%s/%s/%s ordinary = %t", test.source, test.key, test.name, got)
		}
		if (serviceConfig{}).sshCustody().Classify(item) == reach.Ordinary {
			t.Fatal("unconfigured custody published an original")
		}
	}
}
