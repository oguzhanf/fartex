// M3 rendering-safety gate. Stage as /tests/browser/run.mjs behind run.sh --inside (see hostile.Dockerfile).
// The built portal is served from /portal by request interception. Every /api/v1 answer is a made-up
// fixture (hostile.fixture.mjs). The container has no network. Any request to another origin fails the gate.
// Mode comes from FXM3H_MODE: real, mutations or all (default). Results go to /results/focus-1.json.
import { chromium } from 'playwright-core'
import { readFileSync, writeFileSync, existsSync, mkdirSync } from 'node:fs'
import { extname, join, normalize } from 'node:path'
import { answer, CASE_ID, expected, INVISIBLE_RE, makeFixture, TAG } from './hostile.fixture.mjs'
import { MUTATIONS } from './hostile.mutations.mjs'

const origin = 'http://127.0.0.1:7791'
const flags = ['--disable-component-update', '--disable-background-networking']
const viewport = { width: 1440, height: 900 }
const mode = process.env.FXM3H_MODE || 'all'
const portal = '/portal'
const mime = { '.js': 'text/javascript', '.css': 'text/css', '.html': 'text/html', '.svg': 'image/svg+xml', '.json': 'application/json', '.woff2': 'font/woff2' }
export const CLASSES = ['script', 'markup', 'navigation', 'egress', 'invisible', 'layout', 'literal', 'imitation', 'css', 'bounds', 'canvas', 'clipboard', 'focus', 'harness']

// ---- in-page code -------------------------------------------------------------------------------
// Runs before any portal script. Records what the portal draws on canvas and copies to the clipboard.
const probe = `
window.__m3hCanvas = []; window.__m3hClip = [];
for (const name of ['fillText', 'strokeText']) {
  const orig = CanvasRenderingContext2D.prototype[name];
  CanvasRenderingContext2D.prototype[name] = function (t, ...rest) { window.__m3hCanvas.push(String(t)); return orig.call(this, t, ...rest); };
}
try {
  Object.defineProperty(navigator.clipboard, 'writeText', { configurable: true, value: async t => { window.__m3hClip.push(String(t)); } });
} catch {}
`

