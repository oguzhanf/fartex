// Stage as /tests/browser/run.mjs in build/browser.Dockerfile with the M3
// fixture alongside, dist at /portal and writable /results. Run --network none.
import assert from 'node:assert/strict'
import { chromium } from 'playwright-core'
import { answer, CASE_ID, makeFixture } from './hostile.fixture.mjs'

const origin = 'http://127.0.0.1:7791'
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
fx.findings = [{ ...finding(10), id: id(10), case_id: CASE_ID, title: 'Session signal 10', kind: 'rule_match',
  summary: 'Shared session interval', created_at: fx.kase.created_at, created_by: 'detect', evidence_id: evidenceId,
  evidence: [{ evidence_id: evidenceId, locator: 'record-01' }], tactics: [], techniques: [], occurrence_count: 1 }]
const nodes = [entity(1, 'host', 'Host 01'), entity(2, 'host', 'Host 02'), entity(3, 'account', 'Account 03'),
  entity(4, 'process', 'Task 04'), entity(5, 'address', 'Peer 05'), entity(6, 'file', 'Artifact 06'),
  { kind: 'evidence', id: 'evidence:' + evidenceId, label: 'Session-01.evtx', size_bytes: 69632 }, finding(10)]
function edge(n, a, b, predicate, certainty = 'observed') {
  return { id: 'edge-' + n, sourceId: nodes[a].id, targetId: nodes[b].id, predicate, label: predicate.replaceAll('_', ' '),
    certainty, revision: '1', review: 'unreviewed', time: {}, evidence, reason: certainty === 'observed' ? null :
      { ruleId: 'Rule 01', version: 'v1', explanation: 'Shared session interval', premises: evidence } }
}
const edges = [edge(1,6,7,'supports','possible'), edge(2,6,7,'supports'), edge(3,2,0,'logged_on_to','possible'),
  edge(4,2,1,'logged_on_to'), edge(5,3,0,'ran_on'), edge(6,3,2,'ran_as','inferred'), edge(7,3,4,'connected_to'),
  edge(8,3,5,'wrote'), edge(9,7,3,'involves'), edge(10,7,0,'involves')]
const projection = { revision: '1', scope: 'synthetic', coverage: [], nextCursor: null, caseStatus: 'open', nodes, edges }
const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', headless: true,
  args: ['--disable-component-update', '--disable-background-networking'] })

// Observe actual native straight-line strokes separately from caption draws.
// A two-point open path distinguishes an edge from node outlines and arrows.
function install() {
  const original = window.fetch
  window.fetch = (url, init) => {
    if (!String(url).endsWith('/events')) return original(url, init)
    return Promise.resolve(new Response(new ReadableStream({ start(controller) {
      let serial = 0
      window.invalidate = () => controller.enqueue(new TextEncoder().encode('id: ' + (++serial) + '\nevent: graph.changed\ndata: {}\n\n'))
    } }), { headers: { 'content-type': 'text/event-stream' } }))
  }
  const counts = new WeakMap()
  const ctx = CanvasRenderingContext2D.prototype
  for (const proto of [Path2D.prototype, ctx]) {
    for (const name of ['moveTo', 'lineTo', 'closePath', 'arc', 'arcTo', 'quadraticCurveTo', 'bezierCurveTo']) {
      const orig = proto[name]
      proto[name] = function (...args) {
        if (name === 'moveTo') counts.set(this, 0)
        else counts.set(this, (counts.get(this) ?? 0) + (name === 'lineTo' ? 1 : 10))
        return orig.apply(this, args)
      }
    }
  }
  const clear = ctx.clearRect, stroke = ctx.stroke, text = ctx.fillText
  ctx.clearRect = function (...args) {
    if (this.canvas.matches('.graph-labels')) {
      window.frame = { lines: [], captions: [] }
      window.framesSeen?.push(window.frame)
    }
    return clear.apply(this, args)
  }
  ctx.stroke = function (p) {
    if (this.canvas.matches('.graph-labels') && counts.get(p ?? this) === 1) window.frame.lines.push(this.getLineDash())
    return stroke.apply(this, arguments)
  }
  ctx.fillText = function (word, ...args) {
    if (this.canvas.matches('.graph-labels') && /^(supports|holds|records|involves|logged on to|ran on|ran as|connected to|wrote)$/.test(word)) {
      if (window.dropCaption) return
      window.frame.captions.push(word)
    }
    return text.call(this, word, ...args)
  }
}

