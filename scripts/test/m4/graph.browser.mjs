// Stage as /tests/browser/run.mjs in build/browser.Dockerfile with the M3
// fixture alongside, dist at /portal and writable /results. Run --network none.
import assert from 'node:assert/strict'
import { chromium } from 'playwright-core'
import { answer, CASE_ID, makeFixture } from './hostile.fixture.mjs'

const origin = 'http://127.0.0.1:7791'
// Measurement only. Keep this path usable against the pre-folding portal.
const baseline = process.env.FXG10_BASELINE === '1'
const off = [], errors = []
const fx = makeFixture()
Object.assign(fx.kase, { title: 'Endpoint activity', created_by_name: 'Operator 01' })
fx.operator.name = 'Operator 01'
fx.collections = []
fx.endpoints.items = []
fx.timeline = []
fx.evidence = [{ ...fx.evidence[0], original_name: 'Session-01.evtx', source: { kind: 'upload' }, analysis: { status: 'done' } }]
const evidenceId = fx.evidence[0].id
const evidence = [{ kind: 'event', evidenceId, objectId: 'record-01', locator: null }]
const id = n => '00000000-0000-4000-8000-' + String(n).padStart(12, '0')
const entity = (n, kind, label) => ({ kind: 'entity', id: 'entity:' + id(n), entity_kind: kind, label })
const finding = n => ({ kind: 'finding', id: 'finding:' + id(n), label: 'Session signal ' + n, ref: 'F-' + n,
  host: { id: id(1), display: 'Host 01' }, severity: 'high', certainty: 'possible', count: 1 })
const asFinding = f => ({ ...f, id: f.id.slice(8), case_id: CASE_ID, title: f.label, kind: 'rule_match',
  summary: 'Shared session interval', created_at: fx.kase.created_at, created_by: 'detect', evidence_id: evidenceId,
  evidence: [{ evidence_id: evidenceId, locator: 'record-01' }], tactics: [], techniques: [], occurrence_count: 1 })
const nodes = [entity(1, 'host', 'Host 01'), entity(2, 'host', 'Host 02'), entity(3, 'account', 'Account 03'),
  entity(4, 'process', 'Task 04'), entity(5, 'address', 'Peer 05'), entity(6, 'file', 'Artifact 06'),
  { kind: 'evidence', id: 'evidence:' + evidenceId, label: 'Session-01.evtx', size_bytes: 69632 }, finding(10)]
function edge(n, a, b, predicate, certainty = 'observed', list = nodes) {
  return { id: 'edge-' + n, sourceId: list[a].id, targetId: list[b].id, predicate, label: predicate.replaceAll('_', ' '),
    certainty, revision: '1', review: 'unreviewed', time: {}, evidence, reason: certainty === 'observed' ? null :
      { ruleId: 'Rule 01', version: 'v1', explanation: 'Shared session interval', premises: evidence } }
}
const edges = [edge(1,6,7,'supports','possible'), edge(2,6,7,'supports'), edge(3,2,0,'logged_on_to','possible'),
  edge(4,2,1,'logged_on_to'), edge(5,3,0,'ran_on'), edge(6,3,2,'ran_as','inferred'), edge(7,3,4,'connected_to'),
  edge(8,3,5,'wrote'), edge(9,7,3,'involves'), edge(10,7,0,'involves')]
const projection = { revision: '1', scope: 'synthetic', coverage: [], nextCursor: null, caseStatus: 'open', nodes, edges }
// Force a marker on an adjacent-column route even if ordinary captions all fit.
const longCaption = 'logged on to (123456789012345)'
const markerCase = { ...projection, edges: edges.map(e => e.id === 'edge-3' ? { ...e, label: longCaption } : e) }

// Keep the parallel supports and the first shared account from the small
// case. Each subsequent session connects adjacent hosts via a shared account.
function sessions() {
  const ns = [...nodes], es = [...edges]
  const add = node => ns.push(node) - 1
  const link = (a, b, word, certainty) => es.push(edge(es.length + 1, a, b, word, certainty, ns))
  const hosts = [0, 1]
  for (let i = 3; i <= 10; i++) hosts.push(add(entity(100 + i, 'host', 'Host ' + String(i).padStart(2, '0'))))
  for (let i = 1; i <= 9; i++) {
    const seq = String(i + 1).padStart(2, '0')
    const certainty = ['possible','inferred','observed'][i % 3]
    const account = add(entity(200 + i, 'account', 'Service ' + seq))
    const proc = add(entity(300 + i, 'process', 'sync-' + seq + '.exe'))
    const file = add(entity(400 + i, 'file', 'report-' + seq + '.csv'))
    const address = add(entity(500 + i, 'address', '192.0.2.' + (i + 1)))
    const host = hosts[i]
    link(account, host, 'logged_on_to', certainty)
    if (hosts[i + 1]) link(account, hosts[i + 1], 'logged_on_to')
    link(proc, host, 'ran_on')
    link(proc, account, 'ran_as', 'inferred')
    link(proc, file, 'wrote', certainty)
    link(proc, address, 'connected_to')
    if (i === 9) continue
    const signal = add({ ...finding(600 + i), label: ['Session overlap', 'File activity', 'Connection change'][i % 3] + ' ' + seq,
      host: { id: ns[host].id.slice(7), display: ns[host].label }, severity: ['high','medium','low'][i % 3], certainty,
      at: new Date(Date.parse(fx.kase.created_at) + i * 60000).toISOString() })
    link(6, signal, 'supports', certainty)
    for (const target of [host, proc, file, address]) link(signal, target, 'involves', certainty)
  }
  assert.equal(ns.length, 60)
  return { ...projection, nodes: ns, edges: es }
}

function dense(count, supports) {
  const ns = nodes.slice(0, 7), es = edges.slice(2, 8)
  for (let i = 0; i < count; i++) {
    const severity = i % 10 === 0 ? 'high' : i % 2 === 0 ? 'medium' : 'low'
    const label = ['Session overlap', 'Unexpected file change', 'Connection change'][i % 3] + ' ' + (1000 + i)
    const index = ns.push({ ...finding(1000 + i), severity, label }) - 1
    if (supports) es.push(edge(1000 + i, 6, index, 'supports', ['observed', 'inferred', 'possible'][i % 3], ns))
  }
  return { ...projection, nodes: ns, edges: es }
}
const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', headless: true,
  args: ['--disable-component-update', '--disable-background-networking'] })

// Observe actual native strokes, filled arrowheads and caption backgrounds.
// The fixture uses one CSS pixel per canvas pixel. Ignore the renderer's
// separate Path2D node outlines and the hit regions used for interaction.
function install() {
  const original = window.fetch
  window.fetch = (url, init) => {
    if (!String(url).endsWith('/events')) return original(url, init)
    return Promise.resolve(new Response(new ReadableStream({ start(controller) {
      let serial = 0
      window.invalidate = () => controller.enqueue(new TextEncoder().encode('id: ' + (++serial) + '\nevent: graph.changed\ndata: {}\n\n'))
    } }), { headers: { 'content-type': 'text/event-stream' } }))
  }
  const ctx = CanvasRenderingContext2D.prototype
  const paths = new WeakMap()
  for (const name of ['beginPath', 'moveTo', 'lineTo', 'roundRect', 'stroke', 'fill']) {
    const orig = ctx[name]
    ctx[name] = function (...args) {
      if (this.canvas.matches('.graph-labels') && !(args[0] instanceof Path2D)) {
        const [x, y, w, h] = args
        const path = paths.get(this)
        if (name === 'beginPath') paths.set(this, { points: [], parts: [] })
        if (name === 'moveTo' && path?.points.length) {
          path.parts.push(path.points)
          path.points = []
        }
        if (name === 'moveTo' || name === 'lineTo') path?.points.push({ x, y })
        if (name === 'roundRect') path.box = { left: x, top: y, right: x + w, bottom: y + h }
        if (name === 'stroke' && path?.points.length >= 2) {
          // One stroke with two moveTo subpaths paints the feeder and spine.
          // Keep both actual runs, with no phantom segment between them.
          if (path.parts.length) window.frame.trunks.push([...path.parts, path.points])
          else {
            window.frame.lines.push(path.points)
            window.frame.dashes.push(this.getLineDash())
            window.frame.strokes.push({ color: this.strokeStyle, alpha: this.globalAlpha, width: this.lineWidth, cap: this.lineCap })
          }
        }
        if (name === 'fill' && path?.points.length === 3) window.frame.arrows.push(path.points)
        if (name === 'fill' && path?.box) window.frame.background = path.box
      }
      return orig.apply(this, args)
    }
  }
  const clear = ctx.clearRect, text = ctx.fillText
  ctx.clearRect = function (...args) {
    if (this.canvas.matches('.graph-labels')) {
      window.frame = { lines: [], trunks: [], dashes: [], strokes: [], arrows: [], captions: [], boxes: [], time: document.timeline.currentTime }
      window.framesSeen?.push(window.frame)
    }
    return clear.apply(this, args)
  }
  ctx.fillText = function (word, ...args) {
    if (this.canvas.matches('.graph-labels') && /^([1-9]\d*|(supports|holds|records|involves|logged on to|ran on|ran as|connected to|wrote)( \(\d+\))?)$/.test(word)) {
      if (window.dropCaption) return
      if (!window.frame.hover) {
        const box = this.canvas.getBoundingClientRect()
        window.frame.hover = [box.x + args[0] + 3, box.y + args[1]]
      }
      window.frame.captions.push(word)
      const width = this.measureText(word).width
      window.frame.boxes.push({ ...window.frame.background, x: args[0] - (this.textAlign === 'center' ? width / 2 : 0), y: args[1], width })
      window.frame.background = null
    }
    return text.call(this, word, ...args)
  }
}

