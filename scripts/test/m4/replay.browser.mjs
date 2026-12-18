// Stage beside hostile.fixture.mjs with the locked browser driver, portal dist
// at /portal and writable /results. All requests stay inside --network none.
import assert from 'node:assert/strict'
import { chromium } from 'playwright-core'
import { answer, CASE_ID, makeFixture } from './hostile.fixture.mjs'

const origin = 'http://127.0.0.1:7791'
const fx = makeFixture()
const utc = (m, s = 0) => '2026-01-01T00:0' + m + ':0' + s + 'Z'
Object.assign(fx.kase, { title: 'Endpoint activity', created_by_name: 'Operator 01', created_at: utc(0), updated_at: utc(4) })
fx.operator.name = 'Operator 01'
fx.findings = []
fx.timeline = []
fx.collections = []
fx.endpoints.items = []
fx.evidence = [{ ...fx.evidence[0], original_name: 'example.evtx', added_at: utc(1), source: { kind: 'upload' }, analysis: { status: 'done' } }]
const evidenceId = fx.evidence[0].id
const entity = (n, entity_kind, label) => ({ kind: 'entity', id: 'entity:00000000-0000-4000-8000-00000000000' + n, entity_kind, label })
const nodes = [entity(1, 'host', 'host.example'), entity(2, 'account', 'Account 01'), entity(3, 'process', 'Task 01'),
  { kind: 'evidence', id: 'evidence:' + evidenceId, label: 'example.evtx', size_bytes: 69632 }, entity(4, 'host', 'new.example')]
function edge(n, source, target, predicate, second) {
  return { id: 'edge-' + n, sourceId: nodes[source].id, targetId: nodes[target].id, predicate, label: predicate.replaceAll('_', ' '),
    revision: n === 4 ? '5' : '1', recordedAt: utc(n === 4 ? 5 : 1), review: 'unreviewed', certainty: 'observed', reason: null,
    evidence: [{ kind: 'event', evidenceId, objectId: 'record-0' + n, locator: 'row-0' + n }],
    time: { claimed: second ? utc(0, second) : '', zone: 'UTC', basis: 'source', bestUtc: second ? utc(0, second) : null,
      earliestUtc: second ? utc(0, 1) : null, latestUtc: second ? utc(0, 3) : null, observedAt: utc(1), ingestedAt: utc(1), precisionNs: '1000000000' } }
}
const edges = [edge(1, 1, 0, 'logged_on_to', 1), edge(2, 2, 0, 'ran_on', 2), edge(3, 2, 1, 'ran_as'), edge(4, 1, 4, 'logged_on_to', 2)]
function projection(rev) {
  return { revision: String(rev), scope: 'synthetic', caseStatus: 'open', coverage: [], nextCursor: null, knownFrom: utc(0),
    recordedAt: utc(rev), nodes: nodes.slice(0, rev >= 5 ? 5 : 4), edges: edges.slice(0, rev >= 5 ? 4 : 3) }
}

function install() {
  // Observe the actual captions painted on the product canvas, independently
  // of the toggle's pressed state and the screen reader's relationship list.
  const ctx = CanvasRenderingContext2D.prototype
  const { clearRect, fillText } = ctx
  ctx.clearRect = function (...args) {
    if (this.canvas.matches('.graph-labels')) this.canvas.words = []
    return clearRect.apply(this, args)
  }
  ctx.fillText = function (text, ...args) {
    this.canvas.words?.push(text)
    return fillText.call(this, text, ...args)
  }
  let sequence = 0
  const original = window.fetch
  window.fetch = (url, init) => {
    if (!String(url).endsWith('/events')) return original(url, init)
    return Promise.resolve(new Response(new ReadableStream({ start(controller) {
      window.advance = () => controller.enqueue(new TextEncoder().encode('id: ' + ++sequence + '\nevent: graph.changed\ndata: {}\n\n'))
    } }), { headers: { 'content-type': 'text/event-stream' } }))
  }
}

const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', headless: true,
  args: ['--disable-component-update', '--disable-background-networking'] })
