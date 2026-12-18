package launcher

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The launcher is built independently of the ledger. The real restore test
// checks this contract against the embedded migrations. An archive must have
// exactly one COPY block for every table, including those that are empty.
const restoreSchemaVersion = 53

const restoreTables = `
agent_authorities agent_epochs agent_exercises agent_handoffs agent_notes agent_permits
agent_runs agent_steps agent_tree_jobs agent_tree_pins agent_tree_results agent_turn_audit
agent_workers analysis_case_queue analysis_custody analysis_intents analysis_policies
analysis_queue_limits analysis_readers analysis_revisions analysis_sources audit_log
brief_audiences brief_claims brief_clock_choices brief_deadlines brief_decisions
brief_delivery brief_judgements brief_previews brief_records brief_releases brief_schedules
brief_slots brief_sources brief_triggers brief_visibility brief_work brokered_artifacts
brokered_audit brokered_checkpoints brokered_download_permissions brokered_execution
brokered_objects brokered_outcomes brokered_rotation brokered_sessions case_events cases
collection_files collections containment_admission_profiles containment_admissions containment_audit
containment_audit_head
containment_clearance_audit containment_clearances containment_control containment_decisions
containment_delegations containment_dispatch_receipts containment_dispatches
containment_endpoints containment_grants containment_inventory containment_jobs
containment_members containment_observation_evidence containment_observations containment_observers
containment_parents containment_rearms containment_recovery_receipts containment_release_proofs containment_release_proposals
containment_refusal_counts containment_requests containment_reviews
containment_stop_events containment_stop_operators containment_stop_state containment_targets
custody_events custody_grants detection_match_keys
detection_runs edge_sources edges endpoints entities evidence finding_entities
finding_evidence finding_occurrences findings graph_assertions graph_current graph_events
graph_revisions identity_claims identity_lineage identity_merges identity_reversals jobs
lake_detection_legacy_refs lake_detection_receipts lake_detection_rules lake_generations
lake_segments ledger_meta login_links operators reach_cases reach_decisions
reach_import_sources reach_memberships reach_requests reach_restore_cancellations
reach_staged_imports reach_targets schema_migrations service_health sessions
`

var (
	errRestoreRefused = errors.New("The backup was refused")
	errRestoreSchema  = fmt.Errorf("unsupported or unknown ledger schema version: this release requires exactly migrations 1 through %d", restoreSchemaVersion)
	errRestoreRows    = fmt.Errorf("the database archive contains data outside the Fartex backup format for schema version %d", restoreSchemaVersion)
	copyHeader        = regexp.MustCompile(`^COPY public\.([a-z_][a-z_0-9]*) \([a-z_][a-z_0-9]*(, [a-z_][a-z_0-9]*)*\) FROM stdin;$`)
)

// Only the freshly migrated catalog supplies commands. Skip stored generated
// columns just as pg_dump does. Require the actual installed images to have
// applied the release's migrations before loading any data.
var restoreColumnsQuery = fmt.Sprintf(`
SELECT format('COPY public.%%I (%%s) FROM stdin;', c.relname,
              string_agg(quote_ident(a.attname), ', ' ORDER BY a.attnum))
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid
WHERE c.relnamespace = 'public'::regnamespace AND c.relkind = 'r'
  AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = ''
  AND (SELECT array_agg(version ORDER BY version) FROM public.schema_migrations)
      = ARRAY(SELECT generate_series(1, %d))
GROUP BY c.relname`, restoreSchemaVersion)

func (l *Launcher) loadLedgerRows(ctx context.Context, home string, dump *os.File) error {
	args := []string{"exec", "-T", "ledger", "psql", "-X", "-w", "-U", "fartex", "-d", "fartex", "-v", "ON_ERROR_STOP=1"}
	result := l.compose(ctx, home, append(args, "-At", "-c", restoreColumnsQuery)...)
	if !result.ok() || result.stdout == "" {
		return errors.New("the shipped ledger schema version or columns could not be verified")
	}
	commands := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(result.stdout), "\n") {
		match := copyHeader.FindStringSubmatch(line)
		if match == nil || commands[match[1]] != "" {
			return errors.New("unexpected table layout in the shipped ledger")
		}
		commands[match[1]] = line
	}
	if len(commands) != len(strings.Fields(restoreTables)) {
		return errors.New("the installed ledger table set differs from the shipped release")
	}

	// Stream a second extraction rather than writing another copy of private
	// data to disk. No COMMIT is sent unless the entire extraction succeeds.
	reader, writer := io.Pipe()
	done := make(chan commandResult, 1)
	go func() {
		result := l.streamCommand(ctx, reader, io.Discard, l.composeArgs(home, args...)...)
		reader.Close()
		done <- result
	}()
	_, err := io.WriteString(writer, beginRestoreSQL)
	if err == nil {
		err = l.extractRows(ctx, home, dump, commands, writer)
	}
	if err == nil {
		_, err = io.WriteString(writer, finishRestoreSQL)
	}
	writer.Close()
	if result := <-done; !result.ok() || errors.Is(err, io.ErrClosedPipe) {
		// PostgreSQL diagnostics may contain private values from rejected rows.
		return errors.New("the ledger row load or approval cancellation failed")
	}
	return err
}