function sample() {
  const hosts = document.querySelector('.graph.hosts')
  const all = selector => [...document.querySelectorAll(selector)]
  const names = all(hosts ? '.host-relationship' : '[aria-label="Relationships"] [role=listitem]').map(el => el.getAttribute('aria-label'))
  const lines = hosts ? all('.host-relationship > path:first-of-type').filter(el => getComputedStyle(el).visibility === 'visible') : window.frame.lines
  const captions = hosts ? all('.host-relationship-label,.host-relationship-marker').filter(el => getComputedStyle(el).visibility === 'visible' && el.textContent.trim()) : window.frame.captions
  const bare = hosts ? lines.filter(line => !captions.some(c => c.closest('.host-relationship') === line.parentElement)).length : lines.length - captions.length
  const positions = Object.fromEntries(all('.gcard,.hm-node').map(el => {
    const circle = el.matches('.hm-node') && el.querySelector('circle')
    const { x,y } = circle ? { x: circle.cx.baseVal.value, y: circle.cy.baseVal.value } : el.getBoundingClientRect()
    return [el.dataset.id ?? el.getAttribute('aria-label').split(',')[0], [x,y]]
  }))
  return { lines: lines.length, captions: captions.length, bare, names, positions, camera: document.querySelector('.glayer')?.style.transform,
    words: hosts ? captions.map(el => el.textContent) : captions, count: document.querySelector('.bundle .gcard-name')?.textContent,
    selection: document.querySelector('.gcard.selected')?.dataset.id,
    focus: document.activeElement.closest('.gcard')?.dataset.id ?? document.activeElement.getAttribute('aria-label') }
}

function verify(row, on) {
  assert.ok(row.lines > 0, 'no lines')
  assert.equal(row.captions, on ? row.lines : 0, 'caption mismatch')
  if (on) assert.equal(row.bare, 0, 'bare line')
  assert.ok(row.names.length >= row.lines && row.names.every(Boolean), 'missing text')
}
function stable(before, after) {
  assert.ok(Object.keys(before.positions).length > 0)
  for (const [id, point] of Object.entries(before.positions)) assert.deepEqual(after.positions[id], point, 'node moved')
  for (const key of ['camera','selection','focus']) assert.equal(after[key], before[key], key)
}

function canvasGeometry() {
  const { x, y, width, height } = document.querySelector('.graph-labels').getBoundingClientRect()
  const cards = [...document.querySelectorAll('.gcard')].map(card => {
    const r = card.getBoundingClientRect()
    return { id: card.dataset.id, title: card.title, left: r.left - x, right: r.right - x, top: r.top - y, bottom: r.bottom - y }
  })
  const items = [...document.querySelectorAll('[aria-label="Relationships"] [role=listitem]')]
  const names = items.map(el => el.getAttribute('aria-label'))
  const markers = items.filter(el => el.dataset.marker).map(el => ({
    number: el.dataset.marker, name: el.getAttribute('aria-label'), description: el.getAttribute('aria-description'),
  }))
  const status = document.querySelector('.relationship-hint')?.textContent
  // Composite the actual stroke over the computed stage colour, including
  // both the colour's own alpha and any opacity set on the drawing context.
  const pixel = new OffscreenCanvas(1, 1).getContext('2d', { willReadFrequently: true })
  const background = getComputedStyle(document.querySelector('.graph-stage')).backgroundColor
  const rgb = () => [...pixel.getImageData(0, 0, 1, 1).data].slice(0, 3)
  const strokes = window.frame.strokes.map(s => {
    pixel.globalAlpha = 1
    pixel.fillStyle = background
    pixel.fillRect(0, 0, 1, 1)
    const base = rgb()
    pixel.globalAlpha = s.alpha
    pixel.fillStyle = s.color
    pixel.fillRect(0, 0, 1, 1)
    return { ...s, base, ink: rgb() }
  })
  return { ...window.frame, strokes, cards, x, y, width, height, names, markers, status }
}

const overlaps = (a, b) => a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom
const midY = r => (r.top + r.bottom) / 2
const near = (a, b) => Math.abs(a - b) <= 1
function disjoint(boxes) {
  for (let i = 0; i < boxes.length; i++) {
    assert.ok(!boxes.slice(0, i).some(b => overlaps(b, boxes[i])), 'overlapping captions')
  }
}

