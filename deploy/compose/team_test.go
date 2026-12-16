package compose

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func teamSource(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("team.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestM8TeamFixture(t *testing.T) {
	source := teamSource(t)
	if err := ValidateTeamFixture(source); err != nil {
		t.Fatal(err)
	}
	rendered, err := RenderTeamFixture(source)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(rendered) || ValidateTeamFixture(rendered) != nil {
		t.Fatal("invalid rendered fixture")
	}
	again, err := RenderTeamFixture(rendered)
	if err != nil || !bytes.Equal(rendered, again) {
		t.Fatal("unstable fixture render")
	}
}

func TestM8TeamFixtureRejectsChanges(t *testing.T) {
	source := string(teamSource(t))
	for _, tc := range []struct{ name, old, replacement string }{
		{"extra-document", "", "\n---\n{}\n"},
		{"duplicate", "services:", "services: {}\nservices:"},
		{"alias", "services:", "x-extra: &copy {}\nservices: *copy\nignored:"},
		{"merge", "  api:", "  api:\n    <<: {read_only: true}"},
		{"extra-service", "services:", "services:\n  debug: {}"},
		{"missing-role", "  worker:", "  missing:"},
		{"arbitrary-image", "image:", "image: fixture.invalid/tag:latest\n    other:"},
		{"mutable-image", "@sha256:", ":tag-"},
		{"wrong-pin", "@sha256:1", "@sha256:f"},
		{"pull", "pull_policy: never", "pull_policy: always"},
		{"writable", "read_only: true", "read_only: false"},
		{"missing-limit", "pids_limit:", "ignored:"},
		{"memory", "mem_limit: 1g", "mem_limit: 100g"},
		{"cpu", "cpus: 1", "cpus: 0"},
		{"privileged", "  api:", "  api:\n    privileged: true"},
		{"root", "65532:65532", "0:0"},
		{"capability", "cap_drop: [ALL]", "cap_add: [ALL]"},
		{"elevation", "no-new-privileges:true", "no-new-privileges:false"},
		{"socket", "  worker:", "  worker:\n    volumes: [/var/run/docker.sock:/engine]"},
		{"host-network", "  api:", "  api:\n    network_mode: host"},
		{"external-network", "internal: true", "internal: false"},
		{"wrong-network", "networks: [ledger_net]", "networks: [search_net]"},
		{"extra-port", "  ledger:", "  ledger:\n    ports: ['5432:5432']"},
		{"public-portal", "127.0.0.1:", "0.0.0.0:"},
		{"portal-port", "7780:7780", "7790:7780"},
		{"environment", "  api:", "  api:\n    environment: [VALUE=sentinel]"},
		{"env-file", "  api:", "  api:\n    env_file: .env"},
		{"inline", "external: true", "content: sentinel"},
		{"file", "external: true", "file: /tmp/sentinel"},
		{"substitution", "external: true", "name: ${VALUE}"},
		{"secret-scope", "secrets: [db_worker,", "secrets: [db_api,"},
		{"missing-identity", ", oidc_client]", "]"},
		{"missing-storage", ", s3_worker,", ","},
		{"command", "  worker:", "  worker:\n    command: [sentinel]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := strings.Replace(source, tc.old, tc.replacement, 1)
			if tc.old == "" {
				mutated = source + tc.replacement
			}
			if mutated == source {
				t.Fatal("mutation missed source")
			}
			checkTeamRejection(t, []byte(mutated))
		})
	}
}

func TestM8TeamFixtureRenderedChanges(t *testing.T) {
	rendered, err := RenderTeamFixture(teamSource(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"api", "worker", "ledger", "opensearch"} {
		for _, key := range []string{"image", "mem_limit", "cpus", "pids_limit", "read_only", "networks", "secrets"} {
			t.Run(role+"/"+key, func(t *testing.T) {
				var doc struct {
					Services map[string]map[string]any `json:"services"`
					Networks map[string]any            `json:"networks"`
					Secrets  map[string]any            `json:"secrets"`
				}
				if err := json.Unmarshal(rendered, &doc); err != nil {
					t.Fatal(err)
				}
				service := doc.Services[role]
				if _, ok := service[key]; !ok {
					t.Fatal("required field absent")
				}
				delete(service, key)
				data, err := json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				checkTeamRejection(t, data)
			})
		}
	}
}

func checkTeamRejection(t *testing.T, data []byte) {
	t.Helper()
	if err := ValidateTeamFixture(data); err == nil || strings.Contains(err.Error(), "sentinel") {
		t.Fatal("expected redacted rejection")
	}
	if out, err := RenderTeamFixture(data); err == nil || len(out) != 0 || strings.Contains(err.Error(), "sentinel") {
		t.Fatal("unsafe render")
	}
}