function sample() {
  const hosts = document.querySelector('.graph.hosts')
  const all = selector => [...document.querySelectorAll(selector)]
  const names = all(hosts ? '.host-relationship' : '[aria-label="Relationships"] [role=listitem]').map(el => el.getAttribute('aria-label'))
  const lines = hosts ? all('.host-relationship > path:first-of-type') : window.frame.lines
  const captions = hosts ? all('.host-relationship-label').filter(el => getComputedStyle(el).visibility === 'visible') : window.frame.captions
  const positions = Object.fromEntries(all('.gcard,.hm-node').map(el => {
    const circle = el.matches('.hm-node') && el.querySelector('circle')
    const { x,y } = circle ? { x: circle.cx.baseVal.value, y: circle.cy.baseVal.value } : el.getBoundingClientRect()
    return [el.dataset.id ?? el.getAttribute('aria-label').split(',')[0], [x,y]]
  }))
  return { lines: lines.length, captions: captions.length, names, positions, camera: document.querySelector('.glayer')?.style.transform,
    selection: document.querySelector('.gcard.selected')?.dataset.id, focus: document.activeElement.dataset.id }
}

function verify(row, on) {
  assert.ok(row.lines > 0, 'no lines')
  assert.equal(row.captions, on ? row.lines : 0, 'caption mismatch')
  assert.ok(row.names.length >= row.lines && row.names.every(Boolean), 'missing text')
}
function stable(before, after) {
  assert.ok(Object.keys(before.positions).length > 0)
  for (const [id, point] of Object.entries(before.positions)) assert.deepEqual(after.positions[id], point, 'node moved')
  for (const key of ['camera','selection','focus']) assert.equal(after[key], before[key], key)
}