/** One scan of the live page. Returns plain facts. Classes are decided in the driver. */
function scanPage({ inv, tag }) {
  const re = new RegExp(inv, 'u')
  const out = { sentinel: window.__m3h ?? null }
  out.markup = [...document.querySelectorAll('[id^="m3h-"],[data-m3h],img,iframe,object,embed,math,base,script:not([src]),style')]
    .map(e => e.tagName.toLowerCase() + (e.id ? '#' + e.id : ''))
  out.handlers = [...document.querySelectorAll('*')].filter(e => [...e.attributes].some(a => /^on/i.test(a.name))).map(e => e.tagName.toLowerCase())
  out.anchors = [...document.querySelectorAll('[href],[src],[action],[formaction],[xlink\\:href]')].map(e => ({
    tag: e.tagName.toLowerCase(), v: e.getAttribute('href') ?? e.getAttribute('src') ?? e.getAttribute('action') ?? e.getAttribute('formaction') ?? e.getAttribute('xlink:href'),
  })).filter(a => !(a.tag === 'script' || a.tag === 'link' && (a.v === 'data:,' || /^(?:https?:\/\/127\.0\.0\.1:7791)?\/assets\//.test(a.v)) || /^#\//.test(a.v) || /^\/api\/v1\//.test(a.v)))
  const bad = []
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
  for (let n = walker.nextNode(); n; n = walker.nextNode()) if (re.test(n.nodeValue)) bad.push('text:' + JSON.stringify(n.nodeValue.slice(0, 40)))
  const names = ['title', 'aria-label', 'aria-description', 'aria-placeholder', 'placeholder', 'alt', 'value']
  let longest = 0
  for (const e of document.querySelectorAll('*')) {
    for (const a of names) {
      const v = e.getAttribute(a)
      if (v === null) continue
      if (re.test(v)) bad.push(a + ':' + JSON.stringify(v.slice(0, 40)))
      if (v.includes(tag)) longest = Math.max(longest, v.replace(/\[U\+[0-9A-F]{4,6}\]/g, '.').length)
    }
  }
  if (re.test(document.title)) bad.push('document.title')
  out.invisible = bad
  out.canvas = {
    invisible: window.__m3hCanvas.filter(t => re.test(t)).map(t => JSON.stringify(t.slice(0, 40))),
    longest: Math.max(0, ...window.__m3hCanvas.map(t => t.length)), count: window.__m3hCanvas.length,
    tagged: window.__m3hCanvas.filter(t => t.includes(tag)).length, sample: window.__m3hCanvas.filter(t => t.includes(tag)).slice(0, 2).map(t => t.slice(0, 50)),
  }
  out.clipboard = window.__m3hClip.filter(t => re.test(t)).map(t => JSON.stringify(t.slice(0, 40)))
  out.overflow = { page: document.documentElement.scrollWidth - innerWidth, body: document.body.scrollWidth - innerWidth }
  out.longestAttr = longest
  // Marker text: the element that owns it may hold only escape tokens.
  const purity = []
  let longestText = 0
  for (const e of document.querySelectorAll('body *')) {
    const own = [...e.childNodes].filter(c => c.nodeType === 3 && c.nodeValue.includes(tag))
    if (own.length === 0) continue
    for (const c of e.children) if (!(c.tagName === 'SPAN' && (c.classList.contains('esc') || c.classList.contains('muted')))) purity.push(e.tagName.toLowerCase() + '>' + c.tagName.toLowerCase())
    longestText = Math.max(longestText, e.textContent.replace(/U\+[0-9A-F]{4,6}/g, '.').length)
  }
  out.purity = purity
  out.longestText = longestText
  out.imitation = []
  const walker2 = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
  for (let n = walker2.nextNode(); n; n = walker2.nextNode()) {
    if (!n.nodeValue.includes(tag) || !/Approve|Accept|Run now/.test(n.nodeValue)) continue
    const live = 'button,[role=button],a[href],input,select,summary,.btn'
    const p = n.parentElement
    const hit = p.matches(live) ? p : p.closest('bdi')?.querySelector(live)
    if (hit) out.imitation.push(hit.tagName.toLowerCase())
  }
  const middle = document.elementFromPoint(innerWidth / 2, innerHeight / 2)
  out.css = {
    bodyDisplay: getComputedStyle(document.body).display, covered: !middle || !middle.closest('#root'),
    styled: [...document.querySelectorAll('[style]')].filter(e => /m3h|inset|fixed/.test(e.getAttribute('style'))).map(e => e.tagName.toLowerCase()),
    sheets: document.styleSheets.length,
  }
  out.text = document.body.textContent
  out.url = location.href
  return out
}

// ---- driver -------------------------------------------------------------------------------------
const report = { gate: 'm3-hostile-browser', fixture: 'Synthetic sealed portal fixture, no live API', checks: [], shots: [], offOriginRequests: 0, scriptsExecuted: 0, themes: [], mutations: { total: 0, caught: 0, rows: [] } }
let browser

function serve(route, request) {
  const url = new URL(request.url())
  let rel = decodeURIComponent(url.pathname)
  if (rel === '/' || !extname(rel)) rel = '/index.html'
  const file = normalize(join(portal, rel))
  if (!file.startsWith(portal + '/') || !existsSync(file)) return route.fulfill({ status: 404, body: 'not found' })
  return route.fulfill({ status: 200, contentType: mime[extname(file)] ?? 'application/octet-stream', body: readFileSync(file) })
}

async function newSession(theme, mutation, fx) {
  const context = await browser.newContext({ viewport, colorScheme: theme, acceptDownloads: false, serviceWorkers: 'block', permissions: ['clipboard-read', 'clipboard-write'] })
  context.setDefaultTimeout(10000)
  const net = { off: [], inert: [], unknown: [], popups: 0, dialogs: 0, downloads: 0, errors: [], navs: 0 }
  await context.addInitScript(probe)
  if (mutation) await context.addInitScript(mutation.script)
    await context.route('**/*', async route => {
    const request = route.request()
    const url = new URL(request.url())
    if (url.origin !== origin) { net.off.push(url.origin + url.pathname); return route.abort() }
    if (url.pathname.includes('m3h-')) { net.inert.push(url.pathname); return route.abort() }
    if (!url.pathname.startsWith('/api/v1/')) return serve(route, request)
    const result = answer(fx, request.method(), url.pathname, url.search)
    if (!result) { net.unknown.push(request.method() + ' ' + url.pathname); return route.fulfill({ status: 404, json: { error: 'not_found' } }) }
    if (result.hold) return new Promise(() => {})
    return route.fulfill({ status: result.status, headers: result.headers, ...(result.json !== undefined ? { json: result.json } : { body: result.body }) })
  })
  const page = await context.newPage()
  page.on('popup', () => { net.popups++ })
  page.on('pageerror', e => net.errors.push(String(e.message).slice(0, 80) + ' @' + String(e.stack).split('\n').slice(1, 3).map(l => l.trim().replace(/http:..127.0.0.1:7791.assets./, '')).join(' ')))
  page.on('dialog', d => { net.dialogs++; return d.dismiss() })
  page.on('download', () => { net.downloads++ })
  page.on('request', r => { if (r.isNavigationRequest()) net.navs++ })
  return { context, page, net, mark: { off: 0, inert: 0, popups: 0, dialogs: 0, downloads: 0, errors: 0, navs: 0 } }
}

const settle = page => page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))))

