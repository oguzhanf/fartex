import { chromium } from 'playwright-core'
import { createServer } from 'node:http'
import { readFileSync, writeFileSync, appendFileSync, existsSync, readdirSync } from 'node:fs'
import { cpus, networkInterfaces } from 'node:os'
import { createHash } from 'node:crypto'
import { fileURLToPath } from 'node:url'
import { parseArgs } from 'node:util'
import { strict as assert } from 'node:assert'
import { canonical, extra } from './generate.mjs'
import { counter, memoryMonitor } from './memory.mjs'
import { timed, parity } from './protocol.mjs'

const {values:opts} = parseArgs({options:{
  out:{type:'string',default:'/results'}, mode:{type:'string',default:'all'},
  candidates:{type:'string',default:'sigma3,sigma4,cytoscape'}, reps:{type:'string',default:'5'},
  resume:{type:'boolean'}, warmup:{type:'boolean'}, until:{type:'string'},
}})
const base = fileURLToPath(new URL('.', import.meta.url))
const out = opts.out, all = opts.candidates.split(','), reps = Number(opts.reps)
const modes = opts.mode === 'all' ? ['parity','timing','memory'] : [opts.mode]
assert(all.length && all.every(x => ['sigma3','sigma4','cytoscape'].includes(x)))
assert(modes.every(m => ['native','parity','timing','memory','detail'].includes(m)))
assert(Number.isInteger(reps) && reps > 0)
assert(process.platform === 'linux' && process.arch === 'x64')
assert(Object.keys(networkInterfaces()).every(k => k === 'lo') && readdirSync('/sys/class/net').join() === 'lo',
  'S6 requires --network none')
