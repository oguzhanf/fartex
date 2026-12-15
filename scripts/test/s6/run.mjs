import { chromium } from 'playwright-core'
import { createServer } from 'node:http'
import { readFileSync, writeFileSync, appendFileSync, existsSync, readdirSync, mkdirSync } from 'node:fs'
import { cpus, networkInterfaces } from 'node:os'
import { createHash } from 'node:crypto'
import { fileURLToPath } from 'node:url'
import { parseArgs } from 'node:util'
import { strict as assert } from 'node:assert'
import { canonical, extra } from './generate.mjs'
import { counter, memoryMonitor } from './memory.mjs'
import { timed, parity } from './protocol.mjs'
import { schedule, variants, outputRoot } from './schedule.mjs'

const {values:opts} = parseArgs({options:{
  out:{type:'string',default:'/results'}, mode:{type:'string',default:'all'},
  candidates:{type:'string',default:'sigma3,sigma4,cytoscape'}, reps:{type:'string',default:'5'},
  variant:{type:'string',default:'overlay'}, input:{type:'string',default:'dom'},
  resume:{type:'boolean'}, warmup:{type:'boolean'}, until:{type:'string'},
  maxRows:{type:'string'}, view:{type:'string'},
}})
const base = fileURLToPath(new URL('.', import.meta.url))
const reps = Number(opts.reps)
assert(opts.view === undefined || (opts.mode === 'stills' && ['whole','focused'].includes(opts.view)),
  '--view whole|focused requires --mode stills')
const items = [...schedule({...opts,all:opts.candidates.split(','),reps})]
  .filter(item => opts.view === undefined || item.view === opts.view)
assert(['dom','cdp'].includes(opts.input))
assert(opts.until === undefined || Number.isFinite(Number(opts.until)))
const maxRows = opts.maxRows === undefined ? Infinity : Number(opts.maxRows)
assert(opts.maxRows === undefined || (Number.isSafeInteger(maxRows) && maxRows > 0))
assert(process.platform === 'linux' && process.arch === 'x64')
assert(Object.keys(networkInterfaces()).every(k => k === 'lo') && readdirSync('/sys/class/net').join() === 'lo',
  'S6 requires --network none')
