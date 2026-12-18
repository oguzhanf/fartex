// Run beside hostile.fixture.mjs with /portal read-only and /results writable.
// The browser has no network access. Only the synthetic API below is served.
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { chromium } from 'playwright-core'
import { answer, CASE_ID, makeFixture } from './hostile.fixture.mjs'

const origin = 'http://127.0.0.1:7791'
const casePath = '/api/v1/cases/' + CASE_ID
const fx = makeFixture()
Object.assign(fx.kase, { title: 'Endpoint activity', created_by_name: 'Operator 01' })
fx.operator.name = 'Operator 01'
for (const key of ['findings', 'timeline', 'collections', 'evidence', 'profiles']) fx[key] = []
fx.endpoints.items = []
for (const key of ['claims', 'products', 'audiences', 'previews', 'releases', 'deadlines']) fx.briefs[key] = []
const request = { ...fx.reach, reason: 'Verify audit records', source_owner: 'Operator 02',
  impact: 'Read only', stop_behavior: 'Stop reading', scope: { ...fx.reach.scope, source: 'audit.example',
    boundary: 'Example network', purpose: 'Audit' } }
const other = { ...request, id: request.id.slice(0, -1) + '6', at: '2026-12-10T09:59:00Z',
  reason: 'Verify inventory', scope: { ...request.scope, source: 'inventory.example' } }
const recent = Array.from({ length: 100 }, (_, i) => ({ ...other,
  id: other.id.slice(0, -3) + (600 + i), at: '2026-12-10T11:00:00Z', state: 'denied', can_approve: false, can_deny: false }))
function identity(kind, targetId) {
  return { kind, targetId, id: createHash('sha256').update([CASE_ID, kind, targetId].join('/')).digest('hex') }
}
const dueAt = new Date(Date.now() + 240_000).toISOString()
const due = item => item.dueAt.slice(0, 19).replace('T', ' ') + ' UTC'
const approval = { ...identity('approval', request.id), caseId: CASE_ID, title: 'Review collection request',
  urgency: 2, impact: 3, revision: '1', openedAt: request.at, dueAt, interrupt: true }
const lower = { ...approval, ...identity('approval', other.id),
  urgency: 1, openedAt: other.at, dueAt: other.scope.expires_at, interrupt: false }
const dispute = { ...lower, ...identity('contradiction', 'edge-1'), title: 'Review conflicting evidence', impact: 2, dueAt: null }
const blocked = { ...dispute, ...identity('blocked_agent', request.id.slice(0, -1) + '8'),
  title: 'Review paused investigation', impact: 1, revision: String(Date.parse(other.at) * 1000) }
const agent = { id: blocked.targetId, case_id: CASE_ID, root_id: blocked.targetId, parent_id: '', predecessor_id: '',
  role: 'lead', objective: 'triage', status: 'paused', why: 'Verify case timeline', found: 'human_decision',
  provider: 'openai_compatible', model: 'Fixture reader', qualification: 'replay', revision: 'a'.repeat(32),
  created_at: other.at, deadline: request.at, tokens_in: 12, tokens_out: 3, attempts: 1, citations: [],
  handoff: { blocked_at: blocked.openedAt, next_action: 'review', reason: 'budget', retry_eligible: false } }
const projection = { revision: '1', scope: 'fixture', caseStatus: 'open', coverage: [], nextCursor: null,
  knownFrom: other.at, recordedAt: request.at, nodes: [{ id: 'entity:' + request.scope.target_id,
    kind: 'entity', entity_kind: 'host', label: 'audit.example' }], edges: [] }

