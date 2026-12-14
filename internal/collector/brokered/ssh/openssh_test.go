package ssh

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/reach"
)

type fixtureBrokerAuthority struct {
	scope     reach.Scope
	execution reach.Execution
}

func (a *fixtureBrokerAuthority) VerifyBrokerOpen(_ context.Context, e reach.Execution) (reach.Scope, time.Time, error) {
	if e != a.execution {
		return reach.Scope{}, time.Time{}, reach.ErrDenied
	}
	return a.scope, a.scope.ExpiresAt, nil
}

// TestOpenSSHFixture is invoked by scripts/test/m2/ssh/run.sh against the
// disposable OpenSSH daemon, its restricted account, and synthetic native files.
func TestOpenSSHFixture(t *testing.T) {
	env := []string{"FXM2S_SSH_TEST_ADDR", "FXM2S_SSH_TEST_KEY", "FXM2S_SSH_TEST_PIN", "FXM2S_SSH_TEST_USER"}
	config := make(map[string]string, len(env))
	for _, name := range env {
		if value, ok := os.LookupEnv(name); ok {
			config[name] = value
		}
	}
	if len(config) == 0 {
		t.Skip("OpenSSH fixture is started by scripts/test/m2/ssh/run.sh")
	}
	for _, name := range env {
		if config[name] == "" {
			t.Fatalf("missing OpenSSH fixture setting %s", name)
		}
	}
	key, err := os.ReadFile(config["FXM2S_SSH_TEST_KEY"])
	if err != nil {
		t.Fatal("read the synthetic OpenSSH fixture key")
	}
	scope := fixtureScope(false)
	scope.Target.Destination = config["FXM2S_SSH_TEST_ADDR"]
	scope.Target.Peer = config["FXM2S_SSH_TEST_PIN"]
	keyFile := filepath.Join(t.TempDir(), "store-key")
	storeKey := make([]byte, 32)
	if _, err := rand.Read(storeKey); err != nil {
		t.Fatal("generate synthetic store key")
	}
	if err := os.WriteFile(keyFile, storeKey, 0600); err != nil {
		t.Fatal("write synthetic store key")
	}
	clear(storeKey)
	execution := reach.Execution{CollectionID: "fixture-collection", JobID: "fixture-job", Worker: "fixture-worker", LeaseGeneration: 1}
	authority := &fixtureBrokerAuthority{execution: execution}
	state := t.TempDir()
	b, err := broker.New(state, keyFile, authority, map[string]broker.Dialer{
		LinuxProfileID: BrokerDialer(map[string]string{scope.Target.ID: config["FXM2S_SSH_TEST_USER"]}),
	})
	if err != nil {
		t.Fatal("start synthetic credential broker")
	}
	secret := broker.NewSecret(key)
	clear(key)
	scope.Target.CredentialRevision, err = b.Store(scope.Target.CredentialBinding, secret, scope.ExpiresAt)
	secret.Destroy()
	if err != nil {
		t.Fatal("write synthetic credential")
	}
	authority.scope = scope
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	capability, err := b.Open(ctx, execution)
	conn, ok := capability.(Connection)
	if err != nil || !ok {
		t.Fatal("open the pinned OpenSSH fixture and verify its logical identity")
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error("close the OpenSSH fixture")
		}
	}()
	if conn.Source() != "fxm2-linux-fixture-v1" || !conn.Matches(scope) {
		t.Fatal("OpenSSH capability has the wrong logical identity or scope binding")
	}

	sink := &fixtureSink{}
	if err := Linux().Collect(ctx, conn, scope, sink); err != nil {
		t.Fatal("collect fixed reads through the OpenSSH fixture")
	}
	want := []struct {
		key, name, body string
		sourceTime      time.Time
	}{
		{"journal", "journal.export", "__REALTIME_TIMESTAMP=1767225600000000\n_SYSTEMD_UNIT=sshd.service\nMESSAGE=fixture journal auth\n\n" +
			"__REALTIME_TIMESTAMP=1767227400000000\n_SYSTEMD_UNIT=systemd-logind.service\nMESSAGE=fixture journal login\n\n", fixtureStart},
		{"audit", "audit.log", "type=USER_AUTH msg=audit(1767225600.000:2): res=success\n" +
			"type=USER_LOGIN msg=audit(1767227400.125:4): res=success\n", fixtureStart},
		{"state", "live-state.tsv", "process\t42\tsshd\nservice\tsshd.service\tactive\n", fixtureStart.Add(30 * time.Minute)},
	}
	if len(sink.items) != len(want) {
		keys := make([]string, len(sink.items))
		for i, captured := range sink.items {
			keys[i] = captured.item.ObjectKey
		}
		t.Fatalf("collected %d artifacts, want %d, keys=%q", len(keys), len(want), keys)
	}
	for i, expected := range want {
		got := sink.items[i]
		if string(got.body) != expected.body || got.item.Source != scope.Target.Source || got.item.ObjectKey != expected.key ||
			got.item.OriginalName != expected.name || got.item.Version == "" || got.item.Size != int64(len(expected.body)) ||
			!got.item.SourceTime.Equal(expected.sourceTime) {
			t.Errorf("fixture %q native bytes or custody metadata differ", expected.key)
		}
	}
	assertVerifiedSSHCheckpoint(t, sink, scope)
	admin, err := broker.New(state, keyFile, nil, nil)
	if err != nil {
		t.Fatal("open independent fixture administrator")
	}
	if err := admin.Revoke(scope.Target.CredentialBinding); err != nil {
		t.Fatal("revoke fixture binding")
	}
	if reply, err := conn.ReadArtifact(ctx, Request{Operation: Audit, Window: Window{Start: scope.WindowStart, End: scope.WindowEnd}}); err == nil {
		_ = reply.Body.Close()
		t.Fatal("revoked SSH capability read from the source")
	}
	if conn, err := b.Open(ctx, execution); conn != nil || !errors.Is(err, reach.ErrDenied) {
		t.Fatal("revoked fixture binding reopened")
	}
}
