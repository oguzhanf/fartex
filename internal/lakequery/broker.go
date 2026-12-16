package lakequery

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

type SnapshotAuthority interface {
	RecheckQuerySnapshot(context.Context, analysis.Snapshot) error
}

type Engine interface {
	Search(context.Context, EngineRequest, []SegmentInput) ([]analysis.Event, error)
}

type SegmentInput struct {
	Segment analysis.Segment
	Reader  io.Reader
}

type Limits struct {
	Timeout, MaxWindow        time.Duration
	MaxScanBytes              int64
	MaxResponseBytes, MaxRows int
}

const (
	maxQueryTimeout = 15 * time.Second
	defaultTimeout  = 8 * time.Second
	authorityPoll   = 200 * time.Millisecond
	cursorTTL       = 2 * time.Minute
	maxCursors      = 64

	// Provisional, awaiting owner. Leave eight slots free for other actors
	// while allowing one 50-page export and its originating search.
	maxActorCursors = maxCursors - maxCursors/8
	maxScanActors   = maxCursors
)

func (l Limits) bounded() Limits {
	if l.Timeout <= 0 {
		l.Timeout = defaultTimeout
	}
	if l.MaxWindow <= 0 {
		l.MaxWindow = analysis.MaxQueryWindow
	}
	if l.MaxScanBytes <= 0 {
		l.MaxScanBytes = analysis.MaxQueryScan
	}
	if l.MaxResponseBytes <= 0 {
		l.MaxResponseBytes = analysis.MaxQueryResponse
	}
	if l.MaxRows <= 0 {
		l.MaxRows = analysis.MaxQueryRows
	}
	l.Timeout = min(l.Timeout, maxQueryTimeout)
	l.MaxWindow = min(l.MaxWindow, analysis.MaxQueryWindow)
	l.MaxScanBytes = min(l.MaxScanBytes, analysis.MaxQueryScan)
	l.MaxResponseBytes = min(l.MaxResponseBytes, analysis.MaxQueryResponse)
	l.MaxRows = min(l.MaxRows, analysis.MaxQueryRows)
	return l
}

type Broker struct {
	Authority     SnapshotAuthority
	Root          *os.Root
	Engine        Engine
	Limits        Limits
	CursorKey     []byte
	RecordRefusal func(context.Context, analysis.Snapshot, string, analysis.CoverageReason) error

	scanMu   sync.Mutex
	scans    []*scanTicket
	cursorMu sync.Mutex
	cursors  map[string]cursorState
}

// EventKey orders known events by exact UTC estimate and ID, followed by
// events without justified bounds in ID order.
type EventKey struct {
	UTC *time.Time
	ID  string
}

type EngineRequest struct {
	CaseID           string
	Query            analysis.Query
	After            EventKey
	MaxResponseBytes int
	// A non-nil output requests a count before pagination on the initial scan.
	TotalMatches *uint64            `json:",omitempty"`
	Rule         *analysis.RulePlan `json:",omitempty"`
	ruleResult   *ruleScanResult
}

type cursorState struct {
	snapshot *analysis.Snapshot
	token    string
	total    uint64
	filter   [32]byte
	after    EventKey
	expires  time.Time
	coverage analysis.QueryCoverageContext
}

type scanResult struct {
	events  []analysis.Event
	rule    *ruleScanResult
	refused string
	err     error
}

