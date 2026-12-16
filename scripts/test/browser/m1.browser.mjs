// Run in the disposable browser image with --network none and a built portal
// directory as the first argument. Append --graph for relationship checks.
// Every request is answered in this process.
import { equal, ok } from 'node:assert/strict'
import { join } from 'node:path'
import { chromium } from 'playwright-core'

const dist = process.argv[2]
const origin = 'http://127.0.0.1:18762'
const at = new Date(0).toISOString()
const kase = {id:'11111111-1111-4111-8111-111111111111', ref:'C-1', title:'Note review', status:'open', created_at:at}
const base = '/cases/' + kase.id
const warning = 'The connected model did not pass its qualification check. Treat this note with extra care.'
const empty = {items:[], next_cursor:null}

function fixture(state, author) {
  const model = {configured:true, family:'openai_compatible', model:'fixture/current', stays_on_network:true,
    host:null, data_notice:'Fixture only', connect_hint:null, label:'Fixture',
    qualification:{state, label:state.replace('_', ' '), limits:[], reasons:[], checked_at:at}}
  const run = {id:'22222222-2222-4222-8222-222222222222', case_id:kase.id, role:'lead_investigator',
    status:'done', active:false, stop_reason:'', message:'', requested_by:'operator', graph_version_read:null,
    tokens_in:10, tokens_out:10, turns:1, model_family:model.family, model_id:author,
    stop_requested_at:null, created_at:at, started_at:at, finished_at:at}
  const notes = [1,2].map(seq => ({id:'note-' + seq, case_id:kase.id, run_id:run.id, seq,
    text:'Observation ' + seq, certainty:'observed', citations:[], model_family:run.model_family,
    model_id:run.model_id, created_at:at}))
  return {
    '/session':{operator:{id:'fixture', name:'Operator', investigator:true}, expires_at:new Date(Date.now()+60000).toISOString()},
    '/status':{version:'fixture', profile:'test', database:'ok', schema_version:1, ready:true, started_at:at, model:model.model},
    '/model':model, '/cases':{items:[kase]}, [base]:kase, '/endpoints':empty,
    [base+'/graph']:{case_id:kase.id, version:1, truncated:false, dropped_nodes:0, endpoints_outside:0,
      nodes:[{id:'evidence:1', kind:'evidence', label:'Item one', status:'not_event_log'}], edges:[]},
    [base+'/evidence']:empty, [base+'/findings']:empty, [base+'/collections']:empty,
    [base+'/investigations']:{items:[run], next_cursor:null}, [base+'/notes']:{items:notes, next_cursor:null},
    ['/investigations/'+run.id]:{run, steps:empty, notes}
  }
}

