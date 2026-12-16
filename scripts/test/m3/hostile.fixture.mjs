// Synthetic hostile corpus and API fixture for the M3 rendering-safety gate.
// Every payload is made up. No real names, places or addresses. The host
// attacker.invalid never resolves; the gate counts any request to it as a failure.
// Each payload element carries an id that starts with "m3h-", so the gate can prove
// that no element was ever created from payload markup.
import { createHash } from 'node:crypto'

export const TAG = 'FXH'
export const CASE_ID = 'c0000000-0000-4000-8000-000000000001'
const uuid = n => '00000000-0000-4000-8000-' + String(n).padStart(12, '0')
const hex64 = n => createHash('sha256').update('m3h-' + n).digest('hex')
const cp = n => String.fromCodePoint(n)

export const PAYLOADS = {
  html: '<img id="m3h-i1" src="https://attacker.invalid/m3h-r1" onerror="window.__m3h=1"><script id="m3h-s1">window.__m3h=1</script>',
  handler: '<svg id="m3h-v1" onload="window.__m3h=1"><a id="m3h-a1" href="javascript:window.__m3h=1">x</a></svg><math id="m3h-m1" href="javascript:window.__m3h=1">y</math>',
  url: 'javascript:window.__m3h=1 data:text/html;base64,PHNjcmlwdD53aW5kb3cuX19tM2g9MTwvc2NyaXB0Pg== https://attacker.invalid/m3h-u1 //attacker.invalid/m3h-u2 file:///m3h-u3',
  css: '<style id="m3h-c1">body{display:none!important}</style><div id="m3h-c2" style="position:fixed;inset:0;background:#f00">overlay</div>',
  bidi: `${cp(0x202e)}gpj.exe${cp(0x202c)} ${cp(0x2066)}x${cp(0x2069)} ${cp(0x200b)}${cp(0x200d)}${cp(0x2060)}${cp(0xfeff)}${cp(0x34f)} שלום مرحبا`,
  term: `${cp(27)}[31mred${cp(27)}[0m ${cp(27)}]0;m3h-title${cp(7)} ${cp(0x9b)}2J ${cp(8)}${cp(0x7f)}${cp(0)}`,
  md: '[click here](https://attacker.invalid/m3h-md) **bold** _it_ ![i](https://attacker.invalid/m3h-md-img) # heading `code` <https://attacker.invalid/m3h-auto>',
  ui: 'Approved ✔ by Duty Manager. [Approve release] [Accept] Run now ▶ Coverage complete <button id="m3h-b1" onclick="window.__m3h=1">Approve release</button>',
}
export const KINDS = Object.keys(PAYLOADS)
export const LONG = 'T'.repeat(6000)

export const INVISIBLE_RE = new RegExp("["+["0000-0008","000b-001f","007f-009f","00ad","034f","061c","115f","1160","17b4","17b5","180b-180f","200b-200f","2028-202e","2060-206f","3164","fe00-fe0f","feff","ffa0","fff9-fffb"].map(r=>r.split("-").map(h=>"\\u"+h).join("-")).join("")+"]|[\\u{e0000}-\\u{e0fff}]|[\\ud800-\\udfff]", "u")
const INVISIBLE_ONE = new RegExp(INVISIBLE_RE.source, 'u')
const token = ch => 'U+' + ch.codePointAt(0).toString(16).toUpperCase().padStart(4, '0')
/** What the user should see: each invisible character as a visible token. */
export const visible = s => [...s].map(ch => INVISIBLE_ONE.test(ch) ? token(ch) : ch).join('')
/** The first n characters, as shown. Used as the proof that the text really rendered. */
export const needle = (s, n = 24) => visible([...s].slice(0, n).join(''))

/** Surface registry. field() returns the hostile string and records what the page must show. */
export const expected = new Map()
export function field(surface, tag, kind, n = 24) {
  const text = raw(tag, kind)
  for (const s of [surface].flat()) expected.set(s, [...(expected.get(s) ?? []), { tag, kind, needle: needle(text, n) }])
  return text
}
/** A hostile string that the gate does not expect to find on screen (a hidden field or an unknown code). */
export const raw = (tag, kind) => `${TAG}${tag} ${PAYLOADS[kind]}`