function contrast(a, b) {
  const luminance = rgb => rgb.reduce((sum, value, i) => {
    const c = value / 255
    return sum + [0.2126, 0.7152, 0.0722][i] * (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
  }, 0)
  const ratio = (luminance(a) + 0.05) / (luminance(b) + 0.05)
  return Math.max(ratio, 1 / ratio)
}

// Count pairs of actual painted segments. A trunk painted once contributes
// once, even when several branches meet it. Never deduplicate overpainting.
function geometryCounts({ lines, trunks = [], captions }) {
  const segments = []
  let crossings = 0, overlaps = 0
  for (const [index, path] of [...lines, ...trunks.flat()].entries()) {
    for (let j = 1; j < path.length; j++) {
      const a = path[j - 1], b = path[j]
      assert.ok(a.x === b.x || a.y === b.y, 'diagonal route')
      const axis = a.y === b.y ? 'x' : 'y'
      const lane = axis === 'x' ? a.y : a.x
      const lo = Math.min(a[axis], b[axis]), hi = Math.max(a[axis], b[axis])
      if (lo === hi) continue
      for (const s of segments) {
        if (s.axis === axis) {
          if (s.lane === lane && Math.max(lo, s.lo) < Math.min(hi, s.hi)) overlaps++
        } else if (s.index !== index && lo < s.lane && s.lane < hi && s.lo < lane && lane < s.hi) crossings++
      }
      segments.push({ index, axis, lane, lo, hi })
    }
  }
  return { crossings, overlaps, markers: captions.filter(word => /^[1-9]\d*$/.test(word)).length }
}

function checkLanes(data, small = false) {
  const counts = geometryCounts(data)
  assert.equal(counts.overlaps, 0, 'shared relationship segment')
  if (small) assert.ok(counts.crossings <= 2, 'too many Activity crossings: ' + counts.crossings)
  return counts
}

function lineStatus(lines, markers, folded = 0) {
  const count = lines + (lines === 1 ? ' line' : ' lines') + ' visible' + (folded ? ' · ' + folded + ' folded' : '')
  return markers ? count + ' · ' + markers + (markers === 1 ? ' caption' : ' captions') + ' on hover' : count
}

const midX = c => (c.left + c.right) / 2
const inFrame = (c, { width, height }) => midY(c) >= 34 && midY(c) <= height && midX(c) >= 0 && midX(c) <= width
const activityColumns = ['host', 'account', 'process', 'file', 'address', 'finding']
function column(card, doc) {
  const node = doc.nodes.find(n => n.id === card.id)
  const col = activityColumns.indexOf(node?.entity_kind ?? node?.kind ?? card.id.split(':')[1])
  assert.ok(col >= 0, 'unknown Activity column for ' + card.id)
  return col
}

// Derive the expected fold from the fixture and mounted cards, independently
// of the renderer, the indicators and the footer's own count.
function activityLinks(data, doc) {
  const visible = data.cards.filter(c => inFrame(c, data))
  // Both fixtures fit at opening scale. An uncited item may be represented
  // by a group card. Resolve that card by kind and the full directed name.
  const endpoint = (id, matches) => visible.find(c => c.id === id) ??
    visible.find(c => c.id.startsWith('group:' + doc.nodes.find(n => n.id === id)?.entity_kind + ':') && matches(c))
  const links = doc.edges.filter(e => e.predicate !== 'supports').map(e => {
    const certainty = e.certainty[0].toUpperCase() + e.certainty.slice(1)
    const source = endpoint(e.sourceId, c => data.names.some(n => n.startsWith(c.title + ' ' + e.label + ' ')))
    assert.ok(source, 'missing Activity source ' + e.id)
    const name = c => source.title + ' ' + e.label + ' ' + c.title + ' · ' + certainty
    const target = endpoint(e.targetId, c => data.names.includes(name(c)))
    assert.ok(target, 'missing Activity target ' + e.id)
    return { source, target, name: name(target), word: e.label, edge: e,
      long: Math.abs(column(source, doc) - column(target, doc)) > 1 }
  })
  assert.deepEqual(links.map(e => e.name).sort(), [...data.names].sort(), 'Activity fixture endpoints or names missing')
  return links
}

function checkOutside(path, source, target, cards) {
  const top = Math.min(...cards.map(c => c.top))
  const left = Math.min(source.right, target.right), right = Math.max(source.left, target.left)
  const columns = new Set(cards.filter(c => left < midX(c) && midX(c) < right).map(midX))
  assert.ok(columns.size, 'no intervening Activity column')
  // Only the two port stubs may run at card height. Check even short
  // horizontal steps between columns against the top of the whole stack.
  const runs = path.slice(1).flatMap((p, i) => {
    const q = path[i]
    return p.y === q.y && p.x !== q.x ? [{ left: Math.min(p.x, q.x), right: Math.max(p.x, q.x), y: p.y }] : []
  })
  const outside = runs.slice(1, -1)
  const message = 'long Activity link inside rows ' + source.title + ' → ' + target.title
  assert.ok(outside.length && outside.every(run => run.y > 34 && run.y < top), message)
  for (const x of columns) {
    assert.ok(outside.some(run => run.left < x && x < run.right), message)
    assert.ok(![runs[0], runs.at(-1)].some(run => run.left < x && x < run.right), message)
  }
}

// Match branches to the source through the actual feeder and vertical
// spine. Reconstructing a full path per target would count the spine N times.
function checkComb({ cards, lines, boxes }, paths, doc) {
  const clean = doc.nodes.length === 60
  const source = cards.find(c => clean ? c.id === nodes[6].id : c.id.startsWith('case:'))
  assert.equal(paths.length, 2, 'expected one feeder and one shared vertical trunk')
  const [connector, rail] = paths
  assert.equal(rail.length, 2, 'bent comb spine')
  if (clean) assert.equal(connector.length, 2, 'bent evidence feeder')
  const [a, b] = rail, start = connector[0], joint = connector.at(-1)
  const teeth = lines.filter(path => path[0].x === a.x)
  assert.ok(near(start.x, source.right) && near(start.y, midY(source)) && start.x < joint.x &&
    joint.x === a.x && a.x === b.x, 'trunk detached from source')
  if (clean) assert.equal(teeth.length, doc.nodes.filter(n => n.kind === 'finding').length, 'wrong branch count')
  assert.ok(teeth.length > 1, 'isolated trunk')
  const ys = [joint.y]
  for (const path of teeth) {
    assert.ok(path.length === 2 && path[0].x === a.x && path[0].y === path[1].y &&
      path[1].x > a.x, 'branch detached from shared trunk')
    ys.push(path[0].y)
  }
  assert.equal(Math.min(a.y, b.y), Math.min(...ys), 'trunk top')
  assert.equal(Math.max(a.y, b.y), Math.max(...ys), 'trunk bottom')
  for (const [p, q] of paths.flatMap(path => path.slice(1).map((b, i) => [path[i], b]))) {
    assert.ok(p.x === q.x || p.y === q.y, 'diagonal trunk')
    const rect = { left: Math.min(p.x, q.x), right: Math.max(p.x, q.x), top: Math.min(p.y, q.y), bottom: Math.max(p.y, q.y) }
    assert.ok(!cards.some(c => c !== source && overlaps(rect, c)), 'trunk crosses card')
    assert.ok(!boxes.some(box => overlaps(rect, box)), 'trunk crosses caption')
  }
  return [a.x, source]
}

const countedSupport = 'Session-01.evtx supports (2) Session signal 10 · Possible'
function checkCanvas(data, doc, view, on, expandedRow) {
  const { cards, lines, arrows, captions, boxes, dashes, strokes, width, height, names, markers, status, trunks } = data
  assert.equal(lines.length, arrows.length, 'missing arrow')
  assert.equal(boxes.length, on ? lines.length : 0, 'missing caption box')
  disjoint(boxes)
  if (view === 'trail' && doc.nodes.length === 60) {
    assert.equal(trunks.length, 1, 'expected one shared trunk stroke')
    checkLanes(data)
  } else if (doc.nodes.length <= 60) assert.equal(trunks.length, 0, 'unexpected arrowless stroke')
  const feeders = new Map(trunks.map(paths => checkComb(data, paths, doc)))
  assert.equal(feeders.size, trunks.length, 'duplicate fan trunk')
  const links = view === 'activity' && activityLinks(data, doc)
  const reached = new Set(), details = []
  for (const [i, path] of lines.entries()) {
    const start = path[0], end = path.at(-1)
    const port = p => cards.find(c => p.y > c.top && p.y < c.bottom &&
      (near(c.left, p.x) || near(c.right, p.x)))
    const target = port(end)
    const branch = feeders.get(start.x)
    const source = branch ?? port(start)
    assert.ok(source && target, 'unanchored route ' + JSON.stringify({ start, end }))
    const counted = view === 'trail' && source.id === nodes[6].id && target.id === finding(10).id
    const activity = links && links.find(e => e.source === source && e.target === target)
    const edge = links ? activity?.edge : counted ? { label: 'supports (2)', certainty: 'possible' } :
      doc.edges.find(e => source.id === e.sourceId && target.id === e.targetId)
    const context = source.id.startsWith('case:')
    const word = context && target.id.startsWith('evidence:') ? 'holds'
      : context && target.id.startsWith('finding:') && !doc.edges.some(e => e.targetId === target.id && e.predicate === 'supports')
        ? 'records' : edge?.label
    assert.ok(word, 'unexpected directed pair ' + source.id + ' → ' + target.id)
    reached.add(target.id)
    const certainty = edge?.certainty ?? 'observed'
    const title = certainty[0].toUpperCase() + certainty.slice(1)
    const name = source.title + ' ' + word + ' ' + target.title + ' · ' + title
    if (!context) assert.ok(names.includes(name), 'missing directed relationship ' + name)
    const marker = /^[1-9]\d*$/.test(captions[i]) ? captions[i] : null
    details.push({ source: source.id, target: target.id, name, word, certainty: title, marker })
    if (view === 'activity') {
      const direct = { left: Math.min(start.x, end.x), right: Math.max(start.x, end.x), top: end.y, bottom: end.y }
      const blocked = cards.some(c => c !== source && c !== target && overlaps(direct, c))
      if (activity.long) checkOutside(path, source, target, cards)
      else if (near(midY(source), midY(target)) && !blocked) assert.equal(path.length, 2, 'same-row elbow ' + name)
      if (certainty === 'possible') {
        const s = strokes[i]
        assert.ok(s.width >= 2.4 && s.cap === 'round', 'faint dots')
        assert.ok(contrast(s.ink, s.base) >= 3, 'low dotted contrast')
      }
    }
    assert.deepEqual(dashes[i], { observed: [], inferred: [6, 4], possible: [1, 4] }[edge?.certainty ?? 'observed'],
      'stroke certainty for ' + word)
    // In Activity the source can be in a later column than its target.
    const forward = source.left < target.left
    const sign = forward ? 1 : -1
    assert.ok((branch || near(start.x, forward ? source.right : source.left)) && near(end.x, forward ? target.left : target.right), 'wrong card edge')
    if (branch) assert.ok(near(end.y, midY(target)), 'branch misses finding centre')
    const turn = path.at(-2)
    assert.ok(turn.y === end.y && sign * (end.x - turn.x) > 0, 'wrong approach to arrow')
    const [tip, a, b] = arrows[i]
    assert.ok(near(tip.x, end.x) && near(tip.y, end.y) && sign * (tip.x - a.x) > 0 && sign * (tip.x - b.x) > 0 &&
      (a.y - tip.y) * (b.y - tip.y) < 0, 'arrow misses target')
    for (let j = 1; j < path.length; j++) {
      const p = path[j - 1], q = path[j]
      assert.ok(p.x === q.x || p.y === q.y, 'diagonal route')
      const segment = { left: Math.min(p.x, q.x), right: Math.max(p.x, q.x), top: Math.min(p.y, q.y), bottom: Math.max(p.y, q.y) }
      const collision = cards.find(c => c !== source && c !== target && overlaps(segment, c))
      assert.ok(!collision, 'route crosses card ' + JSON.stringify({ name, path, collision }))
      assert.ok(!boxes.some((box, k) => i !== k && overlaps(segment, box)), 'route crosses unrelated caption ' + name)
    }
    if (!on) continue
    if (marker) {
      assert.ok(markers.some(m => m.number === marker && m.name === name && m.description === 'Marker ' + marker),
        'marker missing full accessible name or number')
    } else assert.equal(captions[i], word, 'caption belongs to another route')
    const box = boxes[i]
    // Captions can slide back along a branch or move to another segment.
    // Their centres must still lie on their own line, including at bends.
    const cx = (box.left + box.right) / 2, cy = midY(box)
    assert.ok(near(box.y, cy) && path.slice(1).some((q, j) => {
      const p = path[j]
      return cx >= Math.min(p.x, q.x) - 1 && cx <= Math.max(p.x, q.x) + 1 &&
        cy >= Math.min(p.y, q.y) - 1 && cy <= Math.max(p.y, q.y) + 1
    }), 'caption detached from route')
    assert.ok(box.x >= box.left && box.x + box.width <= box.right, 'text outside caption')
    assert.ok(box.left >= 0 && box.right <= width && box.top >= 0 && box.bottom <= height, 'clipped caption')
    assert.ok(!cards.some(c => overlaps(box, c)), 'caption crosses card')
  }
  let folded = 0
  if (view === 'activity') {
    const dense = doc.nodes.length >= 60
    const counts = checkLanes(data, !dense)
    const expected = links.filter(e => !dense || !e.long || e.source.id === expandedRow)
    folded = links.length - expected.length
    assert.ok(!dense || folded > 0, 'no folded Activity links')
    const drawn = details.map(d => d.name)
    assert.equal(drawn.length, new Set(drawn).size, 'duplicate Activity relationship')
    assert.deepEqual(drawn.sort(), expected.map(e => e.name).sort(), 'wrong visible Activity links')
    if (doc.nodes.length === 60 && expandedRow === undefined) {
      assert.equal(links.length, 93, 'Activity relationship total')
      assert.equal(lines.length, 47, 'default Activity visible lines')
      assert.equal(folded, 46, 'default Activity folded lines')
      assert.equal(lines.length + folded, links.length, 'unaccounted Activity relationships')
      // HEAD measured 124 crossings and 17 markers. Keep the clean default.
      assert.equal(counts.crossings, 0, 'default Activity crossings')
      assert.equal(counts.markers, 0, 'default Activity markers')
    }
    if (!dense) {
      assert.equal(links.length, 8, 'small Activity must show every relationship')
      if (doc !== markerCase) assert.equal(counts.markers, 0, 'small Activity markers')
      assert.equal(details.filter(d => d.source === finding(10).id && d.word === 'involves').length, 2)
    }
    assert.ok(details.some(d => d.certainty === 'Possible'), 'no dotted Activity line')
  } else if (doc.nodes.length > 8) {
    const visible = cards.filter(c => c.id.startsWith('finding:') &&
      c.top >= 34 && c.bottom <= height && c.left >= 0 && c.right <= width)
    assert.ok(visible.length > 1, 'no visible fan')
    for (const finding of visible) assert.ok(reached.has(finding.id), 'fan misses visible finding ' + finding.id)
    console.log('Fan reaches all', visible.length, 'fully visible findings')
  }
  if (view === 'trail' && doc.nodes.length <= 60) {
    assert.deepEqual(details.filter(d => d.target === finding(10).id).map(d => d.name), [countedSupport], 'parallel supports branches')
    assert.deepEqual(names.filter(n => n.includes(' Session signal 10 · ')), [countedSupport], 'parallel supports names')
    if (on) assert.ok(captions.includes('supports (2)'), 'missing counted supports caption')
  }
  const numbers = details.filter(d => d.marker).map(d => d.marker)
  if (view === 'trail' && doc.nodes.length === 60) assert.equal(numbers.length, 0, '60-node Trail markers')
  assert.equal(new Set(numbers).size, numbers.length, 'duplicate marker')
  assert.equal(markers.length, numbers.length, 'marker count mismatch')
  const expectedStatus = lineStatus(lines.length, numbers.length, folded) + ' · Labels ' + (on ? 'on' : 'off')
  assert.ok((' · ' + status).includes(' · ' + expectedStatus), 'incorrect relationship status ' + status)
  return details
}

function hostGeometry() {
  const body = document.querySelector('.hosts-body')
  const viewport = body.getBoundingClientRect()
  const visible = el => el && getComputedStyle(el).visibility === 'visible' && el.getClientRects().length
  const anchor = (arc, id) => {
    const node = document.querySelector((arc ? '.host-row' : '.hm-node') + '[data-host-id="' + id + '"]')
    const r = (arc ? node : node.querySelector('circle')).getBoundingClientRect()
    return { x: arc ? r.right : (r.left + r.right) / 2, y: (r.top + r.bottom) / 2 }
  }
  const inside = p => p.x >= viewport.left && p.x <= viewport.left + body.clientWidth &&
    p.y >= viewport.top && p.y <= viewport.top + body.clientHeight
  // Both fixtures link each consecutive pair of host IDs via a shared account.
  // Derive required paths from the actual rows and ring, even if an entire
  // relationship group has been removed from the SVG.
  const ids = [...document.querySelectorAll('.host-row[data-host-id]')].map(el => el.dataset.hostId).sort()
  const expected = []
  for (const arc of [true, false]) {
    for (let i = 1; i < ids.length; i++) {
      const pair = [ids[i - 1], ids[i]]
      if (pair.every(id => inside(anchor(arc, id)))) expected.push([arc, ...pair].join('|'))
    }
  }
  const links = []
  for (const group of document.querySelectorAll('.host-relationship')) {
    const path = group.querySelector('path:first-of-type')
    const text = [...group.querySelectorAll('.host-relationship-label,.host-relationship-marker')].find(visible)
    const element = group.querySelector('.host-marker-box') ?? text
    const box = visible(element) ? element.getBoundingClientRect().toJSON() : null
    if (!visible(path) && !box) continue
    const arc = !!group.closest('.host-arcs')
    const point = length => {
      const { x, y } = path.getPointAtLength(length).matrixTransform(path.getScreenCTM())
      return { x, y }
    }
    const pair = [group.dataset.a, group.dataset.b].sort()
    links.push({ arc, key: [arc, ...pair].join('|'), box, single: text && text.querySelectorAll('tspan').length <= 1 && !!text.textContent.trim(),
      marker: group.dataset.marker, word: text?.textContent, name: group.getAttribute('aria-label'), description: group.getAttribute('aria-description'),
      anchors: pair.map(id => anchor(arc, id)),
      ends: visible(path) ? [point(0), point(path.getTotalLength())] : [] })
  }
  return { links, expected, status: document.querySelector('.relationship-hint')?.textContent, top: viewport.top, bottom: viewport.top + body.clientHeight,
    left: viewport.left, right: viewport.left + body.clientWidth, scroll: body.scrollTop }
}

function checkHosts({ links, expected, status, top, bottom, left, right }, on) {
  assert.deepEqual(links.map(l => l.key).sort(), expected.slice().sort(), 'missing or extra host line')
  const markers = links.filter(l => l.marker)
  assert.equal(new Set(markers.map(l => l.marker)).size, markers.length, 'duplicate host marker')
  assert.equal(status.trim(), lineStatus(links.length, markers.length) + ' ·', 'host relationship status')
  disjoint(links.map(l => l.box).filter(Boolean))
  for (const { ends, anchors, single, box, marker, name, word, description } of links) {
    assert.equal(ends.length, 2, 'orphan host caption')
    assert.equal(!!box, on, 'bare host line')
    if (on) {
      if (marker) {
        assert.equal(word, marker, 'incorrect host marker number')
        assert.equal(description, 'Marker ' + marker, 'missing accessible host marker number')
      }
      assert.ok(marker ? name.includes('shares account (') : name.includes(word), 'missing named host relationship')
      assert.ok(single && box.height < 22, 'wrapped host caption')
      assert.ok(box.top >= top && box.bottom <= bottom && box.left >= left && box.right <= right, 'clipped host caption')
    }
    for (const end of ends) {
      assert.ok(end.y >= top && end.y <= bottom && end.x >= left && end.x <= right, 'host endpoint clipped on scroll')
    }
    for (const anchor of anchors) {
      assert.ok(ends.some(p => near(p.x, anchor.x) && near(p.y, anchor.y)), 'line misses host')
    }
  }
}

async function clippedHostLabels(page) {
  // Expose the row endpoints and arc, but clip the normal caption column.
  const body = page.locator('.hosts-body')
  await body.evaluate(el => { el.style.width = '590px' })
  const group = page.locator('.host-arcs .host-relationship[data-marker]').first()
  await group.waitFor()
  const data = await page.evaluate(hostGeometry)
  checkHosts(data, true)
  const label = (await group.getAttribute('aria-label')).match(/shares account \([^)]+\)/)?.[0]
  assert.ok(label, 'unnamed clipped relationship')
  const tooltip = page.getByRole('tooltip').filter({ hasText: label })
  const box = await group.locator('.host-marker-box').boundingBox()
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2)
  await tooltip.waitFor()
  await page.mouse.move(1, 1)
  await tooltip.waitFor({ state: 'hidden' })
  await group.focus()
  await tooltip.waitFor()
  await group.blur()
  await body.evaluate(el => { el.style.width = '' })
  await page.waitForTimeout(100)
}

