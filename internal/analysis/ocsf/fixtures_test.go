package ocsf

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const (
	linuxFixtureProfile = "brokered:linux-ssh"
	kubeFixtureProfile  = "brokered:kubernetes-workloads"
	fixtureStamp        = "2026-01-01T00:00:00.123456Z"
	journalAuth         = "__REALTIME_TIMESTAMP=1767225600123456\n__MONOTONIC_TIMESTAMP=12345\n_BOOT_ID=fixture-boot\n_SYSTEMD_UNIT=sshd.service\n_COMM=sshd\nSYSLOG_IDENTIFIER=sshd\nMESSAGE=Accepted publickey for fixture-user from 192.0.2.2 port 1234 ssh2\n\n"
	auditExec           = "type=SYSCALL msg=audit(1767225600.123:17): arch=c000003e syscall=59 success=yes exit=0 pid=42 uid=1000 comm=\"fixture\" exe=\"/bin/fixture\"\n" +
		"type=EXECVE msg=audit(1767225600.123:17): argc=1 a0=\"fixture\"\n" +
		"type=EOE msg=audit(1767225600.123:17):\n"
	auditAuthFailure = `type=USER_AUTH msg=audit(1767225600.124:18): uid=1000 msg='op=PAM:authentication acct="fixture-user" exe="/usr/sbin/sshd" addr=192.0.2.4 terminal=ssh res=failed'` + "\n"
	stateRows        = "process\t42\tfixture\nservice\tfixture.service\tactive\n"
	kubeStart        = `{"apiVersion":"events.k8s.io/v1","kind":"Event","metadata":{"namespace":"fixture-ns","uid":"fixture-event-uid","resourceVersion":"42"},"regarding":{"kind":"Pod","namespace":"fixture-ns","name":"fixture-pod","uid":"fixture-pod-uid","fieldPath":"spec.containers{fixture-container}"},"eventTime":"2026-01-01T00:00:00.123456Z","series":{"count":3,"lastObservedTime":"2026-01-01T00:00:01Z"},"type":"Normal","reason":"Started","reportingController":"kubernetes.io/kubelet","note":"Started container fixture-container"}`
	plainPodLog      = fixtureStamp + " fixture log\n"
	errorPodLog      = "2026-01-01T00:00:01Z {\"format\":\"fartex/application-log/v1\",\"level\":\"error\",\"message\":\"fixture application error\"}\n"
)

func kubeFixture(kind string, native []byte) []byte {
	objectUID := "fixture-pod-uid"
	if kind == "event" {
		objectUID = "fixture-event-uid"
	}
	data, _ := json.Marshal(map[string]any{
		"format": "fartex/kubernetes-evidence/v1", "kind": kind, "cluster": "fixture-cluster", "namespace": "fixture-ns",
		"namespace_uid": "fixture-ns-uid", "pod": "fixture-pod", "pod_uid": "fixture-pod-uid",
		"object_uid": objectUID, "container": "fixture-container", "control_plane_audit": "unavailable",
		"requested_window": map[string]string{"start": "2026-01-01T00:00:00Z", "end": "2026-01-01T01:00:00Z"},
		"covered_window":   map[string]string{"start": fixtureStamp, "end": "2026-01-01T00:00:01.000000001Z"},
		"native_bytes":     native,
	})
	return data
}

func journalBinaryFixture() []byte {
	data := []byte("__REALTIME_TIMESTAMP=1767225600123456\nMESSAGE\n")
	data = binary.LittleEndian.AppendUint64(data, 5)
	return append(data, 'a', '\n', '\n', 0, 'b', '\n', '\n')
}

