package ocsf

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const (
	linuxSSHProfile = "brokered:linux-ssh"
	maxJournalKey   = 64
	maxAuditPending = 32
	maxAuditParts   = 64
	maxUnixSecond   = 253402300799 // Last second representable as RFC 3339.
)

var (
	journalField   = regexp.MustCompile(`^[A-Z_][A-Z_0-9]{0,63}$`)
	sshAuthMessage = regexp.MustCompile(`^(Accepted|Failed) (publickey|password|keyboard-interactive(?:/pam)?|hostbased|gssapi-with-mic|none) for (invalid user )?([^ ]{1,256}) from ([0-9A-Fa-f:.]{1,64}) port ([0-9]{1,5}) ssh2($|[: ].*)`)
	auditHeader    = regexp.MustCompile(`^(?:node=([A-Za-z0-9_.-]{1,253}) )?type=([A-Z][A-Z0-9_]{0,63}) msg=audit\(([0-9]{1,12})(?:\.([0-9]{1,9}))?:([0-9]{1,20})\):(?: |$)`)
	linuxNumeric   = regexp.MustCompile(`^[0-9]+$`)
)

var journalProjection = map[string]string{
	"__CURSOR": "journal_cursor", "__REALTIME_TIMESTAMP": "journal_realtime_usec",
	"__MONOTONIC_TIMESTAMP": "journal_monotonic_usec", "_BOOT_ID": "boot_id",
	"_SYSTEMD_UNIT": "systemd_unit", "_COMM": "process_name", "_PID": "pid",
	"SYSLOG_IDENTIFIER": "syslog_identifier", "SYSLOG_FACILITY": "syslog_facility",
}

type journalEntry struct {
	start   int64
	fields  int
	seen    map[string]bool
	values  map[string]string
	reason  analysis.CoverageReason
	omitted bool
}

// parseJournal uses the Journal Export Format, including binary fields whose
// length prefixes, rather than embedded newlines, determine their boundaries.
func parseJournal(p *normalizer, src io.ReaderAt, size int64) error {
	if p.input.Profile != linuxSSHProfile {
		p.skip(analysis.CoverageUnsupported)
		return nil
	}
	r := bufio.NewReaderSize(io.NewSectionReader(src, 0, size), maxStringBytes+maxJournalKey+2)
	var entry journalEntry
	var offset int64
	for offset < size {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		lineStart := offset
		line, length, err := readJournalLine(p.ctx, r)
		offset += length
		if err != nil {
			if errors.Is(err, io.EOF) {
				p.skip(analysis.CoverageMalformed)
				return nil
			}
			return err
		}
		if length == 1 {
			if entry.fields != 0 {
				if err := p.emitJournal(entry); err != nil {
					return err
				}
				entry = journalEntry{}
			}
			continue
		}
		if entry.fields == 0 {
			entry = journalEntry{start: lineStart, seen: make(map[string]bool), values: make(map[string]string)}
		}
		entry.fields++
		oversized := int64(len(line)) != length
		if !oversized {
			line = line[:len(line)-1]
		}
		name, value, textField := bytes.Cut(line, []byte{'='})
		if entry.fields > maxFields || offset-entry.start > maxRecordBytes || oversized || len(value) > maxStringBytes {
			entry.reason = analysis.CoverageLimit
		}
		if !journalField.Match(name) {
			// A damaged binary field has no trustworthy next-entry delimiter.
			if !textField {
				p.skip(journalReason(entry.reason, analysis.CoverageMalformed))
				return nil
			}
			entry.reason = journalReason(entry.reason, analysis.CoverageMalformed)
			continue
		}
		key := string(name)
		if textField {
			if entry.reason == "" && !journalText(value) {
				entry.reason = analysis.CoverageMalformed
			}
		} else {
			consumed, reason, err := discardJournalBinary(p.ctx, r, size-offset)
			offset += consumed
			if err != nil {
				return err
			}
			if reason != "" {
				p.skip(journalReason(entry.reason, reason))
				return nil
			}
			if consumed-9 > maxStringBytes || offset-entry.start > maxRecordBytes {
				entry.reason = analysis.CoverageLimit
			}
		}
		if entry.reason != "" {
			continue
		}
		if entry.seen[key] || !textField {
			// Duplicate values remain in custody and cannot drive classification.
			delete(entry.values, key)
			entry.omitted = true
		} else if _, projected := journalProjection[key]; projected || key == "MESSAGE" {
			entry.values[key] = string(value)
		} else {
			entry.omitted = true
		}
		entry.seen[key] = true
	}
	if entry.fields != 0 {
		p.skip(journalReason(entry.reason, analysis.CoverageMalformed))
	}
	return nil
}