async function scrollHosts(page, on, mutate) {
  const body = page.locator('.hosts-body')
  for (const position of ['top', 'rows', 'map']) {
    await body.evaluate((el, position) => {
      const map = el.querySelector('.hosts-linkmap').getBoundingClientRect()
      const center = el.scrollTop + map.y - el.getBoundingClientRect().y + (map.height - el.clientHeight) / 2
      el.scrollTop = position === 'top' ? 0 : position === 'rows' ? 153 : center
    }, position)
    await page.waitForTimeout(100)
    const data = await page.evaluate(hostGeometry)
    checkHosts(data, on)
    if (position !== 'top') assert.ok(data.scroll > 0, 'Hosts did not scroll')
    if (position === 'top') assert.ok(data.links.some(l => l.arc), 'no row links')
    if (position === 'map') assert.ok(data.links.some(l => !l.arc), 'no ring links')
    if (mutate && position === 'map') {
      const [first, second] = data.links.filter(l => !l.arc)
      assert.ok(second, 'need two ring captions')
      second.box = first.box
      assert.throws(() => checkHosts(data, on), /overlapping captions/)
      geometryCaught++
    }
    if (mutate && position === 'top') {
      assert.throws(() => checkHosts({ ...data, links: data.links.slice(1) }, on), /missing or extra host line/)
      geometryCaught++
      const link = data.links.find(l => l.arc)
      link.ends[0].x += 8
      assert.throws(() => checkHosts(data, on), /line misses host/)
      link.ends[0].y = data.top - 1
      assert.throws(() => checkHosts(data, on), /endpoint clipped/)
      geometryCaught += 2
    }
  }
  await body.evaluate(el => { el.scrollTop = 0 })
  await page.waitForTimeout(100)
  if (on) await clippedHostLabels(page)
}