const save = (name,data) => writeFileSync(out+'/'+name,JSON.stringify(data,null,2)+'\n')
const fixture = canonical()
const digest = x => createHash('sha256').update(x).digest('hex')
const builds = JSON.parse(readFileSync(base+'builds.json'))
if (opts.mode !== 'detail') {
  if (!existsSync(out+'/fixture.jsonl')) writeFileSync(out+'/fixture.jsonl',fixture)
  assert.equal(digest(readFileSync(out+'/fixture.jsonl')),digest(fixture))
  writeFileSync(out+'/fixture.sha256',digest(fixture)+'  fixture.jsonl\n')
  save('builds.json',builds)
}
const args = ['--enable-automation','--disable-component-update','--disable-background-networking']
const env = {
  image:process.env.FXS6_PLAYWRIGHT_IMAGE ?? 'digest unavailable', arch:process.arch,
  cpu:cpus()[0]?.model, cpuMax:counter('cpu.max'), memoryMax:counter('memory.max'),
  node:process.version, playwright:JSON.parse(readFileSync(base+'package-lock.json')).packages['node_modules/playwright-core'].version,
  lock:digest(readFileSync(base+'package-lock.json')), args, dpr:1,
  network:Object.keys(networkInterfaces()), fixture:digest(fixture), builds:digest(readFileSync(base+'builds.json')),
  started:new Date().toISOString(),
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
async function trial(row) {
  const monitor = row.mode === 'memory' ? memoryMonitor() : null
  let browser, timer
  const diagnostic = row.stage === 'diagnostic'
  const detail = row.mode === 'detail'
  const proof = row.mode === 'parity' || row.mode === 'native'
  try {
    root = base + row.candidate + '/' + (diagnostic ? 'dist' : 'probe')
    assert(existsSync(root+'/index.html'), 'missing build')
    browser = await chromium.launch({headless:true,executablePath:'/usr/bin/chromium',args})
    timer = setTimeout(() => browser.close().catch(() => {}),90000)
    const viewport = proof || detail ? {width:1440,height:900} : {width:1280,height:800}
    const page = await browser.newPage({viewport,deviceScaleFactor:1,colorScheme:row.theme,reducedMotion:'reduce',serviceWorkers:'block'})
    page.setDefaultTimeout(15000)
    const errors = row.errors = []
    page.on('pageerror', e => errors.push(String(e).slice(0,250)))
    page.on('request', r => {
      if (new URL(r.url()).origin !== origin) row.failures.push('non-loopback request')
    })
    await monitor?.start(page)
    if (!detail && !env.chromium) {
      const session = await browser.newBrowserCDPSession()
      env.chromium = browser.version()
      env.actualArgs = (await session.send('Browser.getBrowserCommandLine')).arguments
      env.gpu = (await session.send('SystemInfo.getInfo')).gpu.devices
      await session.detach()
      save('environment.json',env)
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
    const query = new URLSearchParams({size:row.size,labels:row.labels,theme:row.theme,view:row.view,parity:proof?'1':'0'})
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
        unsupported.set(row.candidate,row.unsupported)
      }
      throw error
    }
    if (detail) {
      const file = `s6-${row.candidate}-detail-${row.theme}.png`
      await page.screenshot({path:out+'/'+file})
      row.shots = [file]
    } else if (proof) await parity(browser,page,row,out)
    else await timed(page,row,monitor)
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

const cases = [
  ['growth',500,'focused'],['stationary',500,'focused'],['stationary',2500,'focused'],
  ['stationary',5000,'focused'],['stationary',5000,'whole'],
]
function* plan(mode) {
  if (mode === 'parity' || mode === 'native') {
    if (mode === 'parity') for (const candidate of all) yield {candidate,stage:'diagnostic',theme:'dark'}
    for (const size of [500,2500,5000]) yield {candidate:'diagnostic',stage:'diagnostic',size,theme:'dark'}
    if (mode === 'native') return
    for (const [stage,size,view] of cases.slice(1)) for (const candidate of all)
      for (const theme of ['dark','light']) for (const labels of ['on','off'])
        yield {candidate,stage,size,view,theme,labels}
    return
  }
  const blocks = [[cases[3]], [cases[0]], [cases[1], cases[2], cases[4]]]
  for (const block of blocks) {
    for (let rep = mode === 'timing' || opts.warmup ? 0 : 1; rep <= reps; rep++) {
      const offset = Math.max(0,rep-1) % all.length
      for (const [stage,size,view] of block)
        for (const candidate of [...all.slice(offset),...all.slice(0,offset)])
          for (const labels of rep % 2 ? ['on','off'] : ['off','on'])
            yield {candidate,stage,size,view,theme:'dark',labels,rep,warmup:rep===0}
    }
  }
}

const summaries = []
let failed = builds.some(build => !build.ok)
async function runBenchmarks() {
  for (const mode of modes) {
    const path = out+'/'+mode+'.jsonl'
    const items = [...plan(mode)]
    const results = new Map()
    function remember(row) {
      const {window,samples,memory,phases,checks,...detail} = row
      results.set(row.key,{...detail,phases:phases?.map(({intervals,...p}) => p),
        memory:memory && {current:memory.current,usedSize:memory.usedSize,backingStorageSize:memory.backingStorageSize},
        parity:checks?.map(c => c.pass)})
      if (row.unsupported) unsupported.set(row.candidate,row.unsupported)
    }
    if (opts.resume && existsSync(path)) {
      for (const line of readFileSync(path,'utf8').trim().split('\n').filter(Boolean)) remember(JSON.parse(line))
    } else writeFileSync(path,'')
    const summary = {mode,expected:items.length,completed:0,rows:[],paired:[]}
    summaries.push(summary)
    for (const item of items) {
      const key = Object.values(item).join('-')
      if (results.has(key)) continue
      if (opts.until && Date.now() >= Number(opts.until)) break
      const row = {key,mode,...item,started:new Date().toISOString(),failures:[]}
      const start = performance.now()
      if (unsupported.has(row.candidate) && row.stage !== 'diagnostic') {
        row.unsupported = unsupported.get(row.candidate)
        row.failures.push(row.unsupported)
      } else await trial(row)
      row.duration = performance.now()-start
      appendFileSync(path,JSON.stringify(row)+'\n')
      remember(row)
      console.log(mode,results.size+'/'+items.length,key,Math.round(row.duration),row.failures.join(','))
    }
    summary.rows = [...results.values()]
    summary.completed = summary.rows.length
    summary.failed = summary.rows.filter(r => r.failures.length).length
    if (summary.failed || summary.completed !== summary.expected || (['timing','memory'].includes(mode) && reps < 5)) failed = true
    for (const on of summary.rows.filter(r => r.labels === 'on' && r.phases && !r.warmup)) {
      const off = results.get(on.key.replace('-on-','-off-'))
      if (!off?.phases) continue
      for (const [i,p] of on.phases.entries()) {
        const q = off.phases[i]
        summary.paired.push({key:on.key,phase:p.phase,frameP95:p.frames.p95-q.frames.p95,
          updateMax:p.updates?.max-q.updates?.max,labelP95:p.labelMs?.p95-q.labelMs?.p95,
          peakBytes:p.peakBytes == null || q.peakBytes == null ? null : p.peakBytes-q.peakBytes,
          peakHeap:p.peakHeap == null || q.peakHeap == null ? null : p.peakHeap-q.peakHeap})
      }
    }
    save(mode+'.json',summary)
  }
  const available = ['native','parity','timing','memory'].filter(m => existsSync(out+'/'+m+'.json'))
  const snapshots = available.map(m => JSON.parse(readFileSync(out+'/'+m+'.json')))
  save('summary.json',{failed:failed || snapshots.some(s => s.failed || s.completed !== s.expected),summaries:snapshots})
  writeFileSync(out+'/samples.jsonl','')
  for (const m of available) appendFileSync(out+'/samples.jsonl',readFileSync(out+'/'+m+'.jsonl'))
}

try {
  if (opts.mode === 'detail') {
    for (const candidate of all) for (const theme of ['dark','light']) {
      const row = {candidate,theme,mode:'detail',view:'detail',size:5000,labels:'on',failures:[]}
      await trial(row)
      if (row.failures.length) failed = true
      console.log(candidate,theme,row.failures.length ? row.failures.join(',') : row.shots[0])
    }
  } else await runBenchmarks()
} finally {
  server.close()
}
if (failed) process.exitCode = 1
