// Mount as /tests/browser/run.mjs in build/browser.Dockerfile's
// image with --network none, /portal (built dist, read-only) and /results.
import { chromium } from 'playwright-core'
import { deepEqual, equal, ok } from 'node:assert/strict'
import { readFileSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { once } from 'node:events'

const id = n => '00000000-0000-4000-8000-' + String(n).padStart(12, '0')
const at = '2026-01-01T00:00:00Z'
const kase = {id:id(1), title:'Synthetic review', ref:'Sample', status:'open', created_at:at}
const file = {id:id(2), case_id:kase.id, original_name:'Sample.log', kind:'text', source:{},
  sha256:'a'.repeat(64), size_bytes:60, added_at:at, added_by:'Fixture'}
const lead = {id:id(3), case_id:kase.id, root_id:id(3), parent_id:'', predecessor_id:'',
  role:'lead', objective:'triage', status:'running', why:'Review case evidence', found:'custody_checked',
  provider:'openai_compatible', model:'Fixture reader', qualification:'replay', revision:'a'.repeat(32),
  created_at:at, deadline:'2026-01-01T01:00:00Z', tokens_in:65, tokens_out:18, attempts:2, handoff:null, citations:[]}
const child = {...lead, id:id(4), parent_id:lead.id, role:'analysis', objective:'identity', revision:'b'.repeat(32),
  why:'Compare observations', found:'identity_reviewed', citations:[
    {kind:'evidence', id:file.id, label:'<img src=x>\u202e', href:'/never-follow'},
    {kind:'evidence', id:id(5), label:'Unavailable file', href:null}]}
const base = '/api/v1/cases/' + kase.id

async function check(browser, colorScheme) {
  const writes = [], errors = []
  let stream, reads = 0, revoked = false, stopped = false, changed = false
  const denial = Promise.withResolvers()
  const server = createServer(async (req, res) => {
    const path = req.url.split('?')[0]
    if (path === '/' || /^\/assets\/[\w.-]+\.(js|css)$/.test(path)) {
      res.setHeader('Content-Type', path === '/' ? 'text/html' : path.endsWith('.css') ? 'text/css' : 'text/javascript')
      return res.end(readFileSync('/portal' + (path === '/' ? '/index.html' : path)))
    }
    if (path === base + '/events') {
      stream = res
      res.writeHead(200, {'Content-Type':'text/event-stream'})
      return res.write(': ready\n\n')
    }
    res.setHeader('Content-Type', 'application/json')
    const send = value => res.end(JSON.stringify(value))
    if (req.method !== 'GET') {
      let body = ''
      for await (const chunk of req) body += chunk
      writes.push([req.method, path, JSON.parse(body)])
      stopped = true
      return send({...child, status:'stopped', active:false})
    }
    if (path === '/api/v1/session') return send({operator:{id:id(6), name:'Fixture', investigator:true}, expires_at:'2099-01-01T00:00:00Z'})
    if (path === '/api/v1/model') return send({configured:false, qualification:{state:'unverified',label:'Unverified', limits:[], reasons:[], checked_at:null}})
    if (path === '/api/v1/cases') return send({items:[kase]})
    if (path === base) return send(kase)
    if (path === base + '/evidence') return send({items:[file]})
    if (path === '/api/v1/evidence/' + file.id + '/custody') return send({items:[], chain_valid:true, file_verified_at:null})
    if (path === base + '/agent-roster') {
      reads++
      if (revoked) {
        await denial.promise
        res.statusCode = 403
        return send({})
      }
      return send({items:[changed ? {...lead, status:'done'} : lead, stopped ? {...child, status:'stopped'} : child], next_cursor:null})
    }
    if (path === '/never-follow' || path === '/x') errors.push(path)
    if (path === base + '/graph') return send({case_id:kase.id, version:1, truncated:false, dropped_nodes:0,
      endpoints_outside:0, nodes:[], edges:[]})
    return send({items:[], next_cursor:null})
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const origin = 'http://127.0.0.1:' + server.address().port
  const context = await browser.newContext({colorScheme, viewport:{width:1440,height:900}, serviceWorkers:'block'})
  try {
    context.setDefaultTimeout(7000)
    await context.route('**/*', route => {
      if (new URL(route.request().url()).origin === origin) return route.continue()
      errors.push('external request')
      return route.abort()
    })
    const page = await context.newPage()
    await page.clock.setFixedTime(new Date('2026-01-01T00:15:00Z'))
    page.on('pageerror', error => errors.push(error.message))
    const button = name => page.getByRole('button',{name,exact:true})
    await page.goto(origin + '/#/cases/' + kase.id)
    await page.locator('#tab-investigator').press('Enter')
    await page.getByRole('separator',{name:'Resize the lower panel'}).press('End')
    await button('Agent roster').press('Enter')
    const roster = page.getByRole('region',{name:'Agent roster'})
    equal(await roster.evaluate(el => getComputedStyle(el).colorScheme), colorScheme)
    const select = roster.getByRole('button',{name:/Identity/})
    await select.press('Enter')
    await roster.getByText('Compare observations').waitFor()
    equal(await roster.locator('img,a,script,[role=alert],[aria-live]').count(), 0)
    const visible = await roster.innerText()
    for (const value of ['Child of 1','OpenAI-compatible','Fixture reader','Replay only','U+202E','Identity reviewed']) ok(visible.includes(value), value)
    for (const value of [child.id, lead.id, file.id, 'identity_reviewed', '\u202e']) ok(!visible.includes(value), value)
    equal(await roster.getByRole('button',{name:/Open evidence/}).count(), 1)
    ok(await roster.evaluate(el => el.scrollWidth <= el.clientWidth && document.documentElement.scrollWidth <= innerWidth))
    writeFileSync('/results/roster-' + colorScheme + '.png', await page.screenshot({animations:'disabled'}), {flag:'wx',mode:0o600})
    await roster.getByRole('button',{name:/Open evidence/}).press('Enter')
    await page.locator('.inspector').getByText(file.sha256,{exact:true}).waitFor()
    deepEqual(writes, [])
    await button('Stop agent').press('Enter')
    await roster.getByText('Stopped',{exact:true}).first().waitFor()
    deepEqual(writes, [['POST','/api/v1/investigations/' + child.id + '/stop',{case_id:kase.id}]])
    changed = true
    const before = reads
    stream.write('id: 42\nevent: agent.run\ndata: {}\n\n'.repeat(2))
    await roster.getByText('Complete',{exact:true}).waitFor()
    equal(reads, before + 1)
    await roster.getByText('Compare observations').waitFor()
    revoked = true
    const deniedRequest = page.waitForRequest(r => r.url() === origin + base + '/agent-roster')
    stream.write('event: reach.access_changed\ndata: {}\n\n')
    await deniedRequest
    // Both views must clear before a denial response can arrive.
    await page.locator('.inspector').getByText(file.sha256,{exact:true}).waitFor({state:'hidden'})
    equal(await roster.getByText('Compare observations').count(), 0)
    equal(await select.count(), 0)
    denial.resolve()
    await roster.getByText('Roster unavailable.').waitFor()
    equal(context.pages().length, 1)
    deepEqual(errors, [])
    console.log(colorScheme, 'fixture roster passed')
  } finally {
    denial.resolve()
    await context.close()
    server.closeAllConnections()
    server.close()
  }
}

const browser = await chromium.launch({headless:true, executablePath:'/usr/bin/chromium',
  args:['--disable-component-update','--disable-background-networking']})
try {
  for (const theme of ['light','dark']) await check(browser, theme)
} finally {
  await browser.close()
}
