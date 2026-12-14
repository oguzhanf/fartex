package launcher

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	kit "github.com/oguzhanf/fartex/deploy/compose"
	"github.com/oguzhanf/fartex/internal/release"
)

func TestBrokeredReaderKit(t *testing.T) {
	enabled := true
	home := t.TempDir()
	inst, err := saveInstallation(home, installation{useAnalysis: &enabled}, defaultPort, "dev", endpointRequest{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, analysisFile))
	if err != nil {
		t.Fatal(err)
	}
	overlay := mustParse(t, analysisFile, string(data))
	for _, service := range []string{"analysis", "yara", "lake-query", "analysis-init"} {
		node := overlay.get("services", service)
		want := service == "analysis" || service == "yara"
		if want {
			value := node.get("environment", "FARTEX_BROKERED_EVIDENCE_DIR")
			if value == nil || value.scalar != "/data/collected" {
				t.Errorf("%s lacks a dedicated original reader", service)
			}
		}
		found := false
		for _, m := range serviceMounts(t, node) {
			switch m.volume {
			case "fartex-collected":
				if m.path != "/data/collected" || m.mode != "ro" || found {
					t.Errorf("%s exceeds read-only original access", service)
				}
				found = true
			case "fartex-restricted", "fartex-broker", "fartex-import":
				t.Errorf("%s has private custody or staging access", service)
			}
		}
		if found != want || node.get("labels", installOwnerLabel).scalar != inst.state.InstallID ||
			node.get("user").scalar != "65532:65532" || node.get("read_only").scalar != "true" ||
			node.get("cap_drop").list[0].scalar != "ALL" || node.get("security_opt").list[0].scalar != "no-new-privileges:true" {
			t.Errorf("%s lacks the expected isolation", service)
		}
	}
}

func TestM3AnalysisOverlayPolicy(t *testing.T) {
	data, err := analysisOverlay(kit.Kit)
	if err != nil {
		t.Fatal(err)
	}
	overlay := mustParse(t, analysisFile, string(data))
	services := overlay.get("services")
	value := func(node *yamlNode, path ...string) string {
		if field := node.get(path...); field != nil {
			return field.scalar
		}
		return ""
	}
	if value(services, "collector", "environment", "FARTEX_ANALYSIS_ENABLED") != "1" ||
		value(kitServices(t), "collector", "environment", "FARTEX_ANALYSIS_ENABLED") != "" {
		t.Fatal("collector post-commit analysis must be enabled only with the fleet")
	}
	for _, test := range []struct {
		service, network, role, memory string
	}{
		{"analysis", "analysis_db", "normalizer", "1024m"},
		{"lake-query", "", "", "1024m"},
		{"yara", "scanner_db", "scanner", "512m"},
	} {
		t.Run(test.service, func(t *testing.T) {
			service := services.get(test.service)
			if value(service, "user") != "65532:65532" || value(service, "read_only") != "true" {
				t.Fatal("worker must have a non-root UID and read-only root")
			}
			if value(service, "platform") != "linux/amd64" || value(service, "mem_limit") != test.memory || value(service, "memswap_limit") != test.memory || service.get("ports") != nil {
				t.Fatal("worker must restrict its platform, RAM, swap and published ports")
			}
			scratch := service.get("tmpfs")
			if scratch == nil || len(scratch.list) == 0 {
				t.Fatal("worker has no bounded scratch")
			}
			for _, mount := range scratch.list {
				if !strings.Contains(mount.scalar, "size=") || !strings.Contains(mount.scalar, "noexec,nosuid,nodev") {
					t.Fatal("worker scratch lacks its size cap or mount restrictions")
				}
			}
			if test.network == "" {
				if value(service, "network_mode") != "none" || service.get("networks") != nil {
					t.Fatal("query worker must use only its private IPC socket")
				}
				for _, key := range []string{"FARTEX_DB_URL", "FARTEX_DB_PASSWORD_FILE"} {
					if service.get("environment", key) != nil {
						t.Fatal("query worker has a database credential")
					}
				}
			} else {
				if !slices.Equal(networksOf(service), []string{test.network}) || value(overlay, "networks", test.network, "internal") != "true" {
					t.Fatal("worker lacks its dedicated internal database network")
				}
				if value(service, "environment", "FARTEX_DB_URL") != "postgresql://fartex_"+test.role+"@ledger:5432/fartex?sslmode=disable" ||
					value(service, "environment", "FARTEX_DB_PASSWORD_FILE") != "/run/secrets/db_"+test.role {
					t.Fatal("worker must use only its least-privilege login and password file")
				}
				if value(service, "depends_on", "analysis-init", "condition") != "service_completed_successfully" ||
					value(services, "analysis-init", "depends_on", "ledger-init", "condition") != "service_completed_successfully" {
					t.Fatal("worker can start before the schema and its login are ready")
				}
			}
			mounts := serviceMounts(t, service)
			if slices.ContainsFunc(mounts, func(m mount) bool {
				return strings.HasSuffix(m.path, ".sock") || m.path == "/data/evidence" && m.mode != "ro" ||
					test.service == "lake-query" && strings.HasPrefix(m.path, "/data/")
			}) {
				t.Fatal("worker mount exceeds its storage permissions")
			}
		})
	}
	t.Run("off", func(t *testing.T) {
		for _, service := range analysisServices {
			if kitServices(t).get(service) != nil {
				t.Fatal("the base kit has an enabled analysis service")
			}
		}
	})
}

