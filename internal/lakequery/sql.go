package lakequery

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

type OpenDatabase func() (*sql.DB, error)

// SQLRunner owns the in-memory database and fixed statements. The executable
// supplies the native connector.
type SQLRunner struct{ Open OpenDatabase }

const checkedMetadataSQL = `
	SELECT file_name, num_rows
	FROM parquet_file_metadata(string_split($1::VARCHAR, chr(10)))`

const checkedFooterSQL = `
	SELECT file_name, value
	FROM parquet_kv_metadata(string_split($1::VARCHAR, chr(10)))
	WHERE key = CAST('fartex.segment.v1' AS BLOB)`

const selectEventSQL = `
	SELECT filename, event_id, case_id, evidence_id, source_id, source_sha256, source_size,
		source_format, source_locator, parser_version, schema_version, mapping_version, class_uid,
		claimed_time, time_zone, clock_basis, epoch_us(best_utc), best_utc_submicro_ns,
		epoch_us(earliest_utc), earliest_utc_submicro_ns, epoch_us(latest_utc), latest_utc_submicro_ns,
		epoch_us(observed_at), observed_at_submicro_ns, epoch_us(ingested_at), ingested_at_submicro_ns,
		precision_ns, fields_json, ocsf_json`

const searchSourceSQL = `
	WITH source AS (
		SELECT *, earliest_utc IS NOT NULL AND latest_utc IS NOT NULL AS has_bounds
		FROM read_parquet(string_split($1::VARCHAR, chr(10)), filename = true, hive_partitioning = false)
	)`

const searchFilterSQL = `
	FROM source
	WHERE case_id = $2::VARCHAR
	AND (($3::BOOLEAN AND NOT has_bounds)
		OR (has_bounds
			AND ($4::BIGINT IS NULL OR latest_utc > CAST(make_timestamp($4::BIGINT) AS TIMESTAMPTZ)
				OR (latest_utc = CAST(make_timestamp($4::BIGINT) AS TIMESTAMPTZ) AND latest_utc_submicro_ns >= $5::INTEGER))
			AND ($6::BIGINT IS NULL OR earliest_utc < CAST(make_timestamp($6::BIGINT) AS TIMESTAMPTZ)
				OR (earliest_utc = CAST(make_timestamp($6::BIGINT) AS TIMESTAMPTZ) AND earliest_utc_submicro_ns <= $7::INTEGER))))
	AND CASE $8::VARCHAR
		WHEN '' THEN true
		WHEN 'source_id' THEN source_id = $9::VARCHAR
		WHEN 'event_id' THEN event_id = $9::VARCHAR
		WHEN 'evidence_id' THEN evidence_id = $9::VARCHAR
		WHEN 'source_format' THEN source_format = $9::VARCHAR
		WHEN 'mapping_version' THEN mapping_version = $9::VARCHAR
		WHEN 'parser_version' THEN parser_version = $9::VARCHAR
		WHEN 'schema_version' THEN schema_version = $9::VARCHAR
		ELSE false END
	AND ($10::VARCHAR = '' OR (contains(fields_json, $10::VARCHAR) AND regexp_matches(fields_json, $11::VARCHAR)))`

const countMatchesSQL = searchSourceSQL + " SELECT count(*)" + searchFilterSQL

const searchSQL = searchSourceSQL + selectEventSQL + searchFilterSQL + `
	AND ($12::VARCHAR = ''
		OR (NOT has_bounds AND ($13::BIGINT IS NOT NULL OR event_id > $12::VARCHAR))
		OR (has_bounds AND $13::BIGINT IS NOT NULL AND (
			best_utc > CAST(make_timestamp($13::BIGINT) AS TIMESTAMPTZ)
			OR (best_utc = CAST(make_timestamp($13::BIGINT) AS TIMESTAMPTZ) AND (
				best_utc_submicro_ns > $14::INTEGER OR (best_utc_submicro_ns = $14::INTEGER AND event_id > $12::VARCHAR))))))
	ORDER BY CASE WHEN has_bounds THEN best_utc END ASC NULLS LAST,
		CASE WHEN has_bounds THEN best_utc_submicro_ns END ASC NULLS LAST, event_id
	LIMIT $15::BIGINT`