// Mutate the measured geometry without changing the next frame or still.
function mutateCanvas(data, doc, view) {
  const check = () => checkCanvas(data, doc, view, true)
  data.arrows[0][0].x += 12
  assert.throws(check, /arrow misses target/)
  data.arrows[0][0].x -= 12
  data.boxes[0].top += 6
  assert.throws(check, /caption detached/)
  data.boxes[0].top -= 6
  const p = data.lines[0][0], q = data.lines[0][1]
  const x = (p.x + q.x) / 2, y = (p.y + q.y) / 2
  data.cards.push({ id: 'obstacle', left: x - 2, right: x + 2, top: y - 2, bottom: y + 2 })
  assert.throws(check, /route crosses card/)
  geometryCaught += 3
}

function mutateActivity(data, doc, details) {
  const index = details.findIndex(d => d.certainty === 'Possible')
  const change = (edit, expected) => {
    const copy = structuredClone(data)
    edit(copy)
    assert.throws(() => checkCanvas(copy, doc, 'activity', true), expected)
    activityCaught++
  }
  change(d => { d.strokes[index].ink = d.strokes[index].base }, /low dotted contrast/)
  change(d => { d.strokes[index].width = 1 }, /faint dots/)
  change(d => { d.dashes[index] = [] }, /stroke certainty/)
  change(d => { d.captions[index] = '' }, /caption belongs/)
  // The first finding has only long links, so use a finding with a visible
  // adjacent link. Its accessible name alone must not satisfy the draw check.
  const findingIndex = details.findIndex(d => d.word === 'involves')
  assert.ok(findingIndex >= 0, 'no visible finding to mutate')
  change(d => {
    for (const field of ['lines', 'arrows', 'dashes', 'strokes', 'captions', 'boxes']) {
      d[field] = d[field].filter((_, i) => i !== findingIndex)
    }
  }, /wrong visible Activity links/)
  change(d => { d.status = '0 lines visible · Labels on' }, /incorrect relationship status/)
  change(d => { d.captions[index] = '999' }, /marker missing full accessible name/)
  const straight = data.lines.findIndex(path => path.length === 2)
  assert.ok(straight >= 0, 'no straight Activity line')
  change(d => {
    const [a, b] = d.lines[straight]
    d.lines[straight] = [a, { ...a, y: a.y + 8 }, { ...b, y: b.y + 8 }, b]
  }, /same-row elbow/)
  const [a, b] = data.lines[straight]
  assert.throws(() => checkLanes({ ...data, lines: [...data.lines, [b, { x: (a.x + b.x) / 2, y: a.y }]] }), /shared relationship segment/)
  activityCaught++
  change(d => { d.status = d.status.replace(/\d+ folded/, '0 folded') }, /incorrect relationship status/)
  assert.throws(() => checkCanvas(data, doc, 'activity', true, finding(10).id), /wrong visible Activity links/)
  activityCaught++
}

function mutateComb(data, doc) {
  const check = d => checkCanvas(d, doc, 'trail', true)
  const detached = structuredClone(data)
  const tooth = detached.lines.find(p => p.at(-1).x > data.cards.find(c => c.id === nodes[6].id).right)
  tooth[0].x += 4
  assert.throws(() => check(detached), /wrong branch count/)
  assert.throws(() => check({ ...data, trunks: [] }), /shared trunk stroke/)
  assert.throws(() => checkLanes({ ...data, trunks: [...data.trunks, ...data.trunks] }), /shared relationship segment/)
  assert.throws(() => check({ ...data, captions: data.captions.map(c => c === 'supports (2)' ? 'supports' : c) }), /caption belongs/)
  geometryCaught += 4
}

function mutateSmall(data, doc, details) {
  const i = details.findIndex(d => d.word === 'connected to')
  const path = data.lines[i]
  const direct = structuredClone(data)
  direct.lines[i] = [path[0], path.at(-1)]
  assert.throws(() => checkCanvas(direct, doc, 'activity', true), /long Activity link inside rows/)
  // Cross an actual horizontal stroke at three distinct interior points.
  const [a, b] = data.lines.find(p => p.length === 2)
  const extra = [0.25, 0.5, 0.75].map(t => {
    const x = a.x + t * (b.x - a.x)
    return [{ x, y: a.y - 1 }, { x, y: a.y + 1 }]
  })
  assert.throws(() => checkLanes({ ...data, lines: [...data.lines, ...extra] }, true), /too many Activity crossings/)
  smallCaught += 2
}

async function checkHint(page, { word, certainty }) {
  await page.locator('.relationship-hint').filter({ hasText: word + ' · ' + certainty }).waitFor()
}

async function checkMarkers(page, data, details, focus, button) {
  if (!data.markers.length) return
  const tooltip = d => page.getByRole('tooltip').filter({ hasText: d.word + ' · ' + d.certainty }).waitFor()
  for (const [i, d] of details.entries()) {
    if (!d.marker) continue
    const box = data.boxes[i]
    await page.mouse.move(data.x + (box.left + box.right) / 2, data.y + midY(box))
    await tooltip(d)
    await page.mouse.move(1, 1)
    await page.getByRole('tooltip').waitFor({ state: 'hidden' })
  }
  // Follow the accessible order from a fresh graph focus to a numbered line.
  const first = details.find(d => d.marker)
  await focus.press(']')
  for (let i = 0; i < data.names.indexOf(first.name); i++) await page.keyboard.press(']')
  await tooltip(first)
  await button.focus()
  await page.getByRole('tooltip').waitFor({ state: 'hidden' })
}

function sameRoutes(before, after) {
  for (const key of ['lines', 'trunks', 'arrows', 'dashes', 'names', 'cards']) {
    assert.deepEqual(after[key], before[key], 'changed ' + key)
  }
}

async function checkFolds(page, doc, data, theme, shot) {
  const links = activityLinks(data, doc).filter(e => e.long)
  const rows = Map.groupBy(links, e => e.source.id)
  const controls = page.locator('button.relationship-fold')
  const control = id => page.locator('button.relationship-fold[data-source="' + id + '"]')
  const first = finding(10).id, second = nodes[3].id
  assert.ok(rows.has(first) && rows.has(second), 'missing long links on both source cards')
  const checkControls = async expanded => {
    const buttons = await controls.evaluateAll(items => items.map(el => ({
      source: el.dataset.source, expanded: el.getAttribute('aria-expanded'), text: el.innerText.trim(),
      name: el.getAttribute('aria-label'), focusable: !el.disabled && el.tabIndex >= 0 && el.checkVisibility(),
    })))
    assert.deepEqual(buttons.map(b => b.source).sort(), [...rows.keys()].sort(), 'one indicator per source')
    for (const b of buttons) {
      const members = rows.get(b.source)
      assert.ok(b.name?.includes(members[0].source.title) && b.focusable, 'inaccessible fold indicator')
      assert.equal(b.expanded, String(b.source === expanded), 'wrong expanded source ' + b.source)
      const label = new Set(members.map(e => e.word)).size === 1 ? members[0].word : 'links'
      const count = members.length + ' ' + label
      assert.ok(b.name.includes(count), 'missing accessible fold count')
      if (b.source !== expanded) assert.equal(b.text, '+' + count, 'wrong indicator count')
    }
  }
  const read = async (id, on) => {
    const count = data.lines.length + (rows.get(id)?.length ?? 0)
    await page.waitForFunction(([count, on, folded]) => window.frame.arrows.length === count &&
      window.frame.captions.length === (on ? count : 0) &&
      document.querySelector('.relationship-hint').textContent.includes(count + ' lines visible · ' + folded + ' folded'),
      [count, on, links.length - (rows.get(id)?.length ?? 0)])
    // Two source controls may have the same count. Wait through the paint
    // and React's marker update even when the previous footer also matched.
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
    await checkControls(id)
    const frame = await page.evaluate(canvasGeometry)
    const details = checkCanvas(frame, doc, 'activity', on, id)
    assert.deepEqual(frame.names, data.names, 'expansion changed accessible order')
    return { frame, details }
  }
  await checkControls()
  await control(first).focus()
  const { frame, details } = await read(first, true)
  await page.keyboard.press('l')
  sameRoutes(frame, (await read(first, false)).frame)
  for (const [i, detail] of details.entries()) {
    if (detail.source !== first) continue
    await page.mouse.move(frame.x + midX(frame.boxes[i]), frame.y + midY(frame.boxes[i]))
    await checkHint(page, detail)
  }
  await page.mouse.move(1, 1)
  await page.keyboard.press('l')
  sameRoutes(frame, (await read(first, true)).frame)
  // Pointer focus plus click must expand once, replacing the keyboard row.
  await control(second).click()
  await read(second, true)
  await control(second).click()
  sameRoutes(data, (await read(undefined, true)).frame)
  await page.mouse.move(1, 1)
  const lower = finding(607).id
  await control(lower).focus()
  const expanded = await read(lower, true)
  console.log('FXG10 expanded', theme, expanded.frame.status, geometryCounts(expanded.frame))
  if (theme === 'light') await shot('activity-60-expanded-light')
  await page.keyboard.press('Escape')
  sameRoutes(data, (await read(undefined, true)).frame)
}