func (b *Broker) search(ctx context.Context, incoming analysis.Snapshot, q analysis.Query, pin bool) (analysis.QueryPage, error) {
	var empty analysis.QueryPage
	if len(q.Cursor) > analysis.MaxQueryCursor || len(q.SnapshotToken) > analysis.MaxQueryCursor {
		return empty, ErrStaleCursor
	}
	if err := q.Validate(); err != nil {
		return empty, err
	}
	if b.Authority == nil || b.Engine == nil || len(b.CursorKey) != 32 {
		return empty, ErrUnavailable
	}
	l := b.Limits.bounded()
	if q.Limit == 0 {
		q.Limit = analysis.DefaultQueryRows
	}
	if q.Limit > l.MaxRows || q.From != nil && q.To != nil && q.To.Sub(*q.From) > l.MaxWindow {
		return empty, ErrLimit
	}
	token := q.Cursor
	restart := q.SnapshotToken != ""
	if restart {
		token = q.SnapshotToken
	}
	q.Cursor, q.SnapshotToken = "", ""
	q.From, q.To = utcCopy(q.From), utcCopy(q.To)

	ctx, cancel := context.WithTimeout(ctx, l.Timeout)
	defer cancel()
	snap := &incoming
	state := cursorState{filter: queryFilter(q), expires: time.Now().Add(cursorTTL), coverage: incoming.CoverageContext(q.EmptyCoverageState)}
	q.EmptyCoverageState = ""
	if token != "" {
		prior, ok := b.readCursor(token)
		if !ok || restart != (prior.after.ID == "") || prior.filter != state.filter || prior.snapshot.ActorID != incoming.ActorID ||
			prior.snapshot.CaseID != incoming.CaseID || prior.snapshot.ScopeRevision != incoming.ScopeRevision {
			return empty, ErrStaleCursor
		}
		state, snap = prior, prior.snapshot
		if err := b.checkAuthority(ctx, incoming, true); err != nil {
			return empty, err
		}
	}
	resuming := token != ""
	if err := b.checkAuthority(ctx, *snap, resuming); err != nil {
		return empty, err
	}

	req := EngineRequest{CaseID: snap.CaseID, Query: q, After: state.after, MaxResponseBytes: l.MaxResponseBytes}
	if pin && !resuming {
		req.TotalMatches = &state.total
	}
	result := b.runScan(ctx, *snap, req, l, resuming)
	if result.err != nil {
		if err := b.checkAuthority(ctx, *snap, resuming); err != nil {
			return empty, err
		}
		if result.refused != "" {
			if err := b.auditRefusal(ctx, *snap, resuming, result.refused, analysis.CoverageSegmentRefused); err != nil {
				return empty, err
			}
		}
		return empty, result.err
	}

	if pin && !resuming {
		pinned := copySnapshot(*snap)
		state.snapshot = &pinned
		state.token = b.newCursor()
	}
	page := analysis.QueryPage{Events: result.events, Coverage: snapshotQueryCoverage(*snap, q), SnapshotID: snap.ID,
		SnapshotToken: state.token, TotalMatches: state.total, CoverageContext: state.coverage}
	if page.Events == nil {
		page.Events = []analysis.Event{}
	}
	if len(page.Events) > q.Limit {
		page.Events = page.Events[:q.Limit:q.Limit]
		if pin {
			page.NextCursor = b.newCursor()
		}
	}
	body, err := json.Marshal(page)
	if err != nil {
		return empty, ErrSegment
	}
	if len(body) > l.MaxResponseBytes {
		return empty, ErrLimit
	}
	if err := b.checkAuthority(ctx, *snap, resuming); err != nil {
		return empty, err
	}
	if pin {
		if err := b.publishCursors(ctx, state, &page, resuming); err != nil {
			if err == ErrCapacity {
				return empty, b.refuseCapacity(ctx, *snap, resuming)
			}
			return empty, err
		}
	}
	return page, nil
}

func (b *Broker) auditRefusal(ctx context.Context, snap analysis.Snapshot, cursor bool, segment string, reason analysis.CoverageReason) error {
	record := b.RecordRefusal
	if record == nil {
		if recorder, ok := b.Authority.(interface {
			RecordQueryRefusal(context.Context, analysis.Snapshot, string, analysis.CoverageReason) error
		}); ok {
			record = recorder.RecordQueryRefusal
		}
	}
	if record == nil {
		return nil
	}
	return authorityError(ctx, record(ctx, snap, segment, reason), cursor)
}