func testLinuxKubernetesSources(t *testing.T) {
	journal := append(journalBinaryFixture(), journalAuth...)
	logData := kubeFixture("pod-log", []byte(plainPodLog+errorPodLog))
	authStart := strings.Index(auditExec, "type=EXECVE")
	auditInterleaved := auditExec[:authStart] + auditAuthFailure + auditExec[authStart:]
	for _, tc := range []struct {
		name, format, profile string
		data                  []byte
		classes               []int32
		locators              []string
		lastField, lastValue  string
	}{
		{"journal binary and authentication", FormatJournal, linuxFixtureProfile, journal, []int32{0, 3002}, []string{"offset:0", "offset:" + strconv.Itoa(len(journalBinaryFixture()))}, "user_name", "fixture-user"},
		{"audit grouped execution", FormatAudit, linuxFixtureProfile, []byte(auditExec), []int32{1007}, []string{"offset:0"}, "audit_member_offsets", "0," + strconv.Itoa(strings.Index(auditExec, "type=EXECVE")) + "," + strconv.Itoa(strings.Index(auditExec, "type=EOE"))},
		{"audit interleaved authentication", FormatAudit, linuxFixtureProfile, []byte(auditInterleaved), []int32{1007, 3002}, []string{"offset:0", "offset:" + strconv.Itoa(authStart)}, "status", "failure"},
		{"state observations", FormatLinuxState, linuxFixtureProfile, []byte(stateRows), []int32{5015, 5016}, []string{"offset:0", "offset:" + strconv.Itoa(strings.Index(stateRows, "service"))}, "time_lane", "observation"},
		{"kubernetes event series", FormatKubernetes, kubeFixtureProfile, kubeFixture("event", []byte(kubeStart)), []int32{6002}, []string{"offset:native_bytes#0"}, "series_count", "3"},
		{"kubernetes normal and structured log", FormatKubernetes, kubeFixtureProfile, logData, []int32{0, 6008}, []string{"offset:native_bytes#0", "offset:native_bytes#" + strconv.Itoa(len(plainPodLog))}, "container", "fixture-container"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := linuxKubernetesFixtureInput(tc.format, tc.profile, tc.data)
			input.Clock.Claimed = fixtureStamp
			input.Clock.Basis = "source"
			var events []analysis.Event
			coverage, err := Normalize(t.Context(), input, bytes.NewReader(tc.data), int64(len(tc.data)), func(event analysis.Event) error {
				events = append(events, event)
				return nil
			})
			if err != nil || len(events) != len(tc.classes) || coverage.Parsed+coverage.Fallback != uint64(len(events)) || coverage.Skipped != 0 {
				t.Fatalf("events %d, coverage %+v, error %v", len(events), coverage, err)
			}
			for i, event := range events {
				if event.ClassUID != tc.classes[i] || event.Ref.Locator != tc.locators[i] || event.Time.BestUTC == nil || event.Validate() != nil || len(event.OCSF) == 0 {
					t.Errorf("unexpected event %d: class %d locator %q time %+v", i, event.ClassUID, event.Ref.Locator, event.Time)
				}
			}
			if got := events[len(events)-1].Fields[tc.lastField]; got != tc.lastValue {
				t.Errorf("field %s = %q, want %q", tc.lastField, got, tc.lastValue)
			}
		})
	}
}