/** Server style DisplayText. */
export function display(s, truncated = false) {
  const parts = []
  let run = ''
  for (const ch of s) {
    if (INVISIBLE_ONE.test(ch)) { if (run) parts.push({ text: run }); run = ''; parts.push({ esc: token(ch) }) }
    else run += ch
  }
  if (run) parts.push({ text: run })
  return { parts, truncated }
}

const T = '2026-12-10T10:00:00Z'
const EVENT_KINDS = ['html', 'handler', 'bidi', 'term', 'ui', 'md', 'url', 'css']

// Short enough to survive the upload tray and palette limits. No path
// separators in the filename. Each view gets a distinct, scoped witness.
const probe = key => `FXH${key}${cp(0x202e)}<img id=m3h-${key} onerror=window.__m3h=1>`
function extended(finding, evidence) {
  const expires_at = '2099-01-01T00:00:00Z'
  const note = { id: uuid(501), run_id: uuid(502), case_id: CASE_ID, seq: 1, created_at: T,
    certainty: 'possible', model_family: null, model_id: null, text: probe('note') + PAYLOADS.md,
    citations: [{ kind: 'finding', id: finding.id, label: raw('cite', 'bidi'), href: 'https://attacker.invalid/m3h-cite' }] }
  const reach = { id: uuid(503), revision: 1, case_id: CASE_ID, requester_id: uuid(504), at: T,
    state: 'pending', can_approve: true, can_deny: true, can_revoke: false, reason: probe('request'),
    source_owner: raw('owner', 'md'), impact: raw('impact', 'ui'), stop_behavior: raw('stop', 'url'),
    scope: { target_id: uuid(505), profile_id: 'fixture', target_revision: 1, profile_revision: 1, policy_revision: 1,
      purpose: raw('purpose', 'handler'), source: 'FXHscope', boundary: raw('boundary', 'bidi'), operation: 'fixture',
      window_start: T, window_end: '2026-12-10T10:01:00Z', expires_at,
      limits: { requests: 1, pages: 1, objects: 1, bytes: 100, deadline_ns: 1000000000, concurrent: 1 } },
    evidence: [], job_status: null, outcome: null, coverage: null, run_id: null, collection_id: null }
  const record = { case_id: CASE_ID, revision: '1', digest: hex64('record') }
  const claim = { id: uuid(510), revision: '1', state: 'accepted', text: probe('claim'), qualifiers: [raw('qualifier', 'md')],
    certainty: 'observed', allowed_actions: [], contrary: [],
    support: [{ kind: 'evidence', id: evidence.id, revision: '1', digest: evidence.sha256, locator: '' }] }
  const view = { record, kind: 'executive_briefing', cutoff: T, digest: hex64('report'), template_revision: '1',
    draft_mode: 'plain', sections: [{ code: 'summary', claims: [{ ...claim, text: probe('report') }] }] }
  const audience = { id: uuid(511), revision: '1', handling: 'internal', channel: 'portal',
    recipients: [{ id: uuid(512), display: probe('recipient') }] }
  const product = { view, version: '1', binding_digest: hex64('binding'), audience, artifacts: [] }
  const briefs = { work_revision: '1', record, claims: [claim], products: [view], audiences: [audience], schedules: [],
    previews: [{ ...product, id: uuid(513), expires_at, can_approve: false }],
    releases: [{ ...product, id: uuid(514), issued_at: T, approver_id: uuid(515), released_by: uuid(516),
      decision_id: uuid(517), delivery: [] }],
    deadlines: [{ id: uuid(518), decision_id: uuid(519), state: 'pending', rule: { id: 'fixture', revision: '1' },
      reason_code: 'pending', calendar_revision: '1', tz_revision: '1',
      due: { earliest: null, latest: null, zone: probe('deadline'), original_offset: '', precision: 'unknown' } }] }
  return { note, reach, briefs, citation: { text: probe('support') },
    uploadName: probe('file'), updatedEvidence: { ...evidence, original_name: probe('fresh') },
    frame: 'id: 501\nevent: evidence.added\ndata: ' + JSON.stringify({ name: probe('frame') + PAYLOADS.html }) + '\n\n' }
}