func journalReason(current, fallback analysis.CoverageReason) analysis.CoverageReason {
	if current != "" {
		return current
	}
	return fallback
}

func readJournalLine(ctx context.Context, r *bufio.Reader) ([]byte, int64, error) {
	line, err := r.ReadSlice('\n')
	length := int64(len(line))
	if err != bufio.ErrBufferFull {
		return line, length, err
	}
	// Preserve enough to tell whether an oversized field is textual.
	prefix := bytes.Clone(line[:maxJournalKey+1])
	for err == bufio.ErrBufferFull {
		if err = ctx.Err(); err != nil {
			break
		}
		line, err = r.ReadSlice('\n')
		length += int64(len(line))
	}
	return prefix, length, err
}

func discardJournalBinary(ctx context.Context, r *bufio.Reader, remaining int64) (int64, analysis.CoverageReason, error) {
	var prefix [8]byte
	if remaining < 8 {
		return 0, analysis.CoverageMalformed, nil
	}
	if n, err := io.ReadFull(r, prefix[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return int64(n), analysis.CoverageMalformed, nil
		}
		return int64(n), "", err
	}
	length := binary.LittleEndian.Uint64(prefix[:])
	if remaining < 9 || length > uint64(remaining-9) {
		if length > maxStringBytes {
			return 8, analysis.CoverageLimit, nil
		}
		return 8, analysis.CoverageMalformed, nil
	}
	var read int64 = 8
	for length > 0 {
		if err := ctx.Err(); err != nil {
			return read, "", err
		}
		n, err := r.Discard(int(min(length, 32<<10)))
		read += int64(n)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return read, analysis.CoverageMalformed, nil
			}
			return read, "", err
		}
		length -= uint64(n)
	}
	end, err := r.ReadByte()
	if err != nil && !errors.Is(err, io.EOF) {
		return read, "", err
	}
	if end != '\n' {
		return read, analysis.CoverageMalformed, nil
	}
	return read + 1, "", nil
}

func journalText(value []byte) bool {
	return utf8.Valid(value) && !strings.ContainsFunc(string(value), func(r rune) bool {
		return r != '\t' && unicode.IsControl(r)
	})
}

func (p *normalizer) emitJournal(entry journalEntry) error {
	if entry.reason != "" {
		p.skip(entry.reason)
		return nil
	}
	r := record{locator: offsetLocator(entry.start), basis: "journal_realtime", precision: time.Microsecond, fields: make(map[string]string)}
	for key, field := range journalProjection {
		if value := entry.values[key]; value != "" {
			r.fields[field] = value
		}
	}
	if stamp := entry.values["__REALTIME_TIMESTAMP"]; stamp != "" {
		if micros, ok := linuxInteger(stamp, maxUnixSecond*1000000+999999); ok {
			r.nativeTime = stamp
			r.claimed = time.UnixMicro(micros).UTC().Format(time.RFC3339Nano)
		}
	}
	if entry.omitted {
		r.losses = append(r.losses, analysis.CoveragePrecision)
	}
	message := entry.values["MESSAGE"]
	if entry.values["_SYSTEMD_UNIT"] == "sshd.service" && sshdIdentity(entry.values["_COMM"]) && sshdIdentity(entry.values["SYSLOG_IDENTIFIER"]) {
		m := sshAuthMessage.FindStringSubmatch(message)
		if m != nil && !(m[1] == "Accepted" && m[3] != "") {
			addr, addrErr := netip.ParseAddr(m[5])
			port, portOK := linuxInteger(m[6], 65535)
			if addrErr == nil && portOK && port != 0 {
				mapLinuxAuth(&r, m[4], m[1] == "Accepted", addr.String(), port)
				r.fields["auth_method"] = m[2]
			}
		}
	}
	if message != "" {
		// Project only the reviewed SSH fields; the native message may carry secrets.
		r.losses = append(r.losses, analysis.CoveragePolicy)
	}
	return p.emit(r)
}

func sshdIdentity(value string) bool {
	return value == "sshd" || value == "sshd-session"
}