// pg_restore runs offline only. Its output is untrusted even for a signed
// backup. Both passes use the same parser and never forward its SQL to psql.
func (l *Launcher) extractRows(ctx context.Context, home string, dump *os.File, commands map[string]string, dst io.Writer) error {
	if _, err := dump.Seek(0, io.SeekStart); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	reader, writer := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		result := l.streamCommand(ctx, dump, writer, l.composeArgs(home, "exec", "-T", "ledger", "pg_restore",
			"--data-only", "--no-owner", "--no-privileges", "--file=-")...)
		if !result.ok() {
			writer.CloseWithError(errors.New("the ledger archive could not be decoded"))
			return
		}
		writer.Close()
	}()
	err := readDumpRows(reader, commands, dst)
	reader.Close()
	cancel()
	<-done
	return err
}

func readDumpRows(reader io.Reader, commands map[string]string, dst io.Writer) error {
	pending := make(map[string]bool)
	for _, table := range strings.Fields(restoreTables) {
		pending[table] = true
	}
	var versions [restoreSchemaVersion + 1]bool
	var table string
	var columns int
	out := bufio.NewWriter(dst)
	lines := bufio.NewScanner(reader)
	// Bound memory even for a compressed archive with no line terminators.
	// Evidence and lake objects are streamed separately from these text rows.
	lines.Buffer(make([]byte, 64<<10), 128<<20)
	// Preserve CR for rejection, including immediately before LF.
	lines.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) != 0 {
			return 0, nil, errRestoreRows
		}
		return 0, nil, nil
	})
	for lines.Scan() {
		row := lines.Bytes()
		if table == "" {
			// Ignore all non-COPY archive material, including sequence SQL,
			// settings, comments and psql directives.
			if !bytes.HasPrefix(row, []byte("COPY ")) {
				continue
			}
			if len(row) > 32<<10 {
				return errRestoreRows
			}
			header := string(row)
			match := copyHeader.FindStringSubmatch(header)
			if match == nil || !pending[match[1]] {
				return errRestoreRows
			}
			table = match[1]
			delete(pending, table)
			columns = strings.Count(header, ",") + 1
			if table == "schema_migrations" {
				if header != "COPY public.schema_migrations (version, applied_at) FROM stdin;" {
					return errRestoreSchema
				}
			} else if commands != nil {
				if commands[table] != header {
					return errRestoreRows
				}
				if _, err := out.WriteString(commands[table] + "\n"); err != nil {
					return err
				}
			}
			continue
		}
		if bytes.Equal(row, []byte("\\.")) {
			if table != "schema_migrations" && commands != nil {
				if _, err := out.WriteString("\\.\n"); err != nil {
					return err
				}
			}
			table = ""
			continue
		}
		if !plainCopyRow(row, columns) {
			return errRestoreRows
		}
		if table == "schema_migrations" {
			version, _, _ := bytes.Cut(row, []byte{'\t'})
			v, err := strconv.Atoi(string(version))
			if err != nil || v < 1 || v > restoreSchemaVersion || versions[v] || strconv.Itoa(v) != string(version) {
				return errRestoreSchema
			}
			versions[v] = true
		} else if commands != nil {
			if _, err := out.Write(row); err != nil {
				return err
			}
			if err := out.WriteByte('\n'); err != nil {
				return err
			}
		}
	}
	if errors.Is(lines.Err(), bufio.ErrTooLong) {
		return errors.New("a ledger COPY line exceeds the 128 MiB restore limit")
	}
	if lines.Err() != nil || table != "" {
		return errors.New("the ledger archive is incomplete or contains an unsupported row")
	}
	for _, recorded := range versions[1:] {
		if !recorded {
			return errRestoreSchema
		}
	}
	if len(pending) != 0 {
		return errRestoreRows
	}
	return out.Flush()
}

// pg_dump text COPY emits one physical line per row. Only its canonical
// escapes are accepted. A raw CR, NUL, dangling backslash or embedded end
// marker could change where psql or the server thinks COPY input ends.
func plainCopyRow(row []byte, columns int) bool {
	if !utf8.Valid(row) {
		return false
	}
	for i := 0; i < len(row); i++ {
		switch row[i] {
		case '\r', '\n', 0:
			return false
		case '\t':
			columns--
		case '\\':
			i++
			if i == len(row) {
				return false
			}
			switch row[i] {
			case '\\', 'b', 'f', 'n', 'r', 't', 'v':
			case 'N':
				if (i > 1 && row[i-2] != '\t') || (i+1 < len(row) && row[i+1] != '\t') {
					return false
				}
			default:
				return false
			}
		}
	}
	return columns == 1
}