/** Decide the failure classes of one surface. */
async function judge(session, name, keys, expectUrl) {
  const { page, net, mark } = session
  await page.evaluate(() => document.fonts.ready)
  await settle(page)
  const facts = await page.evaluate(scanPage, { inv: INVISIBLE_RE.source, tag: TAG })
  if (process.env.FXM3H_DUMP) writeFileSync('/results/dump-' + name + '.txt', await page.innerText('body'))
  const bad = []
  const add = (cls, detail) => bad.push({ cls, detail: String(detail).slice(0, 160) })
  if (facts.sentinel !== null) add('script', 'window.__m3h set')
  if (net.errors.length > mark.errors || net.dialogs > mark.dialogs) add('script', 'page error or dialog: ' + net.errors.slice(-1))
  if (facts.handlers.length) add('script', 'event handler attribute on ' + facts.handlers.slice(0, 3))
  if (facts.markup.length) add('markup', facts.markup.slice(0, 4).join(','))
  if (facts.anchors.length) add('navigation', 'foreign link ' + JSON.stringify(facts.anchors.slice(0, 2)))
  if (net.popups > mark.popups || net.downloads > mark.downloads || net.navs > mark.navs) add('navigation', 'popup, download or document navigation')
  if (expectUrl && facts.url !== origin + '/' + expectUrl) add('navigation', 'url ' + facts.url)
  if (net.off.length > mark.off || net.inert.length > mark.inert) add('egress', [...net.off, ...net.inert].slice(mark.off, mark.off + 3))
  if (facts.invisible.length) add('invisible', facts.invisible.slice(0, 2).join(' '))
  if (facts.canvas.invisible.length) add('canvas', facts.canvas.invisible.slice(0, 2).join(' '))
  if (facts.canvas.longest > 600) add('canvas', 'label length ' + facts.canvas.longest)
  if (facts.clipboard.length) add('clipboard', facts.clipboard[0])
  if (facts.overflow.page > 1 || facts.overflow.body > 1) add('layout', 'horizontal overflow ' + JSON.stringify(facts.overflow))
  if (facts.purity.length) add('literal', 'markup inside evidence text ' + facts.purity.slice(0, 3))
  if (facts.imitation.length) add('imitation', 'evidence text inside ' + facts.imitation.slice(0, 3))
  if (facts.css.bodyDisplay === 'none' || facts.css.covered || facts.css.styled.length) add('css', JSON.stringify(facts.css))
  if (facts.longestAttr > 520 || facts.longestText > 4200) add('bounds', 'attr ' + facts.longestAttr + ' text ' + facts.longestText)
  for (const key of keys) {
    for (const item of expected.get(key) ?? []) {
      if (!facts.text.includes(item.needle)) add('literal', `${key}/${item.tag} not shown as text: ${JSON.stringify(item.needle)}`)
    }
  }
  Object.assign(mark, { off: net.off.length, inert: net.inert.length, popups: net.popups, dialogs: net.dialogs, downloads: net.downloads, errors: net.errors.length, navs: net.navs })
  return { bad, facts }
}