func mapLinuxAuth(r *record, user string, success bool, address string, port int64) {
	r.class, r.category, r.activity = 3002, 3, 1
	status, label := 2, "failure"
	if success {
		status, label = 1, "success"
	}
	r.fields["user_name"], r.fields["status"] = user, label
	r.objects = map[string]any{"user": map[string]any{"name": user}, "service": map[string]any{"name": "sshd"}, "status_id": status}
	if address != "" {
		r.fields["src_ip"] = address
		endpoint := map[string]any{"ip": address}
		if port != 0 {
			endpoint["port"] = port
		}
		r.objects["src_endpoint"] = endpoint
		r.objects["is_remote"] = true
	}
}

func linuxInteger(s string, maxValue int64) (int64, bool) {
	if len(s) > 20 || !linuxNumeric.MatchString(s) {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n <= maxValue
}

func parseLinuxState(p *normalizer, src io.ReaderAt, size int64) error {
	if p.input.Profile != linuxSSHProfile {
		p.skip(analysis.CoverageUnsupported)
		return nil
	}
	return p.records(src, size, func(offset int64, line []byte) error {
		kind, rest, ok := strings.Cut(string(line), "\t")
		key, value, found := strings.Cut(rest, "\t")
		if len(kind) > maxStringBytes || len(key) > maxStringBytes || len(value) > maxStringBytes {
			p.skip(analysis.CoverageLimit)
			return nil
		}
		if !ok || !found || key == "" || value == "" || strings.Contains(value, "\t") || !journalText(line) {
			p.skip(analysis.CoverageMalformed)
			return nil
		}
		r := record{locator: offsetLocator(offset), claimed: p.input.Clock.Claimed, basis: "source_snapshot", fields: map[string]string{"time_lane": "observation", "resource_type": kind}}
		switch kind {
		case "process":
			pid, good := linuxInteger(key, 1<<31-1)
			if !good || pid == 0 {
				p.skip(analysis.CoverageMalformed)
				return nil
			}
			r.class, r.category, r.activity = 5015, 5, 1
			r.fields["process_name"], r.fields["pid"] = value, key
			r.objects = map[string]any{"process": map[string]any{"name": value, "pid": pid}, "query_result_id": 1}
		case "service":
			r.fields["service_name"], r.fields["service_state"] = key, value
			if value == "active" {
				r.class, r.category, r.activity = 5016, 5, 1
				r.objects = map[string]any{"service": map[string]any{"name": key}, "query_result_id": 1}
			}
		default:
			p.skip(analysis.CoverageUnsupported)
			return nil
		}
		return p.emit(r)
	})
}

type auditRecord struct {
	serial, nativeTime, claimed, kind, node string
	precision                               time.Duration
	attrs                                   map[string]string
}

type auditGroup struct {
	first               auditRecord
	positions           []int64
	bytes               int
	invalid             analysis.CoverageReason
	syscall, exec, auth map[string]string
	authKind            string
	closed              bool
}

// Linux audit records for one event can be interleaved. A bounded pending
// window preserves constituent offsets and prevents a partial group from
// being classified as an audited launch.
func parseAudit(p *normalizer, src io.ReaderAt, size int64) error {
	if p.input.Profile != linuxSSHProfile {
		p.skip(analysis.CoverageUnsupported)
		return nil
	}
	pending := make(map[string]*auditGroup)
	order := make([]string, 0, maxAuditPending)
	skipped := p.coverage.Skipped
	invalidatePending := func() {
		if p.coverage.Skipped != skipped {
			for _, group := range pending {
				group.invalid = journalReason(group.invalid, analysis.CoverageMalformed)
			}
			skipped = p.coverage.Skipped
		}
	}
	finish := func(key string) error {
		group := pending[key]
		delete(pending, key)
		for i := range order {
			if order[i] == key {
				copy(order[i:], order[i+1:])
				order[len(order)-1] = ""
				order = order[:len(order)-1]
				break
			}
		}
		err := p.emitAudit(group)
		skipped = p.coverage.Skipped
		return err
	}
	err := p.records(src, size, func(offset int64, line []byte) error {
		invalidatePending()
		row, reason := readAuditRecord(line)
		if row.serial == "" {
			p.skip(reason)
			invalidatePending()
			return nil
		}
		key := row.node + " " + row.nativeTime + ":" + row.serial
		group, exists := pending[key]
		if !exists {
			if row.kind == "EOE" {
				p.skip(analysis.CoverageMalformed)
				skipped = p.coverage.Skipped
				return nil
			}
			if len(order) == maxAuditPending {
				// The oldest unfinished group can contain future constituents.
				// Discard its typed interpretation and record the window limit.
				p.gap(analysis.CoverageLimit)
				if err := finish(order[0]); err != nil {
					return err
				}
			}
			group = &auditGroup{first: row}
			group.first.attrs = nil
			pending[key] = group
			order = append(order, key)
		}
		group.add(row, offset, len(line), reason)
		if row.kind == "EOE" {
			group.closed = true
			return finish(key)
		}
		return nil
	})
	if err != nil {
		return err
	}
	invalidatePending()
	for len(order) != 0 {
		if err := finish(order[0]); err != nil {
			return err
		}
	}
	return nil
}

func readAuditRecord(line []byte) (auditRecord, analysis.CoverageReason) {
	if !journalText(line) {
		return auditRecord{}, analysis.CoverageMalformed
	}
	text := string(line)
	m := auditHeader.FindStringSubmatch(text)
	if m == nil {
		return auditRecord{}, analysis.CoverageMalformed
	}
	seconds, ok := linuxInteger(m[3], maxUnixSecond)
	if !ok {
		return auditRecord{}, analysis.CoverageMalformed
	}
	if _, err := strconv.ParseUint(m[5], 10, 64); err != nil {
		return auditRecord{}, analysis.CoverageMalformed
	}
	r := auditRecord{node: m[1], kind: m[2], nativeTime: m[3], serial: m[5], precision: time.Second}
	var nanos int64
	if m[4] != "" {
		r.nativeTime += "." + m[4]
		fraction, _ := strconv.ParseInt(m[4], 10, 64)
		for range len(m[4]) {
			r.precision /= 10
		}
		nanos = fraction * int64(r.precision)
	}
	r.claimed = time.Unix(seconds, nanos).UTC().Format(time.RFC3339Nano)
	attrs := make(map[string]string)
	fields := 0
	reason := auditAttributes(text[len(m[0]):], attrs, &fields, false)
	r.attrs = attrs
	return r, reason
}

// auditAttributes accepts the outer audit key/value fields and one quoted
// nested authentication field set. Other quoted data stays a scalar.
func auditAttributes(text string, attrs map[string]string, fields *int, nested bool) analysis.CoverageReason {
	for text = strings.TrimSpace(text); text != ""; text = strings.TrimSpace(text) {
		key, rest, ok := strings.Cut(text, "=")
		if !ok || key == "" || len(key) > maxJournalKey || strings.ContainsAny(key, " \t'\"") {
			return analysis.CoverageMalformed
		}
		*fields = *fields + 1
		if *fields > maxFields {
			return analysis.CoverageLimit
		}
		value, remaining, ok := auditValue(rest)
		if !ok {
			return analysis.CoverageMalformed
		}
		if len(value) > maxStringBytes {
			return analysis.CoverageLimit
		}
		if _, duplicate := attrs[key]; duplicate {
			return analysis.CoverageMalformed
		}
		if key == "msg" && !nested && strings.HasPrefix(rest, "'") {
			if reason := auditAttributes(value, attrs, fields, true); reason != "" {
				return reason
			}
		}
		attrs[key] = value
		text = remaining
	}
	return ""
}

func auditValue(rest string) (value, remaining string, ok bool) {
	if rest == "" {
		return "", "", true
	}
	if quote := rest[0]; quote == '"' || quote == '\'' {
		if at := strings.IndexByte(rest[1:], quote); at >= 0 {
			remaining = rest[at+2:]
			if remaining == "" || remaining[0] == ' ' || remaining[0] == '\t' {
				return rest[1 : at+1], remaining, true
			}
		}
		return "", "", false
	}
	if end := strings.IndexAny(rest, " \t"); end >= 0 {
		return rest[:end], rest[end:], true
	}
	return rest, "", true
}

func (g *auditGroup) add(row auditRecord, offset int64, size int, reason analysis.CoverageReason) {
	if g.invalid != "" {
		return
	}
	if reason != "" {
		g.invalid = reason
		return
	}
	g.bytes += size + 1
	if g.bytes > maxRecordBytes || len(g.positions) == maxAuditParts {
		g.invalid = analysis.CoverageLimit
		return
	}
	g.positions = append(g.positions, offset)
	switch row.kind {
	case "SYSCALL":
		if g.syscall != nil {
			g.invalid = analysis.CoverageMalformed
		}
		g.syscall = row.attrs
	case "EXECVE":
		if g.exec == nil {
			g.exec = row.attrs
		}
	case "USER_AUTH", "USER_LOGIN":
		if g.auth != nil {
			g.invalid = analysis.CoverageMalformed
		}
		g.auth, g.authKind = row.attrs, row.kind
	}
}

func (p *normalizer) emitAudit(g *auditGroup) error {
	if g.invalid != "" {
		p.skip(g.invalid)
		return nil
	}
	r := record{locator: offsetLocator(g.positions[0]), claimed: g.first.claimed, nativeTime: g.first.nativeTime,
		basis: "audit_realtime", precision: g.first.precision, fields: map[string]string{
			"audit_serial": g.first.serial, "audit_type": g.first.kind, "audit_time": g.first.nativeTime,
		}, losses: []analysis.CoverageReason{analysis.CoveragePolicy}}
	offsets := make([]string, 0, len(g.positions))
	for _, offset := range g.positions {
		offsets = append(offsets, strconv.FormatInt(offset, 10))
	}
	r.fields["audit_member_offsets"] = strings.Join(offsets, ",")
	if g.first.node != "" {
		r.fields["audit_node"] = g.first.node
	}
	for _, key := range []string{"arch", "syscall", "success", "exit", "boot_id"} {
		if value := g.syscall[key]; value != "" {
			r.fields["audit_"+key] = value
		}
	}
	if g.syscall != nil || g.exec != nil {
		if !g.closed || g.syscall == nil || g.exec == nil {
			r.losses = append(r.losses, analysis.CoverageSourceGap)
			p.gap(analysis.CoverageSourceGap)
		} else {
			mapAuditLaunch(&r, g.syscall, g.exec, p.input.SourceID)
		}
	} else if g.auth != nil {
		mapAuditAuth(&r, g.auth)
		r.fields["audit_type"] = g.authKind
	}
	return p.emit(r)
}

func mapAuditAuth(r *record, auth map[string]string) {
	user, outcome := auth["acct"], auth["res"]
	program := auth["exe"]
	if (program != "/usr/sbin/sshd" && program != "/usr/lib/openssh/sshd-session" && program != "/usr/libexec/openssh/sshd-session") ||
		user == "" || user == "?" || user == "(unknown)" || (outcome != "success" && outcome != "failed") {
		return
	}
	var remote string
	if addr, err := netip.ParseAddr(auth["addr"]); err == nil && addr.Zone() == "" {
		remote = addr.String()
	}
	mapLinuxAuth(r, user, outcome == "success", remote, 0)
}

func mapAuditLaunch(r *record, syscall, exec map[string]string, source string) {
	pid, pidOK := linuxInteger(syscall["pid"], 1<<31-1)
	uid, uidOK := linuxInteger(syscall["uid"], 1<<32-2)
	argc, argcOK := linuxInteger(exec["argc"], 1<<31-1)
	if !pidOK || pid == 0 || !uidOK || !argcOK || argc == 0 || syscall["success"] != "yes" || syscall["exit"] != "0" ||
		syscall["comm"] == "" || !strings.HasPrefix(syscall["exe"], "/") || !auditExecSyscall(syscall["arch"], syscall["syscall"]) {
		return
	}
	r.class, r.category, r.activity = 1007, 1, 1
	r.fields["process_name"], r.fields["pid"] = syscall["comm"], syscall["pid"]
	r.objects = map[string]any{
		"status_id": 1, "device": map[string]any{"uid": source},
		"actor":   map[string]any{"user": map[string]any{"uid": strconv.FormatInt(uid, 10)}},
		"process": map[string]any{"pid": pid, "name": syscall["comm"], "path": syscall["exe"]},
	}
}

func auditExecSyscall(arch, syscall string) bool {
	switch arch {
	case "c000003e": // x86-64
		return syscall == "59" || syscall == "322"
	case "40000003": // x86
		return syscall == "11" || syscall == "358"
	case "c00000b7": // AArch64
		return syscall == "221" || syscall == "281"
	default:
		return false
	}
}
