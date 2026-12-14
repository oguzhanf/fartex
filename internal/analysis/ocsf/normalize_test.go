package ocsf

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

func normalizeFixtureInput(format, profile string, raw []byte) Input {
	digest := sha256.Sum256(raw)
	return Input{
		Ref:      analysis.RawRef{CaseID: "case-fixture", EvidenceID: "evidence-fixture", SHA256: hex.EncodeToString(digest[:]), Format: format, Size: int64(len(raw))},
		SourceID: "source-fixture", SourceVersion: "native-v1", ManifestSHA256: strings.Repeat("a", 64),
		Format: format, Profile: profile, Mapping: CurrentMapping(), Classification: reach.Ordinary,
		Authorize: func(context.Context, analysis.RawRef) error { return nil },
	}
}

const fixtureGeneric = `{"timestamp":"2026-01-12T01:02:03.123456Z","vendor":"retained only in custody"}`

func TestM3NormalizeSourceMatrix(t *testing.T) {
	t.Run("linux_kubernetes", testLinuxKubernetesSources)
	t.Run("windows_imports", testWindowsImportedMatrix)
	t.Run("collector_observations", testCollectorObservations)
	t.Run("projection_and_pins", func(t *testing.T) {
		raw := []byte(fixtureGeneric)
		input := normalizeFixtureInput(FormatImported, "native-generic", raw)
		event, cov := oneFixture(t, input, raw)
		if event.Ref.Locator != "offset:0" || event.Ref.SHA256 != input.Ref.SHA256 || event.Ref.Size != int64(len(raw)) || event.ID != analysis.EventID(event.Ref) {
			t.Fatalf("raw locator or identity mismatch: %+v", event)
		}
		if event.ClassUID != 0 || event.SchemaVersion != "1.10.0" || event.MappingVersion != input.Mapping.Version || event.ParserVersion == "" || event.SourceID != input.SourceID {
			t.Fatalf("envelope pins or fallback class mismatch: %+v", event)
		}
		if event.Fields["mapping_state"] != "base" || event.Fields["manifest_sha256"] != input.ManifestSHA256 || event.Fields["source_version"] != input.SourceVersion || event.Fields["mapping_digest"] != input.Mapping.SHA256 {
			t.Fatalf("missing mapping or acquisition provenance: %+v", event.Fields)
		}
		var shape struct {
			Activity int   `json:"activity_id"`
			Category int   `json:"category_uid"`
			Class    int   `json:"class_uid"`
			Type     int   `json:"type_uid"`
			Severity int   `json:"severity_id"`
			Time     int64 `json:"time"`
			Metadata struct {
				Version      string         `json:"version"`
				OriginalTime string         `json:"original_time"`
				Product      map[string]any `json:"product"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(event.OCSF, &shape); err != nil || shape.Activity != 0 || shape.Class != 0 || shape.Category != 0 || shape.Type != 0 || shape.Severity != 0 || shape.Time != time.Date(2026, 1, 12, 1, 2, 3, 123000000, time.UTC).UnixMilli() || shape.Metadata.Version != "1.10.0" || shape.Metadata.OriginalTime != event.Time.Claimed || len(shape.Metadata.Product) == 0 {
			t.Fatalf("invalid Base Event shape: %s (%v)", event.OCSF, err)
		}
		if bytes.Contains(event.OCSF, []byte("retained only in custody")) || cov.Fallback != 1 || cov.Parsed != 0 || !hasReason(cov, analysis.CoveragePrecision) {
			t.Fatalf("fallback projection and loss: %s, %+v", event.OCSF, cov)
		}
		pin, err := os.ReadFile("../../../deploy/analysis/ocsf-pin.json")
		if err != nil || !bytes.Contains(pin, []byte("2d209039d9c476ab76e83fb58b6f99374d40a994")) {
			t.Fatalf("deployed schema pin missing: %v", err)
		}
		mapping, err := os.ReadFile("../../../deploy/analysis/mappings.json")
		sum := sha256.Sum256(mapping)
		if err != nil || hex.EncodeToString(sum[:]) != input.Mapping.SHA256 {
			t.Fatalf("deployed mapping digest does not match runtime: %v", err)
		}
	})
}

func testCollectorObservations(t *testing.T) {
	fixtures := []struct {
		profile string
		payload string
		class   int32
	}{
		{"velociraptor:Windows.System.Pslist", `{"CreateTime":"2026-01-12T01:00:00Z","Pid":42,"Ppid":7,"Name":"fixture.exe","Exe":"C:\\fixture.exe"}`, 5015},
		{"velociraptor:Windows.Network.Netstat", `{"Pid":42,"Type":"TCP","Status":"ESTAB","Laddr.IP":"192.0.2.1","Laddr.Port":12345,"Raddr.IP":"192.0.2.2","Raddr.Port":443,"Timestamp":"2026-01-12T01:00:00Z"}`, 5012},
		{"velociraptor:Windows.System.TaskScheduler/Analysis", `{"TaskName":"\\fixture-task","RegistrationTime":"2026-01-12T01:00:00Z"}`, 5010},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.profile, func(t *testing.T) {
			raw := []byte(fixture.payload)
			input := normalizeFixtureInput(FormatWindowsExport, fixture.profile, raw)
			event, _ := oneFixture(t, input, raw)
			if event.Time.BestUTC != nil || event.OCSF != nil || event.Fields["time_lane"] != "observation" {
				t.Fatalf("collector row with no authenticated observation time: %+v", event)
			}
			input.Clock.Claimed = "2026-01-12T01:01:00Z"
			input.Clock.Basis = "source_snapshot"
			timed, _ := oneFixture(t, input, raw)
			wantType := fmt.Sprintf(`"type_uid":%d`, fixture.class*100+1)
			if timed.Ref != event.Ref || timed.Time.Claimed != input.Clock.Claimed || timed.ClassUID != fixture.class || !bytes.Contains(timed.OCSF, []byte(wantType)) {
				t.Fatalf("timed collector observation: %+v", timed)
			}
		})
	}
}

func TestM3NormalizeBounds(t *testing.T) {
	t.Run("linux_kubernetes", testLinuxKubernetesBounds)
	t.Run("access_before_read", func(t *testing.T) {
		for _, classification := range []reach.Classification{reach.Uncertain, reach.SuspectedSecret, reach.Ordinary} {
			input := normalizeFixtureInput(FormatImportedGZIP, "cloudtrail-management", []byte("sealed"))
			input.Classification = classification
			if classification == reach.Ordinary {
				input.Authorize = func(context.Context, analysis.RawRef) error { return errors.New("private denial detail") }
			}
			cov, err := Normalize(context.Background(), input, unreadableFixture{t}, input.Ref.Size, unexpectedFixture(t))
			if !errors.Is(err, ErrSourceDenied) || strings.Contains(err.Error(), "private denial detail") || !hasReason(cov, analysis.CoveragePolicy) {
				t.Fatalf("classification %d authorization result = %+v, %v", classification, cov, err)
			}
		}
		input := normalizeFixtureInput(FormatImportedGZIP, "native-generic", []byte("sealed"))
		if cov, err := Normalize(context.Background(), input, unreadableFixture{t}, input.Ref.Size, unexpectedFixture(t)); !errors.Is(err, ErrSourceDenied) || !hasReason(cov, analysis.CoveragePolicy) {
			t.Fatalf("archive lacking an eligible profile reached framing: %+v, %v", cov, err)
		}
	})
	t.Run("records_and_recovery", func(t *testing.T) {
		const system = `"System":{"Provider_attributes":{"Name":"fixture-provider"},"EventID":1,"EventRecordID":2,"Channel":"System","TimeCreated_attributes":{"SystemTime":"2026-01-12T01:02:03Z"}}`
		const valid = "{" + system + "}"
		cases := []struct {
			name, line string
			reason     analysis.CoverageReason
		}{
			{"malformed", `{`, analysis.CoverageMalformed},
			{"duplicate_key", `{"System":{},` + system + "}", analysis.CoverageMalformed},
			{"invalid_utf8", "{\"x\":\"\xff\"," + system + "}", analysis.CoverageMalformed},
			{"record_bytes", strings.Repeat(" ", maxRecordBytes+1), analysis.CoverageLimit},
			{"nesting", `{"x":` + strings.Repeat("[", maxDepth) + "0" + strings.Repeat("]", maxDepth) + "}", analysis.CoverageLimit},
			{"field_count", `{"x":[` + strings.Repeat("0,", maxFields) + "0]}", analysis.CoverageLimit},
			{"string_bytes", `{"x":"` + strings.Repeat("a", maxStringBytes+1) + `"}`, analysis.CoverageLimit},
		}
		for _, test := range cases {
			t.Run(test.name, func(t *testing.T) {
				raw := []byte(test.line + "\n" + valid + "\n")
				event, cov := oneFixture(t, normalizeFixtureInput(FormatWindowsExport, "velociraptor:windows-event-log", raw), raw)
				if cov.Skipped != 1 || cov.Fallback != 1 || !hasReason(cov, test.reason) || event.Ref.Locator != "offset:"+strconv.Itoa(len(test.line)+1) {
					t.Fatalf("invalid row was emitted or following row lost: %s %+v", event.Ref.Locator, cov)
				}
			})
		}
	})
	t.Run("clock_mapping_replay", func(t *testing.T) {
		raw := []byte(`{"timestamp":"2026-11-01T01:30:00"}`)
		input := normalizeFixtureInput(FormatImported, "native-generic", raw)
		input.Clock.Zone = "America/New_York"
		input.Clock.ObservedAt = time.Date(2026, 11, 2, 1, 0, 0, 0, time.UTC)
		first, cov := oneFixture(t, input, raw)
		if first.Time.BestUTC != nil || first.Time.EarliestUTC != nil || first.OCSF != nil || first.Time.ObservedAt != input.Clock.ObservedAt || !hasReason(cov, analysis.CoverageMissingField) || first.Fields["mapping_state"] != "unmapped" {
			t.Fatalf("ambiguous clock projected as an exact event: %+v %+v", first, cov)
		}
		input.Mapping.Version = "m3.replay"
		second, _ := oneFixture(t, input, raw)
		if first.ID != second.ID || first.Ref != second.Ref || first.MappingVersion == second.MappingVersion {
			t.Fatalf("replay changed custody or reused a generation: %+v %+v", first, second)
		}
		input.Mapping.SHA256 = strings.Repeat("b", 64)
		if _, err := Normalize(context.Background(), input, unreadableFixture{t}, input.Ref.Size, unexpectedFixture(t)); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("wrong crosswalk digest was accepted: %v", err)
		}
	})
	t.Run("unverified_native_descriptor", func(t *testing.T) {
		file, err := os.CreateTemp(t.TempDir(), "unverified-*.evtx")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		raw := []byte("fixture")
		if _, err := file.Write(raw); err != nil {
			t.Fatal(err)
		}
		input := normalizeFixtureInput(FormatEVTX, "windows-event-log", raw)
		ctx := WithStagingAuthorization(t.Context(), input)
		if cov, err := Normalize(ctx, input, file, input.Ref.Size, unexpectedFixture(t)); !errors.Is(err, ErrSourceDenied) || !hasReason(cov, analysis.CoveragePolicy) {
			t.Fatalf("unverified descriptor result = %+v %v", cov, err)
		}
	})
	t.Run("recorded_size", func(t *testing.T) {
		input := normalizeFixtureInput(FormatImported, "native-generic", []byte(fixtureGeneric))
		cov, err := Normalize(t.Context(), input, unreadableFixture{t}, input.Ref.Size-1, unexpectedFixture(t))
		if !errors.Is(err, ErrInvalidInput) || cov.Skipped != 1 || !hasReason(cov, analysis.CoverageMalformed) {
			t.Fatalf("recorded size mismatch = %+v %v", cov, err)
		}
	})
	t.Run("short_read", func(t *testing.T) {
		raw := []byte(`{"System":{"EventID":1,"EventRecordID":2,"Channel":"System","TimeCreated_attributes":{"SystemTime":"2026-01-12T01:02:03Z"}}}`)
		input := normalizeFixtureInput(FormatWindowsExport, "velociraptor:windows-event-log", raw)
		input.Ref.Size++
		cov, err := Normalize(t.Context(), input, bytes.NewReader(raw), input.Ref.Size, unexpectedFixture(t))
		if err != nil || cov.Skipped != 1 || !hasReason(cov, analysis.CoverageSourceGap) {
			t.Fatalf("short source result = %+v %v", cov, err)
		}
	})
	t.Run("cancellation_and_scope", func(t *testing.T) {
		raw := []byte(fixtureGeneric)
		input := normalizeFixtureInput(FormatImported, "native-generic", raw)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := Normalize(ctx, input, unreadableFixture{t}, input.Ref.Size, unexpectedFixture(t)); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled normalize = %v", err)
		}
		var checked int
		input.Authorize = func(context.Context, analysis.RawRef) error {
			checked++
			if checked > 1 {
				return ErrSourceDenied
			}
			return nil
		}
		if _, err := Normalize(context.Background(), input, bytes.NewReader(raw), input.Ref.Size, unexpectedFixture(t)); !errors.Is(err, ErrSourceDenied) {
			t.Fatalf("revoked scope result = %v", err)
		}
	})
	t.Run("staging", testVerifiedStage)
	t.Run("archive_expansion", testArchiveExpansion)
}

func hasReason(cov analysis.Coverage, wanted analysis.CoverageReason) bool {
	for _, reason := range cov.ReasonCodes {
		if reason == wanted {
			return true
		}
	}
	return false
}

type unreadableFixture struct{ t *testing.T }

func (r unreadableFixture) ReadAt([]byte, int64) (int, error) {
	r.t.Fatal("read before scope, pin or cancellation check")
	return 0, io.EOF
}

func unexpectedFixture(t *testing.T) func(analysis.Event) error {
	return func(analysis.Event) error { t.Fatal("emitted an ineligible row"); return nil }
}

func oneFixture(t *testing.T, input Input, raw []byte) (analysis.Event, analysis.Coverage) {
	t.Helper()
	var event analysis.Event
	var emitted int
	cov, err := Normalize(context.Background(), input, bytes.NewReader(raw), int64(len(raw)), func(e analysis.Event) error {
		event = e
		emitted++
		return e.Validate()
	})
	if err != nil || emitted != 1 {
		t.Fatalf("emitted %d, coverage %+v, error %v", emitted, cov, err)
	}
	return event, cov
}

func testVerifiedStage(t *testing.T) {
	root, scratch := t.TempDir(), t.TempDir()
	store, err := evidence.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	raw := []byte(fixtureGeneric)
	input := normalizeFixtureInput(FormatImported, "native-generic", raw)
	ctx := context.Background()
	hash, size, err := store.Put(ctx, bytes.NewReader(raw), int64(len(raw)))
	if err != nil || hash != input.Ref.SHA256 || size != input.Ref.Size {
		t.Fatalf("put: %s %d %v", hash, size, err)
	}
	if _, err := StageVerified(ctx, store, input.Ref, scratch, size); !errors.Is(err, ErrSourceDenied) {
		t.Fatalf("staging without current authority = %v", err)
	}
	stageCtx := WithStagingAuthorization(ctx, input)
	if _, err := StageVerified(stageCtx, store, input.Ref, scratch, size-1); !errors.Is(err, evidence.ErrTooLarge) {
		t.Fatalf("staging with tighter cap = %v", err)
	}
	wrong := input
	wrong.Ref.Size++
	if _, err := StageVerified(WithStagingAuthorization(ctx, wrong), store, wrong.Ref, scratch, size+1); !errors.Is(err, evidence.ErrIntegrity) {
		t.Fatalf("staging with wrong size = %v", err)
	}
	file, err := StageVerified(stageCtx, store, input.Ref, scratch, size)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(file)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("staged bytes = %q, %v", got, err)
	}
	if _, err := file.WriteAt([]byte("x"), 0); err == nil {
		t.Fatal("staged descriptor is writable")
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(root, filepath.FromSlash(evidence.StoredPath(hash)))
	if err := os.Chmod(original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, bytes.Repeat([]byte("x"), len(raw)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := StageVerified(WithStagingAuthorization(ctx, input), store, input.Ref, scratch, size); !errors.Is(err, evidence.ErrIntegrity) {
		t.Fatalf("staging corrupt digest = %v", err)
	}
}

func testArchiveExpansion(t *testing.T) {
	var encoded bytes.Buffer
	writer := gzip.NewWriter(&encoded)
	block := bytes.Repeat([]byte{' '}, 1<<20)
	if _, err := writer.Write(block); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	raw := encoded.Bytes()
	input := normalizeFixtureInput(FormatImportedGZIP, "cloudtrail-management", raw)
	cov, err := Normalize(context.Background(), input, bytes.NewReader(raw), int64(len(raw)), unexpectedFixture(t))
	if !hasReason(cov, analysis.CoverageLimit) || cov.Skipped != 1 {
		t.Fatalf("expansion result = %+v %v", cov, err)
	}
}

func testWindowsImportedMatrix(t *testing.T) {
	const auth = `{"Event":{"System":{"Provider_attributes":{"Name":"Microsoft-Windows-Security-Auditing"},"EventID":4625,"EventRecordID":18446744073709551615,"Channel":"Security","TimeCreated_attributes":{"SystemTime":"2026-01-12T01:02:03.1234567Z"}},"EventData":{"TargetUserName":"fixture-user","Status":"0xC000006D","IpAddress":"192.0.2.1"}}}`
	const other = `{"System":{"Provider_attributes":{"Name":"fixture-provider"},"EventID":4625,"EventRecordID":2,"Channel":"Security","TimeCreated_attributes":{"SystemTime":"2026-01-12T01:02:03Z"}}}`
	const audit = `{"kind":"Event","apiVersion":"audit.k8s.io/v1","auditID":"fixture-audit","level":"Metadata","requestURI":"/api/v1/pods","stage":"ResponseComplete","verb":"get","user":{"username":"fixture-user"},"sourceIPs":["192.0.2.1"],"objectRef":{"resource":"pods"},"requestReceivedTimestamp":"2026-01-12T01:02:03.123456Z","stageTimestamp":"2026-01-12T01:02:03.127000Z","responseStatus":{"code":200}}`
	const auditListPrefix = `{"kind":"EventList","apiVersion":"audit.k8s.io/v1","items":[  `
	auditList := auditListPrefix + strings.Replace(audit, `"kind":"Event","apiVersion":"audit.k8s.io/v1",`, "", 1) + "]}"
	const trail = `{"Records":[{"eventVersion":"1.09","eventCategory":"Management","eventType":"AwsApiCall","managementEvent":true,"readOnly":true,"eventID":"fixture-trail","eventTime":"2026-01-12T01:02:03Z","eventName":"DescribeInstances","eventSource":"ec2.amazonaws.com","sourceIPAddress":"192.0.2.1","userIdentity":{"type":"IAMUser","principalId":"fixture-principal","userName":"fixture-user"}}]}`
	const security = "Microsoft-Windows-Security-Auditing"
	const sysmon = "Microsoft-Windows-Sysmon"
	const sysmonChannel = "Microsoft-Windows-Sysmon/Operational"
	t.Run("approved_archive_members", func(t *testing.T) {
		for _, format := range []string{FormatImportedGZIP, FormatImportedZIP, FormatImportedTAR} {
			t.Run(format, func(t *testing.T) {
				const name = "fixture.json"
				raw, member := archiveFixture(t, format, name, []byte(trail))
				event, coverage := oneFixture(t, normalizeFixtureInput(format, "cloudtrail-management", raw), raw)
				want := "offset:" + member + "#" + strconv.Itoa(strings.Index(trail, "[{")+1)
				if event.Ref.Locator != want || event.ClassUID != 6003 || coverage.Parsed != 1 {
					t.Fatalf("archive locator = %s, class = %d, coverage = %+v; want %s and class 6003", event.Ref.Locator, event.ClassUID, coverage, want)
				}
			})
		}
	})
	windows := []struct {
		name, provider, channel, data string
		code                          int
		class                         int32
	}{
		{"service", "Service Control Manager", "System", `{"ServiceName":"fixture-service","StartType":"demand start"}`, 7045, 201004},
		{"sysmon_process", sysmon, sysmonChannel, `{"ProcessId":42,"ParentProcessId":7,"Image":"C:\\fixture.exe"}`, 1, 1007},
		{"security_process", security, "Security", `{"NewProcessId":"0x2a","ProcessId":"0x7","NewProcessName":"C:\\fixture.exe"}`, 4688, 1007},
		{"sysmon_connection", sysmon, sysmonChannel, `{"SourceIp":"192.0.2.1","DestinationIp":"192.0.2.2","DestinationPort":443,"Initiated":true}`, 3, 4001},
		{"sysmon_file", sysmon, sysmonChannel, `{"ProcessId":42,"TargetFilename":"C:\\fixture.log"}`, 11, 1001},
		{"job", security, "Security", `{"TaskName":"\\fixture-task"}`, 4698, 1006},
		{"user", security, "Security", `{"TargetSid":"S-1-5-21-42"}`, 4720, 3007},
		{"group", security, "Security", `{"TargetSid":"S-1-5-21-42","MemberSid":"S-1-5-21-43"}`, 4728, 3006},
		{"powershell_fragment", "Microsoft-Windows-PowerShell", "Microsoft-Windows-PowerShell/Operational", `{"ScriptBlockText":"fixture"}`, 4104, 0},
	}
	for _, fixture := range windows {
		t.Run(fixture.name, func(t *testing.T) {
			raw := []byte(fmt.Sprintf(`{"System":{"Provider_attributes":{"Name":%q},"EventID":%d,"EventRecordID":1,"Channel":%q,"TimeCreated_attributes":{"SystemTime":"2026-01-12T01:02:03Z"}},"EventData":%s}`, fixture.provider, fixture.code, fixture.channel, fixture.data))
			event, _ := oneFixture(t, normalizeFixtureInput(FormatWindowsExport, "velociraptor:windows-event-log", raw), raw)
			if event.ClassUID != fixture.class || len(event.OCSF) == 0 || strings.Contains(string(event.OCSF), "ScriptBlockText") {
				t.Fatalf("class, projection, or omission mismatch: %+v", event)
			}
		})
	}
	for _, fixture := range []struct {
		name, format, profile, payload string
		classes                        []int32
		locators                       []string
		skipped                        uint64
	}{
		{"windows_auth_and_nonmatch", FormatWindowsExport, "velociraptor:windows-event-log", auth + "\n{\n" + other + "\n", []int32{3002, 0}, []string{"offset:0", "offset:" + strconv.Itoa(len(auth)+3)}, 1},
		{"kubernetes_audit", FormatImported, "kubernetes-audit", "  " + audit, []int32{6003}, []string{"offset:2"}, 0},
		{"kubernetes_audit_list", FormatImported, "kubernetes-audit", auditList, []int32{6003}, []string{"offset:" + strconv.Itoa(len(auditListPrefix))}, 0},
		{"cloudtrail", FormatImported, "cloudtrail-management", trail, []int32{6003}, []string{"offset:" + strconv.Itoa(strings.Index(trail, "[{")+1)}, 0},
		{"approved_auth_with_no_time", FormatImported, "native-auth", `{"event":"login","outcome":"allowed"}`, []int32{0}, []string{"offset:0"}, 0},
		{"unknown_import", FormatImported, "native-generic", `{"timestamp":"2026-01-12T01:02:03Z","opaque":"omit"}`, []int32{0}, []string{"offset:0"}, 0},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			raw := []byte(fixture.payload)
			var got []analysis.Event
			cov, err := Normalize(context.Background(), normalizeFixtureInput(fixture.format, fixture.profile, raw), bytes.NewReader(raw), int64(len(raw)), func(e analysis.Event) error { got = append(got, e); return e.Validate() })
			if err != nil || len(got) != len(fixture.classes) || cov.Skipped != fixture.skipped {
				t.Fatalf("events=%d coverage=%+v err=%v", len(got), cov, err)
			}
			for i, e := range got {
				if e.ClassUID != fixture.classes[i] || e.Ref.Locator != fixture.locators[i] {
					t.Fatalf("event %d class=%d locator=%s", i, e.ClassUID, e.Ref.Locator)
				}
			}
			if fixture.name == "windows_auth_and_nonmatch" && (got[0].Fields["record_id"] != "18446744073709551615" || !bytes.Contains(got[0].OCSF, []byte(`"status_id":2`))) {
				t.Fatalf("Windows authentication provenance or failure lost: %+v", got[0])
			}
			if fixture.name == "approved_auth_with_no_time" && (got[0].OCSF != nil || got[0].Time.BestUTC != nil) {
				t.Fatalf("invented time for staged login: %+v", got[0])
			}
			if fixture.name == "unknown_import" && strings.Contains(string(got[0].OCSF), "opaque") {
				t.Fatalf("unknown vendor field leaked: %+v", got[0])
			}
		})
	}
}

func archiveFixture(t testing.TB, format, name string, data []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	var writer io.Writer
	var closer io.Closer
	switch format {
	case FormatImportedGZIP:
		gz := gzip.NewWriter(&buf)
		writer, closer, name = gz, gz, "gzip-json"
	case FormatImportedZIP:
		archive := zip.NewWriter(&buf)
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(0600)
		entry, err := archive.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		writer, closer = entry, archive
	case FormatImportedTAR:
		archive := tar.NewWriter(&buf)
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data)), Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		writer, closer = archive, archive
	default:
		t.Fatalf("unknown fixture format %q", format)
	}
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), name
}

func FuzzM3WindowsExport(f *testing.F) {
	profiles := []string{"velociraptor:windows-event-log", "velociraptor:Windows.System.Pslist", "velociraptor:Windows.Network.Netstat", "velociraptor:Windows.System.TaskScheduler/Analysis"}
	f.Add([]byte(`{"System":{"Provider_attributes":{"Name":"Microsoft-Windows-Sysmon"},"EventID":314,"EventRecordID":2,"Channel":"Microsoft-Windows-Sysmon/Operational","TimeCreated_attributes":{"SystemTime":"2026-01-12T01:02:03Z"}}}`), uint8(0))
	f.Add([]byte(`{"Pid":42,"Name":"fixture.exe"}`), uint8(1))
	f.Add([]byte(`{"Type":"TCP","Status":"LISTEN","Laddr.IP":"192.0.2.1","Laddr.Port":443}`), uint8(2))
	f.Add([]byte(`{"TaskName":"\\fixture-task"}`), uint8(3))
	f.Add([]byte{0xff}, uint8(0))
	f.Fuzz(func(t *testing.T, raw []byte, index uint8) {
		fuzzSource(t, raw, FormatWindowsExport, profiles[int(index)%len(profiles)])
	})
}

func FuzzM3ImportedExport(f *testing.F) {
	f.Add([]byte(fixtureGeneric), uint8(0))
	f.Add([]byte{0x1f, 0x8b, 0x08}, uint8(1))
	f.Add([]byte("PK\x03\x04"), uint8(2))
	f.Add(make([]byte, 512), uint8(3))
	f.Add([]byte(`{"kind":"Event","apiVersion":"audit.k8s.io/v1","auditID":"fixture-audit","level":"Metadata","requestURI":"/api/v1/pods","stage":"ResponseComplete","verb":"get","user":{"username":"fixture-user"},"sourceIPs":["192.0.2.1"],"requestReceivedTimestamp":"2026-01-12T01:02:03Z","stageTimestamp":"2026-01-12T01:02:04Z"}`), uint8(4))
	f.Add([]byte(`{"eventVersion":"1.09","eventCategory":"Management","eventType":"AwsApiCall","managementEvent":true,"eventID":"fixture-trail","eventTime":"2026-01-12T01:02:03Z","eventName":"DescribeInstances","eventSource":"ec2.amazonaws.com","sourceIPAddress":"192.0.2.1","userIdentity":{"principalId":"fixture-principal"}}`), uint8(5))
	f.Add([]byte(`{"event":"login","outcome":"allowed"}`), uint8(6))
	for i, format := range []string{FormatImportedGZIP, FormatImportedZIP, FormatImportedTAR} {
		archive, _ := archiveFixture(f, format, "fixture.json", []byte(`{"Records":[]}`))
		f.Add(archive, uint8(i+1))
	}
	f.Fuzz(func(t *testing.T, raw []byte, index uint8) {
		sources := []struct{ format, profile string }{
			{FormatImported, "native-generic"}, {FormatImportedGZIP, "cloudtrail-management"},
			{FormatImportedZIP, "cloudtrail-management"}, {FormatImportedTAR, "cloudtrail-management"},
			{FormatImported, "kubernetes-audit"}, {FormatImported, "cloudtrail-management"}, {FormatImported, "native-auth"},
		}
		source := sources[int(index)%len(sources)]
		fuzzSource(t, raw, source.format, source.profile)
	})
}

func fuzzSource(t *testing.T, raw []byte, format, profile string) {
	if len(raw) == 0 || len(raw) > maxRecordBytes*2 {
		return
	}
	_, _ = Normalize(context.Background(), normalizeFixtureInput(format, profile, raw), bytes.NewReader(raw), int64(len(raw)), func(e analysis.Event) error {
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
		return nil
	})
}
