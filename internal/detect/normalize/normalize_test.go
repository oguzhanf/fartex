package normalize

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/ledger"
)

func TestM4HostAuthority(t *testing.T) {
	scope := ledger.IdentityScope{Authority: "east", ObservationScope: "source-a", Vantage: "site-a"}
	key := func(name string, s ledger.IdentityScope) string {
		t.Helper()
		h, ok := HostWithScope(name, s)
		if !ok || len(h.Key) > MaxKeyBytes || !strings.HasPrefix(h.Key, "v2:") {
			t.Fatalf("invalid scoped host %q: %+v", name, h)
		}
		return h.Key
	}
	other := scope
	other.Authority = "west"
	if key("ws.east.example", scope) == key("ws.east.example", other) {
		t.Error("DNS authority dropped")
	}
	other = scope
	other.ObservationScope = "source-b"
	if key("ws", scope) == key("ws", other) || key("ws.east.example", scope) != key("WS.EAST.EXAMPLE.", other) {
		t.Error("observation scope must separate unaffiliated short names only")
	}
	other = scope
	other.Vantage = "site-b"
	if key("10.0.0.5", scope) == key("10.0.0.5", other) || key("::ffff:10.0.0.5", scope) != key("10.0.0.5", scope) {
		t.Error("IP vantage or canonical address lost")
	}
	if key("10.0.0.500", scope) == key("10.0.0.501", scope) || key("10.0.0.5", scope) == key("10.0.0.005", scope) {
		t.Error("invalid dotted numeric host folded into another claim")
	}
	long := strings.Repeat("s", 600)
	if key(long+"a", scope) == key(long+"b", scope) {
		t.Error("bounded key dropped distinguishing suffix")
	}
	process := func(host, guid string) ledger.EntityInput {
		t.Helper()
		r := ExtractWithScope(Event{Computer: host, Channel: channelSysmon, EventID: 1,
			Fields: SelectFields(map[string]any{"Image": "app.exe", "ProcessGuid": guid})}, scope)
		if r.Host == nil || len(r.Links) != 1 || len(r.Edges) != 1 || r.Edges[0].Dst.Key != key(host, scope) {
			t.Fatalf("missing scoped process or edge %+v", r)
		}
		if guid == "" && r.Edges[0].Certainty != "inferred" {
			t.Error("path-only reference treated as observed instance")
		}
		return r.Links[0].Entity
	}
	observe := func(authority, account string, record uint64) Result {
		return ExtractWithScope(Event{Computer: "10.0.0.5", Channel: "Security", EventID: 4624, RecordID: record,
			DirectoryAuthority: authority, DirectoryID: "stable-id", Fields: fieldsOf("TargetUserName", account, "IpAddress", "10.1.2.3")}, scope)
	}
	one, renamed, foreign := observe("a", "alice", 1), observe("a", "bob", 2), observe("b", "alice", 1)
	if one.Host == nil || renamed.Host == nil || one.Host.Key == renamed.Host.Key || len(one.Links) != 2 ||
		len(renamed.Links) != 2 || len(foreign.Links) != 2 || one.Links[1].Entity.Key == renamed.Links[1].Entity.Key {
		t.Fatal("reused address without lease merged across records")
	}
	if one.Links[0].Entity.Key != renamed.Links[0].Entity.Key || one.Links[0].Entity.Key == foreign.Links[0].Entity.Key ||
		renamed.Links[0].Entity.Attrs["alias"] != "bob" {
		t.Error("directory authority, stable ID or alias lost")
	}
	const guid = "00000001-0000-0000-0000-000000000001"
	p := process("ws", guid)
	if p.Key == process("ws", "").Key || p.Key == process("other", guid).Key ||
		p.Key == process("ws", "00000001-0000-0000-0000-000000000002").Key {
		t.Error("process instance collapsed across path, host or GUID")
	}
	if HostKey("WS.East.example.") != HostKey("ws.east.example") {
		t.Error("case or DNS root dot changed the qualified key")
	}
	for _, other := range []string{"ws", "ws.west.example"} {
		if HostKey("ws.east.example") == HostKey(other) {
			t.Errorf("qualified host collapsed onto %q", other)
		}
	}
	extract := func(name string) Result {
		return Extract(Event{Computer: name, Channel: channelSysmon, EventID: 11,
			Fields: fieldsOf("Image", "program.exe", "TargetFilename", "document.txt")})
	}
	a, b := extract("ws.east.example"), extract("ws.west.example")
	if len(a.Links) != 2 || len(b.Links) != 2 {
		t.Fatal("missing program or file")
	}
	for i, link := range a.Links {
		if link.Entity.Key == b.Links[i].Entity.Key {
			t.Errorf("%s path collapsed across two qualified hosts", link.Role)
		}
	}
}