func TestM3AnalysisOwnershipIsolation(t *testing.T) {
	home := t.TempDir()
	enabled := true
	inst, err := saveInstallation(home, installation{useAnalysis: &enabled}, defaultPort, "dev", endpointRequest{})
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) *yamlNode {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(home, name))
		if err != nil {
			t.Fatal(err)
		}
		return mustParse(t, name, string(data))
	}
	base, optional := read(ownershipFile), read(analysisFile)
	for section, names := range map[string][]string{
		"services": slices.Concat(analysisServices[:], []string{"analysis-init"}),
		"networks": {"analysis_db", "scanner_db"},
		"volumes":  {lakeVolume, lakeIPCVolume},
	} {
		for _, name := range names {
			if base.get(section, name) != nil {
				t.Errorf("base ownership overlay introduces optional %s.%s without its definition", section, name)
			}
			if label := optional.get(section, name, "labels", installOwnerLabel); label == nil || label.scalar != inst.state.InstallID {
				t.Errorf("analysis overlay lacks the install ID on %s.%s", section, name)
			}
		}
	}
}

func TestM3AnalysisOptionalLifecycle(t *testing.T) {
	setAnalysis := func(f *installFixture, setting string) {
		f.app.getenv = func(name string) string {
			if name == "FARTEX_ANALYSIS" {
				return setting
			}
			return ""
		}
	}
	t.Run("arm64 refusal preserves the base kit", func(t *testing.T) {
		f := newInstallFixture(t)
		f.engine.arch = "aarch64"
		setAnalysis(f, "1")
		if f.run("install", "--yes", "--no-open") == 0 || !strings.Contains(f.out.String(), "arm64 analysis images were not built or verified") {
			t.Fatal("the amd64-only fleet was not refused cleanly")
		}
		if f.engine.stackUp || f.engine.count("pull") != 0 {
			t.Fatal("architecture refusal changed the engine")
		}
		setAnalysis(f, "0")
		if f.run("install", "--yes", "--no-open") != 0 || analysisConfigured(f.home) {
			t.Fatal("the ordinary arm64 kit did not start with analysis off")
		}
	})
	for _, failure := range []string{"pull", "start"} {
		t.Run(failure, func(t *testing.T) {
			f := newInstallFixture(t)
			setAnalysis(f, "1")
			for i, name := range analysisServices {
				pin := release.Image{Service: name, Manifest: fmt.Sprintf("sha256:%064x", i+20), Config: fmt.Sprintf("sha256:%064x", i+120)}
				f.app.info.Images = append(f.app.info.Images, pin)
				f.engine.registry[f.app.info.Ref(name)] = pin.Config
			}
			if failure == "pull" {
				f.engine.pullFailRef = "/fartex-lake-query@"
			} else {
				f.engine.hook = func(args []string) (string, string, int, bool) {
					if hasSeq(args, []string{"up", "-d", "--pull", "never"}) {
						return "", "optional query could not start", 1, true
					}
					return "", "", 0, false
				}
			}
			if f.run("install", "--yes", "--no-open") != 0 || !f.engine.stackUp || !strings.Contains(f.out.String(), "Analysis services") {
				t.Fatal("an optional fleet failure blocked the case and custody install")
			}
			if f.engine.count(append([]string{"up", "-d"}, serviceNames[:]...)...) != 1 {
				t.Fatal("the required services did not have a separate startup command")
			}
			inst, err := loadInstallation(f.home)
			if err != nil || inst.state == nil || !inst.state.Analysis {
				t.Fatal("the optional analysis selection was lost")
			}
			for _, name := range analysisSecretNames {
				if secret := inst.roleSecrets[name]; !validSecretValue(secret) || strings.Contains(f.out.String(), secret) {
					t.Fatal("an analysis secret was invalid or exposed")
				}
			}
		})
	}
}