async function checkMembers(inspector) {
  assert.equal(await inspector.locator('.relationship-inspector-label').innerText(), 'supports (2)')
  const group = inspector.getByRole('group', { name: 'Individual assertions' })
  const members = group.getByRole('button')
  assert.deepEqual(await members.evaluateAll(items => items.map(el => el.dataset.relationshipId).sort()), ['edge-1', 'edge-2'])
  // Select in reverse order to finish on the assertion with the reasoning
  // and evidence exercised by the existing inspector mutation.
  for (const [id, certainty] of [['edge-2', 'Observed'], ['edge-1', 'Possible']]) {
    const member = group.locator('button[data-relationship-id="' + id + '"]')
    assert.ok((await member.innerText()).includes('supports · ' + certainty))
    await member.click()
    assert.equal(await member.getAttribute('aria-pressed'), 'true')
    assert.equal(await group.locator('[aria-pressed="true"]').count(), 1)
    const text = await inspector.innerText()
    assert.ok(text.includes(id + ' · ' + certainty), 'wrong assertion selected')
    assert.equal(text.includes('Shared session interval'), certainty === 'Possible', 'wrong member reasoning')
    await inspector.getByText(/Open evidence/).first().waitFor()
  }
}

let caught = 0, bundleCaught = 0, geometryCaught = 0, activityCaught = 0, smallCaught = 0
async function exercise(theme, view, doc, groupWord) {
  const host = view === 'hosts', mid = doc.nodes.length === 60
  const findings = doc.nodes.filter(n => n.kind === 'finding')
  fx.findings = findings.map(asFinding)
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, colorScheme: theme,
    reducedMotion: 'no-preference', serviceWorkers: 'block' })
  await context.addInitScript(install)
  let append = false, deny = false
  const page = await context.newPage()
  page.setDefaultTimeout(groupWord ? 20000 : 6000)
  page.on('pageerror', e => { errors.push(e.message); console.error(e.message) })
  await context.route('**/*', async route => {
    const url = new URL(route.request().url())
    if (url.origin !== origin) { off.push(url.origin); return route.abort() }
    const path = url.pathname
    if (!path.startsWith('/api/')) return route.fulfill({ path: '/portal' + (path === '/' ? '/index.html' : path) })
    if (path === '/api/v1/attention' || path === '/api/v1/cases/' + CASE_ID + '/attention') {
      return route.fulfill({ json: { items: [], nextCursor: null } })
    }
    if (path.endsWith('/graph/projection')) return route.fulfill({ json: doc })
    if (path.endsWith('/graph/changes')) {
      if (deny) return route.fulfill({ status: 403, json: { error: 'forbidden' } })
      const after = url.searchParams.get('after')
      const added = append && after === '1'
      const extra = host ? { ...edge('append',2,0,'logged_on_to'), targetId: 'entity:' + id(12) }
        : groupWord === 'supports' || view === 'trail' && !groupWord ? { ...edge('append',6,7,'supports'), targetId: finding(11).id }
        : view === 'activity' ? { ...edge('append',7,3,'involves'), sourceId: finding(11).id } : null
      return route.fulfill({ json: { after, through: added ? '2' : after, scope: 'synthetic', reset: false,
        upsertNodes: added ? host ? [finding(11), entity(12, 'host', 'Host 12')] : [finding(11)] : [],
        upsertEdges: added && extra ? [{ ...extra, revision: '2' }] : [], removeNodeIds: [], removeEdgeIds: [], coverage: [], caseStatus: 'open' } })
    }
    const result = answer(fx, 'GET', path, url.search)
    return route.fulfill({ status: result?.status ?? 404, json: result?.json ?? {} })
  })
  const shot = name => page.screenshot({ path: '/results/' + name + '.png' })
  const settle = () => page.waitForTimeout(450)
  const button = page.getByRole('button', { name: 'Relationship labels', exact: true })
  const focus = page.locator(host ? '.host-relationship[tabindex="0"]' : 'button.gcard').first()
  const mutate = theme === 'light' && view === 'trail' && !mid
  const grow = async () => {
    append = true
    fx.findings.push(asFinding(finding(11)))
    await page.evaluate(() => window.invalidate())
  }
  try {
    await page.goto(origin + '/#/cases')
    await page.locator('a.row-link').first().waitFor()
    assert.equal(await page.evaluate(() => performance.getEntriesByType('resource').some(e => e.name.includes('GraphView-'))), false)
    if (groupWord) {
      await bundles(page, theme, doc, findings, groupWord, grow, shot)
      return
    }
    await page.goto(origin + '/#/cases/' + CASE_ID)
    await page.getByRole('button', { name: { trail: 'Evidence trail', activity: 'Activity', hosts: 'Hosts' }[view], exact: true }).click()
    await focus.waitFor()
    await settle()
    if (baseline) {
      const data = await page.evaluate(() => window.frame)
      assert.ok(data.arrows.length && data.lines.length && data.captions.length, 'empty baseline')
      console.log('FXG10_BASELINE', JSON.stringify({ theme, view, nodes: doc.nodes.length,
        lines: data.arrows.length, ...geometryCounts(data) }))
      return
    }
    if (doc === markerCase) {
      const data = await page.evaluate(canvasGeometry)
      const details = checkCanvas(data, doc, view, true)
      assert.ok(details.some(d => d.marker && d.word === longCaption), 'long caption did not exercise marker fallback')
      await checkMarkers(page, data, details, focus, button)
      await button.click()
      await settle()
      const hidden = await page.evaluate(canvasGeometry)
      checkCanvas(hidden, doc, view, false)
      sameRoutes(data, hidden)
      console.log(theme, 'long caption marker hover, focus, name, status and toggle passed')
      return
    }
    let hover, names
    for (const on of [true, false]) {
      if (!on) await button.click()
      await settle()
      assert.equal(await button.getAttribute('aria-pressed'), String(on))
      const row = await page.evaluate(sample)
      console.log(doc.nodes.length, theme, view, on, row.lines, row.captions, row.names.length)
      if (!mid) await shot(view + '-' + (on ? 'on-' : 'off-') + theme)
      else if (on && (theme === 'light' || !host)) await shot((view === 'trail' ? 'case' : view) + '-60-' + theme)
      else if (!on && view === 'trail' && theme === 'light') await shot('case-60-labels-off-light')
      verify(row, on)
      if (host && !mid) checkHosts(await page.evaluate(hostGeometry), on)
      else {
        const mutateGeometry = mid && on && theme === 'light'
        if (host) await scrollHosts(page, on, mutateGeometry)
        else {
          const data = await page.evaluate(canvasGeometry)
          const details = checkCanvas(data, doc, view, on)
          if (on) {
            console.log('FXG10', JSON.stringify({ theme, view, nodes: doc.nodes.length, lines: data.lines.length, ...geometryCounts(data) }))
            await checkMarkers(page, data, details, focus, button)
            // Hold the camera and focus fixed. Every unlabelled path must
            // have an identical labelled counterpart when L is pressed.
            await button.click()
            await settle()
            const hidden = await page.evaluate(canvasGeometry)
            checkCanvas(hidden, doc, view, false)
            sameRoutes(data, hidden)
            await page.keyboard.press('l')
            await settle()
            assert.equal(await button.getAttribute('aria-pressed'), 'true')
            const restored = await page.evaluate(canvasGeometry)
            sameRoutes(data, restored)
            assert.deepEqual(restored.captions, data.captions, 'unstable captions')
            if (view === 'activity' && mid) await checkFolds(page, doc, data, theme, shot)
            if (view === 'activity' && !mid && theme === 'light') mutateSmall(data, doc, details)
            if (mutateGeometry && view === 'activity') mutateActivity(data, doc, details)
            if (mutateGeometry && view === 'trail') mutateComb(data, doc)
          } else {
            for (const [i, path] of data.lines.entries()) {
              const tip = path.at(-1), tail = path.at(-2).x - tip.x
              // Crowded lanes can turn less than 14px from the arrow.
              hover = [data.x + tip.x + Math.sign(tail) * Math.min(14, Math.abs(tail) - 1), data.y + tip.y]
              await page.mouse.move(...hover)
              await checkHint(page, details[i])
            }
            await page.mouse.move(1, 1)
          }
          if (mutateGeometry) mutateCanvas(data, doc, view)
        }
      }
      if (view === 'trail') {
        assert.ok(row.names.includes(countedSupport), 'missing counted supports')
      } else if (mid && !host) {
        assert.ok(row.names.includes('Service 02 logged on to Host 02 · Inferred'), 'reverse direction and certainty')
        assert.ok(row.names.includes('sync-02.exe wrote report-02.csv · Inferred'), 'forward direction and certainty')
      }
      if (mid && !host) {
        for (const certainty of ['Observed', 'Inferred', 'Possible']) assert.ok(row.names.some(name => name.endsWith(' · ' + certainty)),
          'missing ' + certainty + ' accessible text')
      }
      if (on) names = row.names
      else assert.deepEqual(row.names, names, 'toggle changed accessible relationships')
      if (!host) {
        if (on) hover = await page.evaluate(() => window.frame.hover)
        await page.evaluate(() => { window.framesSeen = [] })
        await page.mouse.move(...hover)
      } else await page.locator('.host-row').first().hover()
      await settle()
      verify(await page.evaluate(sample), on)
      if (!host && !on) await page.mouse.move(1, 1)
      await focus.press(']')
      if (host) {
        // The relationship list receives keyboard focus below both SVGs.
        // Return to the rows before requiring visible lines again.
        await page.locator('.inspect-link:focus').waitFor()
        await page.locator('.hosts-body').evaluate(el => { el.scrollTop = 0 })
      }
      await settle()
      verify(await page.evaluate(sample), on)
      if (!on) await traverse(page, host, row.names, view === 'activity')
      await button.focus()
      await page.mouse.move(1, 1)
      if (!host) await checkFrames(page, on)
      if (mutate && on) {
        await page.evaluate(() => { window.dropCaption = true })
        await focus.press(']')
        await settle()
        const bare = await page.evaluate(sample)
        assert.throws(() => verify(bare, true), /caption mismatch/)
        caught++
        await page.evaluate(() => { window.dropCaption = false })
      }
      if (!host) {
        const checkZoom = mid && view === 'activity'
        const camera = () => page.locator('.glayer').evaluate(el => {
          const { a, d, e, f } = new DOMMatrixReadOnly(getComputedStyle(el).transform)
          return [a, d, e, f]
        })
        const original = checkZoom && await camera()
        await page.evaluate(() => { window.framesSeen = [] })
        await page.getByRole('button', { name: 'Zoom in (+)' }).click()
        await settle()
        if (checkZoom) assert.notDeepEqual(await camera(), original, 'zoom in did not move the Activity camera')
        await page.getByRole('button', { name: 'Zoom out (-)' }).click()
        await settle()
        if (checkZoom) assert.deepEqual(await camera(), original, 'Activity camera changed after zoom round trip')
        await checkFrames(page, on)
      }
    }
    if (mutate) {
      await page.evaluate(() => document.querySelector('[aria-label="Relationships"]').remove())
      const missing = await page.evaluate(sample)
      assert.throws(() => verify(missing, false), /missing text/)
      caught++
      await page.reload()
      await focus.waitFor()
      assert.equal(await button.getAttribute('aria-pressed'), 'false')
    }
    if (!host) await focus.press('ArrowRight')
    else {
      await page.locator('.hosts-body').evaluate(el => { el.scrollTop = 0 })
      await settle()
      await focus.focus()
    }
    await settle()
    const before = await page.evaluate(sample)
    if (!host) assert.ok(before.selection && before.focus)
    await grow()
    if (host) await page.locator('.hosts-summary').filter({ hasText: (findings.length + 1) + ' findings' }).waitFor()
    else await page.locator('[aria-label="Relationships"] [aria-label*="Session signal 11"]').first().waitFor({ state: 'attached' })
    await settle()
    const after = await page.evaluate(sample)
    stable(before, after)
    if (host) assert.equal(Object.keys(after.positions).length, mid ? 11 : 3)
    if (mutate) {
      await page.evaluate(() => { document.querySelector('.gcard').style.translate = '8px' })
      const moved = await page.evaluate(sample)
      assert.throws(() => stable(before, moved), /node moved/)
      caught++
      await page.evaluate(() => { document.querySelector('.gcard').style.translate = '' })
    }
    await focus.press(']')
    await page.keyboard.press('Enter')
    const inspector = page.getByRole('complementary', { name: 'Relationship inspector' })
    await inspector.waitFor()
    const content = await inspector.innerText()
    const checkPossible = values => assert.equal(values.at(-1), 'Possible', 'inspector certainty')
    const values = await inspector.locator('dd').allTextContents()
    checkPossible(values)
    if (!host) {
      assert.deepEqual(values.slice(0, 2), view === 'trail' ? ['Session-01.evtx', 'Session signal 10'] : ['Account 03', 'Host 01'])
      if (view === 'trail') await checkMembers(inspector)
      else assert.match(content, /Shared session interval/)
    }
    assert.match(content, host ? /shares account/ : view === 'trail' ? /supports/ : /logged on to/)
    assert.match(content, host ? /Host 01/ : /From/i)
    assert.match(content, host ? /Host 02/ : /To/i)
    await inspector.getByText(/Open evidence/).first().waitFor()
    if (mutate) {
      await shot('inspector')
      await page.evaluate(() => { document.querySelector('[aria-label="Relationship inspector"] dd:last-child').textContent = 'Observed' })
      const overstated = await inspector.locator('dd').allTextContents()
      assert.throws(() => checkPossible(overstated), /inspector certainty/)
      caught++
      await inspector.getByText(/Open evidence/).first().click()
      await inspector.waitFor({ state: 'detached' })
      await page.keyboard.press('l')
      await settle()
      assert.equal(await button.getAttribute('aria-pressed'), 'true')
      verify(await page.evaluate(sample), true)
    }
    if (mid && view === 'activity') {
      await inspector.getByRole('button', { name: 'Close relationship inspector' }).click()
      await inspector.waitFor({ state: 'detached' })
      await button.focus()
      await settle()
      const folded = 'Session signal 10 involves Task 04 · Observed'
      const index = after.names.indexOf(folded)
      assert.ok(index >= 0, 'missing folded relationship')
      await focus.press(']')
      for (let i = 0; i < index; i++) await page.keyboard.press(']')
      await checkHint(page, { word: 'involves', certainty: 'Observed' })
      await page.keyboard.press('Enter')
      await inspector.waitFor()
      assert.deepEqual(await inspector.locator('dd').allTextContents(), ['Session signal 10', 'Task 04', 'Observed'])
      assert.equal(await inspector.locator('.relationship-inspector-label').innerText(), 'involves')
      await inspector.getByText(/Open evidence/).first().waitFor()
    }
    deny = true
    await page.evaluate(() => window.invalidate())
    await page.getByText(/Viewing the graph requires/).waitFor()
    assert.equal(await page.locator('.graph-labels,.host-relationship,.relationship-inspector-label').count(), 0)
  } finally { await context.close() }
}