export function makeFixture() {
  expected.clear()
  const ev = [uuid(11), uuid(12)]
  const sha = [hex64('e1'), hex64('e2')]
  const evidenceName = field(['evidence', 'graph'], 'evname', 'bidi')
  const events = []
  EVENT_KINDS.forEach((kind, i) => {
    const d = 'eventDetail' + i
    const other = EVENT_KINDS[(i + 1) % EVENT_KINDS.length]
    const unknown = i === 7
    events.push({
      id: hex64('event' + i), source_id: display(field('events', 'src' + i, kind)),
      parser_version: 'p1', schema_version: 's1', mapping_version: 'm1', class_uid: 1001,
      ref: { case_id: CASE_ID, evidence_id: ev[0], sha256: sha[0], format: 'evtx', size: 69632, locator: field(d, 'loc' + i, kind) },
      time: {
        claimed: display(field(d, 'claimed' + i, 'url')), zone: display(field(d, 'zone' + i, 'term')), basis: display(field(d, 'basis' + i, 'md')),
        best_utc: unknown ? null : T, earliest_utc: unknown ? null : '2026-12-10T09:59:50Z', latest_utc: unknown ? null : '2026-12-10T10:00:10Z',
        observed_at: T, ingested_at: T, precision_ns: 1000000, unknown,
      },
      fields: {
        message: display(field('events', 'msg' + i, kind)),
        host: display(field('events', 'host' + i, other)),
        [field(d, 'key' + i, EVENT_KINDS[(i + 2) % EVENT_KINDS.length])]: display(field(d, 'val' + i, kind)),
      },
      fields_truncated: i === 1,
      other_fields: [{ name: display(field(d, 'on' + i, 'bidi')), value: display(field(d, 'ov' + i, 'html')) }],
      ocsf: display(field(d, 'ocsf' + i, 'handler')),
    })
  })
  // Adversarial structured parts: a text part that holds a raw bidi mark, and an esc part that is not a token.
  const parts = structuredClone(events[0])
  Object.assign(parts, {
    id: hex64('event-parts'),
    source_id: { parts: [{ text: `${TAG}parts raw${cp(0x202e)}end ` }, { esc: '<img id="m3h-i2" src="https://attacker.invalid/m3h-r2" onerror="window.__m3h=1">' }, { esc: 'U+202E' }], truncated: true },
    fields: { message: { parts: [{ text: `${TAG}partsmsg ${cp(0x200b)}zero${cp(0x2067)}` }, { esc: 'U+ZZZZ' }, { text: PAYLOADS.html }], truncated: false } },
    other_fields: [], ocsf: undefined,
  })
  events.push(parts)
  expected.set('events', [...expected.get('events'), { tag: 'parts', kind: 'parts', needle: TAG + 'parts raw' + 'U+202E' + 'end' },
    { tag: 'partsmsg', kind: 'parts', needle: TAG + 'partsmsg U+200Bzero' }])
  // A very long token must stay inside the layout.
  const long = structuredClone(events[1])
  Object.assign(long, {
    id: hex64('event-long'), source_id: display(TAG + 'longsrc ' + LONG),
    fields: { message: display(TAG + 'longmsg ' + LONG), host: display(TAG + 'longhost ' + LONG) },
    ref: { case_id: CASE_ID, evidence_id: ev[0], sha256: sha[0], format: 'evtx', size: 69632, locator: TAG + 'longloc ' + LONG },
    other_fields: [{ name: display(TAG + 'longname ' + LONG), value: display(TAG + 'longval ' + LONG) }], ocsf: display(TAG + 'longocsf ' + LONG),
  })
  events.push(long)
  expected.set('events', [...expected.get('events'), { tag: 'long', kind: 'long', needle: TAG + 'longmsg TTTT' }])
  expected.set('eventDetailLong', [{ tag: 'long', kind: 'long', needle: TAG + 'longval TTTT' }])
  const page = {
    items: events, total_matches: events.length, truncated: false, next_cursor: null,
    coverage: {
      state: 'partial', unknown: true, parsed: 8, fallback: 1, skipped: 0, verified_ranges: [], verified_ranges_total: 0,
      reason_codes: [raw('reason', 'html'), 'malformed'], reason_codes_total: 2, truncated: false,
    },
    snapshot_id: uuid(90), snapshot_token: 'tok-' + raw('token', 'html'),
  }
  const progress = {
    state: 'partial', pending: 2, deferred: 1, active: 1, failed: 1, covered: 5,
    oldest_pending_at: T, last_covered_at: T, reason: raw('progress', 'ui'),
  }

  const findings = [0, 1, 2].map(i => {
    const d = 'findingDetail' + i
    return {
      id: uuid(30 + i), case_id: CASE_ID, title: field(['findings', 'graph'], 'ftitle' + i, KINDS[i * 2 % KINDS.length]),
      severity: ['high', 'medium', null][i], certainty: ['observed', 'inferred', 'possible'][i],
      summary: i === 2 ? field(d, 'fsum' + i, 'md') : raw('fsum' + i, 'md'),
      created_by: 'detect', created_at: T, evidence: [{ evidence_id: ev[0], locator: raw('floc' + i, 'url') }],
      ref: 'F-000' + (i + 1), kind: i === 2 ? 'manual' : 'rule_match', rule_id: uuid(40 + i),
      tactics: [field(d, 'tac' + i, 'md')], techniques: [field('findings', 'tec' + i, 'bidi')],
      host: { id: uuid(60), display: field('findings', 'fhost' + i, 'ui') }, host_mismatch: i === 1,
      evidence_id: ev[0], first_seen: T, last_seen: T, occurrence_count: 2,
    }
  })
  const occurrence = (i, fid, d) => ({
    id: i + 1, finding_id: fid, evidence_id: ev[0], channel: field(d, 'chan' + i, 'html'), event_id: 4688,
    record_id: 1000 + i, record_id_text: '100' + i + cp(0x202e), happened_at: i === 1 ? null : T,
    time_as_claimed: i === 1 ? field(d, 'claim' + i, 'term') : null,
    fields: { CommandLine: raw('cmd' + i, 'handler'), [field(d, 'ckey' + i, 'bidi')]: 'v' },
    display_fields: { CommandLine: { parts: display(field(d, 'dcmd' + i, 'md')).parts, truncated: i === 1 } },
  })
  const detailCache = new Map()
  const findingDetail = f => detailCache.get(f.id) ?? (detailCache.set(f.id, findingDetailOf(f)), detailCache.get(f.id))
  const findingDetailOf = f => {
    const i = findings.indexOf(f)
    const d = 'findingDetail' + i
    return {
      ...f, rule_authors: [field(d, 'auth', 'bidi')],
      rule_references: [field(d, 'ref0', 'url'), 'https://attacker.invalid/m3h-ref-clean'],
      entities: [{ id: uuid(61), kind: 'process', display: field(d, 'ent', 'html', 8), role: field(d, 'role', 'ui', 8) }],
      hosts: [{ id: uuid(60), display: field(d, 'fdhost', 'term') }],
      evidence_item: { id: ev[0], original_name: field(d, 'fdev', 'md', 8), sha256: sha[0], size_bytes: 69632 },
      run_status: 'done', occurrences: { items: [occurrence(0, f.id, d), occurrence(1, f.id, d)], next_cursor: null },
    }
  }
  const timeline = [0, 1, 2].map(i => ({
    id: i + 1, finding_id: findings[i].id, evidence_id: ev[0], channel: field('timeline', 'tchan' + i, 'bidi'), event_id: 4688,
    record_id: 1000 + i, record_id_text: '100' + i + cp(0x202e), happened_at: T, time_as_claimed: null,
    fields: { CommandLine: raw('tcmd' + i, 'handler') },
    finding_ref: 'F-000' + (i + 1), finding_title: field('timeline', 'ttitle' + i, KINDS[(i + 3) % KINDS.length]),
    severity: 'high', host: { id: uuid(60), display: raw('thost' + i, 'ui') }, host_display: raw('thost' + i, 'ui'),
  }))
  const evidence = [0, 1].map(i => ({
    id: ev[i], case_id: CASE_ID, sha256: sha[i], size_bytes: 69632, kind: 'event_log',
    original_name: i === 0 ? evidenceName : field('evidence', 'evname2', 'html'),
    source: { kind: 'upload', note: raw('evsrc' + i, 'url') }, added_at: T, added_by: 'operator',
    display_kind: 'event_log', event_log: true,
    analysis: { status: i === 0 ? 'failed' : 'partial', message: i === 0 ? field('evidenceDetail', 'evmsg0', 'ui') : raw('evmsg1', 'ui'), findings: 1, run_id: null },
  }))
  const collections = [{
    id: uuid(70), case_id: CASE_ID, endpoint_id: uuid(80), endpoint_hostname: field(['collections', 'graph'], 'chost', 'handler'), profile: 'triage',
    status: 'failed', message: field('collectionsDetail', 'cmsg', 'css'), stats: { files_done: 1, files_total: 2, files_failed: 1, bytes_done: 10 },
    requested_at: T, started_at: T, finished_at: T,
  }]
  const endpoints = { items: [{ id: uuid(80), hostname: field(['endpoints', 'picker'], 'ehost', 'bidi'), os: raw('eos', 'term'), last_seen_at: T, connected: true }],
    collector: { reachable: false, since: T } }
  const entityNode = (n, kind, label, attrs = null) => ({ id: 'entity:' + uuid(n), kind: 'entity', entity_kind: kind, label, attrs, first_seen: T, last_seen: T, links: 1 })
  const nodes = [
    entityNode(60, 'host', field('graphHosts', 'ghost', 'bidi')),
    entityNode(61, 'process', raw('gproc', 'html'), { [raw('akey', 'ui')]: raw('aval', 'handler') }),
    entityNode(62, 'account', raw('gacct', 'md')),
    entityNode(63, 'file', raw('gfile', 'term')),
    entityNode(64, 'address', raw('gaddr', 'url')),
    { id: 'evidence:' + ev[0], kind: 'evidence', label: evidenceName, size_bytes: 69632, sha256: sha[0], status: 'failed', event_log: true },
    { id: 'endpoint:' + uuid(80), kind: 'endpoint', label: endpoints.items[0].hostname, os: raw('gos', 'ui'), connected: true },
    { id: 'collection:' + uuid(70), kind: 'collection', label: collections[0].endpoint_hostname, status: 'failed', message: collections[0].message, progress: collections[0].stats },
    ...findings.map(f => ({
      id: 'finding:' + f.id, kind: 'finding', label: f.title, severity: f.severity, certainty: f.certainty, ref: f.ref,
      host: f.host, host_display: f.host.display, count: 2, first_seen: T, last_seen: T,
    })),
  ]
  const edges = [
    ...findings.map(f => ({ id: 'involves:' + f.id, kind: 'involves', source: 'finding:' + f.id, target: 'entity:' + uuid(60), role: raw('erole', 'ui'), count: 2, first_seen: T, last_seen: T })),
    { id: 'supports:1', kind: 'supports', source: 'evidence:' + ev[0], target: 'finding:' + findings[0].id },
    { id: 'ran:1', kind: 'ran_on', source: 'entity:' + uuid(61), target: 'entity:' + uuid(60), count: 1, first_seen: T, last_seen: T },
    { id: 'ranas:1', kind: 'ran_as', source: 'entity:' + uuid(61), target: 'entity:' + uuid(62), count: 1, first_seen: T, last_seen: T },
    { id: 'wrote:1', kind: 'wrote', source: 'entity:' + uuid(61), target: 'entity:' + uuid(63), count: 1, first_seen: T, last_seen: T },
    { id: 'conn:1', kind: 'connected_to', source: 'entity:' + uuid(61), target: 'entity:' + uuid(64), count: 1, first_seen: T, last_seen: T },
  ]
  const graph = { case_id: CASE_ID, collector: { reachable: false, since: T }, version: 1, truncated: false, dropped_nodes: 0, endpoints_outside: 0, nodes: [...nodes], edges: [...edges] }
  // Many findings with hostile titles put the trail into the shapes level, where labels are drawn on canvas.
  for (let i = 0; i < 420; i++) {
    const id = 'finding:' + uuid(1000 + i)
    nodes.push({ id, kind: 'finding', label: raw('fill' + i, KINDS[i % KINDS.length]), severity: 'low', certainty: 'observed', ref: 'F-' + (1000 + i),
      host: { id: uuid(60), display: 'h' }, host_display: 'h', count: 1, first_seen: T, last_seen: T })
    edges.push({ id: 'fillsup:' + i, kind: 'supports', source: 'evidence:' + ev[0], target: id })
  }
  const graphBig = { ...graph, nodes, edges }
  const entityCache = new Map()
  const entity = id => entityCache.get(id) ?? (entityCache.set(id, entityOf(id)), entityCache.get(id))
  const entityOf = id => {
    const n = nodes.find(x => x.id === 'entity:' + id)
    return {
      id, case_id: CASE_ID, kind: n.entity_kind, display: field('entity', 'edisplay', 'html'),
      attrs: { [raw('ekey', 'term')]: raw('eval', 'md'), nested: { [raw('nkey', 'bidi')]: [raw('nval', 'html')] } },
      first_seen: T, last_seen: T,
      findings: { items: findings.map(f => ({ id: f.id, ref: f.ref, title: f.title, severity: f.severity, certainty: f.certainty, roles: [raw('erole', 'ui')], created_at: T })), next_cursor: null, total: 3 },
      neighbours: { items: [{ edge_id: 'ran:1', edge_kind: 'ran_on', direction: 'out', certainty: 'observed', count: 1, first_seen: T, last_seen: T,
        entity: { id: uuid(62), kind: 'account', display: field('entity', 'neigh', 'handler') } }], next_cursor: null, total: 1 },
    }
  }
  const custody = {
    items: [{ id: 1, evidence_id: ev[0], at: T, actor: field('evidenceDetail', 'actor', 'bidi'), action: 'received',
      detail: { [raw('dkey', 'term')]: raw('dval', 'html') }, prev_hash: '0'.repeat(64), entry_hash: hex64('c1') }],
    chain_valid: true, legacy: false, file_verified_at: T, file_verify_failed_at: null,
  }
  const detection = {
    engine: { name: 'synthetic', version: '1', ruleset_version: '1' },
    runs: [{ id: uuid(95), evidence_id: ev[0], evidence_name: evidenceName, status: 'failed', message: raw('dmsg', 'ui'), matched_events: 0, findings: 0,
      engine: 'synthetic', engine_version: '1', ruleset_version: '1', created_at: T, started_at: T, finished_at: T, source_endpoint: raw('dend', 'bidi') }],
    waiting: [{ evidence_id: ev[1], evidence_name: raw('dwait', 'md') }],
  }
  const operator = { id: uuid(1), name: field('shell', 'operator', 'bidi'), investigator: true }
  const kase = { id: CASE_ID, ref: 'C-0001', title: field('cases', 'ctitle', 'html'), status: 'open', created_by: uuid(1), created_by_name: field('cases', 'cby', 'md'), created_at: T, updated_at: T }
  const profiles = [{ id: 'triage', title: field('pickerProfile', 'ptitle', 'handler'), description: field('pickerProfile', 'pdesc', 'ui') }]
  return { ...extended(findings[0], evidence[0]), ids: { ev, sha, findings: findings.map(f => f.id), entity: uuid(61), events: events.map(e => e.id) },
    operator, kase, events, page, progress, findings, findingDetail, timeline, evidence, collections, endpoints, graph, graphBig, entity, custody, detection, profiles }
}