func TestM3AnalysisInstallIdempotency(t *testing.T) {
	f := newInstallFixture(t)
	for i, name := range analysisServices {
		pin := release.Image{Service: name, Manifest: fmt.Sprintf("sha256:%064x", i+20), Config: fmt.Sprintf("sha256:%064x", i+120)}
		f.app.info.Images = append(f.app.info.Images, pin)
		f.engine.registry[f.app.info.Ref(name)] = pin.Config
	}
	install := func() {
		t.Helper()
		f.out.Reset()
		if f.run("install", "--yes", "--no-open") != 0 {
			t.Fatal("the install did not succeed")
		}
	}
	install()
	f.app.getenv = func(name string) string {
		if name == "FARTEX_ANALYSIS" {
			return "1"
		}
		return ""
	}
	const fleetReady = "{\"Service\":\"analysis\",\"State\":\"running\"}\n" +
		"{\"Service\":\"lake-query\",\"State\":\"running\"}\n"
	const readyYARA = "{\"Service\":\"yara\",\"State\":\"running\",\"Health\":\"healthy\"}\n"
	const unhealthyYARA = "{\"Service\":\"yara\",\"State\":\"running\",\"Health\":\"unhealthy\"}\n"
	yaraStatus := readyYARA
	f.engine.hook = func(args []string) (string, string, int, bool) {
		if len(args) > 0 && args[0] == "compose" && composeAction(args) == "ps" {
			return healthyServices + "\n" + fleetReady + yaraStatus, "", 0, true
		}
		return "", "", 0, false
	}
	started := func() int { return f.engine.count("up", "-d", "--pull", "never") }
	install()
	if got := started(); got != 1 || !analysisConfigured(f.home) {
		t.Fatal("changing from the ordinary kit to analysis did not start the fleet")
	}
	install()
	if got := started(); got != 1 || !strings.Contains(f.out.String(), "already installed and running") {
		t.Fatal("a healthy enabled install was not a no-op")
	}
	yaraStatus = ""
	install()
	if got := started(); got != 2 {
		t.Fatal("install did not retry the missing scanner")
	}
	yaraStatus = unhealthyYARA
	install()
	if got := started(); got != 3 {
		t.Fatal("install did not retry the unhealthy scanner")
	}
}

type originalRestoreProbe struct {
	*fakeEngine
	mount, input string
}