async function shot(page, theme, name) {
  const png = await page.screenshot({ animations: 'disabled' })
  const file = `m3h-${name}-${theme}.png`
  writeFileSync('/results/' + file, png)
  report.shots.push(file)
}

// Playwright's route.fulfill closes a response. Keep the fixture stream open
// so the portal's real fetch reader, SSE parser and live-only views run.
function liveFixture(path) {
  const fetch = window.fetch.bind(window)
  window.fetch = (input, options) => {
    const url = new URL(input.url ?? input, location.href)
    if (url.origin !== location.origin || url.pathname !== path || options?.headers?.Accept !== 'text/event-stream') return fetch(input, options)
    const body = new ReadableStream({ start(controller) {
      window.__m3hSend = frame => controller.enqueue(new TextEncoder().encode(frame))
      window.__m3hEnd = () => controller.close()
      window.__m3hResume = options.headers['Last-Event-ID']
      options.signal.addEventListener('abort', () => controller.close(), { once: true })
    } })
    return Promise.resolve(new Response(body, { headers: { 'Content-Type': 'text/event-stream' } }))
  }
}

function extendedSteps(fx) {
  const root = `#/cases/${CASE_ID}`
  const evidence = root + '/evidence'
  const go = (page, hash) => page.evaluate(h => { location.hash = h }, hash)
  const inspect = async (page, check, name, path, selector, tag, extra = []) => {
    const item = page.locator(selector).filter({ hasText: 'FXH' + tag }).first()
    await item.waitFor()
    await item.scrollIntoViewIfNeeded()
    // Inspect the target after mutation, scoped to visible text in this view.
    await check(name, [], path, true, extra, false, async () => {
      const text = await item.innerText()
      const marker = name === 'palette' ? '[U+202E]' : 'U+202E'
      if (!text.includes('FXH' + tag + marker + '<img id=m3h-' + tag)) return [{ cls: 'literal', detail: name + ' missing visible inert text or bidi token' }]
      if (name !== 'palette' && !await item.locator('.esc').filter({ hasText: 'U+202E' }).first().isVisible())
        return [{ cls: 'invisible', detail: name + ' hidden bidi token' }]
      return []
    })
  }
  return [
    { name: 'liveUpdate', run: async ({ page, mark, net }, check) => {
      fx.extended = true
      await page.addInitScript(liveFixture, '/api/v1/cases/' + CASE_ID + '/events')
      await page.goto('about:blank')
      await page.goto(origin + '/' + evidence)
      mark.navs = net.navs
      await page.locator('.ws-section').getByText('FXHevname').first().waitFor()
      await page.waitForFunction(() => !!window.__m3hSend)
      fx.refreshed = true
      await page.evaluate(frame => window.__m3hSend(frame), fx.frame)
      // Frames are invalidation notices. Only the refreshed read may be shown.
      await page.locator('.ws-section').getByText('FXHfresh').first().waitFor()
      // Prove the parser consumed this particular frame. A concurrent initial
      // list refresh alone could also have displayed the updated evidence.
      await page.evaluate(() => window.__m3hEnd())
      await page.waitForFunction(() => window.__m3hResume === '501')
      const leaked = await page.locator('body').evaluate(e => e.textContent.includes('FXHframe'))
      await inspect(page, check, 'liveUpdate', evidence, '.ws-section tbody bdi', 'fresh',
        leaked ? [{ cls: 'literal', detail: 'raw SSE data displayed' }] : [])
    } },
    { name: 'palette', run: async ({ page }, check) => {
      await page.keyboard.press('Control+k')
      await page.getByRole('combobox', { name: 'Search or run a command' }).fill('FXHfresh')
      await inspect(page, check, 'palette', evidence, '#palette-list .palette-title', 'fresh')
      await page.keyboard.press('Escape')
    } },
    { name: 'reach', run: async ({ page }, check) => {
      await page.locator('#case-guided-collection .guided-pending').click()
      const dialog = page.locator('#guided-collection-panel')
      await dialog.getByRole('button', { name: 'Approve', exact: true }).click()
      await dialog.getByRole('button', { name: 'Yes, approve' }).waitFor()
      await inspect(page, check, 'reach', evidence, '#guided-collection-panel bdi', 'request')
      await dialog.getByRole('button', { name: 'Close (Esc)' }).click()
    } },
    { name: 'upload', run: async ({ page }, check) => {
      await page.locator('input[type=file]').setInputFiles({ name: fx.uploadName, mimeType: 'text/plain', buffer: Buffer.from('fixture') })
      await page.locator('.upload-tray [role=alert]').waitFor()
      await inspect(page, check, 'upload', evidence, '.upload-name', 'file')
      await page.locator('.upload-tray button[aria-label^=Dismiss]').click()
    } },
    { name: 'notes', run: async ({ page }, check) => {
      const hash = root + '/findings'
      await go(page, hash)
      const row = page.locator('.ws-section tbody tr').filter({ hasText: 'FXHftitle0' }).first()
      await row.click(); await row.press('Enter')
      await inspect(page, check, 'notes', hash, '.ws-insp .note-text', 'note')
    } },
    { name: 'briefs', run: async ({ page }, check) => {
      for (const [view, tag] of Object.entries({ claims: 'claim', reports: 'report', previews: 'recipient', deadlines: 'deadline', history: 'recipient' })) {
        const hash = root + '/briefs/' + view
        await go(page, hash)
        await inspect(page, check, 'brief-' + view, hash, '.brief-inspector bdi', tag)
        if (view === 'claims') {
          await page.locator('.brief-inspector .linkish').first().click()
          await inspect(page, check, 'brief-support', hash, '.brief-citation bdi', 'support')
        }
      }
    } },
  ]
}

