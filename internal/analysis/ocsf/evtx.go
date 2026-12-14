package ocsf

import (
	"encoding/json"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const (
	windowsNativeProfile    = "windows-event-log"
	windowsForwardedProfile = "windows-wef"
	windowsCollectorProfile = "velociraptor:windows-event-log"
	windowsProcessProfile   = "velociraptor:Windows.System.Pslist"
	windowsNetworkProfile   = "velociraptor:Windows.Network.Netstat"
	windowsTaskProfile      = "velociraptor:Windows.System.TaskScheduler/Analysis"
	windowsSecurity         = "Microsoft-Windows-Security-Auditing"
	windowsSysmon           = "Microsoft-Windows-Sysmon"
)

func parseWindows(p *normalizer, src io.ReaderAt, size int64) error {
	switch p.input.Profile {
	case windowsNativeProfile, windowsForwardedProfile:
	case windowsProcessProfile, windowsNetworkProfile, windowsTaskProfile:
		if p.input.Format != FormatWindowsExport {
			p.skip(analysis.CoverageUnsupported)
			return nil
		}
		return p.records(src, size, func(offset int64, line []byte) error {
			return parseWindowsObservation(p, offset, line)
		})
	case windowsCollectorProfile:
		if p.input.Format != FormatWindowsExport {
			p.skip(analysis.CoverageUnsupported)
			return nil
		}
	default:
		p.skip(analysis.CoverageUnsupported)
		return nil
	}
	if p.input.Format == FormatWindowsExport {
		return p.records(src, size, func(offset int64, line []byte) error {
			return parseWindowsRecord(p, offset, line)
		})
	}
	file, ok := src.(*os.File)
	if !ok || !authorizedStaged(p.ctx, p.input.Ref, file) {
		p.gap(analysis.CoveragePolicy)
		return ErrSourceDenied
	}
	if p.input.Dumper == nil {
		p.skip(analysis.CoverageUnsupported)
		return nil
	}
	cov, err := p.input.Dumper.DumpWithOffsets(p.ctx, file.Name(), func(offset int64, row json.RawMessage) error {
		return parseWindowsRecord(p, offset, row)
	})
	for range cov.Skipped {
		p.skip(analysis.CoverageSourceGap)
	}
	for _, gap := range cov.Gaps {
		switch gap.Reason {
		case "malformed":
			p.gap(analysis.CoverageMalformed)
		case "framing":
			if cov.Expected == 0 {
				p.skip(analysis.CoverageMalformed)
			} else {
				p.gap(analysis.CoverageMalformed)
			}
		case "limit":
			p.gap(analysis.CoverageLimit)
		default:
			p.gap(analysis.CoverageSourceGap)
		}
	}
	return err
}

func parseWindowsObservation(p *normalizer, offset int64, line []byte) error {
	data, reason := decodeObject(line)
	if reason != "" {
		p.skip(reason)
		return nil
	}
	// The artifact histories describe process creation, socket timestamps
	// and task registration. A separately recorded observation claim is the
	// only event-time basis for this snapshot.
	r := record{
		locator: offsetLocator(offset), claimed: p.input.Clock.Claimed,
		basis: "source_snapshot", precision: nativeTimestampPrecision(p.input.Clock.Claimed),
		fields:  map[string]string{"time_lane": "observation"},
		objects: map[string]any{"query_result_id": 1},
	}
	switch p.input.Profile {
	case windowsProcessProfile:
		pid, present := winUint(data["Pid"])
		if !present || pid > 1<<32-1 {
			p.skip(analysis.CoverageMalformed)
			return nil
		}
		process := map[string]any{"pid": pid}
		r.fields["resource_type"], r.fields["pid"] = "process", strconv.FormatUint(pid, 10)
		if name := winText(data["Name"]); name != "" {
			process["name"], r.fields["process_name"] = name, name
		}
		if image := winFile(winText(data["Exe"])); image != nil {
			process["file"] = image
		}
		if parent, ok := winUint(data["Ppid"]); ok && parent <= 1<<32-1 {
			process["parent_process"] = map[string]any{"pid": parent}
		}
		winField(r.fields, "native_process_create_time", winScalarText(data["CreateTime"]))
		r.typed(5015, 5, 1, projectionField{"process", process})
	case windowsNetworkProfile:
		local := winEndpoint(data["Laddr.IP"], data["Laddr.Port"])
		if local == nil {
			p.skip(analysis.CoverageMalformed)
			return nil
		}
		mapWindowsSocketObservation(&r, data, local)
	case windowsTaskProfile:
		r.fields["resource_type"] = "scheduled_task"
		winField(r.fields, "native_task_registration_time", winScalarText(data["RegistrationTime"]))
		winField(r.fields, "native_task_modified_time", winScalarText(data["Mtime"]))
		var job map[string]any
		if name := winText(data["TaskName"]); name != "" {
			job = map[string]any{"name": name}
			r.fields["task_name"] = name
		} else if winText(data["OSPath"]) == "" {
			p.skip(analysis.CoverageMalformed)
			return nil
		}
		r.typed(5010, 5, 1, projectionField{"job", job})
	}
	return p.emit(r)
}

func mapWindowsSocketObservation(r *record, data, local map[string]any) {
	r.fields["resource_type"] = "connection"
	winField(r.fields, "native_socket_time", winScalarText(data["Timestamp"]))
	var process map[string]any
	if pid, ok := winUint(data["Pid"]); ok && pid > 0 && pid <= 1<<32-1 {
		process = map[string]any{"pid": pid}
		r.fields["pid"] = strconv.FormatUint(pid, 10)
	}
	// A socket snapshot supplies endpoint roles, but cannot establish
	// where a connection was initiated or its direction across a boundary.
	connection := map[string]any{"direction_id": 0}
	addWindowsSocketEndpoint(r.fields, "local_", local)
	addWindowsSocketEndpoint(r.fields, "remote_", winEndpoint(data["Raddr.IP"], data["Raddr.Port"]))
	switch winText(data["Type"]) {
	case "TCP":
		connection["protocol_name"], connection["protocol_num"] = "tcp", 6
	case "UDP":
		connection["protocol_name"], connection["protocol_num"] = "udp", 17
	}
	state := winText(data["Status"])
	winField(r.fields, "native_socket_state", state)
	stateIDs := map[string]int{"ESTAB": 1, "SYN_SENT": 2, "SYN_RCVD": 3, "FIN_WAIT1": 4, "FIN_WAIT2": 5, "TIME_WAIT": 6, "CLOSED": 7, "CLOSE_WAIT": 8, "LAST_ACK": 9, "LISTEN": 10, "CLOSING": 11}
	r.objects["state_id"] = stateIDs[state]
	r.typed(5012, 5, 1, projectionField{"process", process}, projectionField{"connection_info", connection})
}

func addWindowsSocketEndpoint(fields map[string]string, prefix string, endpoint map[string]any) {
	if ip, ok := endpoint["ip"].(string); ok {
		fields[prefix+"ip"] = ip
	}
	if port, ok := endpoint["port"].(uint64); ok {
		fields[prefix+"port"] = strconv.FormatUint(port, 10)
	}
}

func parseWindowsRecord(p *normalizer, offset int64, line []byte) error {
	event, reason := decodeObject(line)
	if reason != "" {
		p.skip(reason)
		return nil
	}
	if wrapped, exists := event["Event"]; exists {
		if _, ambiguous := event["System"]; ambiguous {
			p.skip(analysis.CoverageMalformed)
			return nil
		}
		event, _ = wrapped.(map[string]any)
	}
	system := winObject(event, "System")
	code, codeOK := winUint(system["EventID"])
	ordinal, ordinalOK := winUint(system["EventRecordID"])
	channel := winText(system["Channel"])
	if !codeOK || code > 65535 || !ordinalOK || ordinal == 0 || channel == "" {
		p.skip(analysis.CoverageMalformed)
		return nil
	}
	provider := winText(winAttribute(system, "Provider", "Name"))
	computer := winText(system["Computer"])
	claimed, native, precision := windowsTime(winAttribute(system, "TimeCreated", "SystemTime"))
	r := record{
		locator: offsetLocator(offset), claimed: claimed, nativeTime: native,
		basis: "windows-event-time", precision: precision,
		fields:  map[string]string{"channel": channel, "event_code": strconv.FormatUint(code, 10), "record_id": strconv.FormatUint(ordinal, 10)},
		objects: make(map[string]any),
	}
	winField(r.fields, "provider", provider)
	winField(r.fields, "source_computer", computer)
	if version, ok := winUint(system["Version"]); ok {
		r.fields["native_event_version"] = strconv.FormatUint(version, 10)
	}
	qualifier := winAttribute(system, "EventID", "Qualifiers")
	if qualifier == nil {
		qualifier = winObject(system, "EventID")["Qualifiers"]
	}
	if value, ok := winUint(qualifier); ok {
		r.fields["event_qualifiers"] = strconv.FormatUint(value, 10)
	}

	var device map[string]any
	if p.input.Profile != windowsForwardedProfile {
		device = map[string]any{"uid": p.input.SourceID, "type_id": 0}
	} else if computer != "" {
		device = map[string]any{"hostname": computer, "type_id": 0}
	}
	details := winObject(event, "EventData")
	switch {
	case provider == windowsSecurity && channel == "Security":
		mapWindowsSecurity(&r, code, details, device)
	case provider == windowsSysmon && channel == "Microsoft-Windows-Sysmon/Operational":
		mapWindowsSysmon(&r, code, details, device)
	case provider == "Service Control Manager" && channel == "System" && code == 7045:
		mapWindowsService(&r, details, device)
	case provider == "Microsoft-Windows-PowerShell" && channel == "Microsoft-Windows-PowerShell/Operational" && code == 4104:
		winField(r.fields, "script_block_id", winText(details["ScriptBlockId"]))
		if fragment, ok := winUint(details["MessageNumber"]); ok {
			r.fields["script_fragment_number"] = strconv.FormatUint(fragment, 10)
		}
		if size, ok := winUint(details["MessageTotal"]); ok {
			r.fields["script_fragment_count"] = strconv.FormatUint(size, 10)
		}
	default:
		r.losses = append(r.losses, analysis.CoverageUnsupported)
	}
	return p.emit(r)
}

func mapWindowsSecurity(r *record, code uint64, data, device map[string]any) {
	subject := winUser(winText(data["SubjectUserName"]), winText(data["SubjectUserSid"]))
	targetSID := winText(data["TargetUserSid"])
	if targetSID == "" {
		targetSID = winText(data["TargetSid"])
	}
	target := winUser(winText(data["TargetUserName"]), targetSID)
	switch code {
	case 4624, 4625:
		status := 1
		r.fields["outcome"] = "success"
		if code == 4625 {
			status = 2
			r.fields["outcome"] = "failure"
		}
		r.objects["status_id"] = status
		if nativeStatus := winText(data["Status"]); nativeStatus != "" {
			r.objects["status_code"] = nativeStatus
			r.fields["status_code"] = nativeStatus
		}
		winField(r.fields, "sub_status_code", winText(data["SubStatus"]))
		winField(r.fields, "subject_sid", winText(data["SubjectUserSid"]))
		winField(r.fields, "target_sid", targetSID)
		if logonType, ok := winUint(data["LogonType"]); ok {
			r.fields["native_logon_type"] = strconv.FormatUint(logonType, 10)
		}
		if endpoint := winEndpoint(data["IpAddress"], data["IpPort"]); endpoint != nil {
			r.objects["src_endpoint"] = endpoint
		}
		var destination map[string]any
		if device != nil {
			destination = make(map[string]any)
			for _, key := range []string{"uid", "hostname"} {
				if value, found := device[key]; found {
					destination[key] = value
				}
			}
		}
		r.typed(3002, 3, 1, projectionField{"user", target}, projectionField{"dst_endpoint", destination})
	case 4688:
		child := winProcess(data["NewProcessId"], "", winText(data["NewProcessName"]))
		parent := winProcess(data["ProcessId"], "", winText(data["ParentProcessName"]))
		r.typed(1007, 1, 1, projectionField{"process", child}, projectionField{"actor", winActor(subject, parent)}, projectionField{"device", device})
	case 4698:
		var job map[string]any
		if name := winText(data["TaskName"]); name != "" {
			job = map[string]any{"name": name}
		}
		if subject != nil {
			r.objects["actor"] = winActor(subject, nil)
		}
		r.typed(1006, 1, 1, projectionField{"job", job}, projectionField{"device", device})
	case 4720:
		if subject != nil {
			r.objects["actor"] = winActor(subject, nil)
		}
		r.typed(3007, 3, 1, projectionField{"user", target})
	case 4728:
		group := winUser(winText(data["TargetUserName"]), targetSID)
		member := winUser("", winText(data["MemberSid"]))
		if subject != nil {
			r.objects["actor"] = winActor(subject, nil)
		}
		if member != nil {
			r.objects["users"] = []map[string]any{member}
		} else {
			r.partial = true
		}
		r.typed(3006, 3, 3, projectionField{"group", group})
	default:
		r.losses = append(r.losses, analysis.CoverageUnsupported)
	}
}

func mapWindowsSysmon(r *record, code uint64, data, device map[string]any) {
	switch code {
	case 1:
		process := winProcess(data["ProcessId"], winText(data["ProcessGuid"]), winText(data["Image"]))
		parent := winProcess(data["ParentProcessId"], winText(data["ParentProcessGuid"]), winText(data["ParentImage"]))
		r.typed(1007, 1, 1, projectionField{"process", process}, projectionField{"actor", winActor(nil, parent)}, projectionField{"device", device})
	case 3:
		source := winEndpoint(data["SourceIp"], data["SourcePort"])
		dest := winEndpoint(data["DestinationIp"], data["DestinationPort"])
		if initiated, ok := data["Initiated"].(bool); ok {
			r.objects["initiator_id"] = 2
			if initiated {
				r.objects["initiator_id"] = 1
			}
		}
		winField(r.fields, "process_id", winScalarText(data["ProcessId"]))
		winField(r.fields, "process_uid", winText(data["ProcessGuid"]))
		r.typed(4001, 4, 1, projectionField{"src_endpoint", source}, projectionField{"dst_endpoint", dest})
	case 11:
		process := winProcess(data["ProcessId"], winText(data["ProcessGuid"]), winText(data["Image"]))
		target := winFile(winText(data["TargetFilename"]))
		r.typed(1001, 1, 1, projectionField{"file", target}, projectionField{"actor", winActor(nil, process)}, projectionField{"device", device})
	default:
		r.losses = append(r.losses, analysis.CoverageUnsupported)
	}
}

func mapWindowsService(r *record, data, device map[string]any) {
	name := winText(data["ServiceName"])
	var service map[string]any
	if name != "" {
		service = map[string]any{"name": name}
		switch winText(data["StartType"]) {
		case "boot start":
			service["service_start_type_id"] = 1
		case "system start":
			service["service_start_type_id"] = 2
		case "auto start":
			service["service_start_type_id"] = 3
		case "demand start":
			service["service_start_type_id"] = 4
		case "disabled":
			service["service_start_type_id"] = 5
		}
		if account := winText(data["AccountName"]); account != "" {
			service["service_start_name"] = account
		}
		if len(service) == 1 {
			service = nil
		}
	}
	// SCM records the creation it performed. The initiating user is not
	// supplied by this record and the service's execution account is distinct.
	actor := map[string]any{"application": map[string]any{"name": "Service Control Manager"}}
	r.typed(201004, 1, 1, projectionField{"win_service", service}, projectionField{"actor", actor}, projectionField{"device", device})
}

type projectionField struct {
	name  string
	value map[string]any
}

func (r *record) typed(class int32, category, activity int, required ...projectionField) {
	r.class, r.category, r.activity = class, category, activity
	for _, field := range required {
		if field.value == nil {
			r.partial = true
			continue
		}
		r.objects[field.name] = field.value
	}
}

func winObject(object map[string]any, key string) map[string]any {
	value, _ := object[key].(map[string]any)
	return value
}

func winAttribute(system map[string]any, key, attribute string) any {
	first := winObject(system, key+"_attributes")
	second := winObject(system, key)
	if first != nil && second != nil && second[attribute] != nil {
		return nil
	}
	if first != nil {
		return first[attribute]
	}
	return second[attribute]
}

func winText(value any) string {
	text, _ := value.(string)
	if text == "-" {
		return ""
	}
	return text
}

func winScalarText(value any) string {
	if number, ok := value.(json.Number); ok {
		return number.String()
	}
	return winText(value)
}

func winField(fields map[string]string, key, value string) {
	if value != "" {
		fields[key] = value
	}
}

func winUint(value any) (uint64, bool) {
	if object, ok := value.(map[string]any); ok {
		value = object["Value"]
		if _, exists := object["#text"]; exists {
			if value != nil {
				return 0, false
			}
			value = object["#text"]
		}
	}
	if number, ok := value.(json.Number); ok {
		value = number.String()
	}
	number, err := strconv.ParseUint(winText(value), 10, 64)
	return number, err == nil
}

func winUser(name, uid string) map[string]any {
	if name == "" && uid == "" {
		return nil
	}
	user := make(map[string]any)
	if name != "" {
		user["name"] = name
	}
	if uid != "" {
		user["uid"] = uid
	}
	return user
}

func winActor(user, process map[string]any) map[string]any {
	if user == nil && process == nil {
		return nil
	}
	actor := make(map[string]any)
	if user != nil {
		actor["user"] = user
	}
	if process != nil {
		actor["process"] = process
	}
	return actor
}

func winProcess(pid any, uid, image string) map[string]any {
	process := make(map[string]any)
	if text := winText(pid); strings.HasPrefix(text, "0x") || strings.HasPrefix(text, "0X") {
		if value, err := strconv.ParseUint(text[2:], 16, 32); err == nil && value != 0 {
			process["pid"] = value
		}
	} else if value, ok := winUint(pid); ok && value != 0 && value <= 1<<32-1 {
		process["pid"] = value
	}
	if uid != "" {
		process["uid"] = uid
	}
	if len(process) == 0 {
		return nil
	}
	if file := winFile(image); file != nil {
		process["file"] = file
	}
	return process
}

func winFile(text string) map[string]any {
	name := text[strings.LastIndexAny(text, "/\\")+1:]
	if name == "" || name == "." || name == ".." {
		return nil
	}
	return map[string]any{"name": name, "path": text, "type_id": 1}
}

func winEndpoint(ip, port any) map[string]any {
	addr, err := netip.ParseAddr(winText(ip))
	if err != nil || addr.Zone() != "" {
		return nil
	}
	result := map[string]any{"ip": addr.String()}
	if value, ok := winUint(port); ok && value <= 65535 {
		result["port"] = value
	}
	return result
}

func windowsTime(value any) (claimed, native string, precision time.Duration) {
	number, numeric := value.(json.Number)
	if !numeric {
		text := winText(value)
		return text, "", nativeTimestampPrecision(text)
	}
	native = number.String()
	whole, fraction, _ := strings.Cut(native, ".")
	seconds, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || seconds < 0 || seconds > 253402300799 || len(fraction) > 9 {
		return "", native, 0
	}
	nanoseconds := int64(0)
	precision = time.Second
	for i := range len(fraction) {
		digit := fraction[i]
		if digit < '0' || digit > '9' {
			return "", native, 0
		}
		precision /= 10
		nanoseconds += int64(precision) * int64(digit-'0')
	}
	// Keep the native textual decimal and its precision, including zeros
	// after the decimal point. Analysis consumes RFC3339 in the time lane.
	return time.Unix(seconds, nanoseconds).UTC().Format(time.RFC3339Nano), native, precision
}

func nativeTimestampPrecision(text string) time.Duration {
	if len(text) < len("2006-01-02T15:04:05") {
		return 0
	}
	precision := time.Second
	const fractionalStart = len("2006-01-02T15:04:05.")
	if len(text) >= fractionalStart && text[fractionalStart-1] == '.' {
		for i := fractionalStart; i < len(text) && i < fractionalStart+9; i++ {
			if text[i] < '0' || text[i] > '9' {
				break
			}
			precision /= 10
		}
	}
	return precision
}