func (b *Broker) refuseCapacity(ctx context.Context, snap analysis.Snapshot, cursor bool) error {
	if err := b.checkAuthority(ctx, snap, cursor); err != nil {
		return err
	}
	if err := b.auditRefusal(ctx, snap, cursor, "", analysis.CoverageQueryCapacity); err != nil {
		return err
	}
	return ErrCapacity
}

func (b *Broker) checkAuthority(ctx context.Context, snap analysis.Snapshot, cursor bool) error {
	if ctx.Err() != nil {
		return ErrUnavailable
	}
	if snap.ID == "" || snap.CaseID == "" || snap.ActorID == "" || snap.ScopeRevision == "" {
		return authorityError(ctx, ErrForbidden, cursor)
	}
	return authorityError(ctx, b.Authority.RecheckQuerySnapshot(ctx, snap), cursor)
}

func authorityError(ctx context.Context, err error, cursor bool) error {
	switch {
	case ctx.Err() != nil:
		return ErrUnavailable
	case err == nil:
		return nil
	case errors.Is(err, ErrUnavailable), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return ErrUnavailable
	default:
		if cursor {
			return ErrStaleCursor
		}
		return ErrForbidden
	}
}

// The head owns the one engine slot. One outstanding ticket per actor
// prevents a busy actor from queuing more work ahead of another actor.
type scanTicket struct {
	actor string
	ready chan struct{}
}

func (b *Broker) enqueueScan(actor string) *scanTicket {
	b.scanMu.Lock()
	defer b.scanMu.Unlock()
	if len(b.scans) >= maxScanActors {
		return nil
	}
	for _, ticket := range b.scans {
		if ticket.actor == actor {
			return nil
		}
	}
	ticket := &scanTicket{actor: actor, ready: make(chan struct{})}
	b.scans = append(b.scans, ticket)
	if len(b.scans) == 1 {
		close(ticket.ready)
	}
	return ticket
}

func (b *Broker) releaseScan(ticket *scanTicket) {
	b.scanMu.Lock()
	defer b.scanMu.Unlock()
	i := slices.Index(b.scans, ticket)
	b.scans = slices.Delete(b.scans, i, i+1)
	if i == 0 && len(b.scans) != 0 {
		close(b.scans[0].ready)
	}
}

// The poll cancels waiting, staging and execution when a live scope changes. The scan
// retains its single slot until the engine exits, even if its caller has gone.
func (b *Broker) runScan(ctx context.Context, snap analysis.Snapshot, req EngineRequest, l Limits, cursor bool) scanResult {
	ticket := b.enqueueScan(snap.ActorID)
	if ticket == nil {
		return scanResult{err: b.refuseCapacity(ctx, snap, cursor)}
	}
	tick := time.NewTicker(authorityPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			b.releaseScan(ticket)
			return scanResult{err: ErrUnavailable}
		case <-ticket.ready:
			if err := b.checkAuthority(ctx, snap, cursor); err != nil {
				b.releaseScan(ticket)
				return scanResult{err: err}
			}
		case <-tick.C:
			if err := b.checkAuthority(ctx, snap, cursor); err != nil {
				b.releaseScan(ticket)
				return scanResult{err: err}
			}
			continue
		}
		break
	}
	scanCtx, cancel := context.WithCancel(ctx)
	defer func() {
		// The parent can close Done before propagating its deadline to
		// scanCtx. Only cancel locally on completion or live revocation.
		if ctx.Err() == nil {
			cancel()
		}
	}()
	done := make(chan scanResult, 1)
	go func() {
		result := b.scan(scanCtx, snap, req, l)
		b.releaseScan(ticket)
		done <- result
	}()
	for {
		select {
		case <-ctx.Done():
			return scanResult{err: ErrUnavailable}
		case result := <-done:
			if ctx.Err() != nil {
				return scanResult{err: ErrUnavailable}
			}
			return result
		case <-tick.C:
			if err := b.checkAuthority(ctx, snap, cursor); err != nil {
				return scanResult{err: err}
			}
		}
	}
}