function install() {
  const original = window.fetch
  let sequence = 0
  window.fetch = (url, init) => {
    if (!String(url).endsWith('/events')) return original(url, init)
    return Promise.resolve(new Response(new ReadableStream({ start(controller) {
      window.disconnect = () => controller.close()
      window.notify = ({ type, data }) => controller.enqueue(new TextEncoder().encode(
        'id: ' + ++sequence + '\nevent: ' + type + '\ndata: ' + JSON.stringify(data) + '\n\n'))
    } }), { headers: { 'content-type': 'text/event-stream' } }))
  }
  // Record actual announcements, including short-lived or repeated ones.
  window.notices = []
  new MutationObserver(records => {
    const alerts = new Set()
    for (const record of records) {
      const parent = record.target.nodeType === 1 ? record.target : record.target.parentElement
      const alert = parent?.closest('[role=alert]')
      if (alert) alerts.add(alert)
      for (const node of record.addedNodes) {
        if (node.nodeType !== 1) continue
        if (node.matches('[role=alert]')) alerts.add(node)
        for (const child of node.querySelectorAll('[role=alert]')) alerts.add(child)
      }
    }
    for (const alert of alerts) {
      if (alert.closest('[aria-label="Needs attention"]') && alert.textContent.trim()) window.notices.push(alert.textContent)
    }
  }).observe(document, { childList: true, characterData: true, subtree: true })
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
  let items = [lower, approval], previews = 0
  let unavailable = false, crossing = false
  page.on('pageerror', e => errors.push(e.message))
  await context.route('**/*', route => {
    const req = route.request()
    const { origin: host, pathname: path, search } = new URL(req.url())
    if (host !== origin || req.method() !== 'GET') {
      errors.push(req.method() + ' ' + host + path)
      return route.abort()
    }
    if (!path.startsWith('/api/')) return route.fulfill({ path: '/portal' + (path === '/' ? '/index.html' : path) })
    if (path === '/api/v1/attention' || path === casePath + '/attention') {
      const params = new URLSearchParams(search)
      if (params.has('preview')) {
        if (path !== casePath + '/attention' || params.get('preview') !== request.id ||
            params.get('revision') !== approval.revision || !items.includes(approval)) return route.fulfill({ status: 409, json: {} })
        previews++
        return route.fulfill({ json: { items: [approval], nextCursor: null,
          review: { ...request, scope: { ...request.scope, expires_at: dueAt } } } })
      }
      reads.push(path)
      if (unavailable) return route.fulfill({ status: 503, json: {} })
      if (crossing) return params.has('cursor') ? route.fulfill({ status: 409, json: {} }) :
        route.fulfill({ json: { items, nextCursor: 'deadline' } })
      return route.fulfill({ json: { items, nextCursor: null } })
    }
    if (path === casePath + '/reach-requests') return route.fulfill({ json: { items: recent } })
    if (path === casePath + '/agent-roster') return route.fulfill({ json: { items: [agent], next_cursor: null } })
    if (path === casePath + '/graph/assertions/' + dispute.targetId && search === '?at=' + dispute.revision) {
      return route.fulfill({ json: { id: dispute.targetId, sourceId: 'entity:' + request.requester_id,
        targetId: projection.nodes[0].id, revision: dispute.revision, review: 'disputed', recordedAt: dispute.openedAt,
        predicate: 'logged_on_to', label: 'logged on to', certainty: 'possible',
        reason: { ruleId: 'fixture', version: '1', explanation: 'Conflicting source records', premises: [] },
        evidence: [{ kind: 'event', evidenceId: fx.ids.ev[0], objectId: 'audit-record-01', locator: 'row-1' }] } })
    }
    if (path === casePath + '/graph/projection') return route.fulfill({ json: projection })
    if (path === casePath + '/graph/replay') return route.fulfill({ json: {
      projection: { ...projection, scope: '' }, unknownTime: [], nextCursor: null } })
    if (path === casePath + '/notes') return route.fulfill({ json: { items: [], next_cursor: null } })
    const result = answer(fx, 'GET', path, search)
    return route.fulfill({ status: result?.status ?? 404, json: result?.json ?? {} })
  })
  const region = page.getByRole('region', { name: 'Needs attention' })
  const decisionButton = item => region.getByRole('button', { name: new RegExp(item.title) })
  const top = decisionButton(approval)
  const nav = page.getByRole('navigation', { name: 'Main' })
  const press = async name => { await page.getByRole('button', { name, exact: true }).press('Enter') }
  const mutate = (verify, value, pattern) => {
    if (theme === 'light') {
      assert.throws(() => verify(value), pattern)
      caught++
    }
  }
  async function check(section) {
    await top.waitFor()
    await page.evaluate(() => document.fonts.ready)
    const observe = mutation => top.evaluate((el, { mutation, expectedDue }) => {
      const original = el.style.transform
      if (mutation === 'move') el.style.transform = 'translateY(-200vh)'
      const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT)
      const changed = []
      while (walker.nextNode()) {
        const node = walker.currentNode
        if ((mutation === 'live' && /live/i.test(node.data)) || (mutation === 'rank' && node.data.includes(expectedDue))) {
          changed.push([node, node.data])
          node.data = 'other'
        }
      }
      const rect = el.getBoundingClientRect()
      const state = { text: el.innerText, inside: rect.top >= 0 && rect.left >= 0 && rect.bottom <= innerHeight &&
        rect.right <= innerWidth && el.contains(document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2)) }
      for (const [node, text] of changed) node.data = text
      el.style.transform = original
      return state
    }, { mutation, expectedDue: due(approval) })
    const verify = ({ text, inside }) => {
      assert.ok(inside, 'outside viewport')
      assert.ok(text.includes(approval.title) && text.includes(due(approval)), 'wrong decision')
      assert.match(text, /live/i, 'missing Live')
    }
    verify(await observe())
    if (section === 'replay' && theme === 'light') {
      mutate(verify, await observe('move'), /outside viewport/)
      mutate(verify, await observe('rank'), /wrong decision/)
      mutate(verify, await observe('live'), /missing Live/)
    }
    assert.equal(reads.at(-1), section === 'cases' ? '/api/v1/attention' : casePath + '/attention')
    await page.screenshot({ path: '/results/attention-' + section + '-' + theme + '.png', animations: 'disabled' })
  }
  const dialog = page.getByRole('dialog', { name: 'Review approval' })
  async function review(inReplay = false) {
    const before = previews
    for (let i = 0; i < 60 && !(await top.evaluate(el => el === document.activeElement)); i++) await page.keyboard.press('Tab')
    assert.ok(await top.evaluate(el => el === document.activeElement), 'keyboard access')
    await page.keyboard.press('Enter')
    const approve = dialog.getByRole('button', { name: 'Approve', exact: true })
    await approve.waitFor()
    assert.ok(previews > before, 'older approval loaded by target and revision')
    assert.equal(new URL(page.url()).hash, '#/cases/' + CASE_ID + (inReplay ? '' : '/collections'))
    assert.ok(await dialog.evaluate(el => el.contains(document.activeElement)), 'review focus')
    const verify = text => assert.ok(text.includes(request.reason) && !text.includes(other.reason), 'wrong target')
    verify(await dialog.innerText())
    mutate(verify, other.reason, /wrong target/)
    assert.equal(await approve.getAttribute('aria-expanded'), 'false')
    await approve.press('Enter')
    await dialog.getByRole('button', { name: 'Yes, approve' }).waitFor()
    const refreshed = page.waitForResponse(r => r.url() === origin + casePath + '/attention')
    await page.evaluate(() => window.notify({ type: 'graph.changed', data: {} }))
    await refreshed
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
    assert.equal(await approve.getAttribute('aria-expanded'), 'true', 'unrelated event closed confirmation')
    await dialog.getByRole('button', { name: 'Back (Esc)' }).press('Enter')
    await page.keyboard.press('Escape')
    await dialog.waitFor({ state: 'hidden' })
  }
  await page.goto(origin + '/#/')
  await nav.getByRole('link', { name: 'Case list' }).waitFor()
  await check('cases')
  // The aggregate list has no access stream. Its poll must confirm a returning
  // decision on a second fresh read without announcing the same revision.
  items = []
  await top.waitFor({ state: 'hidden', timeout: 8000 })
  const removedAt = reads.length
  items = [lower, approval]
  await top.waitFor({ timeout: 8000 })
  assert.deepEqual(reads.slice(removedAt), ['/api/v1/attention', '/api/v1/attention'])
  assert.deepEqual(await page.evaluate(() => window.notices), [], 'quiet restored decision')
  await review()
  for (const section of ['Collections', 'Evidence', 'Findings', 'Briefs', 'Workspace']) {
    const link = nav.getByRole('link', { name: new RegExp('^' + section) })
    await link.press('Enter')
    await nav.locator('[aria-current=page]').filter({ hasText: section }).waitFor()
    await check(section.toLowerCase())
  }
  await press('Pause')
  const paused = page.getByText('Showing what was known at revision 1', { exact: false }).first()
  await paused.waitFor()
  await check('replay')
  assert.deepEqual(await page.evaluate(() => window.notices), [], 'quiet hydration')
  async function update(next, decision, state, expected = next.at(-1)) {
    items = next
    const refresh = page.waitForResponse(r => new URL(r.url()).pathname === casePath + '/attention')
    if (decision) await page.evaluate(event => window.notify(event), { type: 'reach.updated',
      data: { request_id: decision.targetId, state, collection_id: null } })
    else await page.evaluate(() => window.disconnect())
    await refresh
    await decisionButton(expected).getByText(due(expected), { exact: false }).waitFor()
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
    await paused.waitFor()
  }
  const critical = { ...approval, ...identity('approval', request.id.slice(0, -1) + '7'),
    dueAt: new Date(Date.parse(dueAt) - 60_000).toISOString(), openedAt: other.at }
  const active = [lower, approval, critical]
  await update(active, critical, 'pending')
  await page.waitForFunction(() => window.notices.length > 0)
  await update(active, critical, 'pending')
  await update(active)
  await update([lower, approval], critical, 'denied')
  // Re-read an old page after the authoritative completion. The completed
  // revision must neither displace the remaining approval nor announce again.
  await update([approval, critical], critical, 'pending', approval)
  await top.getByText(/more/).waitFor({ state: 'hidden' })
  assert.ok((await top.innerText()).includes(due(approval)), 'stale approval returned')
  items = [approval]
  const verify = notices => assert.equal(notices.length, 1, 'interrupt count')
  const notices = await page.evaluate(() => window.notices)
  verify(notices)
  mutate(verify, notices.concat(notices), /interrupt count/)
  mutate(verify, [], /interrupt count/)
  await review(true)
  await paused.waitFor()
  async function inspect(next, type, name, text) {
    items = next
    await page.evaluate(type => window.notify({ type, data: {} }), type)
    await decisionButton(next.at(-1)).press('Enter')
    const panel = page.getByRole('dialog', { name })
    await panel.getByText(text, { exact: false }).waitFor()
    assert.equal(new URL(page.url()).hash, '#/cases/' + CASE_ID)
    assert.ok(await panel.evaluate(el => el.contains(document.activeElement)))
    await page.keyboard.press('Escape')
    await panel.waitFor({ state: 'hidden' })
  }
  await inspect([blocked, dispute], 'graph.changed', 'Review contradiction', 'Conflicting source records')
  await inspect([blocked], 'agent.run', 'Review blocked agent', agent.why)
  // Evidence can become visible again without a reach.access_changed event.
  // A second scoped read must confirm this exact dispute, while the old
  // completed approval in the same responses remains suppressed.
  const beforeRestore = reads.length
  items = [blocked, dispute, critical]
  await page.evaluate(() => window.notify({ type: 'graph.changed', data: {} }))
  await decisionButton(dispute).waitFor({ timeout: 3000 })
  assert.deepEqual(reads.slice(beforeRestore, beforeRestore + 2), [casePath + '/attention', casePath + '/attention'])
  await decisionButton(dispute).getByText('+1 more', { exact: true }).waitFor()
  verify(await page.evaluate(() => window.notices))
  // An outage keeps the last readable result visible but disables review.
  unavailable = true
  await page.evaluate(() => window.notify({ type: 'graph.changed', data: {} }))
  const retry = region.getByRole('button', { name: 'Retry', exact: true })
  await retry.waitFor()
  const status = region.getByRole('status')
  assert.match(await status.innerText(), /Stale/)
  assert.ok(await decisionButton(dispute).isDisabled())
  const row = await region.boundingBox(), message = await status.boundingBox(), action = await retry.boundingBox()
  assert.ok(row.height <= 34 && message.x < action.x && message.y < action.y + action.height &&
    action.y < message.y + message.height, 'compact inline retry')
  await paused.waitFor()
  unavailable = false
  crossing = true
  const urgent = { ...dispute, interrupt: true, title: 'First threshold', urgency: 3 }
  const simultaneous = { ...blocked, interrupt: true, title: 'Second threshold', urgency: 2 }
  items = [urgent, simultaneous]
  const conflict = page.waitForResponse(r => r.status() === 409)
  await retry.press('Enter')
  await conflict
  await decisionButton(urgent).waitFor()
  assert.ok(await decisionButton(urgent).isDisabled())
  assert.match(await status.innerText(), /Stale/)
  crossing = false
  await retry.press('Enter')
  await retry.waitFor({ state: 'hidden' })
  await page.waitForFunction(() => window.notices.length >= 3)
  assert.ok(await decisionButton(urgent).isEnabled())
  const reconnected = { ...urgent, title: 'After reconnect', revision: '2', dueAt }
  await update([simultaneous, reconnected])
  await page.waitForFunction(() => window.notices.length >= 4)
  await update([simultaneous, reconnected])
  await paused.waitFor()
  assert.deepEqual(await page.evaluate(() => window.notices.slice(1)), [urgent, simultaneous, reconnected].map(i => 'Time critical · ' + i.title))
  assert.deepEqual(errors, [])
  console.log(theme, 'attention passed, 7 views, 4 keyboard reviews, 4 interrupts, zero writes or off-origin requests')
  await context.close()
}
try {
  console.log('Chromium', browser.version())
  for (const theme of ['light', 'dark']) await exercise(theme)
  assert.equal(caught, 7)
  console.log('Attention mutations caught ' + caught + '/7')
} finally { await browser.close() }
