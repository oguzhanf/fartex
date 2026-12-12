package chainsaw

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/detect/normalize"
)

// The line shapes below are the shapes that Chainsaw v2.18.1 printed in the
// spike (docs/decisions/M1c-chainsaw-contract.md). The values are made up.

const securityLine = `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","path":"/scratch/run/input.evtx","data":{"Event":{"EventData":{"TokenElevationType":"%%1936","TargetDomainName":"-","NewProcessId":"0x3d0","SubjectLogonId":"0x3e7","ParentProcessName":"C:\\Windows\\System32\\svchost.exe","TargetLogonId":"0x0","NewProcessName":"C:\\Windows\\System32\\cmd.exe","SubjectDomainName":"CORP","SubjectUserSid":"S-1-5-18","ProcessId":"0x414","CommandLine":"cmd.exe /C whoami","TargetUserName":"-","MandatoryLabel":"S-1-16-16384","SubjectUserName":"WS01$","TargetUserSid":"S-1-0-0"},"System":{"EventID":4688,"Level":0,"Provider_attributes":{"Name":"Microsoft-Windows-Security-Auditing","Guid":"{54849625-5478-4994-a5ba-3e3b0328c30d}"},"Version":2,"Task":13312,"Opcode":0,"TimeCreated_attributes":{"SystemTime":"2021-06-10T21:21:26.3907508Z"},"Execution_attributes":{"ProcessID":4,"ThreadID":2756},"Correlation":null,"Keywords":"0x8020000000000000","EventRecordID":2004853,"Channel":"Security","Computer":"ws01.corp.example","Security":null}},"Event_attributes":{"xmlns":"http://schemas.microsoft.com/win/2004/08/events/event"}}},"name":"Whoami Execution","timestamp":"2021-06-10T21:21:26.390750800+00:00","authors":["Rule Author One","Rule Author Two"],"level":"medium","source":"sigma","status":"experimental","falsepositives":["Unknown"],"id":"c30fb093-1109-4dc8-88a8-b30d11c95a5d","logsource":{"category":"process_creation","product":"windows"},"references":["https://example.com/a","https://example.com/b"],"tags":["attack.discovery","attack.t1033","attack.t1059.001","attack.s0106","car.2016-03-001"]}`

const serviceLine = `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","path":"/scratch/run/input.evtx","data":{"Event":{"EventData":{"ServiceName":"IyMjIyMjIyMj","ImagePath":"%COMSPEC% /b /c start /b /min powershell.exe","StartType":"demand start","AccountName":"LocalSystem","ServiceType":"user mode service"},"System":{"Opcode":0,"Provider_attributes":{"Name":"Service Control Manager","Guid":"{555908d1-a6d7-4695-8e1e-26931d2012f4}","EventSourceName":"Service Control Manager"},"EventID_attributes":{"Qualifiers":16384},"Security_attributes":{"UserID":"S-1-5-21-1-2-3-1111"},"Execution_attributes":{"ProcessID":484,"ThreadID":2512},"Correlation":null,"Keywords":"0x8080000000000000","EventRecordID":9308,"EventID":7045,"Level":4,"Version":0,"Task":0,"TimeCreated_attributes":{"SystemTime":"2021-11-03T08:15:14.7894479Z"},"Channel":"System","Computer":"FS03.corp.example"}},"Event_attributes":{"xmlns":"http://schemas.microsoft.com/win/2004/08/events/event"}}},"name":"Script Installed as Service","timestamp":"2021-11-03T08:15:14.789447900+00:00","authors":["Someone"],"level":"high","source":"sigma","status":"stable","falsepositives":[],"id":"11111111-2222-3333-4444-555555555555","logsource":{"product":"windows","service":"system"},"references":[],"tags":["attack.execution","attack.t1569.002"]}`

const sysmonLine = `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","path":"/scratch/run/input.evtx","data":{"Event":{"EventData":{"ProcessGuid":"{747f3d96-672c-5f5b-0d00-00000000fc00}","UtcTime":"2020-09-11 12:10:22.357","ProcessId":640,"RuleName":"-","TargetFilename":"C:\\Windows\\System32\\x.log","Image":"C:\\Windows\\system32\\lsass.exe","Initiated":true,"DestinationPort":443,"Extra":null},"System":{"EventID":11,"Level":4,"Provider_attributes":{"Name":"Microsoft-Windows-Sysmon"},"EventRecordID":385052,"Channel":"Microsoft-Windows-Sysmon/Operational","Computer":"LAB10","TimeCreated_attributes":{"SystemTime":"2020-09-11T12:10:22.3987265Z"}}}}},"name":"File made","timestamp":"2020-09-11T12:10:22.398726500+00:00","authors":["A"],"level":"informational","id":"22222222-2222-2222-2222-222222222222","references":["https://example.com"],"tags":["attack.credential-access"]}`