const output = variant => outputRoot(opts.out,opts.variant,variant)
const save = (out,name,data) => writeFileSync(out+'/'+name,JSON.stringify(data,null,2)+'\n')
const fixture = canonical()
const digest = x => createHash('sha256').update(x).digest('hex')
const builds = JSON.parse(readFileSync(base+'builds.json'))
const args = ['--enable-automation','--disable-component-update','--disable-background-networking']
const env = {
  image:process.env.FXS6_PLAYWRIGHT_IMAGE ?? 'digest unavailable', arch:process.arch,
  cpu:cpus()[0]?.model, cpuMax:counter('cpu.max'), memoryMax:counter('memory.max'),
  node:process.version, playwright:JSON.parse(readFileSync(base+'package-lock.json')).packages['node_modules/playwright-core'].version,
  lock:digest(readFileSync(base+'package-lock.json')), args, dpr:1,
  network:Object.keys(networkInterfaces()), fixture:digest(fixture), builds:digest(readFileSync(base+'builds.json')),
  inputMode:opts.input,
  runner:Object.fromEntries(['run.mjs','schedule.mjs','protocol.mjs','memory.mjs','native.mjs'].map(f => [f,digest(readFileSync(base+f))])),
  started:new Date().toISOString(),
}
const environments = new Map()
for (const variant of variants(opts.variant)) {
  const out = output(variant)
  mkdirSync(out,{recursive:true})
  const receipt = {...env,variant}
  if (existsSync(out+'/environment.json')) {
    const prior = JSON.parse(readFileSync(out+'/environment.json'))
    for (const k of Object.keys(receipt)) if (k !== 'started')
      assert.deepEqual(receipt[k],prior[k],'incompatible results for '+k+' in '+out)
    environments.set(variant,prior)
  } else {
    save(out,'environment.json',receipt)
    environments.set(variant,receipt)
  }
  if (!existsSync(out+'/fixture.jsonl')) writeFileSync(out+'/fixture.jsonl',fixture)
  assert.equal(digest(readFileSync(out+'/fixture.jsonl')),digest(fixture))
  writeFileSync(out+'/fixture.sha256',digest(fixture)+'  fixture.jsonl\n')
  save(out,'builds.json',builds)
}
const mime = {html:'text/html', js:'text/javascript', css:'text/css', svg:'image/svg+xml', woff2:'font/woff2',png:'image/png',json:'application/json'}
let root
const server = createServer((req,res) => {
  const path = new URL(req.url, 'http://127.0.0.1').pathname
  const file = path === '/' ? 'index.html' : path.slice(1)
  try {
    if (!/^[\w./-]+$/.test(file) || file.includes('..')) throw Error()
    const data = file === 'fixture.jsonl' ? fixture : file === 'parity.json' ? JSON.stringify(extra) : readFileSync(root+'/'+file)
    res.writeHead(200,{'Content-Type':mime[file.split('.').pop()] || 'application/octet-stream',
      'Cache-Control':file.startsWith('assets/') ? 'public,max-age=3600' : 'no-store'})
    res.end(data)
  } catch {
    res.writeHead(404)
    res.end()
  }
})
await new Promise(resolve => server.listen(0,'127.0.0.1',resolve))
const origin = 'http://127.0.0.1:' + server.address().port
const unsupported = new Map()
const rendererKey = row => row.variant+'/'+row.candidate
async function trial(row) {
  const out = output(row.variant), env = environments.get(row.variant)
  const monitor = row.mode === 'memory' ? memoryMonitor() : null
  let browser, timer, page
  const diagnostic = row.stage === 'diagnostic'
  const detail = row.mode === 'detail'
  const proof = row.mode === 'parity' || row.mode === 'native'
  try {
    root = base + row.candidate + '/' + (diagnostic ? 'dist' : 'probe')
    assert(existsSync(root+'/index.html'), 'missing build')
    browser = await chromium.launch({headless:true,executablePath:'/usr/bin/chromium',args})
    timer = setTimeout(async () => {
      row.failures.push('trial watchdog exceeded 420s')
      row.partial = true
      if (page && !diagnostic && !row.samples) {
        row.samples = await Promise.race([
          page.evaluate(() => window.s6?.samples).catch(() => undefined),
          new Promise(resolve => setTimeout(resolve,2000).unref()),
        ])
      }
      browser.close().catch(() => {})
    },420000)
    const viewport = proof || detail ? {width:1440,height:900} : {width:1280,height:800}
    page = await browser.newPage({viewport,deviceScaleFactor:1,colorScheme:row.theme,reducedMotion:'reduce',serviceWorkers:'block'})
    page.setDefaultTimeout(diagnostic ? 15000 : 60000)
    const errors = row.errors = []
    page.on('pageerror', e => errors.push(String(e).slice(0,250)))
    page.on('request', r => {
      if (new URL(r.url()).origin !== origin) row.failures.push('non-loopback request')
    })
    await monitor?.start(page)
    if (!env.chromium) {
      const session = await browser.newBrowserCDPSession()
      env.chromium = browser.version()
      env.actualArgs = (await session.send('Browser.getBrowserCommandLine')).arguments
      env.gpu = (await session.send('SystemInfo.getInfo')).gpu.devices
      await session.detach()
      save(out,'environment.json',env)
    }
    row.graphics = await page.evaluate(() => {
      const gl = document.createElement('canvas').getContext('webgl2')
      const ext = gl?.getExtension('WEBGL_debug_renderer_info')
      const renderer = ext ? gl.getParameter(ext.UNMASKED_RENDERER_WEBGL) : 'WebGL2 renderer unavailable'
      gl?.getExtension('WEBGL_lose_context')?.loseContext()
      return renderer
    })
    if (diagnostic) {
      const {serveFixture,nativeToggle} = await import('./native.mjs')
      await serveFixture(page,origin,row.size || 500)
      const requests = []
      page.on('request', request => requests.push(new URL(request.url()).pathname.slice(1)))
      await page.goto(origin)
      await page.waitForLoadState('networkidle')
      const files = builds.find(b => b.candidate === row.candidate)?.graphFiles || []
      row.graphBeforeOpen = requests.filter(p => files.includes(p))
      if (row.graphBeforeOpen.length) row.failures.push('graph fetched before open')
      if (row.candidate === 'diagnostic') await nativeToggle(page,origin,row,out)
      if (errors.length) row.failures.push('page exception')
      return
    }
    const query = new URLSearchParams({variant:row.variant,size:row.size,labels:row.labels,theme:row.theme,view:row.view,parity:proof?'1':'0'})
    async function navigate() {
      await page.goto(origin+'/?'+query)
      await page.waitForFunction(() => window.s6?.ready || window.s6?.error)
      const error = await page.evaluate(() => window.s6.error)
      if (error) throw Error(error)
    }
    try {
      await navigate()
      if (!proof && !detail) {
        await page.evaluate(() => window.s6.close())
        await monitor?.baseline()
        await navigate()
      }
    } catch (error) {
      if (/webgl/i.test([String(error),...errors].join(' '))) {
        row.unsupported = 'WebGL initialization failed'
        unsupported.set(rendererKey(row),row.unsupported)
      }
      throw error
    }
    if (detail) {
      const file = `${row.variant === 'native' ? 's6n' : 's6'}-${row.candidate}-detail-${row.theme}.png`
      await page.screenshot({path:out+'/'+file})
      row.shots = [file]
    } else {
      try {
        if (proof) await parity(browser,page,row,out)
        else await timed(page,row,monitor)
      } catch (error) {
        row.partial = true
        row.samples ??= await page.evaluate(() => window.s6?.samples).catch(() => undefined)
        throw error
      }
    }
    await monitor?.retained(page)
    if (errors.length) row.failures.push('page exception')
  } catch (e) {
    row.failures.push(String(e).slice(0,500))
  } finally {
    clearTimeout(timer)
    await browser?.close().catch(() => {})
    if (monitor) row.memory = monitor.stop(row)
  }
}