async function checkFrames(page, on) {
  const frames = await page.evaluate(() => {
    const seen = window.framesSeen
    window.framesSeen = null
    return seen
  })
  assert.ok(frames.length, 'no redraw')
  for (const frame of frames) {
    assert.equal(frame.arrows.length, frame.lines.length, 'arrow mismatch during motion')
    assert.equal(frame.captions.length, on ? frame.lines.length : 0, 'caption mismatch during motion')
  }
  assert.equal(new Set(frames.map(f => f.time)).size, frames.length, 'multiple redraws in one animation frame')
}

// Start with ] already pressed. Include folded relationships in both the
// accessible order and the keyboard traversal, including wrap in each direction.
async function traverse(page, host, names, activity) {
  if (host) await page.locator('.inspect-link:focus').waitFor()
  const expected = host ? await page.locator('.hosts-link-list li').allTextContents() : names
  const read = () => page.evaluate(host => host ? document.activeElement.closest('li')?.textContent
    : document.querySelector('.graph-stage [aria-live]')?.textContent.replaceAll(' — ', ' ').replace(/\.$/, ''), host)
  for (const name of expected) {
    assert.equal(await read(), name, 'bracket traversal')
    if (activity) {
      const word = name.match(/ (logged on to|ran on|ran as|connected to|wrote|involves|supports) /)?.[1]
      assert.ok(word, 'unknown Activity relationship')
      await checkHint(page, { word, certainty: name.split(' · ').at(-1) })
    }
    await page.keyboard.press(']')
  }
  assert.equal(await read(), expected[0])
  await page.keyboard.press('[')
  assert.equal(await read(), expected.at(-1))
}

