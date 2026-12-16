package compose

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"

	"go.yaml.in/yaml/v4"
)

var errTeamFixture = errors.New("invalid Team topology fixture")

// ValidateTeamFixture accepts only the provisional, awaiting owner topology.
// The synthetic pins and external references carry no deployment authority.
func ValidateTeamFixture(source []byte) error {
	if len(source) > 32<<10 {
		return errTeamFixture
	}
	d := yaml.NewDecoder(bytes.NewReader(source))
	var doc, extra yaml.Node
	if d.Decode(&doc) != nil || d.Decode(&extra) != io.EOF || !plainTeamNode(&doc, 0) {
		return errTeamFixture
	}
	var got map[string]any
	if doc.Decode(&got) != nil || !reflect.DeepEqual(got, teamContract()) {
		return errTeamFixture
	}
	return nil
}

// RenderTeamFixture produces deterministic Compose JSON without environment
// expansion, secret resolution, engine access or a launcher integration.
func RenderTeamFixture(source []byte) ([]byte, error) {
	if err := ValidateTeamFixture(source); err != nil {
		return nil, err
	}
	out, err := json.Marshal(teamContract())
	if err != nil || ValidateTeamFixture(out) != nil {
		return nil, errTeamFixture
	}
	return out, nil
}

// Reject YAML indirection before decoding can erase it. The decoder also
// rejects duplicate mapping keys when decoding the node into the map.
func plainTeamNode(n *yaml.Node, depth int) bool {
	if depth > 8 || n.Anchor != "" || n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 || n.ShortTag() == "!!merge" {
		return false
	}
	for _, child := range n.Content {
		if !plainTeamNode(child, depth+1) {
			return false
		}
	}
	return true
}

// Keep a closed allowlist independent of the YAML under test. Each role has
// its own connection profiles. Neither backend joins the other's network.
func teamContract() map[string]any {
	services := map[string]any{}
	secrets := map[string]any{}
	add := func(role, pin string, cpu int, memory string, networks []any, refs ...string) {
		profiles := make([]any, len(refs))
		for i, ref := range refs {
			profiles[i] = ref
			secrets[ref] = map[string]any{"external": true}
		}
		service := map[string]any{
			"image":        "fixture.invalid/team/" + role + "@sha256:" + strings.Repeat(pin, 64),
			"pull_policy":  "never",
			"user":         "65532:65532",
			"cap_drop":     []any{"ALL"},
			"security_opt": []any{"no-new-privileges:true"},
			"read_only":    true,
			"cpus":         cpu,
			"mem_limit":    memory,
			"pids_limit":   256,
			"networks":     networks,
			"secrets":      profiles,
		}
		if role == "api" {
			service["ports"] = []any{"127.0.0.1:7780:7780"}
		}
		services[role] = service
	}
	both := []any{"ledger_net", "search_net"}
	add("api", "1", 1, "1g", both, "db_api", "s3_api", "search_api", "oidc_client")
	add("worker", "2", 2, "2g", both, "db_worker", "s3_worker", "search_worker")
	add("ledger", "3", 2, "4g", []any{"ledger_net"}, "db_owner")
	add("opensearch", "4", 4, "8g", []any{"search_net"}, "search_owner")
	return map[string]any{
		"services": services,
		"secrets":  secrets,
		"networks": map[string]any{
			"ledger_net": map[string]any{"internal": true},
			"search_net": map[string]any{"internal": true},
		},
	}
}