// Review Focus 4: the same account or host written in different forms.
func TestHostKey(t *testing.T) {
	same := [][]string{
		{"HOST1", "host1", " \\\\Host1 "},
		{"host1.corp.example", "HOST1.CORP.EXAMPLE."},
		{"10.0.0.5", "::ffff:10.0.0.5"},
		{"2001:DB8::1", "2001:db8:0:0:0:0:0:1"},
	}
	for _, group := range same {
		first, ok := Host(group[0])
		if !ok {
			t.Fatalf("%q gave no host", group[0])
		}
		for _, form := range group[1:] {
			other, ok := Host(form)
			if !ok || other.Key != first.Key {
				t.Errorf("%q has key %q, want the key of %q (%q)", form, other.Key, group[0], first.Key)
			}
		}
	}
	a, _ := Host("host1")
	b, _ := Host("host2")
	ip, _ := Host("10.0.0.5")
	if a.Key == b.Key || a.Key == ip.Key {
		t.Error("different hosts share a key")
	}
	if ip.Kind != ledger.EntityHost || ip.Display != "10.0.0.5" {
		t.Errorf("an IP address as a host name: %+v", ip)
	}
	if fqdn, _ := Host("Host1.Corp.Example"); fqdn.Key == a.Key || fqdn.Display != "Host1.Corp.Example" {
		t.Errorf("qualified key and original display required: %+v", fqdn)
	}
}

func TestAccountKey(t *testing.T) {
	corp, _ := Account("CORP", "alice")
	if corp.Key != `corp\alice` || corp.Attrs["domain_unknown"] != nil {
		t.Fatalf("domain account = %+v", corp)
	}
	upper, _ := Account("corp", "ALICE")
	if upper.Key != corp.Key {
		t.Errorf("CORP\\alice and corp\\ALICE are the same account: %q != %q", upper.Key, corp.Key)
	}
	bare, _ := Account("", "alice")
	if bare.Key == corp.Key || bare.Attrs["domain_unknown"] != true {
		t.Errorf("a bare name is its own entity, marked domain unknown: %+v", bare)
	}
	if bare2, _ := Account("-", "ALICE"); bare2.Key != bare.Key {
		t.Errorf("a placeholder domain is no domain: %+v", bare2)
	}
	upn, _ := Account("", "alice@corp.example")
	if upn.Key == corp.Key || upn.Key == bare.Key || upn.Attrs["form"] != "upn" {
		t.Errorf("a user principal name is not merged with the others: %+v", upn)
	}
	// A name that holds the domain in the usual way.
	split, _ := ParseAccount(`CORP\Alice`)
	if split.Key != corp.Key {
		t.Errorf("ParseAccount(CORP\\Alice) = %+v", split)
	}
	for _, name := range []string{"SYSTEM", "LocalSystem"} {
		builtin, _ := Account("", name)
		if builtin.Attrs["builtin"] != true {
			t.Errorf("%s is a built-in account: %+v", name, builtin)
		}
	}
	if sys, _ := Account("NT AUTHORITY", "SYSTEM"); sys.Attrs["builtin"] != true || sys.Key != `nt authority\system` {
		t.Errorf("NT AUTHORITY\\SYSTEM = %+v", sys)
	}
	if machine, _ := Account("CORP", "FS01$"); machine.Attrs["machine"] != true {
		t.Errorf("a machine account is marked: %+v", machine)
	}
}

