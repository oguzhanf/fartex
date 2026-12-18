package launcher

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
)

const testFingerprint = "SHA256:abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"

type sshCall struct {
	name string
	args []string
}

// fakeSSH answers ssh, scp, ssh-keyscan and ssh-keygen.
type fakeSSH struct {
	calls       []sshCall
	remoteSum   string
	uname       string
	installExit int
	known       func() bool
}

func (s *fakeSSH) record(name string, args []string) { s.calls = append(s.calls, sshCall{name, args}) }

func (s *fakeSSH) joined(i int) string {
	return s.calls[i].name + " " + strings.Join(s.calls[i].args, " ")
}

func (s *fakeSSH) find(sub string) int {
	for i := range s.calls {
		if strings.Contains(s.joined(i), sub) {
			return i
		}
	}
	return -1
}

func (s *fakeSSH) Run(_ context.Context, name string, args ...string) (string, string, int, error) {
	s.record(name, args)
	line := name + " " + strings.Join(args, " ")
	exit := func(text string) (string, string, int, error) { return "", text, 255, errors.New("exit status 255") }
	switch {
	case name == "ssh" && len(args) == 1 && args[0] == "-V":
		return "", "OpenSSH_9.6", 0, nil
	case name == "ssh-keyscan":
		return "server ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItestkey\n", "", 0, nil
	case name == "ssh-keygen" && len(args) == 4 && args[0] == "-F":
		data, err := os.ReadFile(args[3])
		if err == nil && strings.Contains(string(data), args[1]+" ") {
			return string(data), "", 0, nil
		}
		return "", "", 1, errors.New("no key")
	case name == "ssh":
		if !s.known() {
			return exit("Host key verification failed.")
		}
		switch {
		case strings.HasSuffix(line, " true"):
			return "", "", 0, nil
		case strings.Contains(line, "uname -s"):
			return s.uname, "", 0, nil
		case strings.Contains(line, "sha256sum"):
			return s.remoteSum + "  file\n", "", 0, nil
		case strings.Contains(line, "state.json"):
			return `{"port": 7781}`, "", 0, nil
		case strings.Contains(line, "login-link"):
			return "Sign in: http://127.0.0.1:7781/login#token=" + testToken + "\nThis link works once.\n", "", 0, nil
		}
		return "", "", 0, nil
	case name == "scp":
		return "", "", 0, nil
	}
	return exit("unexpected " + line)
}

func (s *fakeSSH) RunStream(_ context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) (string, int, error) {
	s.record(name, args)
	switch name {
	case "ssh-keygen":
		_, _ = io.WriteString(stdout, "256 "+testFingerprint+" server (ED25519)\n")
		return "", 0, nil
	case "ssh":
		if strings.Contains(strings.Join(args, " "), "install --yes") {
			_, _ = io.WriteString(stdout, "Fartex is installed and running at http://127.0.0.1:7781.\n")
			if s.installExit != 0 {
				return "", s.installExit, errors.New("exit")
			}
			return "", 0, nil
		}
		if strings.Contains(strings.Join(args, " "), " -N ") {
			return "", 0, nil
		}
	}
	return "", 1, errors.New("unexpected stream")
}

func remoteFixture(t *testing.T) (*Launcher, *fakeSSH, *bytes.Buffer, string, string) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "state")
	t.Setenv("FARTEX_HOME", home)
	dir := t.TempDir()
	launcher := filepath.Join(dir, "fartex-linux-amd64")
	_ = os.WriteFile(launcher, []byte("launcher bytes"), 0o755)
	sum, _ := release.FileSHA256(launcher)
	writeSignedFixture(t, launcher, sum, "0.1.0")
	ssh := &fakeSSH{remoteSum: sum, uname: "Linux\nx86_64\n1000\n"}
	ssh.known = func() bool { _, err := os.Stat(filepath.Join(home, "known_hosts")); return err == nil }
	var out bytes.Buffer
	app := New(ssh, &out)
	app.info = releaseFixture()
	app.verifySignature = verifySignedFixture
	app.stdinTTY = func() bool { return false }
	app.portFree = func(int) bool { return true }
	app.goos, app.goarch = "windows", "amd64"
	return app, ssh, &out, home, launcher
}

