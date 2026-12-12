//go:build integration

package vr

// This test needs a running Fartex stack with the development endpoint (see
// deploy/compose/dev-endpoint.yaml) and the velociraptor binary. It is not part
// of the normal test run. To run it, start a throwaway container on the stack's
// network that has the Go toolchain, the velociraptor binary and the keys volume
// (read-only):
//
//	docker run --rm --network fartex_default --user 65532:65532 \
//	  -v fartex-collector-keys:/vr-keys:ro -v "$PWD":/src:ro -v fartex-test-gocache:/go:ro \
//	  -e HOME=/tmp -e GOCACHE=/tmp/gocache -e FARTEX_VR_KEYS=/vr-keys \
//	  -e FARTEX_IT_PASSWD_SHA256=<sha256sum of /etc/passwd on the endpoint> \
//	  -w /src <image with go and velociraptor> go test -tags integration -count=1 ./internal/collector/vr/
//
// Variables: FARTEX_VR_BIN (default velociraptor), FARTEX_VR_KEYS (default
// /vr-keys), FARTEX_IT_HOSTNAME (default dev-linux-01), FARTEX_IT_PASSWD_SHA256
// (optional: the hash of /etc/passwd on the endpoint, checked against the upload).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func integrationClient() *Client {
	return &Client{Runner: ExecRunner{Binary: envOr("FARTEX_VR_BIN", "velociraptor")}, KeyDir: envOr("FARTEX_VR_KEYS", "/vr-keys"), Timeout: 2 * time.Minute}
}

// waitPhase polls a flow until it reaches one of the phases.
func waitPhase(t *testing.T, c *Client, clientID, flowID string, within time.Duration, phases ...Phase) FlowState {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		state, err := c.FlowStatus(context.Background(), clientID, flowID)
		if err != nil {
			t.Fatalf("flow status: %v", err)
		}
		for _, p := range phases {
			if state.Phase() == p {
				return state
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("flow %s did not reach phase %v within %s", flowID, phases, within)
	return FlowState{}
}

func TestIntegrationCollectAndReadFromTheDevEndpoint(t *testing.T) {
	c := integrationClient()
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	names, err := c.ArtifactNames(ctx)
	if err != nil || len(names) == 0 {
		t.Fatalf("artifact names: %d %v", len(names), err)
	}
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	for _, want := range []string{"Generic.Collectors.File", "Linux.Sys.Pslist", "Windows.Triage.Targets"} {
		if !have[want] {
			t.Errorf("the server does not have the artifact %s", want)
		}
	}

	// The newest client of the test host name (a recreated container enrols again).
	clients, err := c.ListClients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var endpoint *Endpoint
	for i := range clients {
		if clients[i].Hostname == envOr("FARTEX_IT_HOSTNAME", "dev-linux-01") && (endpoint == nil || clients[i].LastSeen.After(endpoint.LastSeen)) {
			endpoint = &clients[i]
		}
	}
	if endpoint == nil {
		t.Fatalf("the development endpoint is not in the client list: %+v", clients)
	}
	if endpoint.OS != "linux" || !ValidClientID(endpoint.ClientID) {
		t.Fatalf("endpoint = %+v", endpoint)
	}

	profile := Profile{
		Artifacts: []string{"Generic.Collectors.File", "Linux.Sys.Pslist"},
		Parameters: map[string]map[string]string{
			"Generic.Collectors.File": {"Root": "/", "collectionSpec": "Glob\n/etc/hostname\n/etc/passwd\n"},
		},
	}
	flowID, err := c.StartCollection(ctx, endpoint.ClientID, profile, Limits{TimeoutSeconds: 120, MaxBytes: 16 << 20, CPUPercent: 25})
	if err != nil || !ValidFlowID(flowID) {
		t.Fatalf("start: %q %v", flowID, err)
	}
	state := waitPhase(t, c, endpoint.ClientID, flowID, 90*time.Second, PhaseFinished, PhaseError, PhaseLimit)
	if state.Phase() != PhaseFinished || state.FilesUploaded != 2 {
		t.Fatalf("state = %+v", state)
	}

	uploads, err := c.ListUploads(ctx, endpoint.ClientID, flowID, 16<<20, 1000)
	if err != nil || len(uploads) != 2 {
		t.Fatalf("uploads = %+v %v", uploads, err)
	}
	for _, u := range uploads {
		if u.SHA256 == "" || u.Size <= 0 {
			t.Errorf("upload without a hash or size: %+v", u)
		}
		var buf bytes.Buffer
		n, err := c.ReadUpload(ctx, endpoint.ClientID, flowID, u, &buf)
		if err != nil || n != u.Size || int64(buf.Len()) != u.Size {
			t.Fatalf("read %s: n=%d len=%d err=%v", u.Path, n, buf.Len(), err)
		}
		sum := sha256.Sum256(buf.Bytes())
		if got := hex.EncodeToString(sum[:]); got != u.SHA256 {
			t.Errorf("%s: the bytes hash to %s, the server reported %s", u.Path, got, u.SHA256)
		}
		if u.Path == "/etc/passwd" {
			if want := os.Getenv("FARTEX_IT_PASSWD_SHA256"); want != "" && u.SHA256 != want {
				t.Errorf("/etc/passwd: upload hash %s, endpoint hash %s", u.SHA256, want)
			}
		}
	}

	// Every result name that the flow lists has rows when read by that name. An
	// empty read of a listed name is the silent failure this guards against.
	read := 0
	for _, name := range state.Artifacts {
		if !strings.HasPrefix(name, "Linux.Sys.Pslist") {
			continue
		}
		rows := 0
		err := c.Results(ctx, endpoint.ClientID, flowID, name, func(row json.RawMessage) error { rows++; return nil })
		if err != nil || rows == 0 {
			t.Errorf("results of %q: rows=%d err=%v", name, rows, err)
		}
		read++
	}
	if read == 0 {
		t.Errorf("the flow lists no Linux.Sys.Pslist result: %v", state.Artifacts)
	}
}

func TestIntegrationCancelAFlow(t *testing.T) {
	c := integrationClient()
	ctx := context.Background()
	clients, err := c.ListClients(ctx)
	if err != nil || len(clients) == 0 {
		t.Fatalf("clients: %v %v", clients, err)
	}
	var endpoint *Endpoint
	for i := range clients {
		if clients[i].Hostname == envOr("FARTEX_IT_HOSTNAME", "dev-linux-01") && (endpoint == nil || clients[i].LastSeen.After(endpoint.LastSeen)) {
			endpoint = &clients[i]
		}
	}
	if endpoint == nil {
		t.Skip("no development endpoint")
	}
	profile := Profile{Artifacts: []string{"Linux.Sys.Pslist"}}
	flowID, err := c.StartCollection(ctx, endpoint.ClientID, profile, Limits{TimeoutSeconds: 120, MaxBytes: 1 << 20, CPUPercent: 25})
	if err != nil {
		t.Fatal(err)
	}
	// Cancel at once: the flow is waiting or running. The call must succeed (a
	// null answer from the server would be ErrRefused).
	if err := c.CancelFlow(ctx, endpoint.ClientID, flowID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	state := waitPhase(t, c, endpoint.ClientID, flowID, 60*time.Second, PhaseCancelled, PhaseFinished, PhaseError)
	if state.Phase() == PhaseError {
		t.Logf("the flow ended in error: %s", state.Status)
	}
}