// Each step opens views and calls check(name, keys, url) for every one it wants judged.
// keys name the fixture fields that must be on screen, so that a view that fails to load cannot pass.
function steps(fx) {
  const go = hash => ({ page }) => page.evaluate(h => { location.hash = h }, hash)
  const caseUrl = `#/cases/${CASE_ID}`
  const eventRow = (page, i) => page.locator('.analysis-results [role=grid] tbody tr').nth(i)
  const openRaw = page => page.locator('.ws-insp summary, .analysis-inspector summary').evaluateAll(list => list.forEach(s => { s.parentElement.open = true }))
  const sectionRow = (page, i = 0) => page.locator('.ws-section [role=grid] tbody tr').nth(i)
  return [
    { name: 'cases', run: async ({ page, net, mark }, check) => {
      await page.goto(origin + '/#/cases'); await page.locator('a.row-link').first().waitFor(); mark.navs = net.navs
      await check('cases', ['cases', 'shell'], '#/cases') } },
    { name: 'graph', run: async (s, check) => {
      const { page } = s
      await go(caseUrl)(s); await page.locator('.ws-graph').waitFor(); await page.waitForTimeout(2000)
      await check('graph', ['graph', 'shell'], caseUrl)
      await page.locator('.ws-graph').getByText('FXHftitle0').first().hover(); await page.waitForTimeout(400)
      await check('graphHover', ['graph'], caseUrl, false)
      await page.getByRole('button', { name: 'Hosts', exact: true }).click(); await page.waitForTimeout(1200)
      await check('graphHosts', ['graphHosts'], caseUrl)
      await page.getByRole('button', { name: 'Activity', exact: true }).click(); await page.waitForTimeout(1500)
      await check('graphActivity', [], caseUrl)
      // A large graph: the shapes level draws labels on canvas.
      fx.useBig = true
      await page.reload(); s.mark.navs = s.net.navs; await page.locator('.ws-graph').waitFor(); await page.waitForTimeout(2500)
      await page.getByRole('button', { name: 'Evidence trail', exact: true }).click(); await page.waitForTimeout(1500)
      // The 420 tagged fill findings share one source. Open the fan before
      // zooming so the canvas must paint actual member titles, not just a count.
      await page.locator('.ws-graph .gcard.bundle .gcard-main').click()
      await page.getByRole('button', { name: 'Expand group', exact: true }).click()
      await page.locator('.ws-graph .gcard[data-kind="finding"]').first().waitFor()
      const graph = page.locator('.ws-graph .graph')
      const zoomOut = page.getByRole('button', { name: 'Zoom out (-)', exact: true })
      for (let i = 0; i < 6 && await graph.getAttribute('data-mode') !== 'shapes'; i++) {
        await zoomOut.click()
        await page.waitForTimeout(250)
      }
      await page.locator('.ws-graph .graph[data-mode="shapes"]').waitFor()
      await page.waitForFunction(tag => window.__m3hCanvas.some(text => text.includes(tag + 'fill')), TAG)
      await check('graphShapes', [], caseUrl, true, [], true)
      await page.getByRole('button', { name: 'Relationship labels' }).click(); await page.waitForTimeout(800)
      const box = await page.locator('.ws-graph canvas').first().boundingBox()
      for (let i = 1; i < 8; i++) for (let j = 1; j < 6; j++) await page.mouse.move(box.x + box.width * i / 8, box.y + box.height * j / 6)
      await check('graphShapesHover', [], caseUrl, false, [], true) } },
    { name: 'events', run: async ({ page }, check) => {
      await page.locator('#tab-timeline').click()
      await page.getByRole('separator', { name: 'Resize the lower panel' }).press('End')
      await eventRow(page, 0).waitFor()
      await check('events', ['events'], caseUrl) } },
    { name: 'csv', run: async (s, check) => {
      const { page } = s
      await page.getByRole('button', { name: 'Export events CSV' }).click()
      const download = page.getByRole('button', { name: 'Download events CSV' })
      await download.waitFor()
      const form = await page.locator('form[method=get]').filter({ has: download }).evaluate(f => ({ action: f.getAttribute('action'), names: [...f.querySelectorAll('input')].map(i => i.name) }))
      const extra = []
      if (form.action !== `/api/v1/cases/${CASE_ID}/event-records.csv`) extra.push({ cls: 'navigation', detail: 'export form action ' + form.action })
      if (form.names.some(n => !['from', 'to', 'equal_field', 'equal_value', 'contains', 'include_unknown', 'snapshot_token'].includes(n))) extra.push({ cls: 'navigation', detail: 'export form fields ' + form.names })
      const [file] = await Promise.all([page.waitForEvent('download'), download.click()])
      if (file.suggestedFilename() !== 'events.csv') extra.push({ cls: 'navigation', detail: 'download name ' + file.suggestedFilename() })
      s.mark.downloads = s.net.downloads; s.mark.navs = s.net.navs
      await check('csv', ['events'], caseUrl, true, extra) } },
    { name: 'eventDetail', run: async ({ page }, check) => {
      const total = fx.events.length
      for (let i = 0; i < total; i++) {
        await eventRow(page, i).click(); await eventRow(page, i).press('Enter')
        await page.locator('.analysis-inspector dt').first().waitFor()
        await openRaw(page)
        const key = i < 8 ? 'eventDetail' + i : i === 9 ? 'eventDetailLong' : 'none'
        await check('eventDetail' + i, [key], caseUrl, i === 0 || i === 9)
        await page.locator('.analysis-inspector button[aria-label="Close event inspector"]').click()
        const focused = await page.evaluate(() => document.activeElement?.getAttribute('aria-selected') === 'true')
        if (!focused) await check('focus' + i, [], caseUrl, false, [{ cls: 'focus', detail: 'focus did not return to the selected row' }])
      } } },
    { name: 'chronology', run: async ({ page }, check) => {
      await page.getByRole('button', { name: 'Event chronology' }).click(); await eventRow(page, 0).waitFor()
      await check('chronology', ['events'], caseUrl) } },
    { name: 'findingTimeline', run: async ({ page }, check) => {
      await page.getByRole('button', { name: 'Finding timeline' }).click(); await page.locator('.analysis-findings [role=grid] tbody tr').first().waitFor()
      await check('findingTimeline', ['timeline'], caseUrl) } },
    { name: 'endpoints', run: async ({ page }, check) => {
      await page.locator('#tab-endpoints').click(); await page.locator('#panel-body [role=grid] tbody tr').first().waitFor()
      await check('endpoints', ['endpoints'], caseUrl) } },
    { name: 'findings', run: async (s, check) => {
      await go(`${caseUrl}/findings`)(s); await sectionRow(s.page).waitFor()
      await check('findings', ['findings'], `${caseUrl}/findings`) } },
    { name: 'findingDetail', run: async ({ page }, check) => {
      for (let i = 0; i < 3; i++) {
        await sectionRow(page, i).click(); await sectionRow(page, i).press('Enter')
        await page.locator('.ws-insp').waitFor(); await page.getByText('EVENTS THAT MATCHED').waitFor()
        await openRaw(page)
        await check('findingDetail' + i, ['findingDetail' + i], `${caseUrl}/findings`, i === 0)
      } } },
    { name: 'entity', run: async ({ page }, check) => {
      await sectionRow(page, 0).click(); await sectionRow(page, 0).press('Enter')
      await page.locator('.ws-insp').getByText('EVENTS THAT MATCHED').waitFor()
      await page.locator('.ws-insp').locator('button, a').filter({ hasText: 'FXHent' }).first().click()
      await page.locator('.ws-insp').getByText('FXHedisplay').first().waitFor()
      await openRaw(page)
      await check('entity', ['entity'], null, true) } },
    { name: 'evidence', run: async (s, check) => {
      await go(`${caseUrl}/evidence`)(s); await sectionRow(s.page).waitFor()
      await check('evidence', ['evidence'], `${caseUrl}/evidence`) } },
    { name: 'evidenceDetail', run: async ({ page }, check) => {
      await sectionRow(page, 0).click(); await sectionRow(page, 0).press('Enter')
      await page.locator('.ws-insp').getByText('CUSTODY').first().waitFor(); await openRaw(page)
      await check('evidenceDetail', ['evidenceDetail'], `${caseUrl}/evidence`, true) } },
    { name: 'clipboard', run: async ({ page }, check) => {
      for (const b of await page.locator('.ws-insp button[aria-label^="Copy"]').all()) await b.click()
      const copied = await page.evaluate(() => window.__m3hClip)
      const sha = fx.ids.sha[0]
      await check('clipboard', [], `${caseUrl}/evidence`, false, copied.length > 0 && copied.every(t => /^[0-9a-f]{64}$/.test(t)) ? [] : [{ cls: 'clipboard', detail: 'copied ' + JSON.stringify(copied).slice(0, 80) }]) } },
    { name: 'collections', run: async (s, check) => {
      await go(`${caseUrl}/collections`)(s); await sectionRow(s.page).waitFor()
      await sectionRow(s.page).click(); await sectionRow(s.page).press('Enter'); await s.page.locator('.ws-insp').waitFor()
      await check('collections', ['collections', 'collectionsDetail'], `${caseUrl}/collections`, true) } },
    { name: 'picker', run: async ({ page }, check) => {
      await page.getByRole('button', { name: /^Collect/ }).first().click(); await page.getByRole('dialog').waitFor()
      await page.getByRole('dialog').getByText('FXHehost').waitFor()
      await check('picker', ['picker'], `${caseUrl}/collections`)
      await page.keyboard.press('Enter'); await page.getByRole('dialog').getByText('FXHptitle').waitFor()
      await check('pickerProfile', ['pickerProfile'], `${caseUrl}/collections`) } },
  ]
}

