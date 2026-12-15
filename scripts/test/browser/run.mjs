import { chromium } from 'playwright-core'
import { ok } from 'node:assert/strict'
import { readFileSync, writeFileSync } from 'node:fs'
import { observations } from '../m2/browser.mjs'
import { analysis, openSearch, firstEvent, paint } from './analysis.browser.mjs'
import { guidedReview } from './walkthrough.mjs'

const origin = 'http://127.0.0.1:7780'
const viewport = {width:1440, height:900}
const flags = ['--disable-component-update', '--disable-background-networking']
const report = {milestone:false, checks:[], shots:[], timingLabel:'fixture observation, provisional, awaiting owner'}
const skip = (name, reason) => report.checks.push({name, ran:false, result:'not run', reason})
let browser, context, page, assertion, external = 0, extraPages = 0
const stage = text => { assertion = text }

async function screenshot(name) {
  // Only case routes in this disposable kit. Never take a login/error-page capture.
  const url = new URL(page.url())
  ok(url.origin === origin && url.pathname === '/' && !url.search &&
    /^#\/(cases\/[a-f0-9-]+(\/(collections|evidence|findings))?)?$/.test(url.hash))
  ok(await page.locator('.rail-user').isVisible())
  await page.evaluate(() => document.fonts.ready)
  await paint(page)
  const safe = await page.evaluate(() => !/fartex_session=|#token=|\/login\b|\b[A-Za-z0-9_-]{43}\b/.test(document.body.innerText))
  ok(safe)
  const file = name + '.png'
  const png = await page.screenshot({animations:'disabled', maskColor:'#697580',
    mask:[page.locator('.rail-user, input[type=password], [autocomplete=current-password], textarea')]})
  ok(png.readUInt32BE(16) === page.viewportSize().width && png.readUInt32BE(20) === page.viewportSize().height)
  writeFileSync('/results/' + file, png, {flag:'wx',mode:0o600})
  report.shots.push(file)
  return file
}

async function check(name, test) {
  const row = {name, ran:true, result:'fail'}
  report.checks.push(row)
  stage(name)
  try {
    row.value = await test(row)
    row.result = 'pass'
    return true
  } catch (err) {
    row.assertion = assertion
    row.error = err?.name === 'TimeoutError' ? 'timeout' : 'check failed'
    // Only code coordinates from our own test files. No exception text, URLs or page logs.
    row.location = err?.stack?.match(/\/(?:m2|browser)\/[\w.]+\.mjs:\d+:\d+/)?.[0]
    page = context?.pages()[0]
    if (page) row.failureShot = await screenshot('failure-' + name).catch(() => null)
    return false
  }
}

async function fresh(cookie, options = {}) {
  if (context) await context.close()
  page = undefined
  ok(/^fartex_session=[A-Za-z0-9_-]+$/.test(cookie))
  context = await browser.newContext({viewport, acceptDownloads:false, serviceWorkers:'block', ...options})
  let pages = 0
  context.on('page', () => { if (++pages > 1) extraPages++ })
  context.setDefaultTimeout(10000)
  await context.addCookies([{name:'fartex_session', value:cookie.slice('fartex_session='.length), url:origin, httpOnly:true}])
  await context.route('**/*', route => {
    if (new URL(route.request().url()).origin === origin) return route.continue()
    external++
    return route.abort()
  })
}

async function run() {
  const m2Only = process.argv[2] === '--m2-only'
  ok(process.argv.length === (m2Only ? 3 : 2))
  const fixture = JSON.parse(readFileSync(0, 'utf8'))
  const {cookie, caseId} = fixture
  if (!m2Only) ok(/^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(caseId))
  const root = origin + '/#/cases/' + caseId
  if (!await check('launch', async () => {
    // Chromium requires automation mode for Browser.getBrowserCommandLine.
    browser = await chromium.launch({headless:true, executablePath:'/usr/bin/chromium', args:['--enable-automation', ...flags]})
    stage('active Chromium command line includes both required flags')
    const cdp = await browser.newBrowserCDPSession()
    const args = (await cdp.send('Browser.getBrowserCommandLine')).arguments
    await cdp.detach()
    ok(flags.every(flag => args.includes(flag)))
    return {chromium:browser.version(), flags}
  })) throw new Error()

  let collectionSetup
  await check('m2-walkthrough', async row => {
    row.value = observations()
    stage('fixture operator and reviewer prepare three real requests')
    const open = async session => {
      await fresh(session)
      page = await context.newPage()
      page.setDefaultTimeout(15000)
      return page
    }
    if (!m2Only) {
      await open(cookie)
      await page.goto(origin + '/#/')
      await page.locator('a.row-link[href="#/cases/' + caseId + '"]').waitFor()
    }
    return guidedReview({fixture,origin,open,stage,screenshot,metrics:row.value,
      prepared:setup => { collectionSetup = setup },
      isolation:() => ({external,extraPages,pages:context?.pages().length})})
  })
  if (m2Only) {
    await check('origin',async () => { ok(external === 0 && extraPages === 0); return {external,extraPages} })
    return
  }
  skip('m3-hostile','outside functional checks')
  await fresh(cookie,{viewport:{width:1280,height:800}})
  page = await context.newPage()
  await analysis({page,root,fixture,stage,check,skip})

  const views = {
    overview: async () => {
      await page.goto(origin + '/#/')
      await page.locator('a.row-link[href="#/cases/' + caseId + '"]').waitFor()
    },
    case: async () => {
      await page.goto(root)
      await page.locator('.graph-views').waitFor()
      await page.locator('#tab-evidence .tab-count').filter({hasText:/[1-9]/}).waitFor()
    },
    evidence: async () => {
      await page.goto(root + '/evidence')
      await page.locator('[aria-label="Evidence"][role=grid] tbody tr').first().click()
      await page.locator('.inspector .status-lines').waitFor()
    },
    search: async () => {
      await openSearch(page, root)
      await firstEvent(page).waitFor()
    },
    findings: async () => {
      await page.goto(root + '/findings')
      await page.locator('[aria-label="Findings"][role=grid] tbody tr').first().waitFor()
    },
    'finding-detail': async () => {
      await page.goto(root + '/findings')
      const title = 'Synthetic observation 1'
      const grid = page.locator('[aria-label="Findings"][role=grid]')
      const [detail] = await Promise.all([
        page.waitForResponse(r => r.request().method() === 'GET' &&
          /^\/api\/v1\/findings\/[a-f0-9-]+$/.test(new URL(r.url()).pathname)),
        grid.getByText(title,{exact:true}).click()
      ])
      ok(detail.status() === 200 && (await detail.json()).title === title)
      const inspector = page.locator('.inspector')
      await inspector.getByText(title,{exact:true}).waitFor()
      await inspector.getByRole('heading',{name:'What matched',exact:true}).waitFor()
      const properties = inspector.locator('section').filter({has:page.getByRole('heading',{name:'Properties',exact:true})})
      await properties.getByRole('button',{name:'Synthetic.evtx',exact:true}).waitFor()
    },
    collections: async () => {
      // Brokered requests appear in Guided collection, separate from endpoint rows.
      await page.goto(origin + '/#/cases/' + collectionSetup.caseId + '/collections')
      await page.locator('#case-guided-collection button').click()
      const panel = page.locator('#guided-collection')
      await panel.locator('summary').filter({hasText:'Collection requests'}).click()
      await panel.getByRole('list',{name:'Collection requests'}).getByRole('button',{name:collectionSetup.partialSource})
        .filter({has:page.locator('time[datetime="' + collectionSetup.created.cancel + '"]')}).click()
      const request = panel.locator('[aria-label="Collection request detail"]')
      await request.getByText(collectionSetup.partialSource,{exact:true}).waitFor()
      await request.getByText('fixture-cancel',{exact:true}).waitFor()
      await request.locator('[aria-label="Collection decision"]').getByText('Revoked',{exact:true}).waitFor()
    },
    graph: async () => {
      await page.goto(root)
      await page.getByRole('button',{name:'Evidence trail',exact:true}).click()
      await page.locator('.graph-host').waitFor()
      // Card mode hides the shapes canvas and draws relationships in SVG.
      await page.locator('.graph-stage canvas.graph-labels').waitFor()
      const trail = page.locator('.graph-stage .glayer[data-view="trail"]')
      await trail.locator('button[data-kind="evidence"]').getByText('Synthetic.evtx', {exact:true}).waitFor()
      await trail.locator('button[data-kind="finding"]').first().waitFor()
      await trail.locator('svg.gedges path.gedge:visible').first().waitFor()
    }
  }
  for (const theme of ['light','dark']) {
    for (const [view,open] of Object.entries(views)) {
      const name = 'm3-' + view + '-' + theme
      await check(name, async () => {
        await fresh(view === 'collections' && collectionSetup ? collectionSetup.reviewerCookie : cookie,{colorScheme:theme})
        if (view === 'collections') ok(collectionSetup)
        page = await context.newPage()
        stage('show fixture data for ' + view)
        await open()
        stage('requested theme and safe 1440x900 viewport capture')
        ok(await page.evaluate(t => matchMedia('(prefers-color-scheme: ' + t + ')').matches,theme))
        return screenshot(name)
      })
    }
  }
  skip('m3-investigator','workspace tab has no synthetic investigation runs or notes')
  for (const view of ['agents','briefs']) skip('m3-' + view,'no portal route')
  await check('origin',async () => { ok(external === 0); return {external} })
}

try {
  await run()
} catch {
  report.incomplete = true
} finally {
  await browser?.close().catch(() => { report.incomplete = true })
  const ran = report.checks.filter(row => row.ran)
  report.ran = ran.length
  report.failed = ran.filter(row => row.result === 'fail').length
  if (report.incomplete || report.failed || !ran.some(row => !['launch','origin'].includes(row.name))) process.exitCode = 1
  writeFileSync('/results/report.json',JSON.stringify(report,null,2) + '\n',{mode:0o600})
  console.log(JSON.stringify(report))
}
