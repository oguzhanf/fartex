package launcher

import (
	"context"
	"net"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestPreflightRuntimeNotRunning(t *testing.T) {
	app, runner, _, home := testLauncher(t)
	runner.dockerInfoExit = 1
	check := requireCheck(t, app.preflight(context.Background(), home, defaultPort, false), "runtime-running")
	want := "Start the Docker service"
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		want = "Start Docker Desktop"
	}
	if check.OK || !strings.Contains(check.Problem, "Docker") || !strings.Contains(check.Fix, want) {
		t.Fatalf("unexpected Docker check on %s: %+v", runtime.GOOS, check)
	}
}

func TestRuntimeFixPermissionDeniedOnLinux(t *testing.T) {
	denied := "permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock"
	fix := runtimeFix("linux", denied)
	if !strings.Contains(fix, "docker group") || strings.Contains(fix, "Start the Docker service") {
		t.Fatalf("linux permission fix is wrong: %q", fix)
	}
	if !strings.Contains(fix, "rootless") && !strings.Contains(fix, "sudo") {
		t.Fatalf("fix should offer rootless or sudo: %q", fix)
	}
	if got := runtimeFix("linux", "Cannot connect to the Docker daemon"); !strings.Contains(got, "Start the Docker service") {
		t.Fatalf("plain linux failure must say start the service: %q", got)
	}
	if got := runtimeFix("windows", denied); !strings.Contains(got, "Start Docker Desktop") {
		t.Fatalf("windows fix wrong: %q", got)
	}
}

func TestPreflightPermissionDeniedUsesGroupFixOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("permission-denied wording applies to Linux only")
	}
	app, runner, _, home := testLauncher(t)
	runner.dockerInfoExit = 1
	runner.infoStderr = "permission denied while trying to connect to the Docker daemon socket"
	check := requireCheck(t, app.preflight(context.Background(), home, defaultPort, false), "runtime-running")
	if check.OK || !strings.Contains(check.Fix, "docker group") {
		t.Fatalf("unexpected check: %+v", check)
	}
}

func TestMemoryCheckAcceptsSlightlyUnderEightGiB(t *testing.T) {
	under := strconv.FormatUint(8*gibibyte-200<<20, 10)
	if check := memoryCheck(under); !check.OK {
		t.Fatalf("7.8 GiB must pass: %+v", check)
	}
	if check := memoryCheck(strconv.FormatUint(15*gibibyte/2, 10)); !check.OK {
		t.Fatalf("7.5 GiB must pass: %+v", check)
	}
	check := memoryCheck(strconv.FormatUint(4*gibibyte, 10))
	if check.OK || !strings.Contains(check.Problem, "4.0 GB") || !strings.Contains(check.Problem, "8 GB") ||
		!strings.Contains(check.Problem, "7.5 GB") {
		t.Fatalf("4 GiB must fail and state both numbers: %+v", check)
	}
	if check := memoryCheck(strconv.FormatUint(7*gibibyte, 10)); check.OK {
		t.Fatalf("7 GiB must fail: %+v", check)
	}
}

func TestPreflightPortTaken(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	app, _, _, home := testLauncher(t)
	app.portFree = canBind
	check := requireCheck(t, app.preflight(context.Background(), home, port, false), "port-free")
	if check.OK || !strings.Contains(check.Fix, "--port") {
		t.Fatalf("unexpected port check: %+v", check)
	}
}

func TestPreflightLowDisk(t *testing.T) {
	app, _, _, home := testLauncher(t)
	app.diskFree = func(string) (uint64, error) { return 5 * gibibyte, nil }
	check := requireCheck(t, app.preflight(context.Background(), home, defaultPort, false), "disk-space")
	if check.OK || !strings.Contains(check.Problem, "5 GB") || !strings.Contains(check.Problem, "20 GB") {
		t.Fatalf("unexpected disk check: %+v", check)
	}
}

func TestInternetIsWarningOnly(t *testing.T) {
	app, _, _, home := testLauncher(t)
	app.internet = func(context.Context) bool { return false }
	result := app.preflight(context.Background(), home, defaultPort, false)
	if requireCheck(t, result, "internet").OK || !result.passes() {
		t.Fatalf("unexpected preflight checks: %+v", result.checks)
	}
}

func requireCheck(t *testing.T, result preflightResult, id string) Check {
	t.Helper()
	for _, check := range result.checks {
		if check.ID == id {
			return check
		}
	}
	t.Fatalf("missing check %q", id)
	return Check{}
}

func TestPreflightCommandAcceptsPortFlag(t *testing.T) {
	app, _, output, _ := testLauncher(t)
	var checked int
	app.portFree = func(port int) bool { checked = port; return false }
	code := app.Execute(context.Background(), []string{"preflight", "--port", "9123"})
	if code != 1 || checked != 9123 || !strings.Contains(output.String(), "Port 9123 is already in use.") ||
		!strings.Contains(output.String(), "--port") {
		t.Fatalf("preflight --port returned %d, checked port %d: %s", code, checked, output)
	}
}