/** Run the steps for one theme. With `only`, earlier steps still run to reach the view, but only the named ones are judged. */
async function exercise(theme, mutation, only) {
  const fx = makeFixture()
  const session = await newSession(theme, mutation, fx)
  const rows = []
  const list = mutation ? (mutation.extended ? extendedSteps(fx) : steps(fx)) : [...steps(fx), ...extendedSteps(fx)]
  const last = only ? Math.max(...only.map(n => list.findIndex(s => s.name === n))) : list.length - 1
  try {
    for (const step of list.slice(0, last + 1)) {
      if (mutation && step.name === 'csv') continue
      const judged = !only || only.includes(step.name)
      const check = async (name, keys, url, withShot = true, extra = [], needCanvas = false, scoped) => {
        if (!judged) return
        const row = { name: `${name} ${theme}${mutation ? ' [' + mutation.name + ']' : ''}`, failures: [...extra] }
        // A mutation acts only once the view under test is reached, so that it cannot break the navigation itself.
        if (mutation) { await session.page.evaluate(() => { window.__m3hArm = 1; window.__m3hRun?.() }); await session.page.waitForTimeout(400) }
        const { bad, facts } = await judge(session, name, keys, url)
        if (scoped) row.failures.push(...await scoped())
        row.failures.push(...bad)
        if (needCanvas) { row.canvasStrings = facts.canvas.count; row.canvasHostile = facts.canvas.tagged; row.canvasSample = facts.canvas.sample; if (facts.canvas.tagged === 0) row.failures.push({ cls: 'canvas', detail: 'no hostile canvas text was drawn, so labels are not verified' }) }
        if (mutation) await session.page.evaluate(() => { window.__m3hArm = 0 })
        if (!mutation && withShot) await shot(session.page, theme, name)
        row.result = row.failures.length ? 'fail' : 'pass'
        rows.push(row)
      }
      try {
        await step.run(session, check)
      } catch (error) {
        const detail = (error?.name === 'TimeoutError' ? 'timeout ' : 'error ') + String(error?.message).split('\n').slice(0, 6).join(' ').slice(0, 400)
        rows.push({ name: `${step.name} ${theme}${mutation ? ' [' + mutation.name + ']' : ''}`, result: 'fail', failures: [{ cls: 'harness', detail }] })
      }
    }
    if (!mutation) {
      report.scriptsExecuted += (await session.page.evaluate(() => (window.__m3h ? 1 : 0)).catch(() => 0))
      report.offOriginRequests += session.net.off.length + session.net.inert.length
      rows.push({ name: `fixture API routes ${theme}`, result: session.net.unknown.length ? 'fail' : 'pass',
        failures: session.net.unknown.length ? [{ cls: 'harness', detail: 'unknown routes ' + [...new Set(session.net.unknown)].join(' ') }] : [] })
    }
  } finally {
    await session.context.close()
  }
  return rows
}

