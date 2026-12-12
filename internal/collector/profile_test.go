package collector

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"testing/fstest"

	assets "github.com/oguzhanf/fartex/deploy/collector"
)

func TestShippedProfilesAreValid(t *testing.T) {
	profiles, err := LoadProfiles(assets.Files)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]Profile{}
	for _, p := range profiles {
		ids[p.ID] = p
		if p.Title == "" || p.Description == "" || len(p.Artifacts) == 0 {
			t.Errorf("profile %s lacks a title, a description or artifacts: %+v", p.ID, p)
		}
		if p.Limits.TimeoutSeconds != 900 || p.Limits.MaxBytes != 1<<30 || p.Limits.CPUPercent != 25 {
			t.Errorf("profile %s limits = %+v, want the defaults 900 s, 1 GiB, 25 percent", p.ID, p.Limits)
		}
	}
	if _, ok := ids["triage-windows"]; !ok {
		t.Error("no triage-windows profile")
	}
	if _, ok := ids["triage-linux"]; !ok {
		t.Error("no triage-linux profile")
	}
	if profiles[0].ID != "triage-windows" {
		t.Errorf("the first profile is the default; it is %s, want triage-windows", profiles[0].ID)
	}
	if got := ids["triage-linux"].OS; got != "linux" {
		t.Errorf("triage-linux os = %q", got)
	}
}

func TestPinnedArtifactMatchesItsHash(t *testing.T) {
	data, err := assets.Files.ReadFile("artifacts/Windows.Triage.Targets.yaml")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != TriageArtifactSHA256 {
		t.Fatalf("the vendored artifact hashes to %s, the pin is %s", got, TriageArtifactSHA256)
	}
}

func profileFS(json string) fstest.MapFS {
	return fstest.MapFS{"profiles/p.json": {Data: []byte(json)}}
}

func TestInvalidProfilesAreRefused(t *testing.T) {
	good := `{"id":"p-1","title":"T","description":"D","os":"linux","order":1,"artifacts":["A.B"],"parameters":{"A.B":{"X":"1"}},"limits":{"timeout_seconds":60,"max_bytes":1000,"cpu_percent":10}}`
	if _, err := LoadProfiles(profileFS(good)); err != nil {
		t.Fatalf("the base profile must load: %v", err)
	}
	cases := map[string]string{
		"id with a slash":           strings.Replace(good, `"p-1"`, `"../p"`, 1),
		"empty id":                  strings.Replace(good, `"p-1"`, `""`, 1),
		"unknown os":                strings.Replace(good, `"linux"`, `"plan9"`, 1),
		"no artifacts":              strings.Replace(good, `["A.B"]`, `[]`, 1),
		"artifact name with vql":    strings.Replace(good, `"A.B"]`, `"A.B') FROM x --"]`, 1),
		"parameters for a stranger": strings.Replace(good, `"parameters":{"A.B"`, `"parameters":{"C.D"`, 1),
		"zero timeout":              strings.Replace(good, `"timeout_seconds":60`, `"timeout_seconds":0`, 1),
		"no byte limit":             strings.Replace(good, `"max_bytes":1000`, `"max_bytes":0`, 1),
		"cpu over 100":              strings.Replace(good, `"cpu_percent":10`, `"cpu_percent":101`, 1),
		"unknown field":             strings.Replace(good, `"order":1`, `"order":1,"query":"SELECT 1"`, 1),
		"not json":                  `{`,
	}
	for name, text := range cases {
		if _, err := LoadProfiles(profileFS(text)); err == nil {
			t.Errorf("%s: the profile was accepted", name)
		}
	}
	// Two profiles with one id.
	both := fstest.MapFS{"profiles/a.json": {Data: []byte(good)}, "profiles/b.json": {Data: []byte(good)}}
	if _, err := LoadProfiles(both); err == nil {
		t.Error("a duplicate id was accepted")
	}
}

func TestCheckAgainstServerNamesTheMissingArtifacts(t *testing.T) {
	profiles, err := LoadProfiles(assets.Files)
	if err != nil {
		t.Fatal(err)
	}
	server := []string{"Generic.Collectors.File", "Linux.Sys.Pslist", "Linux.Network.Netstat", "Linux.Sys.Crontab",
		"Windows.Triage.Targets", "Windows.System.Pslist", "Windows.Network.Netstat", "Windows.System.TaskScheduler"}
	if problems := CheckAgainstServer(profiles, server); len(problems) != 0 {
		t.Fatalf("problems with a complete server: %v", problems)
	}
	problems := CheckAgainstServer(profiles, []string{"Linux.Sys.Pslist"})
	if len(problems) == 0 {
		t.Fatal("a server without the artifacts passed")
	}
	joined := strings.Join(problems, "\n")
	if !strings.Contains(joined, "triage-linux") || !strings.Contains(joined, "Generic.Collectors.File") {
		t.Errorf("problems do not name the profile and the artifact: %s", joined)
	}
}

func TestProfileLookup(t *testing.T) {
	profiles, _ := LoadProfiles(assets.Files)
	if p, ok := FindProfile(profiles, "triage-linux"); !ok || p.ID != "triage-linux" {
		t.Error("triage-linux not found")
	}
	for _, bad := range []string{"", "nope", "Triage-Linux", "triage-linux ", "../triage-linux"} {
		if _, ok := FindProfile(profiles, bad); ok {
			t.Errorf("%q matched a profile", bad)
		}
	}
}