func TestParseSecurityLine(t *testing.T) {
	matches, err := ParseLine([]byte(securityLine))
	if err != nil || len(matches) != 1 {
		t.Fatalf("matches = %v err = %v", matches, err)
	}
	m := matches[0]
	if m.RuleID != "c30fb093-1109-4dc8-88a8-b30d11c95a5d" || m.Title != "Whoami Execution" || m.Level != "medium" {
		t.Errorf("rule = %q %q %q", m.RuleID, m.Title, m.Level)
	}
	if m.Channel != "Security" || m.EventID != 4688 || m.RecordID != 2004853 || m.Computer != "ws01.corp.example" {
		t.Errorf("event = %q %d %d %q", m.Channel, m.EventID, m.RecordID, m.Computer)
	}
	if want := time.Date(2021, 6, 10, 21, 21, 26, 390750800, time.UTC); !m.Time.Equal(want) || m.Time.Location() != time.UTC {
		t.Errorf("time = %v", m.Time)
	}
	if len(m.Authors) != 2 || len(m.References) != 2 || len(m.Tags) != 5 || m.Aggregate {
		t.Errorf("credits = %v %v %v %v", m.Authors, m.References, m.Tags, m.Aggregate)
	}
	// Only allow-listed fields leave the parser.
	if m.Fields["NewProcessName"] != `C:\Windows\System32\cmd.exe` || m.Fields["CommandLine"] != "cmd.exe /C whoami" {
		t.Errorf("fields = %v", m.Fields)
	}
	for name := range m.Fields {
		if !normalize.Allowed(name) {
			t.Errorf("field %q is not in the allow-list", name)
		}
	}
	if _, found := m.Fields["SubjectUserSid"]; found {
		t.Error("a field outside the allow-list was kept")
	}
}

func TestParseEventIDWithQualifiersAndNumbersAndNulls(t *testing.T) {
	m, err := ParseLine([]byte(serviceLine))
	if err != nil || len(m) != 1 || m[0].EventID != 7045 || m[0].Channel != "System" || m[0].RecordID != 9308 {
		t.Fatalf("service = %+v err = %v", m, err)
	}
	if m[0].Fields["AccountName"] != "LocalSystem" || m[0].Fields["ImagePath"] == "" {
		t.Errorf("fields = %v", m[0].Fields)
	}
	s, err := ParseLine([]byte(sysmonLine))
	if err != nil || len(s) != 1 {
		t.Fatalf("sysmon = %+v err = %v", s, err)
	}
	if s[0].Level != "info" {
		t.Errorf("informational must be info, got %q", s[0].Level)
	}
	if s[0].Fields["Initiated"] != "true" || s[0].Fields["DestinationPort"] != "443" {
		t.Errorf("booleans and numbers are text: %v", s[0].Fields)
	}
}

func TestParseUserDataAndObjectEventID(t *testing.T) {
	line := `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","path":"/p","data":{"Event":{"UserData":{"EventXML":{"TaskName":"\\evil","UserContext":"CORP\\bob"}},"System":{"EventID":{"#text":"106","Qualifiers":0},"EventRecordID":77,"Channel":"Microsoft-Windows-TaskScheduler/Operational","Computer":"h1"}}}},"name":"Task","timestamp":"2022-01-01T00:00:00.000000000+00:00","authors":["x"],"level":"low","id":"33333333-3333-3333-3333-333333333333","references":[],"tags":[]}`
	m, err := ParseLine([]byte(line))
	if err != nil || len(m) != 1 || m[0].EventID != 106 || m[0].Fields["TaskName"] != `\evil` {
		t.Fatalf("user data = %+v err = %v", m, err)
	}
}