function checkCount(row, n, word) {
  assert.equal(row.count, n + ' findings', 'card count')
  assert.ok(row.words.includes(word + ' (' + n + ')'), 'counted caption')
  assert.ok(row.names.some(name => name.includes(word + ' (' + n + ')')), 'counted accessible name')
}

async function bundles(page, theme, doc, findings, word, grow, shot) {
  const n = findings.length
  const card = page.locator('.gcard.bundle .gcard-main')
  // Time the case route from the already loaded case list. A stable draw has
  // the counted caption, cards and unchanged camera/geometry for three RAFs.
  await page.evaluate(({ url, caption }) => {
    window.framesSeen = []
    const start = performance.now()
    let previous, first, same = 0
    const sample = () => {
      const cards = [...document.querySelectorAll('.gcard')]
      const frame = window.frame
      if (cards.some(c => c.classList.contains('bundle')) && frame?.captions.includes(caption) && frame.lines.length === frame.captions.length) {
        const key = JSON.stringify([document.querySelector('.glayer').style.transform, frame.captions,
          cards.map(c => [c.dataset.id, c.getBoundingClientRect()])])
        if (key !== previous) { previous = key; first = performance.now(); same = 0 }
        if (++same === 3) { window.stableMs = first - start; return }
      } else { same = 0; previous = undefined }
      requestAnimationFrame(sample)
    }
    location.href = url
    requestAnimationFrame(sample)
  }, { url: origin + '/#/cases/' + CASE_ID, caption: word + ' (' + n + ')' })
  await card.waitFor()
  await page.waitForFunction(() => Number.isFinite(window.stableMs))
  const initial = await page.evaluate(sample)
  verify(initial, true)
  checkCount(initial, n, word)
  assert.equal(initial.names.length, 2, 'one counted fan and one case-to-evidence link')
  assert.ok(initial.names.some(name => name.includes(' holds Session-01.evtx')), 'case context')
  console.log(theme, n, 'findings, provisional software time to first stable frame, awaiting owner (ms)', await page.evaluate(() => window.stableMs))
  if (n === 500) await shot(theme === 'light' ? 'case-500' : 'case-500-dark')
  await card.press('Enter')
  const drawer = page.getByRole('region', { name: 'Bundle members' })
  await drawer.waitFor()
  if (word === 'supports') assert.match(await drawer.innerText(), /supports \(4993\) · Possible/)
  const ratings = await drawer.locator('.bundle-ratings .pill-label').allTextContents()
  for (const level of ['High', 'Medium', 'Low']) {
    const count = findings.filter(f => f.severity === level.toLowerCase()).length
    assert.ok(ratings.includes(level + ' ' + count), 'severity count for ' + level)
  }
  if (n === 500 && theme === 'light') await shot('case-500-members')
  const next = drawer.getByRole('button', { name: 'Next page' })
  const refs = []
  const readPage = () => drawer.locator('.bundle-member').evaluateAll(items =>
    items.map(item => !item.disabled && item.getBoundingClientRect().height > 0 && item.querySelector('.mono')?.textContent))
  const checkPage = list => {
    assert.ok(list.length && list.every(Boolean), 'no reachable members')
    assert.equal(new Set(list).size, list.length, 'duplicate member')
  }
  while (refs.length < n) {
    const pageRefs = await readPage()
    checkPage(pageRefs)
    if (!refs.length && n === 500 && theme === 'light') {
      await page.evaluate(() => {
        const labels = document.querySelectorAll('.bundle-member .mono')
        labels[0].textContent = labels[1].textContent
      })
      const duplicated = await readPage()
      assert.throws(() => checkPage(duplicated), /duplicate member/)
      bundleCaught++
    }
    refs.push(...pageRefs)
    if (refs.length < n) await next.press('Enter')
  }
  const expected = findings.map(f => f.ref).sort()
  assert.deepEqual(refs.slice().sort(), expected, 'member references')
  assert.equal(await next.isEnabled(), false)
  console.log(theme, n, 'unique members reachable', new Set(refs).size)
  await drawer.getByRole('button', { name: 'Expand group' }).click()
  await drawer.waitFor({ state: 'detached' })
  await page.locator('.gcard[data-kind="finding"]').first().waitFor()
  await page.waitForTimeout(350)
  const expanded = await page.evaluate(sample)
  verify(expanded, true)
  assert.equal(expanded.names.filter(name => name.includes(' ' + word + ' ')).length, n)
  const visible = await page.evaluate(() => {
    const stage = document.querySelector('.graph-stage').getBoundingClientRect()
    return [...document.querySelectorAll('.gcard[data-kind="finding"]')].filter(card => {
      const r = card.getBoundingClientRect()
      return r.left < stage.right && r.right > stage.left && r.top < stage.bottom && r.bottom > stage.top
    }).length
  })
  assert.ok(visible && expanded.words.filter(c => c === word).length <= visible, 'expanded fan reaches offscreen findings')
  if (n === 500 && theme === 'light') await shot('case-500-expanded')
  if (n === 500) checkCanvas(await page.evaluate(canvasGeometry), doc, 'trail', true)
  await page.getByRole('button', { name: 'Collapse group' }).click()
  await card.waitFor()
  await card.focus()
  await page.waitForTimeout(350)
  const before = await page.evaluate(sample)
  checkCount(before, n, word)
  await grow()
  await page.locator('.gcard.bundle .gcard-new[aria-label="Changed"]').waitFor()
  await page.waitForTimeout(350)
  const after = await page.evaluate(sample)
  stable(before, after)
  checkCount(after, n + 1, word)
  verify(after, true)
  await checkFrames(page, true)
  if (theme === 'light' && n === 500) {
    await page.evaluate(() => { document.querySelector('.bundle .gcard-name').textContent = '500 findings' })
    const stale = await page.evaluate(sample)
    assert.throws(() => checkCount(stale, n + 1, word), /card count/)
    bundleCaught++
    await page.evaluate(() => { document.querySelector('.bundle').style.translate = '8px' })
    const moved = await page.evaluate(sample)
    assert.throws(() => stable(before, moved), /node moved/)
    bundleCaught++
    await page.evaluate(() => {
      document.querySelector('.bundle').style.translate = ''
      document.querySelector('.bundle .gcard-name').textContent = '501 findings'
    })
  }
  await card.press('Enter')
  await next.click()
  const member = drawer.locator('.bundle-member').first()
  const ref = await member.locator('.mono').innerText()
  const target = findings.find(f => f.ref === ref)
  assert.ok(target, 'unknown member')
  await member.press('Enter')
  await drawer.waitFor({ state: 'detached' })
  await page.locator('.gcard.selected[data-id="' + target.id + '"]').waitFor()
}

// A single fixture can be selected during diagnosis. Only the default matrix
// checks both sizes, both themes and the complete mutation totals.
const only = process.env.FXM4_GRAPH_CASE
assert.ok(!only || ['8', '60', '500', '5000'].includes(only), 'unknown FXM4_GRAPH_CASE')
async function matrix() {
  for (const doc of [projection, sessions()]) {
    if (only && only !== String(doc.nodes.length)) continue
    for (const theme of ['light','dark']) {
      for (const view of ['trail','activity','hosts']) await exercise(theme, view, doc)
    }
    console.log(doc.nodes.length, 'nodes, 12 states passed')
  }
  if (!only || only === '8') {
    for (const theme of ['light','dark']) await exercise(theme, 'activity', markerCase)
    assert.equal(caught, 4)
    console.log('Relationship mutations caught ' + caught + '/4')
    assert.equal(smallCaught, 2)
    console.log('Small Activity mutations caught ' + smallCaught + '/2')
  }
  if (!only || only === '60') {
    assert.equal(activityCaught, 11)
    console.log('Activity mutations caught ' + activityCaught + '/11')
    assert.equal(geometryCaught, 14)
    console.log('Geometry mutations caught ' + geometryCaught + '/14')
  }
  if (!only || only === '500') {
    for (const theme of ['light','dark']) await exercise(theme, 'trail', dense(500, false), 'records')
    assert.equal(bundleCaught, 3)
    console.log('Bundle mutations caught ' + bundleCaught + '/3')
  }
  if (!only || only === '5000') await exercise('light', 'trail', dense(4993, true), 'supports')
}

try {
  if (baseline) {
    const sixty = sessions()
    for (const theme of ['light', 'dark']) {
      await exercise(theme, 'activity', projection)
      await exercise(theme, 'activity', sixty)
      await exercise(theme, 'trail', sixty)
    }
  } else await matrix()
  assert.deepEqual(off, [])
  assert.deepEqual(errors, [])
  console.log('Off-origin requests 0')
} finally { await browser.close() }
