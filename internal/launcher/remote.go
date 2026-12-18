package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
)

// remoteRecord is saved in the state folder so that fartex connect knows the host.
type remoteRecord struct {
	Host       string `json:"host"`
	Identity   string `json:"identity,omitempty"`
	SSHPort    int    `json:"sshPort,omitempty"`
	RemoteHome string `json:"remoteHome"`
	Launcher   string `json:"launcher"`
	Port       int    `json:"port"`
}

var (
	hostPattern = regexp.MustCompile(`^([A-Za-z0-9._-]+@)?[A-Za-z0-9][A-Za-z0-9._-]*(:[0-9]{1,5})?$`)
	// The fingerprint that ssh-keygen prints.
	fingerprintPattern  = regexp.MustCompile(`SHA256:[A-Za-z0-9+/]{43}`)
	remotePathPattern   = regexp.MustCompile(`^(~/|/)?[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	remoteBinaryPattern = regexp.MustCompile(`^~/\.fartex-remote/fartex-[a-f0-9]{12}$`)
)

const remoteDir = ".fartex-remote"

// sshTarget is the parsed --host value.
type sshTarget struct {
	userHost string
	host     string
	port     int
}

func parseSSHHost(value string) (sshTarget, bool) {
	var t sshTarget
	if !hostPattern.MatchString(value) || strings.HasPrefix(value, "-") {
		return t, false
	}
	rest := value
	if i := strings.LastIndex(rest, ":"); i >= 0 {
		port, err := strconv.Atoi(rest[i+1:])
		if err != nil || !validPort(port) {
			return t, false
		}
		t.port, rest = port, rest[:i]
	}
	t.userHost = rest
	t.host = rest
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		t.host = rest[i+1:]
	}
	return t, true
}

func (l *Launcher) sshOptions(home string, t sshTarget, identity string, batch bool) []string {
	opts := []string{"-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + filepath.Join(home, "known_hosts"),
		"-o", "UpdateHostKeys=no", "-o", "GlobalKnownHostsFile=none", "-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=30", "-o", "IdentitiesOnly=yes"}
	if batch {
		opts = append(opts, "-o", "BatchMode=yes")
	}
	if identity != "" {
		opts = append(opts, "-i", identity)
	}
	if t.port != 0 {
		opts = append(opts, "-p", strconv.Itoa(t.port))
	}
	return opts
}

func (l *Launcher) ssh(ctx context.Context, home string, t sshTarget, identity string, remoteCommand string) commandResult {
	args := append(l.sshOptions(home, t, identity, true), "--", t.userHost, remoteCommand)
	return runCommand(ctx, l.runner, "ssh", args...)
}

func validRemotePath(value string) bool {
	if !remotePathPattern.MatchString(value) {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func shellArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func remoteFileArg(value string) string {
	if tail, ok := strings.CutPrefix(value, "~/"); ok {
		return `"$HOME"/` + shellArg(tail)
	}
	return shellArg(value)
}

func knownHostName(t sshTarget) string {
	if t.port != 0 && t.port != 22 {
		return fmt.Sprintf("[%s]:%d", t.host, t.port)
	}
	return t.host
}

// verifyHostKey makes sure that the host key is known. On first use it shows the
// fingerprint and asks; an unattended run needs the fingerprint on the command line.
func (l *Launcher) verifyHostKey(ctx context.Context, home string, t sshTarget, opts installOptions) error {
	probe := l.ssh(ctx, home, t, opts.identity, "true")
	if probe.ok() {
		return nil
	}
	const changed = "the server's host key has changed or no longer matches the saved key. Verify the change with the server administrator before changing known_hosts"
	if strings.Contains(strings.ToLower(probe.stderr), "identification has changed") {
		return errors.New(changed)
	}
	if !strings.Contains(probe.stderr, "Host key verification failed") && !strings.Contains(probe.stderr, "No ED25519 host key is known") &&
		!strings.Contains(probe.stderr, "No RSA host key is known") && !strings.Contains(probe.stderr, "host key is known") {
		return fmt.Errorf("the connection to %s failed: %s", t.userHost, firstLine(redact(probe.stderr)))
	}
	known := filepath.Join(home, "known_hosts")
	if _, err := os.Lstat(known); err == nil {
		lookup := runCommand(ctx, l.runner, "ssh-keygen", "-F", knownHostName(t), "-f", known)
		switch {
		case lookup.ok() || strings.TrimSpace(lookup.stdout) != "":
			return errors.New(changed)
		case lookup.exitCode != 1 || strings.TrimSpace(lookup.stderr) != "":
			return errors.New("Fartex could not check the saved host keys")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("Fartex could not check the saved host keys")
	}
	scanArgs := []string{"-t", "ed25519,ecdsa,rsa"}
	if t.port != 0 {
		scanArgs = append(scanArgs, "-p", strconv.Itoa(t.port))
	}
	scan := runCommand(ctx, l.runner, "ssh-keyscan", append(scanArgs, t.host)...)
	if !scan.ok() || strings.TrimSpace(scan.stdout) == "" {
		return fmt.Errorf("the host key of %s could not be read", t.host)
	}
	var lines []string
	for _, line := range strings.Split(scan.stdout, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	// Show each key's fingerprint. The first one that matches --host-key-fingerprint is accepted.
	var accepted string
	var shown []string
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		out := l.keyFingerprint(ctx, line)
		if out == "" {
			continue
		}
		shown = append(shown, out)
		if opts.hostKey != "" && out == opts.hostKey && accepted == "" {
			accepted = knownHostName(t) + " " + strings.Join(fields[1:], " ")
		}
	}
	if len(shown) == 0 {
		return errors.New("the host key fingerprint could not be computed")
	}
	fmt.Fprintf(l.out, "This is the first connection to %s. The host key fingerprints are:\n", t.host)
	for _, f := range shown {
		fmt.Fprintln(l.out, "  "+f)
	}
	switch {
	case opts.hostKey != "" && accepted == "":
		return fmt.Errorf("none of the host keys of %s matches the fingerprint you gave (%s). Do not continue: someone may be answering in the server's place", t.host, opts.hostKey)
	case accepted == "":
		if !l.stdinTTY() || !l.confirm(installOptions{}, "Is this the fingerprint of your server?", false) {
			return errors.New("the host key was not confirmed. Compare the fingerprint with the server's (ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub on the server), then run again with --host-key-fingerprint SHA256:...")
		}
		for _, line := range lines {
			fields := strings.Fields(line)
			if len(fields) == 3 && l.keyFingerprint(ctx, line) == shown[0] {
				accepted = knownHostName(t) + " " + strings.Join(fields[1:], " ")
				break
			}
		}
		if accepted == "" {
			return errors.New("the confirmed host key could not be read")
		}
	}
	if err := ensureStateHome(home); err != nil {
		return err
	}
	file, err := os.OpenFile(known, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = fmt.Fprintln(file, accepted)
	return err
}

// keyFingerprint computes the SHA256 fingerprint of one ssh-keyscan line with ssh-keygen.
func (l *Launcher) keyFingerprint(ctx context.Context, scanLine string) string {
	// ssh-keygen -lf - reads known_hosts format from standard input.
	runner, ok := l.runner.(StreamRunner)
	if !ok {
		return ""
	}
	var out strings.Builder
	_, code, _ := runner.RunStream(ctx, strings.NewReader(scanLine+"\n"), &out, "ssh-keygen", "-lf", "-")
	if code != 0 {
		return ""
	}
	return fingerprintPattern.FindString(out.String())
}

func (l *Launcher) installRemote(ctx context.Context, opts installOptions) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(l.out, format+"\n", a...)
		fmt.Fprintln(l.out, "Nothing was changed on the remote machine.")
		return 1
	}
	target, ok := parseSSHHost(opts.host)
	if !ok {
		fmt.Fprintln(l.out, "The host is not valid. Use user@server, for example fartex install --host admin@203.0.113.7.")
		return 2
	}
	if opts.remoteHome == "" {
		opts.remoteHome = "~/.fartex"
	}
	if !validRemotePath(opts.remoteHome) {
		fmt.Fprintln(l.out, "The remote state folder name is not valid.")
		return 2
	}
	if !l.probeCommand(ctx, "ssh", "-V").ok() && l.probeCommand(ctx, "ssh", "-V").exitCode != 0 {
		return fail("The ssh program was not found on this machine. Install the OpenSSH client (on Windows: Settings, Apps, Optional features, OpenSSH Client), then run again.")
	}
	home, err := stateHome()
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return 1
	}
	if opts.identity != "" {
		if _, err := os.Stat(opts.identity); err != nil {
			return fail("The identity file %s cannot be read.", opts.identity)
		}
	}
	fmt.Fprintf(l.out, "Fartex will install on %s over SSH. It uploads the launcher to ~/%s and runs it there. The portal will be bound to the loopback address of the server; fartex connect opens a tunnel to it.\n", target.userHost, remoteDir)
	if !l.confirm(opts, "Continue?", false) {
		if !opts.yes && !l.stdinTTY() {
			fmt.Fprintln(l.out, "There is no terminal to ask you. Run again with --yes.")
		}
		return fail("Stopped.")
	}
	if err := ensureStateHome(home); err != nil {
		return l.stateError()
	}
	lock, err := lockInstallation(home)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()
	if err := l.verifyHostKey(ctx, home, target, opts); err != nil {
		return fail("%s.", capitalFirst(strings.TrimSuffix(err.Error(), ".")))
	}
	info := l.ssh(ctx, home, target, opts.identity, "uname -s; uname -m; id -u")
	if !info.ok() {
		return fail("The connection to %s failed: %s.", target.userHost, firstLine(redact(info.stderr)))
	}
	lines := strings.Fields(info.stdout)
	if len(lines) < 2 || lines[0] != "Linux" {
		return fail("The server is not a Linux machine (%s). The remote path needs a Linux server.", strings.Join(lines, " "))
	}
	arch := normalizeArch(lines[1])
	if arch != "amd64" && arch != "arm64" {
		return fail("The server has a %s processor. Fartex supports amd64 and arm64.", lines[1])
	}
	// The launcher for that server.
	launcher := opts.remoteLauncher
	if launcher == "" {
		if self, err := l.selfPath(); err == nil && l.hostOS() == "linux" && l.hostArch() == arch {
			launcher = self
		}
	}
	if launcher == "" {
		return fail("Give the launcher for the server with --remote-launcher fartex-linux-%s. Download it from the release page together with SHA256SUMS and SHA256SUMS.minisig in the same folder.", arch)
	}
	sum, err := l.verifiedLauncherSum(launcher, arch, opts.remoteLauncherSum)
	if err != nil {
		return fail("%s.", capitalFirst(strings.TrimSuffix(err.Error(), ".")))
	}
	var bsum string
	if opts.bundle != "" {
		bsum, err = l.bundleChecksum(opts.bundle, arch, opts.sha256)
		if err != nil {
			return fail("%s", err)
		}
		actual, err := release.FileSHA256(opts.bundle)
		if err != nil || actual != bsum {
			return fail("The bundle on this machine cannot be read or does not match the expected checksum. It was not sent.")
		}
	}
	dir := "~/" + remoteDir
	if r := l.ssh(ctx, home, target, opts.identity, "umask 077 && mkdir -p -- "+remoteFileArg(dir)); !r.ok() {
		return fail("The folder %s could not be made on the server: %s.", dir, firstLine(r.stderr))
	}
	remoteLauncher := dir + "/fartex-" + sum[:12]
	if err := l.upload(ctx, home, target, opts, launcher, remoteLauncher+".part"); err != nil {
		return fail("%s.", capitalFirst(err.Error()))
	}
	part := remoteFileArg(remoteLauncher + ".part")
	check := l.ssh(ctx, home, target, opts.identity, "sha256sum -- "+part)
	if fields := strings.Fields(check.stdout); !check.ok() || len(fields) == 0 || fields[0] != sum {
		_ = l.ssh(ctx, home, target, opts.identity, "rm -f -- "+part)
		return fail("The launcher on the server does not match the one that was sent (the upload was damaged). It was removed.")
	}
	if r := l.ssh(ctx, home, target, opts.identity, "chmod 700 -- "+part+" && mv -- "+part+" "+remoteFileArg(remoteLauncher)); !r.ok() {
		return fail("The launcher could not be made ready on the server.")
	}
	command := "FARTEX_HOME=" + remoteFileArg(opts.remoteHome) + " " + remoteFileArg(remoteLauncher) + " install --yes --no-open"
	if opts.port != 0 {
		command += " --port " + shellArg(strconv.Itoa(opts.port))
	}
	if opts.runtimeName != "" {
		command += " --engine " + shellArg(opts.runtimeName)
	}
	if opts.registry != "" {
		command += " --registry " + shellArg(opts.registry)
	}
	if opts.installPodman {
		command += " --install-podman"
	}
	if opts.bundle != "" {
		bundleDir := dir + "/bundle-" + bsum[:12]
		name := filepath.Base(opts.bundle)
		if !remotePathPattern.MatchString(name) || !validRemotePath(name) {
			return fail("Invalid remote bundle name.")
		}
		if r := l.ssh(ctx, home, target, opts.identity, "umask 077 && mkdir -p -- "+remoteFileArg(bundleDir)); !r.ok() {
			return fail("Cannot prepare the remote bundle directory.")
		}
		for _, sidecar := range []string{"SHA256SUMS", "SHA256SUMS.minisig"} {
			if err := l.upload(ctx, home, target, opts, filepath.Join(filepath.Dir(opts.bundle), sidecar), bundleDir+"/"+sidecar); err != nil {
				return fail("%s.", capitalFirst(err.Error()))
			}
		}
		remoteBundle := bundleDir + "/" + name
		fmt.Fprintln(l.out, "Sending the bundle to the server.")
		if err := l.upload(ctx, home, target, opts, opts.bundle, remoteBundle); err != nil {
			return fail("%s.", capitalFirst(err.Error()))
		}
		command += " --bundle " + remoteFileArg(remoteBundle) + " --sha256 " + shellArg(bsum)
	}
	fmt.Fprintln(l.out, "Running the install on the server. Its messages follow.")
	args := append(l.sshOptions(home, target, opts.identity, true), "--", target.userHost, command)
	runner, ok := l.runner.(StreamRunner)
	var code int
	if ok {
		var buf strings.Builder
		stderr, c, _ := runner.RunStream(ctx, nil, io.MultiWriter(&buf, &lineFilter{out: l.out}), "ssh", args...)
		code = c
		if stderr != "" {
			fmt.Fprintln(l.out, strings.TrimSpace(redact(stderr)))
		}
		_ = buf
	} else {
		r := runCommand(ctx, l.runner, "ssh", args...)
		fmt.Fprint(l.out, r.stdout)
		code = r.exitCode
	}
	if code != 0 {
		fmt.Fprintln(l.out, "The install on the server did not finish. The server undid its own steps and says so above. This machine was not changed.")
		return 1
	}
	port := opts.port
	if port == 0 {
		port = defaultPort
	}
	if got := l.remotePort(ctx, home, target, opts); got != 0 {
		port = got
	}
	rec := remoteRecord{Host: opts.host, Identity: opts.identity, SSHPort: target.port, RemoteHome: opts.remoteHome, Launcher: remoteLauncher, Port: port}
	data, _ := json.MarshalIndent(rec, "", "  ")
	if err := writeStateFile(home, "remote.json", append(data, '\n'), false); err != nil {
		fmt.Fprintln(l.out, "The server install finished, but its local connection record could not be saved.")
		return 1
	}
	fmt.Fprintf(l.out, "Fartex is installed on %s. To open the portal from this machine, run: fartex connect\n", target.userHost)
	return 0
}

// lineFilter writes what it is given to out.
type lineFilter struct{ out io.Writer }

func (f *lineFilter) Write(p []byte) (int, error) { return f.out.Write(p) }

// remotePort asks the server's state for the portal port.
func (l *Launcher) remotePort(ctx context.Context, home string, t sshTarget, opts installOptions) int {
	r := l.ssh(ctx, home, t, opts.identity, "cat -- "+remoteFileArg(path.Join(opts.remoteHome, "state.json")))
	if !r.ok() {
		return 0
	}
	var state savedState
	if json.Unmarshal([]byte(r.stdout), &state) != nil {
		return 0
	}
	return state.Port
}

// A file read from disk for upload must be authenticated even if it is
// the path returned by os.Executable. Its contents could have changed.
func (l *Launcher) verifiedLauncherSum(file, arch, supplied string) (string, error) {
	asset := "fartex-linux-" + arch
	dir, name := filepath.Dir(file), filepath.Base(file)
	if name != asset && name != "fartex" {
		return "", fmt.Errorf("use the signed fartex-linux-%s release file with --remote-launcher", arch)
	}
	if name == "fartex" {
		// Only an absent bootstrap directory permits adjacent sidecars.
		metadata := filepath.Join(dir, ".fartex-release")
		info, err := os.Lstat(metadata)
		switch {
		case errors.Is(err, os.ErrNotExist):
			// Older installations keep both files beside the launcher.
		case err != nil:
			return "", err
		case !info.IsDir() || info.Mode()&os.ModeSymlink != 0:
			return "", errors.New("invalid .fartex-release directory")
		default:
			dir = metadata
		}
	}
	// The signed entry always keeps the platform name.
	want, err := l.signedChecksum(filepath.Join(dir, asset), supplied)
	if err != nil {
		return "", err
	}
	sum, err := release.FileSHA256(file)
	if err != nil || sum != want {
		return "", errors.New("the launcher does not match the signed SHA256SUMS")
	}
	return sum, nil
}

func (l *Launcher) upload(ctx context.Context, home string, t sshTarget, opts installOptions, local, remote string) error {
	args := []string{"-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + filepath.Join(home, "known_hosts"),
		"-o", "UpdateHostKeys=no", "-o", "GlobalKnownHostsFile=none", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "IdentitiesOnly=yes"}
	if opts.identity != "" {
		args = append(args, "-i", opts.identity)
	}
	if t.port != 0 {
		args = append(args, "-P", strconv.Itoa(t.port))
	}
	args = append(args, "--", local, t.userHost+":"+remote)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if r := runCommand(ctx, l.runner, "scp", args...); !r.ok() {
		return fmt.Errorf("the upload failed: %s", firstLine(redact(r.stderr)))
	}
	return nil
}

const connectUsage = "Usage: fartex connect [--local-port N] [--no-open]"

func (l *Launcher) cmdConnect(ctx context.Context, args []string) int {
	var localPort int
	var noOpen bool
	var portText string
	flags := flag.NewFlagSet("connect", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&portText, "local-port", "", "")
	flags.BoolVar(&noOpen, "no-open", false, "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		fmt.Fprintln(l.out, connectUsage)
		return 2
	}
	if portText != "" {
		p, ok := parsePort(portText)
		if !ok {
			fmt.Fprintln(l.out, invalidPortMessage)
			return 2
		}
		localPort = p
	}
	home, err := stateHome()
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return 1
	}
	data, err := os.ReadFile(filepath.Join(home, "remote.json"))
	var rec remoteRecord
	if err != nil || json.Unmarshal(data, &rec) != nil {
		fmt.Fprintln(l.out, "No remote installation is recorded here. Install on a server first: fartex install --host user@server.")
		return 1
	}
	target, ok := parseSSHHost(rec.Host)
	if !ok {
		fmt.Fprintln(l.out, "The recorded host is not valid.")
		return 1
	}
	if !validPort(rec.Port) || !validRemotePath(rec.RemoteHome) || !remoteBinaryPattern.MatchString(rec.Launcher) {
		fmt.Fprintln(l.out, "The recorded remote paths or port are not valid.")
		return 1
	}
	if localPort == 0 {
		localPort = rec.Port
		for p := rec.Port; p < rec.Port+50 && p <= 65535; p++ {
			if l.portFree(p) {
				localPort = p
				break
			}
		}
	}
	if !l.portFree(localPort) {
		fmt.Fprintf(l.out, "Port %d is in use on this machine. Choose another with --local-port N.\n", localPort)
		return 1
	}
	opts := installOptions{identity: rec.Identity}
	link := l.ssh(ctx, home, target, opts.identity, "FARTEX_HOME="+remoteFileArg(rec.RemoteHome)+" "+remoteFileArg(rec.Launcher)+" login-link")
	if !link.ok() {
		fmt.Fprintf(l.out, "Fartex could not reach the server or its Fartex is not running: %s. Check with: ssh %s\n", firstLine(redact(link.stderr)), target.userHost)
		return 1
	}
	if m := regexp.MustCompile(`Sign in: \S+?#token=([A-Za-z0-9_-]{43})`).FindStringSubmatch(link.stdout); m != nil {
		fmt.Fprintf(l.out, "Sign in: %s/login#token=%s\n", portalURL(localPort), m[1])
	}
	fmt.Fprintf(l.out, "The portal is at %s while this command runs. Press Ctrl+C to close the tunnel.\n", portalURL(localPort))
	sshArgs := append(l.sshOptions(home, target, opts.identity, true), "-o", "ExitOnForwardFailure=yes", "-N",
		"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", localPort, rec.Port), "--", target.userHost)
	if runner, ok := l.runner.(StreamRunner); ok {
		stderr, code, _ := runner.RunStream(ctx, nil, io.Discard, "ssh", sshArgs...)
		if ctx.Err() != nil {
			fmt.Fprintln(l.out, "The tunnel is closed.")
			return 0
		}
		fmt.Fprintf(l.out, "The tunnel ended (%d): %s\n", code, firstLine(redact(stderr)))
		return 1
	}
	r := runCommand(ctx, l.runner, "ssh", sshArgs...)
	if ctx.Err() != nil {
		fmt.Fprintln(l.out, "The tunnel is closed.")
		return 0
	}
	fmt.Fprintf(l.out, "The tunnel ended: %s\n", firstLine(redact(r.stderr)))
	return 1
}