func (p *originalRestoreProbe) RunStream(_ context.Context, in io.Reader, _ io.Writer, _ string, args ...string) (string, int, error) {
	data, err := io.ReadAll(in)
	p.input = string(data)
	p.mount = strings.Join(args, " ")
	return "", 0, err
}

func TestM3LakeBackupValidation(t *testing.T) {
	t.Run("brokered_original_verification", func(t *testing.T) {
		f := dataFixture(t)
		probe := &originalRestoreProbe{fakeEngine: f.engine}
		f.app.runner = probe
		hash := strings.Repeat("ab", 32)
		path := "collected/sha256/ab/ab/" + hash
		f.engine.hook = func(args []string) (string, string, int, bool) {
			if slices.Contains(args, "psql") {
				if !strings.Contains(args[len(args)-1], "brokered_objects") {
					t.Error("restore does not reconcile brokered object identity")
				}
				return hash + "\t" + path, "", 0, true
			}
			return "", "", 0, false
		}
		check := func() error {
			return f.app.reconcileRestoredLake(t.Context(), f.home, mustLoad(t, f.home))
		}
		if err := check(); err != nil || probe.input != hash+"  /data/"+path+"\n" ||
			!strings.Contains(probe.mount, "fartex-collected:/data/collected:ro") ||
			strings.Contains(probe.mount, "fartex-restricted") || !strings.Contains(probe.mount, "sha256sum") {
			t.Fatalf("original restore check failed: %v, %q, %q", err, probe.input, probe.mount)
		}
		for _, bad := range []string{"restricted/sha256/ab/ab/" + hash, "collected/sha256/aa/bb/" + hash, "collected/../" + hash} {
			path = bad
			if check() == nil {
				t.Errorf("unsafe restored path accepted: %s", path)
			}
		}
	})
	contents := []byte("synthetic derived file")
	key := strings.Repeat("a", 64) + "-" + sha256hex(contents) + ".parquet"
	for _, test := range []struct {
		name    string
		headers []tar.Header
		data    []byte
		valid   bool
	}{
		{"content address", []tar.Header{{Name: key, Typeflag: tar.TypeReg}}, contents, true},
		{"digest mismatch", []tar.Header{{Name: key, Typeflag: tar.TypeReg}}, []byte("changed"), false},
		{"path escape", []tar.Header{{Name: "../" + key, Typeflag: tar.TypeReg}}, contents, false},
		{"symlink", []tar.Header{{Name: key, Typeflag: tar.TypeSymlink, Linkname: "other"}}, nil, false},
		{"extra metadata", []tar.Header{{Name: key, Typeflag: tar.TypeReg, PAXRecords: map[string]string{"SCHILY.xattr.user.extra": "disallowed"}}}, contents, false},
		{"duplicate", []tar.Header{{Name: key, Typeflag: tar.TypeReg}, {Name: key, Typeflag: tar.TypeReg}}, contents, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var buf bytes.Buffer
			writer := tar.NewWriter(&buf)
			for _, hdr := range test.headers {
				hdr.Size = int64(len(test.data))
				if err := writer.WriteHeader(&hdr); err != nil {
					t.Fatal(err)
				}
				if len(test.data) > 0 {
					if _, err := writer.Write(test.data); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(t.TempDir(), partLake)
			if err := os.WriteFile(file, buf.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			if valid, err := validateLakeBackup(file); valid != test.valid || (err == nil) != test.valid {
				t.Fatalf("derived archive validation returned valid=%t, error=%v", valid, err)
			}
		})
	}
}

func TestM3InstallIntegration(t *testing.T) {
	t.Run("amd64", testM3InstallAMD64)
	t.Run("arm64", func(t *testing.T) {
		t.Skip("arm64 analysis not built, not verified: DuckDB and YARA-X native images require a native arm64 qualification runner")
	})
}

func testM3InstallAMD64(t *testing.T) {
	if os.Getenv("FXM3_INSTALL_INTEGRATION") != "1" {
		t.Skip("requires the disposable fxm3f Debian Docker lane and offline bundles")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	run := func(executable string, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, executable, args...).Output()
		return strings.TrimSpace(string(out)), err
	}
	check := func(executable string, args ...string) string {
		t.Helper()
		out, err := run(executable, args...)
		if err != nil {
			t.Fatalf("%s %s failed: %v", filepath.Base(executable), args[0], err)
		}
		return out
	}
	docker := func(args ...string) string { return check("docker", args...) }
	if info := strings.Fields(docker("info", "--format", "{{.Name}} {{.Architecture}}")); len(info) != 2 ||
		!strings.HasPrefix(info[0], "fxm3f") || (info[1] != "x86_64" && info[1] != "amd64") {
		t.Fatal("refusing to use an engine outside the disposable fxm3f amd64 lane")
	}
	project := "label=com.docker.compose.project=fartex"
	resources := func() bool {
		return docker("ps", "-aq", "--filter", project) != "" ||
			docker("volume", "ls", "-q", "--filter", project) != "" ||
			docker("network", "ls", "-q", "--filter", project) != ""
	}
	if resources() {
		t.Fatal("the disposable engine already has a Fartex project")
	}
	required := func(name string) string {
		t.Helper()
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("set %s for the disposable offline lane", name)
		}
		return value
	}
	launcher := required("FXM3_INSTALL_LAUNCHER")
	bundle := required("FXM3_INSTALL_BUNDLE")
	badLauncher := required("FXM3_INSTALL_BAD_LAUNCHER")
	badBundle := required("FXM3_INSTALL_BAD_BUNDLE")
	goodSum := required("FXM3_INSTALL_SHA256")
	badSum := required("FXM3_INSTALL_BAD_SHA256")
	control, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(control.Addr().(*net.TCPAddr).Port)
	control.Close()
	home := filepath.Join(t.TempDir(), "home")
	t.Setenv("FARTEX_HOME", home)
	t.Setenv("FARTEX_ANALYSIS", "1")
	install := func(binary, archive, checksum string) (string, error) {
		return run(binary, "install", "--yes", "--no-open", "--port", port, "--bundle", archive, "--sha256", checksum)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 45*time.Second)
		defer stop()
		cmd := exec.CommandContext(cleanup, launcher, "uninstall", "--remove-data", "--confirm-name", "fartex", "--yes")
		cmd.Env = append(os.Environ(), "FARTEX_HOME="+home)
		if err := cmd.Run(); err != nil {
			t.Errorf("disposable install cleanup: %v", err)
		}
	})
	if out, err := install(badLauncher, badBundle, badSum); err == nil || !strings.Contains(out, "Everything was undone") || resources() {
		t.Fatal("failing offline release did not roll back the new installation")
	}
	if _, err := install(launcher, bundle, goodSum); err != nil {
		t.Fatalf("offline amd64 install failed: %v", err)
	}
	manifest := m3InstallManifest(t, bundle)
	if manifest.Arch != "amd64" {
		t.Fatal("unexpected release bundle architecture")
	}
	serviceID := func(service string) string {
		t.Helper()
		id := docker("ps", "-q", "--filter", project, "--filter", "label=com.docker.compose.service="+service)
		if id == "" || strings.Contains(id, "\n") {
			t.Fatalf("expected one running %s container", service)
		}
		return id
	}
	for _, service := range []string{"analysis", "lake-query", "yara"} {
		id := serviceID(service)
		var inspectors []struct {
			Image  string
			Config struct {
				Image, User string
				Env         []string
			}
			HostConfig struct {
				ReadonlyRootfs bool
				Memory         int64
				NetworkMode    string
				CapDrop        []string
				SecurityOpt    []string
				Tmpfs          map[string]string
			}
			Mounts []struct {
				Destination string
				RW          bool
			}
		}
		if json.Unmarshal([]byte(docker("inspect", id)), &inspectors) != nil || len(inspectors) != 1 {
			t.Fatalf("invalid engine inspection for %s", service)
		}
		got := inspectors[0]
		match := slices.ContainsFunc(manifest.Images, func(image release.Member) bool {
			return image.Ref == got.Config.Image && image.Config == got.Image && image.Manifest != ""
		})
		if !match || docker("image", "inspect", "--format", "{{.Architecture}}", got.Image) != "amd64" {
			t.Errorf("%s image does not match its amd64 release digest", service)
		}
		if got.Config.User != "65532:65532" || !got.HostConfig.ReadonlyRootfs || got.HostConfig.Memory <= 0 ||
			!slices.Contains(got.HostConfig.CapDrop, "ALL") || len(got.HostConfig.SecurityOpt) == 0 || len(got.HostConfig.Tmpfs) == 0 {
			t.Errorf("%s is missing a runtime isolation setting", service)
		}
		if mode := got.HostConfig.NetworkMode; mode != "none" && docker("network", "inspect", "--format", "{{.Internal}}", mode) != "true" {
			t.Errorf("%s is attached to an egress network", service)
		}
		pid := docker("inspect", "--format", "{{.State.Pid}}", id)
		if routes := check("nsenter", "-t", pid, "-n", "ip", "route", "show", "default"); routes != "" {
			t.Errorf("%s has an IPv4 default route", service)
		}
		if routes := check("nsenter", "-t", pid, "-n", "ip", "-6", "route", "show", "default"); routes != "" {
			t.Errorf("%s has an IPv6 default route", service)
		}
		hasOrdinary := false
		for _, mount := range got.Mounts {
			if mount.Destination == "/data/collected" {
				hasOrdinary = true
			}
			if strings.HasSuffix(mount.Destination, ".sock") || mount.RW &&
				(mount.Destination == "/data/evidence" || mount.Destination == "/data/collected" ||
					strings.HasPrefix(mount.Destination, "/run/secrets/")) ||
				mount.Destination == "/data/restricted" || mount.Destination == "/data/broker" || mount.Destination == "/data/import" {
				t.Errorf("%s has an unsafe volume or secret ACL", service)
			}
			if service == "lake-query" && strings.HasPrefix(mount.Destination, "/data/") {
				t.Error("lake query has direct evidence or lake access")
			}
		}
		if hasOrdinary != (service == "analysis" || service == "yara") {
			t.Errorf("%s unexpected access to ordinary brokered originals", service)
		}
		if service == "lake-query" && slices.ContainsFunc(got.Config.Env, func(env string) bool { return strings.HasPrefix(env, "FARTEX_DB_") }) {
			t.Error("lake query has database configuration")
		}
		licences := []string{"/licenses/LICENSE", "/licenses/NOTICE"}
		switch service {
		case "lake-query":
			licences = append(licences, "/licenses/duckdb/LICENSE", "/licenses/debian/versions.tsv")
		case "yara":
			licences = append(licences, "/licenses/yara/CARGO-LICENSES.txt", "/licenses/debian/versions.tsv")
		}
		for i, path := range licences {
			file := filepath.Join(t.TempDir(), fmt.Sprint(i))
			docker("cp", id+":"+path, file)
			if stat, err := os.Stat(file); err != nil || stat.Size() == 0 {
				t.Errorf("%s is missing a nonempty licence at %s", service, path)
			}
		}
	}
	ledger := serviceID("ledger")
	query := func(sql string) string {
		return docker("exec", ledger, "psql", "-w", "-U", "fartex", "-d", "fartex", "-Atc", sql)
	}
	if got := query("SELECT count(*) FROM pg_roles WHERE rolcanlogin AND rolname IN ('fartex_normalizer','fartex_scanner')"); got != "2" {
		t.Fatal("coordinated migration did not provision the two isolated logins")
	}
	portal := "http://127.0.0.1:" + port
	request := func(method, route, contentType string, cookie *http.Cookie, data []byte, status int) ([]byte, []*http.Cookie) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, portal+route, bytes.NewReader(data))
		if err != nil {
			t.Fatal("invalid test API request")
		}
		req.Header.Set("X-Fartex-Request", "1")
		req.Header.Set("Origin", portal)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := readyClient.Do(req)
		if err != nil {
			t.Fatalf("API request %s failed: %v", method, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("API request %s returned %d, want %d", method, resp.StatusCode, status)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			t.Fatal("API response could not be read")
		}
		return body, resp.Cookies()
	}
	token := docker("exec", serviceID("api"), "/app/fartex-api", "login-link")
	if !loginTokenShape.MatchString(token) {
		t.Fatal("API sign-in fixture failed")
	}
	_, cookies := request("POST", "/api/v1/session/login", "application/json", nil, []byte(`{"token":"`+token+`"}`), http.StatusNoContent)
	var cookie *http.Cookie
	for _, item := range cookies {
		if item.Name == "fartex_session" {
			cookie = item
		}
	}
	if cookie == nil {
		t.Fatal("API sign-in fixture did not create a session")
	}
	idOf := func(body []byte) string {
		var result struct{ ID string }
		if json.Unmarshal(body, &result) != nil || !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(result.ID) {
			t.Fatal("API fixture did not return an object identity")
		}
		return result.ID
	}
	caseBody, _ := request("POST", "/api/v1/cases", "application/json", cookie, []byte(`{"title":"Synthetic offline restore"}`), http.StatusCreated)
	caseRoute := "/api/v1/cases/" + idOf(caseBody)
	original := []byte("synthetic original for offline restore\n")
	var form bytes.Buffer
	formWriter := multipart.NewWriter(&form)
	upload, err := formWriter.CreateFormFile("file", "synthetic.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := upload.Write(original); err != nil || formWriter.Close() != nil {
		t.Fatal("could not create custody upload fixture")
	}
	evidence, _ := request("POST", caseRoute+"/evidence", formWriter.FormDataContentType(), cookie, form.Bytes(), http.StatusCreated)
	evidenceRoute := "/api/v1/evidence/" + idOf(evidence)
	backup := filepath.Join(t.TempDir(), "install.fxbak")
	check(launcher, "backup", "--out", backup)
	check(launcher, "restore", backup, "--yes")
	apiContainer := serviceID("api")
	check(launcher, "analysis", "stop")
	for _, service := range analysisServices {
		if got := docker("ps", "-q", "--filter", project, "--filter", "label=com.docker.compose.service="+service); got != "" {
			t.Errorf("the stopped fleet still has a running %s", service)
		}
	}
	if serviceID("api") != apiContainer {
		t.Fatal("stopping analysis replaced the API container")
	}
	request("GET", caseRoute, "", cookie, nil, http.StatusOK)
	request("GET", evidenceRoute+"/custody", "", cookie, nil, http.StatusOK)
	content, _ := request("GET", evidenceRoute+"/content", "", cookie, nil, http.StatusOK)
	if !bytes.Equal(content, original) {
		t.Fatal("restoring and stopping analysis changed the custody original")
	}
	resp, err := readyClient.Get("http://127.0.0.1:" + port + "/readyz")
	if err != nil {
		t.Fatal("case and custody API stopped with analysis")
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("case and custody API was not ready after analysis stopped: %d", resp.StatusCode)
	}
}

func m3InstallManifest(t *testing.T, bundle string) release.Manifest {
	t.Helper()
	file, err := os.Open(bundle)
	if err != nil {
		t.Fatal("release bundle cannot be opened")
	}
	defer file.Close()
	tr := tar.NewReader(file)
	for {
		hdr, err := tr.Next()
		if err != nil {
			t.Fatal("release bundle has no readable manifest")
		}
		if hdr.Name == release.BundleManifestName {
			var manifest release.Manifest
			if json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&manifest) != nil {
				t.Fatal("release manifest is invalid")
			}
			return manifest
		}
	}
}