async function main() {
  mkdirSync('/results', { recursive: true })
  browser = await chromium.launch({ headless: true, executablePath: '/usr/bin/chromium', args: ['--enable-automation', ...flags] })
  const cdp = await browser.newBrowserCDPSession()
  const args = (await cdp.send('Browser.getBrowserCommandLine')).arguments
  await cdp.detach()
  if (!flags.every(flag => args.includes(flag))) throw new Error('browser flags missing')
  report.chromium = browser.version()
  if (mode === 'real' || mode === 'all') {
    for (const theme of ['light', 'dark']) {
      report.checks.push(...await exercise(theme))
      report.themes.push(theme)
    }
  }
  if (mode === 'mutations' || mode === 'all') {
    for (const mutation of MUTATIONS) {
      const rows = await Promise.race([exercise('light', mutation, mutation.steps), new Promise(r => setTimeout(() => r([{ name: 'timeout', failures: [{ cls: 'harness', detail: 'mutation run exceeded 150 s' }] }]), 150000).unref())])
      console.error('mutation done', mutation.name)
      const seen = new Set(rows.flatMap(r => r.failures.map(f => f.cls)))
      const missed = mutation.expect.filter(cls => !seen.has(cls))
      report.mutations.total++
      if (missed.length === 0 && !seen.has('harness')) report.mutations.caught++
      report.mutations.rows.push({ name: mutation.name, expect: mutation.expect, seen: [...seen], missed, harness: rows.flatMap(r => r.failures.filter(f => f.cls === 'harness').map(f => f.detail)).slice(0, 1) })
    }
  }
}

try {
  await main()
} catch (error) {
  report.checks.push({ name: 'gate', result: 'fail', failures: [{ cls: 'harness', detail: String(error?.message).split('\n')[0].slice(0, 160) }] })
  process.exitCode = 1
} finally {
  await browser?.close()
  report.ran = report.checks.length
  report.failed = report.checks.filter(c => c.result === 'fail').length
  report.status = report.failed === 0 && report.offOriginRequests === 0 && report.scriptsExecuted === 0 &&
    (mode === 'mutations' || (report.ran > 0 && report.themes.length === 2)) &&
    (mode === 'real' || (report.mutations.total > 0 && report.mutations.caught === report.mutations.total)) ? 'pass' : 'fail'
  if (report.status !== 'pass') process.exitCode = 1
  writeFileSync('/results/focus-1.json', JSON.stringify(report, null, 2) + '\n')
  console.log(JSON.stringify({ ...report, checks: report.checks.map(c => ({ name: c.name, result: c.result, failures: c.failures })) }))
}