func testLinuxKubernetesBounds(t *testing.T) {
	for _, tc := range []struct {
		name, format, profile string
		data                  []byte
		class                 int32
		count                 int
		reason                analysis.CoverageReason
	}{
		{"journal event recovery after string limit", FormatJournal, linuxFixtureProfile, []byte("MESSAGE=" + strings.Repeat("x", 17<<10) + "\n\n" + journalAuth), 3002, 1, analysis.CoverageLimit},
		{"journal duplicate source identity", FormatJournal, linuxFixtureProfile, []byte(strings.Replace(journalAuth, "_COMM=sshd\n", "_COMM=sshd\n_COMM=fixture-other\n", 1)), 0, 1, analysis.CoveragePrecision},
		{"journal binary length overflow", FormatJournal, linuxFixtureProfile, append([]byte("MESSAGE\n"), bytes.Repeat([]byte{255}, 8)...), 0, 0, analysis.CoverageLimit},
		{"journal unbound profile", FormatJournal, kubeFixtureProfile, []byte(journalAuth), 0, 0, analysis.CoverageUnsupported},
		{"audit missing completion", FormatAudit, linuxFixtureProfile, []byte(auditExec[:strings.Index(auditExec, "type=EOE")]), 0, 1, analysis.CoverageSourceGap},
		{"state bad pid", FormatLinuxState, linuxFixtureProfile, []byte("process\tno-pid\tfixture\n"), 0, 0, analysis.CoverageMalformed},
		{"kubernetes wrong pod binding", FormatKubernetes, kubeFixtureProfile, kubeFixture("event", []byte(strings.Replace(kubeStart, "fixture-pod-uid", "another-pod-uid", 1))), 0, 0, analysis.CoverageMalformed},
		{"kubernetes untrusted controller", FormatKubernetes, kubeFixtureProfile, kubeFixture("event", []byte(strings.Replace(kubeStart, "kubernetes.io/kubelet", "example.org/other", 1))), 0, 1, analysis.CoverageUnsupported},
		{"kubernetes malformed series count", FormatKubernetes, kubeFixtureProfile, kubeFixture("event", []byte(strings.Replace(kubeStart, `"count":3`, `"count":"3"`, 1))), 0, 0, analysis.CoverageMalformed},
		{"kubernetes truncated final log", FormatKubernetes, kubeFixtureProfile, kubeFixture("pod-log", []byte(plainPodLog+strings.TrimSuffix(errorPodLog, "\n"))), 0, 1, analysis.CoverageMalformed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := linuxKubernetesFixtureInput(tc.format, tc.profile, tc.data)
			var classes []int32
			coverage, _ := Normalize(t.Context(), input, bytes.NewReader(tc.data), int64(len(tc.data)), func(event analysis.Event) error {
				classes = append(classes, event.ClassUID)
				return nil
			})
			if len(classes) != tc.count || tc.count > 0 && classes[0] != tc.class || !slices.Contains(coverage.ReasonCodes, tc.reason) {
				t.Fatalf("classes %v, covered %+v, want %d of class %d and reason %s", classes, coverage, tc.count, tc.class, tc.reason)
			}
		})
	}
}

func FuzzM3Journal(f *testing.F) {
	fuzzLinuxKubernetes(f, FormatJournal, linuxFixtureProfile, []byte(journalAuth), journalBinaryFixture())
}

func FuzzM3Audit(f *testing.F) {
	fuzzLinuxKubernetes(f, FormatAudit, linuxFixtureProfile, []byte(auditExec))
}

func FuzzM3LinuxState(f *testing.F) {
	fuzzLinuxKubernetes(f, FormatLinuxState, linuxFixtureProfile, []byte(stateRows))
}

func FuzzM3Kubernetes(f *testing.F) {
	fuzzLinuxKubernetes(f, FormatKubernetes, kubeFixtureProfile, kubeFixture("event", []byte(kubeStart)), kubeFixture("pod-log", []byte(plainPodLog+errorPodLog)))
}

func linuxKubernetesFixtureInput(format, profile string, raw []byte) Input {
	input := normalizeFixtureInput(format, profile, raw)
	if format == FormatKubernetes {
		input.SourceID = "fixture-cluster"
	}
	return input
}

func fuzzLinuxKubernetes(f *testing.F, format, profile string, seeds ...[]byte) {
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		input := linuxKubernetesFixtureInput(format, profile, raw)
		input.Clock.Claimed = fixtureStamp
		input.Clock.Precision = time.Microsecond
		var emitted uint64
		coverage, _ := Normalize(t.Context(), input, bytes.NewReader(raw), int64(len(raw)), func(event analysis.Event) error {
			if err := event.Validate(); err != nil {
				t.Fatalf("invalid emitted event: %v", err)
			}
			emitted++
			return nil
		})
		if coverage.Parsed+coverage.Fallback != emitted {
			t.Fatalf("emitted %d, coverage %+v", emitted, coverage)
		}
	})
}
