package normalize

import (
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// A name made only of digits and dots that is not an IP address is one name,
// not "the first label". 10.1.1 must not become the host "10".
func TestNumericDottedHostNamesAreNotSplit(t *testing.T) {
	for _, name := range []string{"10.1.1", "1.2.3.4.5", "10.1.1.999", "300.1.1.1", "1.2"} {
		h, ok := Host(name)
		if !ok {
			t.Fatalf("%q gave no host", name)
		}
		if h.Kind != ledger.EntityHost || h.Key != HostKey(name) || h.Display != name {
			t.Errorf("%q: key %q display %q", name, h.Key, h.Display)
		}
		if h.Attrs["form"] != "dotted_numeric" {
			t.Errorf("%q: attrs %v", name, h.Attrs)
		}
	}
	// A real address stays an address-form host; qualified names keep the domain.
	if h, _ := Host("10.1.1.1"); h.Display != "10.1.1.1" || h.Attrs["form"] != "address" {
		t.Errorf("IPv4 address: %+v", h)
	}
	if h, _ := Host("1host.corp.example"); h.Key == HostKey("1host") {
		t.Errorf("name with letters: %+v", h)
	}
	a, _ := Host("10.1.1")
	b, _ := Host("10.1.2")
	if a.Key == b.Key {
		t.Error("10.1.1 and 10.1.2 share a key")
	}
	// The key function used for an endpoint name is the same.
	if HostKey("10.1.1") != a.Key || HostKey("FS01.corp.example") == HostKey("fs01") || HostKey("-") != "" {
		t.Errorf("HostKey: %q %q %q", HostKey("10.1.1"), HostKey("FS01.corp.example"), HostKey("-"))
	}
}

// Edges that name a process or a file come from a path, not from a process
// instance, so they are inferred. Account-to-host and address-to-host edges are observed.
func TestEdgesFromPathsAreInferred(t *testing.T) {
	proc := Extract(Event{Channel: "Security", EventID: 4688, Computer: "FS01", Fields: map[string]string{
		"NewProcessName": `C:\Windows\System32\cmd.exe`, "ParentProcessName": `C:\Windows\explorer.exe`,
		"TargetUserName": "alice", "TargetDomainName": "CORP"}})
	if len(proc.Edges) == 0 {
		t.Fatal("no edges")
	}
	for _, e := range proc.Edges {
		if e.Certainty != "inferred" {
			t.Errorf("edge %s %s->%s certainty %q, want inferred", e.Kind, e.Src.Kind, e.Dst.Kind, e.Certainty)
		}
	}
	logon := Extract(Event{Channel: "Security", EventID: 4624, Computer: "FS01", Fields: map[string]string{
		"TargetUserName": "alice", "TargetDomainName": "CORP", "IpAddress": "10.0.0.9"}})
	kinds := map[string]string{}
	for _, e := range logon.Edges {
		kinds[e.Kind] = e.Certainty
	}
	if kinds[ledger.EdgeLoggedOnTo] != "observed" || kinds[ledger.EdgeConnectedFrom] != "observed" {
		t.Errorf("logon edges: %v", kinds)
	}
	file := Extract(Event{Channel: "Microsoft-Windows-Sysmon/Operational", EventID: 11, Computer: "FS01", Fields: map[string]string{
		"Image": `C:\a.exe`, "TargetFilename": `C:\b.txt`}})
	for _, e := range file.Edges {
		if e.Certainty != "inferred" {
			t.Errorf("sysmon 11 edge %s certainty %q", e.Kind, e.Certainty)
		}
	}
	net := Extract(Event{Channel: "Microsoft-Windows-Sysmon/Operational", EventID: 3, Computer: "FS01", Fields: map[string]string{
		"Image": `C:\a.exe`, "DestinationIp": "10.0.0.7", "Initiated": "true", "User": `CORP\bob`}})
	for _, e := range net.Edges {
		if e.Certainty != "inferred" {
			t.Errorf("sysmon 3 edge %s certainty %q", e.Kind, e.Certainty)
		}
	}
}

func TestDisplayIsBoundedAndEscapedForHostileNames(t *testing.T) {
	h, ok := Host(strings.Repeat(string(rune(0x202e)), 400) + "x")
	if !ok || len(h.Display) > MaxDisplayBytes || strings.ContainsRune(h.Display, 0x202e) {
		t.Errorf("display %d bytes %q", len(h.Display), h.Display)
	}
}