func verifiedRemoteArgs(t *testing.T, launcher string) []string {
	t.Helper()
	sum, err := release.FileSHA256(launcher)
	if err != nil {
		t.Fatal(err)
	}
	return []string{"--remote-launcher", launcher, "--sha256", sum}
}

func TestRemoteInstallPinsTheHostKeyAndInstalls(t *testing.T) {
	app, ssh, out, home, launcher := remoteFixture(t)
	code := app.Execute(context.Background(), append([]string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", testFingerprint}, verifiedRemoteArgs(t, launcher)...))
	if code != 0 {
		t.Fatalf("returned %d:\n%s", code, out)
	}
	known, _ := os.ReadFile(filepath.Join(home, "known_hosts"))
	if !strings.Contains(string(known), "ssh-ed25519") {
		t.Fatal("the host key was not saved")
	}
	record, _ := os.ReadFile(filepath.Join(home, "remote.json"))
	if !strings.Contains(string(record), `"port": 7781`) {
		t.Fatalf("remote.json: %s", record)
	}
	if i := ssh.find("install --yes --no-open"); i < 0 || !strings.Contains(ssh.joined(i), `FARTEX_HOME="$HOME"/'.fartex'`) {
		t.Fatalf("the remote install command is wrong: %v", ssh.calls)
	}
	for i := range ssh.calls {
		line := ssh.joined(i)
		if ssh.calls[i].name == "ssh" && line != "ssh -V" && !strings.Contains(line, "StrictHostKeyChecking=yes") {
			t.Fatalf("an ssh call does not check the host key: %s", line)
		}
		if strings.Contains(line, "StrictHostKeyChecking=no") || strings.Contains(line, "accept-new") {
			t.Fatalf("host key checking was relaxed: %s", line)
		}
	}
}

func TestRemoteInstallRefusesAWrongFingerprintAndSendsNothing(t *testing.T) {
	app, ssh, out, home, launcher := remoteFixture(t)
	code := app.Execute(context.Background(), []string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", "SHA256:" + strings.Repeat("Z", 43), "--remote-launcher", launcher})
	if code != 1 || !strings.Contains(out.String(), "matches the fingerprint") && !strings.Contains(out.String(), "none of the host keys") && !strings.Contains(out.String(), "None of the host keys") {
		t.Fatalf("returned %d:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(home, "known_hosts")); err == nil {
		t.Fatal("a key that did not match was saved")
	}
	if ssh.find("scp") >= 0 && ssh.calls[ssh.find("scp")].name == "scp" {
		t.Fatal("something was uploaded")
	}
}

func TestRemoteInstallWithYesDoesNotAcceptAnUnknownHostKey(t *testing.T) {
	app, _, out, home, launcher := remoteFixture(t)
	code := app.Execute(context.Background(), []string{"install", "--host", "admin@server.example", "--yes", "--remote-launcher", launcher})
	if code != 1 || !strings.Contains(out.String(), "--host-key-fingerprint") {
		t.Fatalf("returned %d:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(home, "known_hosts")); err == nil {
		t.Fatal("--yes accepted a host key")
	}
}

func TestRemoteInstallRejectsAHostThatLooksLikeAnOption(t *testing.T) {
	app, ssh, out, _, _ := remoteFixture(t)
	for _, host := range []string{"-oProxyCommand=evil", "a b", "x;rm", "user@-evil"} {
		out.Reset()
		if code := app.Execute(context.Background(), []string{"install", "--host", host, "--yes"}); code != 2 {
			t.Errorf("%q returned %d", host, code)
		}
	}
	if len(ssh.calls) != 0 {
		t.Fatalf("ssh ran for a bad host: %v", ssh.calls)
	}
}

func TestRemoteInstallRefusesALauncherWithoutItsChecksum(t *testing.T) {
	app, ssh, out, _, launcher := remoteFixture(t)
	_ = os.Remove(filepath.Join(filepath.Dir(launcher), "SHA256SUMS"))
	code := app.Execute(context.Background(), []string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", testFingerprint, "--remote-launcher", launcher})
	if code != 1 || !strings.Contains(out.String(), "SHA256SUMS") {
		t.Fatalf("returned %d:\n%s", code, out)
	}
	if ssh.find("scp") >= 0 && ssh.calls[ssh.find("scp")].name == "scp" {
		t.Fatal("an unchecked launcher was uploaded")
	}
}

func TestRemoteInstallRefusesATamperedLauncher(t *testing.T) {
	app, ssh, out, _, launcher := remoteFixture(t)
	args := verifiedRemoteArgs(t, launcher)
	_ = os.WriteFile(launcher, []byte("tampered"), 0o755)
	if code := app.Execute(context.Background(), append([]string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", testFingerprint}, args...)); code != 1 || ssh.find("scp") >= 0 || !strings.Contains(out.String(), "does not match") {
		t.Fatalf("returned %d:\n%s", code, out)
	}
}

func TestRemoteInstallDetectsADamagedUpload(t *testing.T) {
	app, ssh, out, _, launcher := remoteFixture(t)
	ssh.remoteSum = strings.Repeat("0", 64)
	if code := app.Execute(context.Background(), append([]string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", testFingerprint}, verifiedRemoteArgs(t, launcher)...)); code != 1 || !strings.Contains(out.String(), "damaged") {
		t.Fatalf("returned %d:\n%s", code, out)
	}
	if ssh.find("install --yes") >= 0 {
		t.Fatal("the remote install ran with a damaged launcher")
	}
}

func TestRemoteInstallRefusesAServerThatIsNotLinux(t *testing.T) {
	app, ssh, out, _, launcher := remoteFixture(t)
	ssh.uname = "Darwin\narm64\n501\n"
	if code := app.Execute(context.Background(), append([]string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", testFingerprint}, verifiedRemoteArgs(t, launcher)...)); code != 1 || !strings.Contains(out.String(), "Linux") {
		t.Fatalf("returned %d:\n%s", code, out)
	}
}

func TestRemoteInstallFailureIsReported(t *testing.T) {
	app, ssh, out, home, launcher := remoteFixture(t)
	ssh.installExit = 1
	if code := app.Execute(context.Background(), append([]string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", testFingerprint}, verifiedRemoteArgs(t, launcher)...)); code != 1 || !strings.Contains(out.String(), "undid its own steps") {
		t.Fatalf("returned %d:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(home, "remote.json")); err == nil {
		t.Fatal("a failed install was recorded")
	}
}

func TestConnectOpensATunnelToTheRemoteLoopback(t *testing.T) {
	app, ssh, out, home, launcher := remoteFixture(t)
	if code := app.Execute(context.Background(), append([]string{"install", "--host", "admin@server.example", "--yes", "--host-key-fingerprint", testFingerprint}, verifiedRemoteArgs(t, launcher)...)); code != 0 {
		t.Fatalf("install returned %d:\n%s", code, out)
	}
	app.portFree = func(p int) bool { return p != 7781 }
	out.Reset()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if code := app.Execute(ctx, []string{"connect"}); code != 1 && code != 0 {
		t.Fatalf("connect returned %d:\n%s", code, out)
	}
	i := ssh.find("-L 127.0.0.1:7782:127.0.0.1:7781")
	if i < 0 {
		t.Fatalf("no tunnel to the remote loopback (local 7782, as 7781 is taken): %v", ssh.calls)
	}
	if !strings.Contains(out.String(), "http://127.0.0.1:7782/login#token="+testToken) {
		t.Fatalf("the sign-in link was not rewritten for the tunnel:\n%s", out)
	}
	_ = home
}

func TestConnectWithoutARemoteInstallSaysSo(t *testing.T) {
	app, _, out, _, _ := remoteFixture(t)
	if code := app.Execute(context.Background(), []string{"connect"}); code != 1 || !strings.Contains(out.String(), "fartex install --host") {
		t.Fatalf("returned %d:\n%s", code, out)
	}
}

func TestUpdateCheckReadsTheLatestTagAndOnlyWhenAsked(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			w.Header().Set("Location", "/oguzhanf/fartex/releases/tag/v0.3.0")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.WriteHeader(404)
	}))
	defer server.Close()
	f := newInstallFixture(t)
	f.app.getenv = func(k string) string {
		if k == "FARTEX_RELEASE_BASE" {
			return server.URL
		}
		return ""
	}
	if code := f.run("update", "--check"); code != 0 || !strings.Contains(f.out.String(), "A newer version is available: 0.3.0") {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	f.out.Reset()
	f.app.getenv = func(k string) string {
		if k == "FARTEX_RELEASE_BASE" {
			return "http://example.com/x"
		}
		return ""
	}
	if code := f.run("update", "--check"); code != 0 || !strings.Contains(f.out.String(), "not allowed") {
		t.Fatalf("plain HTTP to a remote host must be refused: %d\n%s", code, f.out)
	}
}

func TestDoctorJSONListsEveryCheckWithItsFix(t *testing.T) {
	f := newInstallFixture(t)
	f.engine.daemonUp = false
	if code := f.run("doctor", "--json"); code != 1 {
		t.Fatalf("returned %d:\n%s", code, f.out)
	}
	text := f.out.String()
	for _, want := range []string{`"id": "runtime-running"`, `"ok": false`, `"fix": "Start the Docker service`, `"id": "proxy"`, `"id": "cpu-arch"`} {
		if !strings.Contains(text, want) {
			t.Errorf("JSON misses %s:\n%s", want, text)
		}
	}
}

func TestDoctorReportsProxyWithoutCredentials(t *testing.T) {
	f := newInstallFixture(t)
	f.app.getenv = func(k string) string {
		if k == "HTTPS_PROXY" {
			return "http://user:s3cret@proxy.example:3128"
		}
		return ""
	}
	f.run("doctor", "--json")
	if strings.Contains(f.out.String(), "s3cret") || !strings.Contains(f.out.String(), "proxy.example:3128") {
		t.Fatalf("proxy output:\n%s", f.out)
	}
}

func TestDoctorFlagsClockSkewAndOldVersions(t *testing.T) {
	f := newInstallFixture(t)
	f.app.probeHost = func(context.Context, string) (bool, time.Time) {
		return true, time.Unix(1_800_000_000, 0).Add(-time.Hour)
	}
	f.engine.version["docker"] = "Docker version 20.10.7, build x"
	f.engine.composeVersion = "2.5.0"
	if code := f.run("doctor"); code != 1 {
		t.Fatalf("returned %d", code)
	}
	for _, want := range []string{"FAILED   clock", "FAILED   runtime-version", "FAILED   compose-version"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("misses %q:\n%s", want, f.out)
		}
	}
}

func TestDoctorOnWindowsReadsWSLAndVirtualisationWithoutChangingAnything(t *testing.T) {
	f := newInstallFixture(t)
	f.app.goos = "windows"
	f.engine.have = map[string]bool{"wsl.exe": true, "powershell.exe": true}
	f.engine.hook = func(args []string) (string, string, int, bool) {
		if len(args) > 0 && args[0] == "--status" {
			return "Default Version: 2", "", 0, true
		}
		if len(args) > 0 && args[0] == "-NoProfile" {
			return "True\n", "", 0, true
		}
		return "", "", 0, false
	}
	f.run("doctor", "--json")
	for _, want := range []string{`"id": "wsl2"`, `"id": "virtualization"`, "hypervisor present: true"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("misses %s:\n%s", want, f.out)
		}
	}
}