// Search runs in the worker's per-request process over the private stage.
func (r SQLRunner) Search(ctx context.Context, dir string, req EngineRequest, segments []analysis.Segment) ([]analysis.Event, error) {
	if len(segments) == 0 {
		return nil, nil
	}
	if !safeStageDir(dir) {
		return nil, ErrUnavailable
	}
	paths := make([]string, 0, len(segments))
	allowed := make(map[string]analysis.Segment, len(segments))
	for _, s := range segments {
		s.StorageKey = stageName(s)
		if s.Validate() != nil {
			return nil, ErrSegment
		}
		path := filepath.Join(dir, s.StorageKey)
		paths = append(paths, path)
		allowed[path] = s
	}
	db, err := r.Open()
	if err != nil {
		return nil, ErrUnavailable
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer conn.Close()
	if err := lockDatabase(ctx, conn, dir, paths); err != nil {
		return nil, err
	}
	list := strings.Join(paths, "\n")
	if err := verifyStagedMetadata(ctx, conn, list, allowed); err != nil {
		return nil, err
	}
	var rows *sql.Rows
	if req.Rule != nil {
		rows, err = ruleRows(ctx, conn, req, list)
	} else {
		rows, err = searchRows(ctx, conn, req, list)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	results := make([]analysis.Event, 0, req.Query.Limit+1)
	remaining := req.MaxResponseBytes
	if req.Rule != nil {
		req.ruleResult.Segments = make(map[string]string)
	}
	for rows.Next() {
		e, path, err := readEventRow(rows)
		if err != nil {
			if s, ok := allowed[path]; ok {
				return nil, &segmentFailure{id: s.ID}
			}
			return nil, err
		}
		s, ok := allowed[path]
		if !ok || !matchesSegment(e, s) || e.Validate() != nil || !matchesQuery(e, req.Query) {
			return nil, &segmentFailure{id: s.ID}
		}
		body, err := json.Marshal(e)
		if err != nil {
			return nil, &segmentFailure{id: s.ID}
		}
		remaining -= len(body) + 1
		if remaining < 0 || len(results) > req.Query.Limit {
			return nil, ErrLimit
		}
		if req.Rule != nil {
			req.ruleResult.Segments[e.ID] = s.ID
		}
		results = append(results, e)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	if req.TotalMatches != nil {
		*req.TotalMatches = uint64(len(results))
		// Only a lookahead row leaves the exact count unknown. Aggregate
		// over the same verified stage without materializing more events.
		if len(results) > req.Query.Limit {
			if err := conn.QueryRowContext(ctx, countMatchesSQL, filterArgs(req, list)...).Scan(req.TotalMatches); err != nil {
				return nil, ErrUnavailable
			}
		}
	}
	return results, nil
}

func filterArgs(req EngineRequest, list string) []any {
	from, fromNS := instantParts(req.Query.From)
	to, toNS := instantParts(req.Query.To)
	literal, pattern := messagePattern(req.Query.Contains)
	return []any{list, req.CaseID, req.Query.IncludeUnknown, from, fromNS, to, toNS,
		req.Query.EqualField, req.Query.EqualValue, literal, pattern}
}

func searchRows(ctx context.Context, conn *sql.Conn, req EngineRequest, list string) (*sql.Rows, error) {
	after, afterNS := instantParts(req.After.UTC)
	args := append(filterArgs(req, list), req.After.ID, after, afterNS, int64(req.Query.Limit+1))
	rows, err := conn.QueryContext(ctx, searchSQL, args...)
	if err != nil {
		return nil, ErrUnavailable
	}
	return rows, nil
}

func instantParts(t *time.Time) (any, int64) {
	if t == nil {
		return nil, 0
	}
	return t.UnixMicro(), int64(t.Nanosecond() % 1000)
}

// Match the canonical JSON encoding of the literal at token boundaries in
// the approved message value. This keeps a backslash-n distinct from newline.
func messagePattern(value string) (string, string) {
	if value == "" {
		return "", ""
	}
	encoded, _ := json.Marshal(value)
	literal := string(encoded[1 : len(encoded)-1])
	const jsonChar = `(?:[^"\\]|\\(?:u[0-9a-f]{4}|[^u]))`
	return literal, `(?:^\{|,)"message":"` + jsonChar + "*" + regexp.QuoteMeta(literal) + jsonChar + `*"(?:,|\}$)`
}

func safeStageDir(dir string) bool {
	return filepath.IsAbs(dir) && !strings.ContainsAny(dir, "\x00\r\n[]*?\\")
}

func sqlString(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

func lockDatabase(ctx context.Context, conn *sql.Conn, dir string, paths []string) error {
	spill := filepath.Join(dir, "spill")
	if err := os.MkdirAll(spill, 0700); err != nil {
		return ErrUnavailable
	}
	quoted := make([]string, 0, len(paths))
	for _, path := range paths {
		if filepath.Dir(path) != dir {
			return ErrSegment
		}
		quoted = append(quoted, sqlString(path))
	}
	// DuckDB's SET syntax does not bind parameters; only locally generated
	// staging paths and fixed settings enter these initialization statements.
	for i, command := range []string{
		"SET threads=1",
		"SET memory_limit='320MiB'",
		"SET temp_directory=" + sqlString(spill),
		"SET max_temp_directory_size='48MiB'",
		"SET home_directory=" + sqlString(dir),
		"SET autoload_known_extensions=false",
		"SET autoinstall_known_extensions=false",
		"SET allow_unsigned_extensions=false",
		"SET allow_community_extensions=false",
		"SET allow_persistent_secrets=false",
		"SET allowed_paths=[" + strings.Join(quoted, ",") + "]",
		"SET enable_external_access=false",
		"SET lock_configuration=true",
	} {
		if _, err := conn.ExecContext(ctx, command); err != nil {
			return fmt.Errorf("%w: initialize configuration setting %d", ErrUnavailable, i+1)
		}
	}
	return nil
}

func verifyStagedMetadata(ctx context.Context, conn *sql.Conn, list string, allowed map[string]analysis.Segment) error {
	meta, err := conn.QueryContext(ctx, checkedMetadataSQL, list)
	if err != nil {
		return ErrSegment
	}
	seen := make(map[string]bool, len(allowed))
	for meta.Next() {
		var path string
		var rows int64
		if err := meta.Scan(&path, &rows); err != nil {
			meta.Close()
			return ErrSegment
		}
		s, ok := allowed[path]
		if !ok || seen[path] || rows != s.Rows {
			meta.Close()
			return &segmentFailure{id: s.ID}
		}
		seen[path] = true
	}
	meta.Close()
	if meta.Err() != nil || len(seen) != len(allowed) {
		return ErrSegment
	}
	footer, err := conn.QueryContext(ctx, checkedFooterSQL, list)
	if err != nil {
		return ErrSegment
	}
	defer footer.Close()
	clear(seen)
	for footer.Next() {
		var path string
		var data []byte
		if err := footer.Scan(&path, &data); err != nil {
			return ErrSegment
		}
		s, ok := allowed[path]
		id := s.ID
		s.SHA256, s.StorageKey, s.Bytes = "", "", 0
		expected, err := json.Marshal(s)
		if !ok || seen[path] || err != nil || string(data) != string(expected) {
			return &segmentFailure{id: id}
		}
		seen[path] = true
	}
	if footer.Err() != nil || len(seen) != len(allowed) {
		return ErrSegment
	}
	return nil
}

type lakeStamp struct {
	micro, nano sql.NullInt64
}

func (s lakeStamp) instant() (*time.Time, bool) {
	if !s.micro.Valid || !s.nano.Valid {
		return nil, !s.micro.Valid && !s.nano.Valid
	}
	t := time.UnixMicro(s.micro.Int64).UTC().Add(time.Duration(s.nano.Int64))
	return &t, s.nano.Int64 >= 0 && s.nano.Int64 < 1000 && t.Year() >= 1 && t.Year() <= 9999
}

func readEventRow(rows *sql.Rows) (analysis.Event, string, error) {
	var e analysis.Event
	var path, fields string
	var ocsf sql.NullString
	var stamps [5]lakeStamp
	var precision int64
	if err := rows.Scan(&path, &e.ID, &e.Ref.CaseID, &e.Ref.EvidenceID, &e.SourceID, &e.Ref.SHA256, &e.Ref.Size,
		&e.Ref.Format, &e.Ref.Locator, &e.ParserVersion, &e.SchemaVersion, &e.MappingVersion, &e.ClassUID,
		&e.Time.Claimed, &e.Time.Zone, &e.Time.Basis, &stamps[0].micro, &stamps[0].nano,
		&stamps[1].micro, &stamps[1].nano, &stamps[2].micro, &stamps[2].nano, &stamps[3].micro, &stamps[3].nano,
		&stamps[4].micro, &stamps[4].nano, &precision, &fields, &ocsf); err != nil {
		return analysis.Event{}, path, ErrSegment
	}
	var times [5]*time.Time
	for i, stamp := range stamps {
		t, valid := stamp.instant()
		if !valid {
			return analysis.Event{}, path, ErrSegment
		}
		times[i] = t
	}
	e.Time.BestUTC, e.Time.EarliestUTC, e.Time.LatestUTC = times[0], times[1], times[2]
	if times[3] != nil {
		e.Time.ObservedAt = *times[3]
	}
	if times[4] != nil {
		e.Time.IngestedAt = *times[4]
	}
	e.Time.Precision = time.Duration(precision)
	if len(fields) > 1<<20 || json.Unmarshal([]byte(fields), &e.Fields) != nil ||
		len(e.Fields) > 512 || len(ocsf.String) > analysis.MaxOCSFBytes {
		return analysis.Event{}, path, ErrSegment
	}
	if ocsf.Valid {
		e.OCSF = json.RawMessage(ocsf.String)
	}
	return e, path, nil
}

// SelfTest runs the isolation probes against the same locked configuration as
// a staged search. It creates its own fixtures and uses fixed SQL.
func (r SQLRunner) SelfTest(ctx context.Context, tempRoot string) (map[string]any, error) {
	root, err := os.MkdirTemp(tempRoot, "query-self-test-")
	if err != nil {
		return nil, ErrUnavailable
	}
	defer os.RemoveAll(root)
	dir := filepath.Join(root, "stage")
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, ErrUnavailable
	}
	approved := filepath.Join(dir, "approved.parquet")
	unlisted := filepath.Join(dir, "unlisted.parquet")
	outside := filepath.Join(root, "outside.parquet")

	writer, err := r.Open()
	if err != nil {
		return nil, ErrUnavailable
	}
	_, writeErr := writer.ExecContext(ctx, "COPY (SELECT 1 AS n) TO "+sqlString(approved)+" (FORMAT PARQUET)")
	closeErr := writer.Close()
	if writeErr != nil || closeErr != nil {
		return nil, fmt.Errorf("%w: write fixture", ErrUnavailable)
	}
	fixture, err := os.ReadFile(approved)
	if err != nil {
		return nil, ErrUnavailable
	}
	if os.WriteFile(unlisted, fixture, 0600) != nil || os.WriteFile(outside, fixture, 0600) != nil {
		return nil, ErrUnavailable
	}

	db, err := r.Open()
	if err != nil {
		return nil, ErrUnavailable
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer conn.Close()
	// DuckDB enumerates its on-disk extension directory even for an empty
	// cache. Inspect the isolated cache and static catalog before disabling
	// directory access on this same connection.
	if _, err := conn.ExecContext(ctx, "SET extension_directory="+sqlString(filepath.Join(dir, "extensions"))); err != nil {
		return nil, fmt.Errorf("%w: configure the extension inventory", ErrUnavailable)
	}
	extensions, err := selfTestExtensions(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("verify extensions: %w", err)
	}
	if err := lockDatabase(ctx, conn, dir, []string{approved}); err != nil {
		return nil, err
	}

	var version string
	var rowCount int
	if conn.QueryRowContext(ctx, "SELECT version()").Scan(&version) != nil || version != "v2.0.1" {
		return nil, fmt.Errorf("%w: verify engine version", ErrUnavailable)
	}
	if conn.QueryRowContext(ctx, "SELECT count(*) FROM read_parquet(?::VARCHAR)", approved).Scan(&rowCount) != nil || rowCount != 1 {
		return nil, fmt.Errorf("%w: read the allowed Parquet fixture", ErrUnavailable)
	}
	for name, query := range map[string]string{"tpch": "LOAD tpch", "tpcds": "LOAD tpcds"} {
		_, err := conn.ExecContext(ctx, query)
		if err == nil || ctx.Err() != nil {
			return nil, fmt.Errorf("%w: deny load of %s", ErrUnavailable, name)
		}
		extensions[name]["load_denied"] = true
	}
	settings := make(map[string]bool)
	for _, name := range []string{"autoinstall_known_extensions", "autoload_known_extensions",
		"allow_unsigned_extensions", "allow_community_extensions", "allow_persistent_secrets",
		"enable_external_access", "lock_configuration"} {
		var value bool
		if err := conn.QueryRowContext(ctx, "SELECT current_setting("+sqlString(name)+")").Scan(&value); err != nil ||
			value != (name == "lock_configuration") {
			return nil, fmt.Errorf("%w: verify %s", ErrUnavailable, name)
		}
		settings[name] = value
	}
	probes := map[string]string{
		"dbgen":                    "CALL dbgen(sf=0.01)",
		"dsdgen":                   "CALL dsdgen(sf=0.01)",
		"unlisted_file":            "SELECT count(*) FROM read_parquet(" + sqlString(unlisted) + ")",
		"outside_file":             "SELECT count(*) FROM read_parquet(" + sqlString(outside) + ")",
		"attach":                   "ATTACH " + sqlString(filepath.Join(root, "other.duckdb")) + " AS other",
		"export":                   "COPY (SELECT 1) TO " + sqlString(filepath.Join(root, "export.parquet")) + " (FORMAT PARQUET)",
		"network":                  "SELECT count(*) FROM read_parquet('http://127.0.0.1:1/denied.parquet')",
		"reenable_external_access": "SET enable_external_access=true",
		"load_httpfs":              "LOAD httpfs",
	}
	denied := make(map[string]bool, len(probes))
	for name, query := range probes {
		_, err := conn.ExecContext(ctx, query)
		if err == nil || ctx.Err() != nil {
			return nil, fmt.Errorf("%w: verify denial of %s", ErrUnavailable, name)
		}
		denied[name] = true
	}
	return map[string]any{"version": version, "parquet_rows": rowCount, "extensions": extensions,
		"settings": settings, "denied": denied}, nil
}

func selfTestExtensions(ctx context.Context, conn *sql.Conn) (map[string]map[string]bool, error) {
	extensions := map[string]map[string]bool{
		"tpch":  {"loaded": false, "installed": false, "built_in": false, "load_denied": false},
		"tpcds": {"loaded": false, "installed": false, "built_in": false, "load_denied": false},
	}
	rows, err := conn.QueryContext(ctx, "SELECT extension_name, loaded, installed FROM duckdb_extensions()")
	if err != nil {
		return nil, ErrUnavailable
	}
	for rows.Next() {
		var name string
		var loaded, installed bool
		if err := rows.Scan(&name, &loaded, &installed); err != nil {
			rows.Close()
			return nil, ErrUnavailable
		}
		if ext, exists := extensions[name]; exists {
			ext["loaded"], ext["installed"] = loaded, installed
		}
		if (loaded || installed) && name != "core_functions" && name != "parquet" {
			rows.Close()
			return nil, ErrUnavailable
		}
	}
	rows.Close()
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	modes, err := conn.QueryContext(ctx, "SELECT extension_name, install_mode FROM duckdb_extensions()")
	if err != nil {
		return nil, ErrUnavailable
	}
	built := make(map[string]bool)
	for modes.Next() {
		var name string
		var mode sql.NullString
		if err := modes.Scan(&name, &mode); err != nil {
			modes.Close()
			return nil, ErrUnavailable
		}
		if mode.String == "STATICALLY_LINKED" {
			built[name] = true
		}
	}
	modes.Close()
	if modes.Err() != nil || len(built) != 2 || !built["core_functions"] || !built["parquet"] {
		return nil, ErrUnavailable
	}
	for name, ext := range extensions {
		ext["built_in"] = built[name]
		if ext["built_in"] || ext["loaded"] || ext["installed"] {
			return nil, ErrUnavailable
		}
	}
	return extensions, nil
}
