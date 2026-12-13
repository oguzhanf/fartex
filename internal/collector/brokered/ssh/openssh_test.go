package ssh

import (
	"context"
	"os"
	"testing"
	"time"

	protocol "golang.org/x/crypto/ssh"
)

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
	signer, err := protocol.ParsePrivateKey(key)
	clear(key)
	if err != nil {
		t.Fatal("parse the synthetic OpenSSH fixture key")
	}

	scope := fixtureScope(false)
	scope.Target.Destination = config["FXM2S_SSH_TEST_ADDR"]
	scope.Target.Peer = config["FXM2S_SSH_TEST_PIN"]
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	conn, err := OpenLinux(ctx, scope, config["FXM2S_SSH_TEST_USER"], signer)
	if err != nil || conn == nil {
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
}