let browser, activePage, stage = 'launch'
async function check(state, author, expected, width = 1440, colorScheme = 'dark') {
  stage = state + ' ' + author
  const responses = fixture(state, author)
  const page = await browser.newPage({viewport:{width,height:width === 1440 ? 900 : 1080}, colorScheme, reducedMotion:'reduce', serviceWorkers:'block', acceptDownloads:false})
  activePage = page
  page.setDefaultTimeout(10000)
  let unexpected = false
  page.on('pageerror', () => { unexpected = true })
  await page.route('**/*', route => {
    const req = route.request()
    const url = new URL(req.url())
    if (url.origin !== origin || req.method() !== 'GET') {
      unexpected = true
      return route.abort()
    }
    const path = url.pathname
    if (path === '/') return route.fulfill({path:join(dist, 'index.html')})
    if (/^\/assets\/[\w.-]+\.(js|css|woff2)$/.test(path)) return route.fulfill({path:join(dist, path)})
    const key = path.replace(/^\/api\/v1/, '')
    if (Object.hasOwn(responses, key)) return route.fulfill({json:responses[key]})
    if (key === base+'/events') return route.fulfill({status:204})
    return route.fulfill({status:404, json:{error:'unavailable'}})
  })
  await page.goto(origin + '/#' + base)
  if (!process.argv.includes('--graph')) {
    stage += ' model state'
    await page.locator('.status-strip').getByText('fixture/current (' + state.replace('_',' ') + ')', {exact:true}).waitFor()
    stage += ' investigator'
    await page.getByRole('tab', {name:/^Investigator/}).click()
    const cards = page.locator('#panel-body article.note')
    await cards.nth(1).waitFor()
    equal(await cards.count(), 2)
    for (const seq of [1,2]) {
      stage = state + ' ' + author + ' note ' + seq
      const card = cards.filter({hasText:'Observation ' + seq})
      await card.scrollIntoViewIfNeeded()
      ok(await card.isVisible())
      const line = card.getByRole('note').filter({hasText:warning})
      equal(await line.count(), expected)
      if (expected) {
        await line.scrollIntoViewIfNeeded()
        ok(await line.isVisible())
      } else {
        equal(await card.getByText(warning, {exact:false}).count(), 0)
      }
    }
    equal(unexpected, false)
    console.log('PASS', state, author, 'warnings', 2 * expected)
  } else {
    stage = 'relationship toggle'
    const toggle = page.getByRole('button', {name:'Relationship labels', exact:true})
    await toggle.waitFor()
    equal(await toggle.getAttribute('aria-pressed'), 'true')
    await toggle.click()
    await page.locator('.relationship-toggle[aria-pressed=false]').waitFor()
    stage = 'relationship preference after reload'
    await page.reload()
    await page.locator('.relationship-toggle[aria-pressed=false]').waitFor()
    await page.keyboard.press('l')
    await page.locator('.relationship-toggle[aria-pressed=true]').waitFor()
    stage = 'relationship rendered edge'
    const edge = page.locator('.relationship-hit')
    await edge.waitFor({state:'attached'})
    stage = 'relationship ready'
    await page.locator('.graph-stage .graph-note.quiet').waitFor({state:'hidden'})
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
    const graph = page.getByRole('group', {name:/^Case graph/})
    stage = 'relationship bracket'
    await graph.press(']')
    stage = 'relationship focus announcement'
    await page.locator('.graph-stage [aria-live=polite]').filter({hasText:'Item one'}).waitFor({state:'attached'})
    // A new layout clears the keyboard selection. Test pointer inspection
    // independently, at the actual midpoint of the visible SVG stroke.
    stage = 'relationship pointer target'
    const point = await edge.evaluate(path => {
      const mid = path.getPointAtLength(path.getTotalLength() / 2).matrixTransform(path.getScreenCTM())
      return {x:mid.x, y:mid.y, hit:document.elementFromPoint(mid.x, mid.y) === path}
    })
    ok(point.hit)
    await page.mouse.click(point.x, point.y)
    const inspector = page.getByRole('complementary', {name:'Relationship inspector'})
    stage = 'relationship inspector open'
    await inspector.waitFor()
    stage = 'relationship inspector label'
    equal(await inspector.locator('.relationship-inspector-label').innerText(), 'holds')
    stage = 'relationship inspector endpoints'
    equal((await inspector.locator('dd').allInnerTexts()).join(' / '), 'Note review / Item one')
    stage = 'relationship no errors'
    equal(unexpected, false)
    console.log('PASS relationship preference and directed case-to-evidence label', width, colorScheme)
  }
  await page.close()
}

try {
  ok(dist)
  browser = await chromium.launch({headless:true, executablePath:'/usr/bin/chromium',
    args:['--enable-automation','--disable-component-update','--disable-background-networking']})
  if (process.argv.includes('--graph')) {
    for (const width of [1440,1920]) {
      for (const theme of ['dark','light']) await check('qualified', 'fixture/current', 0, width, theme)
    }
  } else {
    await check('not_qualified', 'fixture/current', 1)
    await check('not_qualified', 'fixture/previous', 0)
    await check('qualified', 'fixture/current', 0)
  }
} catch (error) {
  const kind = error?.name === 'TimeoutError' ? 'timeout' : error?.code === 'ERR_ASSERTION' ? 'assertion' : 'other'
  const facts = await activePage?.evaluate(() => ({
    width:innerWidth, light:matchMedia('(prefers-color-scheme: light)').matches,
    edges:document.querySelectorAll('.relationship-hit').length,
    webglUnavailable:!!document.querySelector('.graph-stage .graph-note[role=alert]'),
    focus:!!document.querySelector('.graph-stage [aria-live=polite]')?.textContent,
    inspector:!!document.querySelector('.relationship-inspector-label')
  })).catch(() => null)
  console.error('FAIL', stage, kind, JSON.stringify(facts))
  process.exitCode = 1
} finally {
  await browser?.close()
}