let caught = 0
async function exercise(theme) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, colorScheme: theme,
    reducedMotion: 'reduce', serviceWorkers: 'block' })
  await context.addInitScript(install)
  const page = await context.newPage()
  page.setDefaultTimeout(6000)
  const errors = [], reads = []
  let head = 4, snapshots = 0, reset = false, deny = false
  page.on('pageerror', e => errors.push(e.message))
  await context.route('**/*', route => {
    const request = route.request()
    const { origin: host, pathname: path, search, searchParams: params } = new URL(request.url())
    if (host !== origin || request.method() !== 'GET') {
      errors.push(request.method() + ' ' + host + path)
      return route.abort()
    }
    if (!path.startsWith('/api/')) return route.fulfill({ path: '/portal' + (path === '/' ? '/index.html' : path) })
    if (path === '/api/v1/attention' || path === '/api/v1/cases/' + CASE_ID + '/attention') {
      return route.fulfill({ json: { items: [], nextCursor: null } })
    }
    const graph = '/api/v1/cases/' + CASE_ID + '/graph/'
    if (path === graph + 'projection') {
      snapshots++
      return route.fulfill({ json: projection(head) })
    }
    if (path === graph + 'changes') {
      const after = params.get('after'), add = after === '4' && head === 5
      return route.fulfill({ json: { after, through: String(head), scope: 'synthetic', reset, coverage: [], caseStatus: 'open',
        upsertNodes: add ? [nodes[4]] : [], upsertEdges: add ? [edges[3]] : [], removeNodeIds: [], removeEdgeIds: [] } })
    }
    if (path === graph + 'replay') {
      if (deny) return route.fulfill({ status: 404, json: {} })
      reads.push(Object.fromEntries(params))
      const doc = projection(Number(params.get('knownAt')))
      doc.scope = ''
      const unknownTime = params.get('mode') === 'incident' ? doc.edges.splice(2, 1) : []
      return route.fulfill({ json: { projection: doc, unknownTime, nextCursor: null } })
    }
    const result = answer(fx, 'GET', path, search)
    return route.fulfill({ status: result?.status ?? 404, json: result?.json ?? {} })
  })
  const button = name => page.getByRole('button', { name, exact: true })
  const press = async name => { await button(name).focus(); await page.keyboard.press('Enter') }
  const focused = async name => {
    await button(name).waitFor()
    assert.ok(await button(name).evaluate(el => el === document.activeElement), 'focus ' + name)
  }
  const status = page.getByLabel('Graph replay').getByRole('status')
  const known = rev => status.getByText('Showing what was known at revision ' + rev).waitFor()
  const captions = ['logged on to', 'ran on', 'ran as']
  const checkCaptions = async (on, mutate = false) => {
    await page.locator('.graph-labels').waitFor({ state: 'visible' })
    await page.waitForFunction(({ captions, on }) => {
      const words = document.querySelector('.graph-labels')?.words
      return words && captions.every(label => words.includes(label) === on)
    }, { captions, on })
    const words = await page.locator('.graph-labels').evaluate(canvas => canvas.words)
    const verify = painted => {
      for (const label of captions) assert.equal(painted.includes(label), on, 'caption visibility ' + label)
    }
    verify(words)
    if (mutate) {
      for (const label of captions) {
        assert.throws(() => verify(words.filter(word => word !== label)), /caption visibility/)
      }
      caught++
    }
  }
  const shot = async mode => {
    const strip = page.getByRole('region', { name: 'Needs attention', includeHidden: true })
    assert.equal(await strip.textContent(), '', 'empty live decision queue during replay')
    await page.evaluate(() => document.fonts.ready)
    await checkCaptions(true)
    await page.screenshot({ path: '/results/replay-' + mode + '-' + theme + '.png', animations: 'disabled' })
  }
  const activity = async () => {
    await press('Activity')
    await press('Everything')
    await page.getByRole('listitem', { name: /Account 01 logged on to host\.example/ }).waitFor({ state: 'attached' })
  }
  async function checkText(value) {
    const target = page.getByText(value, { exact: false }).first()
    await target.waitFor()
    const verify = text => assert.ok(text.includes(value), 'missing ' + value)
    verify(await target.innerText())
    if (theme === 'light') {
      const altered = await target.evaluate((el, value) => {
        const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT)
        while (walker.nextNode()) {
          const node = walker.currentNode
          if (!node.data.includes(value.split(' ')[0])) continue
          const original = node.data
          node.data = 'removed'
          const text = el.innerText
          node.data = original
          return text
        }
        throw Error('No matching text node')
      }, value)
      assert.throws(() => verify(altered), /missing/)
      caught++
    }
  }
  await page.goto(origin + '/#/cases/' + CASE_ID)
  await activity()
  await press('Pause')
  await known(4)
  await focused('Play')
  await press('Step back')
  await known(3)
  await focused('Step back')
  await press('Step forward')
  await known(4)
  await press('Step back')
  await known(3)
  await press('Play')
  await focused('Pause')
  await page.keyboard.press('Space')
  await focused('Play')
  await known(3)
  await press('Play')
  await known(4)
  await button('Play').waitFor()
  const history = page.getByText('History details', { exact: true })
  assert.match(await status.innerText(), /Case open/)
  assert.ok(!await page.getByText(/Earlier history unavailable/).isVisible())
  await history.press('Enter')
  await checkText(utc(4))
  await page.getByText('History from ' + utc(0) + ' · Earlier history unavailable').waitFor()
  await history.press('Enter')
  await page.getByRole('heading', { name: 'Overlapping ranges · 2' }).waitFor()
  await page.getByRole('heading', { name: 'Unknown time · 1' }).waitFor()
  await shot('revision')
  const mode = page.getByLabel('Replay mode')
  await mode.focus()
  await page.keyboard.press('End')
  await page.keyboard.press('Enter')
  await page.getByLabel('Through UTC').waitFor()
  await known(4)
  assert.deepEqual(reads.at(-1), { mode: 'incident', knownAt: '4', from: utc(0), through: utc(4) })
  await page.getByRole('heading', { name: 'Unknown time · 1' }).waitFor()
  await checkText('Precision 1 s')
  assert.equal(await page.getByText('Precision 1 s', { exact: true }).first().getAttribute('title'), '1000000000 ns')
  await checkText(utc(0, 1))
  await page.getByLabel('Through UTC').fill(utc(5))
  assert.ok(await button('Apply window').isDisabled(), 'outside coverage')
  await page.getByLabel('Through UTC').fill(utc(3))
  assert.match(await status.innerText(), /incident window 00:00:00–00:04:00 UTC/)
  await press('Apply window')
  await known(4)
  assert.match(await status.innerText(), /incident window 00:00:00–00:03:00 UTC/)
  assert.ok(await button('Apply window').isDisabled())
  assert.equal(await button('Apply window').evaluate(el => getComputedStyle(el).opacity), '1')
  assert.equal(reads.at(-1).through, utc(3))
  const labels = button('Relationship labels')
  for (const [i, on] of [true, false, true].entries()) {
    if (i) await press('Relationship labels')
    assert.equal(await labels.getAttribute('aria-pressed'), String(on))
    await page.getByRole('listitem', { name: /Account 01 logged on to host\.example/ }).waitFor({ state: 'attached' })
    await checkCaptions(on, theme === 'light' && !i)
  }
  await shot('incident')
  const pivot = page.getByRole('button', { name: /^Open evidence/ }).first()
  await pivot.press('Enter')
  const evidence = page.getByLabel('Replay inspector').getByRole('heading', { name: 'example.evtx' })
  await evidence.waitFor()
  const relationships = page.getByRole('list', { name: 'Relationships' }).getByRole('listitem')
  const names = () => relationships.evaluateAll(items => items.map(item => item.getAttribute('aria-label')))
  const pinned = await names()
  assert.ok(pinned.some(name => name.includes('holds example.evtx')), 'evidence trail pivot')
  head = 5
  await page.evaluate(() => window.advance())
  await checkText('1 new revision')
  await known(4)
  assert.ok(await evidence.isVisible(), 'evidence selection kept')
  assert.deepEqual(await names(), pinned, 'paused graph kept')
  const before = snapshots
  await press('Return to live')
  await focused('Pause')
  await activity()
  await page.getByRole('listitem', { name: /new\.example/ }).waitFor({ state: 'attached' })
  assert.ok(snapshots > before, 'fresh live checkpoint')
  await press('Pause')
  await known(5)
  await pivot.press('Enter')
  await evidence.waitFor()
  reset = true
  await page.evaluate(() => window.advance())
  const unavailable = page.getByRole('alert').filter({ hasText: 'History unavailable or access changed' })
  await unavailable.waitFor()
  assert.equal(await evidence.count(), 0)
  assert.equal(await relationships.count(), 0)
  assert.equal(await page.getByLabel('Replay relationships').count(), 0)
  reset = false
  await press('Return to live')
  await focused('Pause')
  await press('Pause')
  await known(5)
  // A steady stream must not reset the one-second playback timer. Start a
  // step behind live and keep advancing the ceiling faster than playback.
  await press('Step back')
  await known(4)
  const start = reads.length
  await press('Play')
  while (head < 9) {
    await page.evaluate(() => new Promise(resolve => setTimeout(resolve, 350)))
    head++
    await page.evaluate(() => window.advance())
  }
  assert.ok(reads.slice(start).some(q => q.knownAt === '5'), 'playback stalled during live updates')
  await press('Pause')
  await known(5)
  await page.getByText('4 new revisions', { exact: false }).first().waitFor()
  deny = true
  await press('Step back')
  await unavailable.waitFor()
  assert.ok(await mode.locator('option[value=incident]').isDisabled())
  assert.equal(await page.getByLabel('Replay relationships').count(), 0)
  assert.deepEqual(errors, [])
  console.log(theme, 'replay passed')
  await context.close()
}

try {
  console.log('Chromium', browser.version())
  for (const theme of ['light', 'dark']) await exercise(theme)
  assert.equal(caught, 5)
  console.log('Replay mutations caught ' + caught + '/5')
} finally { await browser.close() }