func TestPlaceholdersCreateNothing(t *testing.T) {
	for _, value := range []string{"", " ", "-", "--", "(null)", "NULL", "n/a", "N/A", "\x00", "  -  "} {
		if _, ok := Host(value); ok {
			t.Errorf("%q made a host", value)
		}
		if _, ok := Account("CORP", value); ok {
			t.Errorf("%q made an account", value)
		}
		host, _ := Host("h1")
		if _, ok := Process(host, value); ok {
			t.Errorf("%q made a process", value)
		}
		if _, ok := File(host, value); ok {
			t.Errorf("%q made a file", value)
		}
		if _, ok := Address(value); ok {
			t.Errorf("%q made an address", value)
		}
	}
	for _, value := range []string{"0.0.0.0", "::", "not an address", "300.1.1.1"} {
		if _, ok := Address(value); ok {
			t.Errorf("%q made an address", value)
		}
	}
}

func TestProcessAndFileKeysAreScopedToTheHost(t *testing.T) {
	h1, _ := Host("HOST1")
	h2, _ := Host("host2")
	p1, _ := Process(h1, `C:\Windows\System32\CMD.exe`)
	p1b, _ := Process(h1, `c:\windows\system32\cmd.exe`)
	p2, _ := Process(h2, `C:\Windows\System32\cmd.exe`)
	if p1.Key != p1b.Key || p1.Key == p2.Key {
		t.Errorf("process keys: %q %q %q", p1.Key, p1b.Key, p2.Key)
	}
	if p1.Display != `C:\Windows\System32\CMD.exe` {
		t.Errorf("display = %q", p1.Display)
	}
	f1, _ := File(h1, `C:\Windows\Temp\a.tmp`)
	if f1.Kind != ledger.EntityFile || !strings.HasPrefix(f1.Key, h1.Key+"\x1f") {
		t.Errorf("file = %+v", f1)
	}
	a1, _ := Address("10.0.0.5")
	a2, _ := Address("::ffff:10.0.0.5")
	if a1.Key != "10.0.0.5" || a2.Key != a1.Key || a1.Kind != ledger.EntityAddress {
		t.Errorf("addresses: %+v %+v", a1, a2)
	}
}

