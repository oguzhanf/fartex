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
      window.frame = { lines: [], captions: [], time: document.timeline.currentTime }
      window.framesSeen?.push(window.frame)
    }
    return clear.apply(this, args)
  }
  ctx.stroke = function (p) {
    if (this.canvas.matches('.graph-labels') && counts.get(p ?? this) === 1) window.frame.lines.push(this.getLineDash())
    return stroke.apply(this, arguments)
  }
  ctx.fillText = function (word, ...args) {
    if (this.canvas.matches('.graph-labels') && /^(supports|holds|records|involves|logged on to|ran on|ran as|connected to|wrote)( \(\d+\))?$/.test(word)) {
      if (window.dropCaption) return
      if (!window.frame.hover) {
        const box = this.canvas.getBoundingClientRect()
        window.frame.hover = [box.x + args[0] + 3, box.y + args[1]]
      }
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
  const captions = hosts ? all('.host-relationship-label').filter(el => getComputedStyle(el).visibility === 'visible' && el.textContent.trim()) : window.frame.captions
  const bare = hosts ? lines.filter(line => !captions.includes(line.parentElement.querySelector('text'))).length : lines.length - captions.length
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

let caught = 0, bundleCaught = 0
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
  const button = page.locator('.relationship-toggle')
  const focus = page.locator(host ? '.host-relationship' : 'button.gcard').first()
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
      await bundles(page, theme, findings, groupWord, grow, shot)
      return
    }
    await page.goto(origin + '/#/cases/' + CASE_ID)
    await page.getByRole('button', { name: { trail: 'Evidence trail', activity: 'Activity', hosts: 'Hosts' }[view], exact: true }).click()
    await focus.waitFor()
    await settle()
    let hover, names
    for (const on of [true, false]) {
      if (!on) await button.click()
      await settle()
      assert.equal(await button.getAttribute('aria-pressed'), String(on))
      const row = await page.evaluate(sample)
      console.log(doc.nodes.length, theme, view, on, row.lines, row.captions, row.names.length)
      if (!mid) await shot(view + '-' + (on ? 'on-' : 'off-') + theme)
      else if (on && (theme === 'light' || view === 'trail')) await shot((view === 'trail' ? 'case' : view) + '-60-' + theme)
      verify(row, on)
      if (view === 'trail') {
        assert.equal(row.names.filter(n => n.includes('Session-01.evtx supports Session signal 10')).length, 2)
        if (!mid) assert.equal(row.words.filter(t => t === 'supports').length, on ? 1 : 0)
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
      await focus.press(']')
      await settle()
      verify(await page.evaluate(sample), on)
      if (!on) await traverse(page, host, row.names)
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
        await page.evaluate(() => { window.framesSeen = [] })
        await page.getByRole('button', { name: 'Zoom in (+)' }).click()
        await settle()
        await page.getByRole('button', { name: 'Zoom out (-)' }).click()
        await settle()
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
    else await focus.focus()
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
      assert.match(content, /Shared session interval/)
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
  for (const frame of frames) assert.equal(frame.captions.length, on ? frame.lines.length : 0, 'caption mismatch during motion')
  assert.equal(new Set(frames.map(f => f.time)).size, frames.length, 'multiple redraws in one animation frame')
}

// Start with ] already pressed. Check both wrap directions as well as
// relationships that lost a caption collision and are absent from the canvas.
async function traverse(page, host, names) {
  if (host) await page.locator('.inspect-link:focus').waitFor()
  const expected = host ? await page.locator('.hosts-link-list li').allTextContents() : names
  const read = () => page.evaluate(host => host ? document.activeElement.closest('li')?.textContent
    : document.querySelector('.graph-stage [aria-live]')?.textContent.replaceAll(' — ', ' ').replace(/\.$/, ''), host)
  for (const name of expected) {
    assert.equal(await read(), name, 'bracket traversal')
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

async function bundles(page, theme, findings, word, grow, shot) {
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
try {
  for (const doc of [projection, sessions()]) {
    if (only && only !== String(doc.nodes.length)) continue
    for (const theme of ['light','dark']) {
      for (const view of ['trail','activity','hosts']) await exercise(theme, view, doc)
    }
    console.log(doc.nodes.length, 'nodes, 12 states passed')
  }
  if (!only || only === '8') {
    assert.equal(caught, 4)
    console.log('Relationship mutations caught ' + caught + '/4')
  }
  if (!only || only === '500') {
    for (const theme of ['light','dark']) await exercise(theme, 'trail', dense(500, false), 'records')
    assert.equal(bundleCaught, 3)
    console.log('Bundle mutations caught ' + bundleCaught + '/3')
  }
  if (!only || only === '5000') await exercise('light', 'trail', dense(4993, true), 'supports')
  assert.deepEqual(off, [])
  assert.deepEqual(errors, [])
  console.log('Off-origin requests 0')
} finally { await browser.close() }
