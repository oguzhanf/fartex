package launcher

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testOperatorID = "00000000-0000-4000-8000-000000000002"

func TestOperatorCommands(t *testing.T) {
	app, runner, output, home := testLauncher(t)
	ctx := context.Background()
	if code := app.Execute(ctx, []string{"up", "--no-open"}); code != 0 {
		t.Fatal("could not set up the kit fixture")
	}
	runner.services = strings.Replace(healthyServices, `"PublishedPort":7780`, `"PublishedPort":7791`, 1)
	runner.onOpen = func([]string) { t.Error("operator commands opened a browser") }
	tests := []struct {
		name  string
		args  []string
		reply string
		want  string
	}{
		{"add", []string{"add", "--approver"}, testToken + "\n", "http://127.0.0.1:7791/login#token=" + testToken},
		{"add both roles", []string{"add", "reviewer", "--investigator", "--approver", "--admin"}, testToken, "http://127.0.0.1:7791/login#token=" + testToken},
		{"link", []string{"link", testOperatorID}, testToken + "\r\n", "http://127.0.0.1:7791/login#token=" + testToken},
		{"list", []string{"list"}, `[{"id":"` + testOperatorID + `","name":"reviewer","investigator":false,"approver":true,"admin":false,"disabled_at":null}]`, testOperatorID},
		{"disable", []string{"disable", testOperatorID}, "", "disabled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output.Reset()
			before := runner.count("exec")
			wantArgs := append([]string{"-T", "api", "/app/fartex-api", "operator"}, tt.args...)
			runner.execFn = func(args []string) (string, int) {
				if !slices.Equal(args, wantArgs) {
					t.Errorf("container args = %v, want %v", args, wantArgs)
				}
				return tt.reply, 0
			}
			code := app.Execute(ctx, append([]string{"operator"}, tt.args...))
			if code != 0 || runner.count("exec") != before+1 || !strings.Contains(output.String(), tt.want) {
				t.Fatalf("operator %s returned %d, missing its expected container call or output", tt.name, code)
			}
			if strings.Contains(tt.want, "#token=") && strings.Count(output.String(), testToken) != 1 {
				t.Fatal("one-time link must appear exactly once")
			}
		})
	}
	for _, pattern := range []string{"signin-*.html", "*journal*"} {
		if matches, err := filepath.Glob(filepath.Join(home, pattern)); err != nil || len(matches) != 0 {
			t.Errorf("operator commands left files matching %q", pattern)
		}
	}
}

func TestOperatorRejectsInvalidInputAndUnhealthyAPI(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	ctx := context.Background()
	if code := app.Execute(ctx, []string{"up", "--no-open"}); code != 0 {
		t.Fatal("could not set up the kit fixture")
	}
	before := runner.count("exec")
	for _, args := range [][]string{
		{"operator"},
		{"operator", "add", "--admin"},
		{"operator", "add", "--approver", "--approver"},
		{"operator", "add", "--approver", "--other"},
		{"operator", "add", "--investigator", "one", "two"},
		{"operator", "list", "extra"},
		{"operator", "disable"},
		{"operator", "link", "--other"},
	} {
		if code := app.Execute(ctx, args); code != 2 || runner.count("exec") != before {
			t.Errorf("%v returned %d or executed a container command", args, code)
		}
	}
	output.Reset()
	runner.services = ""
	if code := app.Execute(ctx, []string{"operator", "add", "--approver"}); code != 1 || runner.count("exec") != before ||
		!strings.Contains(output.String(), "fartex up") {
		t.Fatal("operator add should need a running API")
	}
}

func TestOperatorNeverPrintsUnexpectedContainerOutput(t *testing.T) {
	app, runner, output, _ := testLauncher(t)
	ctx := context.Background()
	if code := app.Execute(ctx, []string{"up", "--no-open"}); code != 0 {
		t.Fatal("could not set up the kit fixture")
	}
	for _, tt := range []struct {
		args  []string
		reply string
		exit  int
	}{
		{[]string{"add", "--approver"}, testToken, 1},
		{[]string{"add", "--approver"}, "diagnostic\n" + testToken, 0},
		{[]string{"link", testOperatorID}, testToken + "\nsecond line", 0},
		{[]string{"list"}, testToken, 0},
		{[]string{"disable", testOperatorID}, testToken, 0},
	} {
		output.Reset()
		runner.execOut, runner.execExit = tt.reply, tt.exit
		if code := app.Execute(ctx, append([]string{"operator"}, tt.args...)); code != 1 ||
			strings.Contains(output.String(), testToken) || strings.Contains(output.String(), "#token=") {
			t.Errorf("operator %s returned %d or leaked unexpected output", tt.args[0], code)
		}
	}
}