// Review Focus 2: hostile values are stored bounded and inert, and never merge
// two different things by accident.
func TestHostileValues(t *testing.T) {
	h, _ := Host("host1")
	huge := strings.Repeat("A", 2<<20)
	p, ok := Process(h, `C:\`+huge)
	if !ok || len(p.Key) > MaxKeyBytes || len(p.Display) > MaxDisplayBytes {
		t.Fatalf("a huge path is not bounded: key %d display %d", len(p.Key), len(p.Display))
	}
	other, _ := Process(h, `C:\`+huge+"B")
	if other.Key == p.Key {
		t.Error("two different long paths got the same key")
	}
	if strings.Contains(p.Key[:strings.Index(p.Key, "\x1f")+1], "\x1f\x1f") {
		t.Error("separator repeated")
	}
	hostile := "ali\x00ce\x1f\u202e\x07\x1b[31m<script>alert(1)</script>\xff\xfe"
	acc, ok := Account("CORP", hostile)
	if !ok {
		t.Fatal("a hostile name made no account")
	}
	for _, text := range []string{acc.Key, acc.Display} {
		if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			t.Errorf("%q is not valid text", text)
		}
	}
	if strings.ContainsAny(acc.Key, "\x1b\x07") || strings.Count(acc.Key, "\x1f") != 0 {
		t.Errorf("control characters survive in the key: %q", acc.Key)
	}
	if strings.ContainsAny(acc.Display, "\x1b\x07\u202e") {
		t.Errorf("control or direction characters survive in the display: %q", acc.Display)
	}
	// The right-to-left override does not make a name equal to the plain name.
	plain, _ := Account("CORP", "alice")
	rlo, _ := Account("CORP", "alice\u202e")
	if rlo.Key == plain.Key {
		t.Error("a name with a hidden character merged with the plain name")
	}
	// A key never contains a character that the store cannot hold.
	hp, _ := Host("ho\x00st1")
	if strings.ContainsRune(hp.Key, 0) || !utf8.ValidString(hp.Key) {
		t.Errorf("host key = %q", hp.Key)
	}
}

func TestCleanCutsAtACharacterBoundary(t *testing.T) {
	text := strings.Repeat("é", 5000) // two bytes each
	cut := Clean(text, MaxFieldBytes)
	if len(cut) > MaxFieldBytes || !utf8.ValidString(cut) {
		t.Errorf("cut is %d bytes, valid = %v", len(cut), utf8.ValidString(cut))
	}
	if got := Clean("a\x00b\xffc", 100); got != "a\uFFFDb\uFFFDc" {
		t.Errorf("Clean = %q", got)
	}
}

func TestSelectFieldsUsesTheAllowListAndBounds(t *testing.T) {
	data := map[string]any{
		"CommandLine":     strings.Repeat("x", 100000),
		"Image":           `C:\x.exe`,
		"LogonType":       3.0,
		"ProcessId":       640.0,
		"Secret":          "not in the list",
		"TargetUserName":  nil,
		"ScriptBlockText": "ok",
		"IpAddress":       true,
	}
	fields := SelectFields(data)
	if _, found := fields["Secret"]; found {
		t.Error("a field that is not in the allow-list was kept")
	}
	if _, found := fields["ProcessId"]; found {
		t.Error("ProcessId is not in the allow-list")
	}
	if len(fields["CommandLine"]) != MaxFieldBytes {
		t.Errorf("CommandLine kept %d bytes, want %d", len(fields["CommandLine"]), MaxFieldBytes)
	}
	if fields["LogonType"] != "3" || fields["IpAddress"] != "true" {
		t.Errorf("numbers and booleans are written as text: %v", fields)
	}
	if _, found := fields["TargetUserName"]; found {
		t.Error("a null field was kept")
	}
	// The whole map stays under the bound.
	big := map[string]any{}
	for _, name := range AllowedFields {
		big[name] = strings.Repeat("y", 100000)
	}
	total := 0
	for k, v := range SelectFields(big) {
		total += len(k) + len(v)
	}
	if total > MaxFieldsBytes {
		t.Errorf("fields hold %d bytes, bound is %d", total, MaxFieldsBytes)
	}
}

func fieldsOf(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func hasEdge(r Result, kind, srcKind, dstKind string) bool {
	for _, e := range r.Edges {
		if e.Kind == kind && e.Src.Kind == srcKind && e.Dst.Kind == dstKind {
			return true
		}
	}
	return false
}

func TestExtractLogon4624(t *testing.T) {
	r := Extract(Event{Channel: "Security", EventID: 4624, Computer: "fs01.offsec.lan",
		Fields: fieldsOf("TargetUserName", "alice", "TargetDomainName", "OFFSEC", "IpAddress", "10.1.2.3", "LogonType", "3", "WorkstationName", "WS7")})
	if r.Host == nil || r.Host.Key != HostKey("fs01.offsec.lan") {
		t.Fatalf("host = %+v", r.Host)
	}
	if !hasEdge(r, ledger.EdgeLoggedOnTo, ledger.EntityAccount, ledger.EntityHost) {
		t.Errorf("no logged_on_to edge: %+v", r.Edges)
	}
	if !hasEdge(r, ledger.EdgeConnectedFrom, ledger.EntityAddress, ledger.EntityHost) {
		t.Errorf("no connected_from edge: %+v", r.Edges)
	}
	// A logon from the same machine has no remote address to show.
	local := Extract(Event{Channel: "Security", EventID: 4624, Computer: "fs01",
		Fields: fieldsOf("TargetUserName", "alice", "TargetDomainName", "OFFSEC", "IpAddress", "-", "LogonType", "2")})
	if hasEdge(local, ledger.EdgeConnectedFrom, ledger.EntityAddress, ledger.EntityHost) {
		t.Error("a placeholder address made an edge")
	}
}

func TestExtractProcessCreation(t *testing.T) {
	// Security 4688 uses NewProcessName and ParentProcessName, not Image.
	r := Extract(Event{Channel: "Security", EventID: 4688, Computer: "fs01.offsec.lan",
		Fields: fieldsOf("NewProcessName", `C:\Windows\System32\cmd.exe`, "ParentProcessName", `C:\Windows\System32\svchost.exe`,
			"SubjectUserName", "FS01$", "SubjectDomainName", "OFFSEC", "TargetUserName", "-", "TargetDomainName", "-")})
	for _, want := range [][3]string{
		{ledger.EdgeRanOn, ledger.EntityProcess, ledger.EntityHost},
		{ledger.EdgeStarted, ledger.EntityProcess, ledger.EntityProcess},
		{ledger.EdgeRanAs, ledger.EntityProcess, ledger.EntityAccount},
	} {
		if !hasEdge(r, want[0], want[1], want[2]) {
			t.Errorf("4688: no %s edge from %s to %s: %+v", want[0], want[1], want[2], r.Edges)
		}
	}
	// Sysmon 1 uses Image, ParentImage and User.
	s := Extract(Event{Channel: "Microsoft-Windows-Sysmon/Operational", EventID: 1, Computer: "MSEDGEWIN10",
		Fields: fieldsOf("Image", `C:\Windows\System32\cmd.exe`, "ParentImage", `C:\Windows\explorer.exe`, "User", `MSEDGEWIN10\IEUser`, "CommandLine", "cmd")})
	if !hasEdge(s, ledger.EdgeStarted, ledger.EntityProcess, ledger.EntityProcess) || !hasEdge(s, ledger.EdgeRanAs, ledger.EntityProcess, ledger.EntityAccount) {
		t.Errorf("Sysmon 1 edges: %+v", s.Edges)
	}
}

func TestExtractNetworkAndFile(t *testing.T) {
	out := Extract(Event{Channel: "Microsoft-Windows-Sysmon/Operational", EventID: 3, Computer: "h1",
		Fields: fieldsOf("Image", `C:\x.exe`, "DestinationIp", "203.0.113.9", "DestinationPort", "443", "Initiated", "true", "User", `H1\bob`)})
	if !hasEdge(out, ledger.EdgeConnectedTo, ledger.EntityProcess, ledger.EntityAddress) {
		t.Errorf("outbound edges: %+v", out.Edges)
	}
	in := Extract(Event{Channel: "Microsoft-Windows-Sysmon/Operational", EventID: 3, Computer: "h1",
		Fields: fieldsOf("Image", `C:\x.exe`, "DestinationIp", "203.0.113.9", "Initiated", "false")})
	if !hasEdge(in, ledger.EdgeConnectedFrom, ledger.EntityAddress, ledger.EntityProcess) || hasEdge(in, ledger.EdgeConnectedTo, ledger.EntityProcess, ledger.EntityAddress) {
		t.Errorf("inbound edges: %+v", in.Edges)
	}
	file := Extract(Event{Channel: "Microsoft-Windows-Sysmon/Operational", EventID: 11, Computer: "h1",
		Fields: fieldsOf("Image", `C:\Windows\system32\lsass.exe`, "TargetFilename", `C:\Windows\System32\mimilsa.log`)})
	if !hasEdge(file, ledger.EdgeWrote, ledger.EntityProcess, ledger.EntityFile) {
		t.Errorf("file edges: %+v", file.Edges)
	}
}

func TestExtractServiceTaskAndScriptLinkEntitiesWithoutEdges(t *testing.T) {
	svc := Extract(Event{Channel: "System", EventID: 7045, Computer: "FS03.offsec.lan",
		Fields: fieldsOf("ServiceName", "evil", "ImagePath", `"C:\Windows\Temp\x y.exe" -k run`, "AccountName", "LocalSystem")})
	if len(svc.Edges) != 0 {
		t.Errorf("a service installation says nothing ran: %+v", svc.Edges)
	}
	roles := map[string]bool{}
	for _, l := range svc.Links {
		roles[l.Role] = true
	}
	if !roles["file"] || !roles["account"] {
		t.Errorf("7045 links = %+v", svc.Links)
	}
	for _, l := range svc.Links {
		if l.Role == "file" && !strings.HasSuffix(l.Entity.Display, `x y.exe`) {
			t.Errorf("the executable of a quoted image path is %q", l.Entity.Display)
		}
	}
	task := Extract(Event{Channel: "Security", EventID: 4698, Computer: "fs01",
		Fields: fieldsOf("SubjectUserName", "alice", "SubjectDomainName", "OFFSEC", "TaskName", `\evil`)})
	if task.Host == nil || len(task.Links) == 0 || len(task.Edges) != 0 {
		t.Errorf("4698: %+v", task)
	}
	ps := Extract(Event{Channel: "Microsoft-Windows-PowerShell/Operational", EventID: 4104, Computer: "fs01",
		Fields: fieldsOf("ScriptBlockText", "Get-Process")})
	if ps.Host == nil || len(ps.Edges) != 0 {
		t.Errorf("4104: %+v", ps)
	}
}

// Unknown event families still give the host.
func TestExtractUnknownFamilyGivesTheHost(t *testing.T) {
	r := Extract(Event{Channel: "Application", EventID: 1234, Computer: "Server9.corp", Fields: fieldsOf("Image", "C:\\x.exe")})
	if r.Host == nil || r.Host.Key != HostKey("server9.corp") || len(r.Edges) != 0 || len(r.Links) != 0 {
		t.Errorf("unknown family: %+v", r)
	}
	none := Extract(Event{Channel: "Application", EventID: 1, Computer: "-"})
	if none.Host != nil {
		t.Errorf("a placeholder computer made a host: %+v", none.Host)
	}
}

// Every edge names entities that the result holds, so the ledger can resolve it.
func TestEdgesRefersOnlyToEntitiesOfTheResult(t *testing.T) {
	events := []Event{
		{Channel: "Security", EventID: 4624, Computer: "h", Fields: fieldsOf("TargetUserName", "a", "TargetDomainName", "D", "IpAddress", "1.2.3.4")},
		{Channel: "Security", EventID: 4688, Computer: "h", Fields: fieldsOf("NewProcessName", "c:\\a.exe", "ParentProcessName", "c:\\b.exe", "SubjectUserName", "u", "SubjectDomainName", "d")},
		{Channel: "Microsoft-Windows-Sysmon/Operational", EventID: 3, Computer: "h", Fields: fieldsOf("Image", "c:\\a.exe", "DestinationIp", "1.2.3.4", "Initiated", "true")},
		{Channel: "Microsoft-Windows-Sysmon/Operational", EventID: 11, Computer: "h", Fields: fieldsOf("Image", "c:\\a.exe", "TargetFilename", "c:\\t")},
	}
	for _, ev := range events {
		r := Extract(ev)
		known := map[ledger.EntityRef]bool{}
		if r.Host != nil {
			known[ledger.EntityRef{Kind: r.Host.Kind, Key: r.Host.Key}] = true
		}
		for _, l := range r.Links {
			known[ledger.EntityRef{Kind: l.Entity.Kind, Key: l.Entity.Key}] = true
		}
		for _, e := range r.Edges {
			if !known[e.Src] || !known[e.Dst] {
				t.Errorf("event %d: edge %+v names an entity that is not in the result", ev.EventID, e)
			}
		}
	}
}