func (b *Broker) scan(ctx context.Context, snap analysis.Snapshot, req EngineRequest, l Limits) scanResult {
	if len(snap.Segments) > analysis.MaxQuerySegments {
		return scanResult{err: ErrLimit}
	}
	var eligible []analysis.Segment
	seen := make(map[string]bool, len(snap.Segments))
	for _, seg := range snap.Segments {
		if seg.CaseID != req.CaseID {
			return scanResult{err: ErrForbidden}
		}
		if seg.Validate() != nil || seen[seg.ID] {
			return scanResult{refused: seg.ID, err: ErrSegment}
		}
		seen[seg.ID] = true
		if !segmentMayMatch(seg, req.Query) || !segmentMayFollow(seg, req) {
			continue
		}
		eligible = append(eligible, seg)
	}
	if len(eligible) == 0 {
		return scanResult{}
	}
	batch := len(eligible)
	if req.TotalMatches != nil {
		if total, ok := manifestMatches(eligible, req.Query); ok {
			*req.TotalMatches = total
			req.TotalMatches = nil
		}
	}
	// An unresolved initial count needs every eligible segment in one
	// admitted scan. Pinned counts let subsequent pages stop at lookahead.
	if req.Rule == nil && req.TotalMatches == nil && orderDisjointSegments(eligible, req.Query.IncludeUnknown) {
		batch = 1
	}
	var results []analysis.Event
	budget := l.MaxScanBytes
	var earliest, latest *time.Time
	for len(eligible) != 0 {
		n := min(batch, len(eligible))
		for _, seg := range eligible[:n] {
			if seg.Bytes > budget {
				return scanResult{err: ErrLimit}
			}
			budget -= seg.Bytes
			if seg.EarliestUTC != nil && (earliest == nil || seg.EarliestUTC.Before(*earliest)) {
				earliest = seg.EarliestUTC
			}
			if seg.LatestUTC != nil && (latest == nil || seg.LatestUTC.After(*latest)) {
				latest = seg.LatestUTC
			}
		}
		if scanWindowExceeded(req.Query, earliest, latest, l.MaxWindow) {
			return scanResult{err: ErrLimit}
		}
		result := b.scanBatch(ctx, req, eligible[:n])
		if result.err != nil || req.Rule != nil {
			return result
		}
		results = append(results, result.events...)
		if len(results) > req.Query.Limit {
			return scanResult{events: results[:req.Query.Limit+1]}
		}
		eligible = eligible[n:]
		batch *= 2
	}
	return scanResult{events: results}
}

// segmentMayMatch has already applied the equality fields fixed per
// segment. Only count from the sealed manifest when the entire known-time
// range is included and no row-level predicate remains.
func manifestMatches(eligible []analysis.Segment, q analysis.Query) (uint64, bool) {
	if q.Contains != "" || q.EqualField == "source_id" || q.EqualField == "event_id" {
		return 0, false
	}
	var total uint64
	for _, s := range eligible {
		if s.EarliestUTC != nil && (q.From != nil && s.EarliestUTC.Before(*q.From) ||
			q.To != nil && s.LatestUTC.After(*q.To)) {
			return 0, false
		}
		rows := s.Rows
		if !q.IncludeUnknown {
			rows -= s.UnknownBounds
		}
		if uint64(rows) > ^uint64(0)-total {
			return 0, false
		}
		total += uint64(rows)
	}
	return total, true
}

// A disjoint prefix can satisfy a page when its lookahead precedes every
// later segment. Unknown rows or overlapping bounds use a global scan.
func orderDisjointSegments(segments []analysis.Segment, unknown bool) bool {
	for _, s := range segments {
		if s.EarliestUTC == nil || s.LatestUTC == nil || unknown && s.UnknownBounds > 0 {
			return false
		}
	}
	slices.SortFunc(segments, func(a, b analysis.Segment) int { return a.EarliestUTC.Compare(*b.EarliestUTC) })
	for i := 1; i < len(segments); i++ {
		if !segments[i-1].LatestUTC.Before(*segments[i].EarliestUTC) {
			return false
		}
	}
	return true
}