func TestParseAggregateGivesOneMatchPerDocument(t *testing.T) {
	doc := func(record int) string {
		return `{"kind":"evtx","path":"/p","data":{"Event":{"EventData":{"TargetUserName":"bob"},"System":{"EventID":4625,"EventRecordID":` +
			itoa(record) + `,"Channel":"Security","Computer":"dc1","TimeCreated_attributes":{"SystemTime":"2022-02-02T10:00:00.1Z"}}}}}`
	}
	line := `{"group":"Sigma","kind":"aggregate","documents":[` + doc(1) + `,` + doc(2) + `,` + doc(3) + `],"name":"Many failures","timestamp":"2022-02-02T10:00:00.100000000+00:00","authors":["x"],"level":"high","id":"44444444-4444-4444-4444-444444444444","references":[],"tags":["attack.credential-access","attack.t1110"]}`
	matches, err := ParseLine([]byte(line))
	if err != nil || len(matches) != 3 {
		t.Fatalf("aggregate = %d matches, err = %v", len(matches), err)
	}
	for i, m := range matches {
		if !m.Aggregate || m.RecordID != uint64(i+1) || m.Title != "Many failures" {
			t.Errorf("match %d = %+v", i, m)
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestParseRejectsLinesItCannotUse(t *testing.T) {
	for name, line := range map[string]string{
		"not json":      `{"group":`,
		"empty":         ``,
		"no event":      `{"group":"Sigma","kind":"individual","document":{"kind":"evtx"},"name":"x","id":"i"}`,
		"no record id":  `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","data":{"Event":{"EventData":{},"System":{"EventID":1,"Channel":"Security","Computer":"h"}}}},"name":"x","id":"i"}`,
		"no channel":    `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","data":{"Event":{"EventData":{},"System":{"EventID":1,"EventRecordID":5,"Computer":"h"}}}},"name":"x","id":"i"}`,
		"unknown kind":  `{"group":"Sigma","kind":"cached","name":"x","id":"i"}`,
		"event id text": `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","data":{"Event":{"System":{"EventID":"abc","EventRecordID":5,"Channel":"S","Computer":"h"}}}},"name":"x","id":"i"}`,
	} {
		if matches, err := ParseLine([]byte(line)); err == nil {
			t.Errorf("%s: accepted: %+v", name, matches)
		}
	}
}

func TestParseBoundsHostileContent(t *testing.T) {
	big := strings.Repeat("A", 3<<20)
	line := `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","data":{"Event":{"EventData":{"CommandLine":"` + big + `","Image":"x\u0000y\ud800"},"System":{"EventID":1,"EventRecordID":5,"Channel":"Microsoft-Windows-Sysmon/Operational","Computer":"` + big + `"}}}},"name":"` + big + `","id":"i","authors":["` + big + `"],"references":["` + big + `"],"tags":["` + big + `"],"level":"high","timestamp":"2022-01-01T00:00:00Z"}`
	matches, err := ParseLine([]byte(line))
	if err != nil || len(matches) != 1 {
		t.Fatalf("err = %v", err)
	}
	m := matches[0]
	if len(m.Fields["CommandLine"]) > normalize.MaxFieldBytes || len(m.Title) > MaxRuleTextBytes || len(m.Computer) > MaxRuleTextBytes {
		t.Errorf("not bounded: command %d title %d computer %d", len(m.Fields["CommandLine"]), len(m.Title), len(m.Computer))
	}
	if strings.ContainsRune(m.Fields["Image"], 0) {
		t.Errorf("NUL kept: %q", m.Fields["Image"])
	}
	if len(m.Authors[0]) > MaxRuleTextBytes || len(m.References[0]) > MaxRuleTextBytes || len(m.Tags[0]) > MaxRuleTextBytes {
		t.Error("rule credits are not bounded")
	}
}

func TestParseUnknownRuleIDGetsAStableOne(t *testing.T) {
	line := `{"group":"Sigma","kind":"individual","document":{"kind":"evtx","data":{"Event":{"System":{"EventID":1,"EventRecordID":5,"Channel":"S","Computer":"h"}}}},"name":"No id rule","level":"low","timestamp":"2022-01-01T00:00:00Z"}`
	a, err := ParseLine([]byte(line))
	b, _ := ParseLine([]byte(line))
	if err != nil || a[0].RuleID == "" || a[0].RuleID != b[0].RuleID {
		t.Errorf("rule ids = %v %v err = %v", a, b, err)
	}
}