let caught = 0
async function exercise(theme, view) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, colorScheme: theme,
    reducedMotion: 'no-preference', serviceWorkers: 'block' })
  await context.addInitScript(install)
  let append = false, big = false, deny = false
  const page = await context.newPage()
  page.setDefaultTimeout(6000)
  page.on('pageerror', e => { errors.push(e.message); console.error(e.message) })
  await context.route('**/*', async route => {
    const url = new URL(route.request().url())
    if (url.origin !== origin) { off.push(url.origin); return route.abort() }
    const path = url.pathname
    if (!path.startsWith('/api/')) return route.fulfill({ path: '/portal' + (path === '/' ? '/index.html' : path) })
    if (path.endsWith('/graph/projection')) return route.fulfill({ json: big ? { ...projection,
      nodes: nodes.concat(Array.from({ length: 500 - nodes.length }, (_, i) => finding(100 + i))) } : projection })
    if (path.endsWith('/graph/changes')) {
      if (deny) return route.fulfill({ status: 403, json: { error: 'forbidden' } })
      const after = url.searchParams.get('after')
      return route.fulfill({ json: { after, through: append ? '2' : after, scope: 'synthetic', reset: false,
        upsertNodes: append ? host ? [finding(11), entity(12, 'host', 'Host 12')] : [finding(11)] : [],
        upsertEdges: append && host ? [{ ...edge(11,2,0,'logged_on_to'), targetId: 'entity:' + id(12) }] : [], removeNodeIds: [], removeEdgeIds: [], coverage: [], caseStatus: 'open' } })
    }
    const result = answer(fx, 'GET', path, url.search)
    return route.fulfill({ status: result?.status ?? 404, json: result?.json ?? {} })
  })
  const shot = name => page.screenshot({ path: '/results/' + name + '.png' })
  const settle = () => page.waitForTimeout(450)
  const button = page.locator('.relationship-toggle')
  const host = view === 'hosts'
  const focus = page.locator(host ? '.host-relationship' : '.gcard').first()
  const mutate = theme === 'light' && view === 'trail'
  try {
    await page.goto(origin + '/#/cases')
    await page.locator('a.row-link').first().waitFor()
    assert.equal(await page.evaluate(() => performance.getEntriesByType('resource').some(e => e.name.includes('GraphView-'))), false)
    await page.goto(origin + '/#/cases/' + CASE_ID)
    await page.getByRole('button', { name: { trail: 'Evidence trail', activity: 'Activity', hosts: 'Hosts' }[view], exact: true }).click()
    await focus.waitFor()
    await settle()
    for (const on of [true, false]) {
      if (!on) await button.click()
      await settle()
      assert.equal(await button.getAttribute('aria-pressed'), String(on))
      const row = await page.evaluate(sample)
      console.log(theme, view, on, row.lines, row.captions, row.names.length)
      await shot(view + '-' + (on ? 'on-' : 'off-') + theme)
      verify(row, on)
      if (view === 'trail') {
        assert.equal(row.names.filter(n => n.includes('supports')).length, 2)
        assert.equal(await page.evaluate(() => window.frame.captions.filter(t => t === 'supports').length), on ? 1 : 0)
      }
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
        await page.evaluate(() => { window.framesSeen = [] })
        await page.getByRole('button', { name: 'Zoom in (+)' }).click()
        await settle()
        verify(await page.evaluate(sample), on)
        const frames = await page.evaluate(() => window.framesSeen)
        assert.ok(frames.length)
        for (const frame of frames) assert.equal(frame.captions.length, on ? frame.lines.length : 0)
        await page.evaluate(() => { window.framesSeen = null })
        await page.getByRole('button', { name: 'Zoom out (-)' }).click()
        await settle()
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
    else await focus.focus()
    await settle()
    const before = await page.evaluate(sample)
    if (!host) assert.ok(before.selection && before.focus)
    append = true
    await page.evaluate(() => window.invalidate())
    if (host) await page.locator('.hosts-summary').filter({ hasText: '2 findings' }).waitFor()
    else await page.locator('.gcard[data-id="finding:' + id(11) + '"]').waitFor({ state: 'attached' })
    await settle()
    const after = await page.evaluate(sample)
    stable(before, after)
    if (host) assert.equal(Object.keys(after.positions).length, 3)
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
    assert.match(content, /Possible/)
    if (!host) {
      const values = await inspector.locator('dd').allTextContents()
      assert.deepEqual(values.slice(0, 2), view === 'trail' ? ['Session-01.evtx', 'Session signal 10'] : ['Account 03', 'Host 01'])
      assert.match(content, /Shared session interval/)
    }
    assert.match(content, host ? /shares account/ : view === 'trail' ? /supports/ : /logged on to/)
    assert.match(content, host ? /Host 01/ : /From/i)
    assert.match(content, host ? /Host 02/ : /To/i)
    await inspector.getByText(/Open evidence/).first().waitFor()
    if (mutate) {
      await shot('inspector')
      await inspector.getByText(/Open evidence/).first().click()
      await inspector.waitFor({ state: 'detached' })
      big = true
      fx.findings = [fx.findings[0], ...Array.from({ length: 500 - nodes.length }, (_, i) => ({
        ...fx.findings[0], id: id(100 + i), title: 'Session signal ' + (100 + i), ref: 'F-' + (100 + i)
      }))]
      append = false
      await page.reload()
      await button.waitFor()
      await page.keyboard.press('l')
      await settle()
      assert.equal(await button.getAttribute('aria-pressed'), 'true')
      assert.equal(await page.locator('.graph').getAttribute('data-mode'), 'shapes')
      verify(await page.evaluate(sample), true)
      await shot('case-500')
      fx.findings = fx.findings.slice(0, 1)
    }
    deny = true
    await page.evaluate(() => window.invalidate())
    await page.getByText(/Viewing the graph requires/).waitFor()
    assert.equal(await page.locator('.graph-labels,.host-relationship,.relationship-inspector-label').count(), 0)
  } finally { await context.close() }
}

try {
  for (const theme of ['light','dark']) for (const view of ['trail','activity','hosts']) await exercise(theme, view)
  assert.deepEqual(off, [])
  assert.deepEqual(errors, [])
  assert.equal(caught, 3)
  console.log('12 states passed, mutations caught ' + caught + '/3, off-origin requests 0')
} finally { await browser.close() }