func segmentMayFollow(s analysis.Segment, req EngineRequest) bool {
	if req.After.ID == "" || req.Query.IncludeUnknown && s.UnknownBounds > 0 {
		return true
	}
	return req.After.UTC != nil && s.LatestUTC != nil && !s.LatestUTC.Before(*req.After.UTC)
}

func scanWindowExceeded(q analysis.Query, earliest, latest *time.Time, maxWindow time.Duration) bool {
	if q.From != nil && q.To != nil || q.EqualField == "event_id" && validEventID(q.EqualValue) ||
		earliest == nil || latest == nil {
		return false
	}
	if q.From != nil && earliest.Before(*q.From) {
		earliest = q.From
	}
	if q.To != nil && latest.After(*q.To) {
		latest = q.To
	}
	return latest.Sub(*earliest) > maxWindow
}

func (b *Broker) scanBatch(ctx context.Context, req EngineRequest, eligible []analysis.Segment) scanResult {
	var inputs []SegmentInput
	defer func() {
		for _, in := range inputs {
			in.Reader.(*os.File).Close()
		}
	}()
	for _, seg := range eligible {
		file, err := openQuerySegment(ctx, b.Root, seg)
		if err != nil {
			if ctx.Err() != nil {
				return scanResult{err: ErrUnavailable}
			}
			return scanResult{refused: seg.ID, err: ErrSegment}
		}
		inputs = append(inputs, SegmentInput{Segment: seg, Reader: file})
	}
	if req.Rule != nil {
		req.ruleResult = new(ruleScanResult)
	}
	rows, err := b.Engine.Search(ctx, req, inputs)
	if err != nil {
		var refused *segmentFailure
		if errors.As(err, &refused) && slices.ContainsFunc(eligible, func(s analysis.Segment) bool { return s.ID == refused.id }) {
			return scanResult{refused: refused.id, err: ErrSegment}
		}
		return scanResult{err: publicEngineError(err)}
	}
	if len(rows) > req.Query.Limit+1 {
		return scanResult{err: ErrLimit}
	}
	if !validResultRows(rows, eligible, req) || !validRuleResult(rows, eligible, req) {
		return scanResult{err: ErrSegment}
	}
	if req.TotalMatches != nil {
		// Subtract instead of summing manifest row counts to avoid overflow.
		excess := *req.TotalMatches
		for _, seg := range eligible {
			excess -= min(excess, uint64(seg.Rows))
		}
		if excess != 0 {
			return scanResult{err: ErrUnavailable}
		}
		if len(rows) <= req.Query.Limit {
			*req.TotalMatches = uint64(len(rows))
		} else if *req.TotalMatches < uint64(len(rows)) {
			return scanResult{err: ErrUnavailable}
		}
	}
	return scanResult{events: rows, rule: req.ruleResult}
}