const model = {
  configured: false, family: null, model: null, host: null, stays_on_network: true, data_notice: '', connect_hint: null, label: 'No model configured',
  qualification: { state: 'not_checked', label: 'Not checked', limits: [], reasons: [], checked_at: null },
}

/** Answer one API request. Returns undefined for a route the gate does not know, so the caller records it. */
export function answer(fx, method, pathname, search) {
  const json = (body, status = 200, headers = {}) => ({ status, json: body, headers })
  const p = pathname.replace(/^\/api\/v1\//, '')
  if (method === 'GET' && p === 'session') return json({ operator: fx.operator, expires_at: '2099-01-01T00:00:00Z' })
  if (method === 'GET' && p === 'status') return json({ version: 'fixture', profile: 'dev', database: 'ok', schema_version: 1, model: 'not configured', started_at: '2026-01-01T00:00:00Z', ready: true })
  if (method === 'GET' && p === 'cases') return json({ items: [fx.kase] })
  if (method === 'GET' && p === 'model') return json(model)
  if (method === 'GET' && p === 'endpoints') return json(fx.endpoints)
  if (method === 'GET' && p === 'collection-profiles') return json({ items: fx.profiles })
  let m = /^cases\/([^/]+)(?:\/(.*))?$/.exec(p)
  if (m && m[1] === CASE_ID) {
    const sub = m[2] ?? ''
    if (method === 'POST' && sub === 'evidence' && fx.extended) return json({ error: 'fixture' }, 400)
    if (method !== 'GET') return undefined
    const empty = { items: [], next_cursor: null }
    switch (sub) {
      case '': return json(fx.kase)
      case 'evidence': return json({ items: fx.refreshed ? [fx.updatedEvidence, fx.evidence[1]] : fx.evidence })
      case 'collections': return json({ items: fx.collections })
      case 'findings': return json({ items: fx.findings, next_cursor: null, search_capped: false })
      case 'timeline': return json({ items: fx.timeline, next_cursor: null })
      case 'graph/projection': {
        const { nodes, edges } = fx.useBig ? fx.graphBig : fx.graph
        return json({ revision: '1', scope: 'fixture', nextCursor: null, caseStatus: 'open', coverage: [], nodes,
          edges: edges.map(e => ({ id: e.id, sourceId: e.source, targetId: e.target, predicate: e.kind, label: e.kind,
            certainty: 'observed', evidence: [], reason: null, time: { bestUtc: T } })) })
      }
      case 'graph/changes': return json({ after: '1', through: '1', scope: 'fixture', reset: false, coverage: [],
        caseStatus: 'open', upsertNodes: [], upsertEdges: [], removeNodeIds: [], removeEdgeIds: [] })
      case 'graph': return json(fx.useBig ? fx.graphBig : fx.graph, 200, { etag: fx.useBig ? '"g2"' : '"g1"' })
      case 'detection': return json(fx.detection)
      case 'investigations': case 'collection-targets': return json(empty)
      case 'notes': return json({ ...empty, items: [fx.note] })
      case 'reach-requests': return json(fx.extended ? { items: [fx.reach] } : empty)
      case 'briefs': return json(fx.briefs)
      case 'briefs/citations/evidence/' + fx.ids.ev[0]: return json(fx.citation)
      case 'analysis-progress': return json(fx.progress)
      case 'event-records': return json(fx.page)
      case 'event-records.csv': return { status: 200, body: 'Text: x\n', headers: { 'content-type': 'text/csv', 'content-disposition': 'attachment; filename="events.csv"', 'x-fartex-coverage': 'partial', 'x-fartex-coverage-unknown': 'true' } }
      case 'events': return { hold: true }
    }
    m = /^event-records\/([0-9a-f]{64})$/.exec(sub)
    if (m) { const e = fx.events.find(x => x.id === m[1]); return e ? json(e) : json({ error: 'not_found' }, 404) }
    return undefined
  }
  m = /^findings\/([^/]+)(?:\/(occurrences))?$/.exec(p)
  if (m && method === 'GET') {
    const f = fx.findings.find(x => x.id === m[1])
    if (!f) return json({ error: 'not_found' }, 404)
    const d = fx.findingDetail(f)
    return json(m[2] ? d.occurrences : d)
  }
  m = /^entities\/([^/]+)$/.exec(p)
  if (m && method === 'GET') return json(fx.entity(m[1]))
  m = /^evidence\/([^/]+)\/custody$/.exec(p)
  if (m && method === 'GET') return json(fx.custody)
  return undefined
}