let failed = builds.some(build => !build.ok)
const paths = new Set()
const done = new Set()
try {
  for (const {mode,variant} of items) {
    const path = output(variant)+'/'+mode+'.jsonl'
    if (paths.has(path)) continue
    paths.add(path)
    if (!opts.resume || !existsSync(path)) {
      writeFileSync(path,'')
      continue
    }
    const raw = readFileSync(path,'utf8')
    for (const line of raw.split('\n').filter(Boolean)) {
      const row = JSON.parse(line)
      assert(row.variant===variant && row.mode===mode && row.inputMode===opts.input && !done.has(row.key),
        'invalid or repeated result in '+path)
      done.add(row.key)
      if (row.failures.length) failed = true
      if (row.unsupported) unsupported.set(rendererKey(row),row.unsupported)
    }
    if (raw && !raw.endsWith('\n')) appendFileSync(path,'\n')
  }
  let completed = 0, attempted = 0
  for (const item of items) {
    if (done.has(item.key)) { completed++; continue }
    if (attempted >= maxRows || (opts.until && Date.now() >= Number(opts.until))) break
    attempted++
    const row = {...item,inputMode:opts.input,started:new Date().toISOString(),failures:[]}
    const start = performance.now()
    if (unsupported.has(rendererKey(row)) && row.stage !== 'diagnostic') {
      row.unsupported = unsupported.get(rendererKey(row))
      row.failures.push(row.unsupported)
    } else await trial(row)
    row.duration = performance.now()-start
    appendFileSync(output(row.variant)+'/'+row.mode+'.jsonl',JSON.stringify(row)+'\n')
    if (row.failures.length) failed = true
    console.log(++completed+'/'+items.length,row.key,Math.round(row.duration),row.failures.join(','))
  }
  if (completed !== items.length || (reps<5 && items.some(r => r.rep))) failed = true
  console.log(JSON.stringify({attempted,completed,expected:items.length,failed}))
} finally {
  server.close()
}
if (failed) process.exitCode = 1