func openQuerySegment(ctx context.Context, root *os.Root, seg analysis.Segment) (*os.File, error) {
	if root == nil {
		return nil, ErrSegment
	}
	before, err := root.Lstat(seg.StorageKey)
	if err != nil || !before.Mode().IsRegular() || before.Size() != seg.Bytes {
		return nil, ErrSegment
	}
	file, err := root.Open(seg.StorageKey)
	if err != nil {
		return nil, ErrSegment
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || opened.Size() != seg.Bytes {
		file.Close()
		return nil, ErrSegment
	}
	if err := copyVerifiedSegment(ctx, io.Discard, file, seg); err != nil {
		file.Close()
		return nil, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		file.Close()
		return nil, ErrSegment
	}
	return file, nil
}

func segmentMayMatch(s analysis.Segment, q analysis.Query) bool {
	if q.EqualField == "evidence_id" && s.EvidenceID != q.EqualValue ||
		q.EqualField == "source_format" && s.SourceFormat != q.EqualValue ||
		q.EqualField == "parser_version" && s.ParserVersion != q.EqualValue ||
		q.EqualField == "schema_version" && s.SchemaVersion != q.EqualValue ||
		q.EqualField == "mapping_version" && s.MappingVersion != q.EqualValue {
		return false
	}
	if q.IncludeUnknown && s.UnknownBounds != 0 {
		return true
	}
	return s.EarliestUTC != nil && s.LatestUTC != nil &&
		(q.From == nil || !s.LatestUTC.Before(*q.From)) &&
		(q.To == nil || !s.EarliestUTC.After(*q.To))
}

func publicEngineError(err error) error {
	for _, code := range []error{ErrSegment, ErrLimit, ErrQuery, ErrForbidden} {
		if errors.Is(err, code) {
			return code
		}
	}
	return ErrUnavailable
}

func validEventID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func eventKey(e analysis.Event) EventKey {
	key := EventKey{ID: e.ID}
	if e.Time.EarliestUTC != nil && e.Time.LatestUTC != nil {
		key.UTC = utcCopy(e.Time.BestUTC)
	}
	return key
}

func compareKey(a, b EventKey) int {
	switch {
	case a.UTC != nil && b.UTC == nil:
		return -1
	case a.UTC == nil && b.UTC != nil:
		return 1
	case a.UTC != nil:
		if cmp := a.UTC.Compare(*b.UTC); cmp != 0 {
			return cmp
		}
	}
	return strings.Compare(a.ID, b.ID)
}

func matchesSegment(e analysis.Event, s analysis.Segment) bool {
	if e.Ref.CaseID != s.CaseID || e.Ref.EvidenceID != s.EvidenceID ||
		e.Ref.SHA256 != s.SourceSHA256 || e.Ref.Size != s.SourceSize || e.Ref.Format != s.SourceFormat ||
		e.SchemaVersion != s.SchemaVersion || e.ParserVersion != s.ParserVersion || e.MappingVersion != s.MappingVersion ||
		analysis.CompareLocators(e.Ref.Locator, s.FirstLocator) < 0 ||
		analysis.CompareLocators(e.Ref.Locator, s.LastLocator) > 0 {
		return false
	}
	lo, hi, best := e.Time.EarliestUTC, e.Time.LatestUTC, e.Time.BestUTC
	if lo == nil || hi == nil {
		return lo == nil && hi == nil && s.UnknownBounds != 0
	}
	return s.EarliestUTC != nil && s.LatestUTC != nil && best != nil &&
		!lo.After(*best) && !hi.Before(*best) && !lo.Before(*s.EarliestUTC) && !hi.After(*s.LatestUTC)
}

func matchesQuery(e analysis.Event, q analysis.Query) bool {
	if e.Time.EarliestUTC == nil || e.Time.LatestUTC == nil {
		if !q.IncludeUnknown {
			return false
		}
	} else if q.From != nil && e.Time.LatestUTC.Before(*q.From) || q.To != nil && e.Time.EarliestUTC.After(*q.To) {
		return false
	}
	var value string
	switch q.EqualField {
	case "source_id":
		value = e.SourceID
	case "event_id":
		value = e.ID
	case "evidence_id":
		value = e.Ref.EvidenceID
	case "source_format":
		value = e.Ref.Format
	case "mapping_version":
		value = e.MappingVersion
	case "parser_version":
		value = e.ParserVersion
	case "schema_version":
		value = e.SchemaVersion
	}
	return (q.EqualField == "" || value == q.EqualValue) && strings.Contains(e.Fields["message"], q.Contains)
}

func validResultRows(rows []analysis.Event, segments []analysis.Segment, req EngineRequest) bool {
	prior := req.After
	seen := make(map[string]bool, len(rows))
	for _, event := range rows {
		if event.Validate() != nil || event.Ref.CaseID != req.CaseID || seen[event.ID] ||
			!matchesQuery(event, req.Query) ||
			!slices.ContainsFunc(segments, func(s analysis.Segment) bool { return matchesSegment(event, s) }) {
			return false
		}
		key := eventKey(event)
		if prior.ID != "" && compareKey(key, prior) <= 0 {
			return false
		}
		prior = key
		seen[event.ID] = true
	}
	return true
}

func utcCopy(instant *time.Time) *time.Time {
	if instant == nil {
		return nil
	}
	utc := instant.UTC()
	return &utc
}

func copySnapshot(snap analysis.Snapshot) analysis.Snapshot {
	snap.Segments = slices.Clone(snap.Segments)
	for i := range snap.Segments {
		s := &snap.Segments[i]
		s.EarliestUTC, s.LatestUTC = utcCopy(s.EarliestUTC), utcCopy(s.LatestUTC)
	}
	snap.Generations = slices.Clone(snap.Generations)
	for i := range snap.Generations {
		c := &snap.Generations[i].Coverage
		c.VerifiedRanges = slices.Clone(c.VerifiedRanges)
		c.ReasonCodes = slices.Clone(c.ReasonCodes)
		c.Detection = slices.Clone(c.Detection)
	}
	snap.Coverage.VerifiedRanges = slices.Clone(snap.Coverage.VerifiedRanges)
	snap.Coverage.ReasonCodes = slices.Clone(snap.Coverage.ReasonCodes)
	snap.Coverage.Detection = slices.Clone(snap.Coverage.Detection)
	return snap
}

func snapshotQueryCoverage(snap analysis.Snapshot, q analysis.Query) analysis.Coverage {
	c := queryCoverage(snap.Coverage, q)
	if len(snap.Generations) == 0 {
		return c
	}
	if q.EqualField == "evidence_id" {
		for _, gen := range snap.Generations {
			if gen.EvidenceID == q.EqualValue {
				coverage := queryCoverage(gen.Coverage, q)
				coverage.Unknown = coverage.Unknown || snap.Incomplete
				return coverage
			}
		}
		return analysis.Coverage{Unknown: true}
	}
	c.VerifiedRanges = nil
	for i, gen := range snap.Generations {
		part := queryCoverage(gen.Coverage, q)
		c.Unknown = c.Unknown || part.Unknown
		if i == 0 {
			c.VerifiedRanges = part.VerifiedRanges
		} else {
			c.VerifiedRanges = intersectRanges(c.VerifiedRanges, part.VerifiedRanges)
		}
	}
	return c
}

func intersectRanges(a, b []analysis.CoverageRange) []analysis.CoverageRange {
	var out []analysis.CoverageRange
	for len(a) != 0 && len(b) != 0 {
		start, end := a[0].FromUTC, a[0].ToUTC
		if b[0].FromUTC.After(start) {
			start = b[0].FromUTC
		}
		if b[0].ToUTC.Before(end) {
			end = b[0].ToUTC
		}
		if !end.Before(start) {
			out = append(out, analysis.CoverageRange{FromUTC: start, ToUTC: end})
		}
		if a[0].ToUTC.Before(b[0].ToUTC) {
			a = a[1:]
		} else {
			b = b[1:]
		}
	}
	return out
}

func queryCoverage(c analysis.Coverage, q analysis.Query) analysis.Coverage {
	ranges := make([]analysis.CoverageRange, 0, len(c.VerifiedRanges))
	for _, r := range c.VerifiedRanges {
		if q.From != nil && r.FromUTC.Before(*q.From) {
			r.FromUTC = *q.From
		}
		if q.To != nil && r.ToUTC.After(*q.To) {
			r.ToUTC = *q.To
		}
		if !r.ToUTC.Before(r.FromUTC) {
			ranges = append(ranges, r)
		}
	}
	ranges = mergeVerifiedRanges(ranges)
	if q.From == nil || q.To == nil || len(ranges) == 0 {
		c.Unknown = true
	} else {
		position := *q.From
		for _, r := range ranges {
			if r.FromUTC.After(position) {
				break
			}
			if r.ToUTC.After(position) {
				position = r.ToUTC
			}
		}
		c.Unknown = c.Unknown || position.Before(*q.To) || ranges[0].FromUTC.After(*q.From)
	}
	if len(ranges) == 0 {
		ranges = nil
	}
	c.VerifiedRanges = ranges
	c.ReasonCodes = slices.Clone(c.ReasonCodes)
	return c
}

func mergeVerifiedRanges(ranges []analysis.CoverageRange) []analysis.CoverageRange {
	slices.SortFunc(ranges, func(a, b analysis.CoverageRange) int { return a.FromUTC.Compare(b.FromUTC) })
	merged := ranges[:0]
	for _, next := range ranges {
		if len(merged) == 0 || next.FromUTC.After(merged[len(merged)-1].ToUTC.Add(time.Nanosecond)) {
			merged = append(merged, next)
		} else if next.ToUTC.After(merged[len(merged)-1].ToUTC) {
			merged[len(merged)-1].ToUTC = next.ToUTC
		}
	}
	return merged
}

func queryFilter(q analysis.Query) [32]byte {
	q.Limit = 0
	encoded, _ := json.Marshal(q)
	return sha256.Sum256(encoded)
}

func (b *Broker) cursorMAC(nonce []byte) []byte {
	mac := hmac.New(sha256.New, b.CursorKey)
	mac.Write([]byte("fartex/lake-cursor/v1\x00"))
	mac.Write(nonce)
	return mac.Sum(nil)
}

func (b *Broker) newCursor() string {
	var nonce [32]byte
	rand.Read(nonce[:])
	return base64.RawURLEncoding.EncodeToString(append(nonce[:], b.cursorMAC(nonce[:])...))
}

func (b *Broker) readCursor(token string) (cursorState, bool) {
	if len(token) != base64.RawURLEncoding.EncodedLen(64) || len(token) > analysis.MaxQueryCursor {
		return cursorState{}, false
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(data) != 64 || !hmac.Equal(data[32:], b.cursorMAC(data[:32])) {
		return cursorState{}, false
	}
	b.cursorMu.Lock()
	defer b.cursorMu.Unlock()
	state, ok := b.cursors[token]
	if ok && !time.Now().Before(state.expires) {
		delete(b.cursors, token)
		return cursorState{}, false
	}
	return state, ok
}

// Publish both tokens or neither. A replay of the same pinned position
// (e.g. CSV check followed by download) uses its existing continuation.
func (b *Broker) publishCursors(ctx context.Context, state cursorState, page *analysis.QueryPage, resuming bool) error {
	b.cursorMu.Lock()
	defer b.cursorMu.Unlock()
	if ctx.Err() != nil {
		return ErrUnavailable
	}
	now := time.Now()
	if !now.Before(state.expires) {
		return ErrStaleCursor
	}
	var after EventKey
	needed := 0
	if !resuming {
		needed++
	}
	if page.NextCursor != "" {
		after = eventKey(page.Events[len(page.Events)-1])
		needed++
	}
	owned := 0
	for id, saved := range b.cursors {
		if !now.Before(saved.expires) {
			delete(b.cursors, id)
			continue
		}
		if saved.snapshot.ActorID == state.snapshot.ActorID {
			owned++
			if resuming && after.ID != "" && saved.token == state.token && compareKey(saved.after, after) == 0 {
				page.NextCursor = id
				return nil
			}
		}
	}
	if owned+needed > maxActorCursors || len(b.cursors)+needed > maxCursors {
		return ErrCapacity
	}
	if b.cursors == nil {
		b.cursors = make(map[string]cursorState)
	}
	if !resuming {
		b.cursors[state.token] = state
	}
	if page.NextCursor != "" {
		state.after = after
		b.cursors[page.NextCursor] = state
	}
	return nil
}
