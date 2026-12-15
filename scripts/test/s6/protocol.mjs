import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync } from 'node:fs'
import { gzipSync } from 'node:zlib'

export function stats(series) {
  const a = series.filter(Number.isFinite).sort((a,b) => a-b)
  const p = n => a[Math.ceil(a.length * n / 100) - 1]
  return { n:a.length, p50:p(50), p95:p(95), p99:p(99), max:a.at(-1) }
}

// The Node controller never awaits a render before scheduling the next release.
async function drive(page, row, count, idle, growth, monitor) {
  const {width, height} = page.viewportSize()
  const input = await page.context().newCDPSession(page)
  row.releases = []
  row.gestures = []
  const start = await page.evaluate(() => {
    window.frameTimes = []
    window.receipts = []
    let gesture = 0
    const receive = event => {
      if (event.type === 'pointermove' && !event.buttons) return
      if (event.type === 'pointerdown') gesture++
      window.receipts.push({gesture, type:event.type, at:performance.now(), x:event.clientX,
        y:event.clientY, deltaY:event.deltaY, coalesced:event.getCoalescedEvents?.().length})
    }
    for (const name of ['pointerdown','pointermove','pointerup','wheel'])
      window.addEventListener(name,receive,{capture:true,passive:true})
    function tick() {
      window.frameTimes.push(performance.now())
      window.frameToken = requestAnimationFrame(tick)
    }
    window.frameToken = requestAnimationFrame(tick)
    performance.mark('s6-start')
    return performance.now()
  })
  const t0 = performance.now()
  row.monitorStart = monitor?.clock()
  const elapsed = () => performance.now() - t0
  const until = ms => sleep(Math.max(0, ms - elapsed()))
  const pending = []
  const fail = e => row.failures.push(String(e).slice(0,200))
  // Register every deadline up front. In particular a late compositor ACK
  // cannot push out the next pointer event, camera reset or delta.
  function schedule(due,action) {
    pending.push(until(due).then(action).catch(fail))
  }
  for (let i=0; i<count; i++) {
    const base = idle + i * 1000
    const trace = {index:i+1, due:base+500, events:[]}
    row.gestures.push(trace)
    function dispatch(type,step,due,detail) {
      const t = (i % 2 ? 5-step : step) / 5
      const x = width*(.5+.1*t), y = height*(.5+.05*t)
      const event = {type,step,x,y,due,...detail}
      trace.events.push(event)
      schedule(due,async () => {
        event.actual = elapsed()
        event.late = event.actual-due
        await input.send('Input.dispatchMouseEvent',{type,x,y,...detail})
        event.ack = elapsed()
      })
    }
    dispatch('mousePressed',0,base+500,{button:'left',buttons:1,clickCount:1})
    for (let step=1; step<=5; step++)
      dispatch('mouseMoved',step,base+500+40*step,{button:'left',buttons:1})
    dispatch('mouseReleased',5,base+705,{button:'left',buttons:0,clickCount:1})
    dispatch('mouseWheel',5,base+710,{deltaX:0,deltaY:i%2 ? -120 : 120})
    schedule(base+875,async () => {
      trace.reset = elapsed()
      await page.evaluate(() => window.s6.reset())
      trace.restored = elapsed()
    })
    if (growth) schedule((i+1)*1000,async () => {
      row.releases.push({index:i+1, due:(i+1)*1000, actual:elapsed()})
      await page.evaluate(index => window.s6.apply(index), i+1)
    })
  }
  await Promise.all([...pending, until(idle + count*1000)])
  await input.detach()
  const drained = await page.evaluate(async () => {
    // Late browser delivery can overtake the last scheduled reset.
    const lastReset = window.s6.samples.findLast(s => s.kind === 'reset')
    const late = window.receipts.at(-1)?.at > (lastReset?.at ?? 0)
    if (late) await window.s6.reset()
    return {receipts:window.receipts, at:performance.now(), late}
  })
  row.receipts = drained.receipts
  const kinds = {pointerdown:'mousePressed',pointermove:'mouseMoved',pointerup:'mouseReleased',wheel:'mouseWheel'}
  const renders = await page.evaluate(() => window.s6.samples
    .filter(s => s.kind === 'wheel' || s.kind === 'pan')
    .map(({kind,at,done,epoch}) => ({kind,at,done,epoch})))
  for (const receipt of row.receipts) {
    const event = row.gestures[receipt.gesture-1]?.events.find(e => e.type === kinds[receipt.type] &&
      e.receipt == null && Math.abs(e.x-receipt.x)<1.1 && Math.abs(e.y-receipt.y)<1.1)
    if (!event) continue
    event.receipt = receipt.at-start
    event.receiptLate = event.receipt-event.due
    if (['wheel','pointermove'].includes(receipt.type)) {
      const render = renders.find(r => !r.used && r.kind === (receipt.type === 'wheel' ? 'wheel' : 'pan') &&
        r.at >= receipt.at && r.at-receipt.at < 10)
      if (render) {
        render.used = true
        event.epoch = render.epoch
        event.dispatchToRender = render.done-start-event.actual
      }
    }
  }
  const missing = row.gestures.flatMap(g => g.events).filter(e => e.receipt == null ||
    (['mouseMoved','mouseWheel'].includes(e.type) && !e.epoch))
  if (missing.length) row.failures.push('missing input receipt or render epoch: '+missing.length)
  row.lateReset = drained.late
  const motionEnd = drained.at-start
  if (idle) await sleep(idle)
  const {times,end} = await page.evaluate(async () => {
    await new Promise(requestAnimationFrame)
    cancelAnimationFrame(window.frameToken)
    performance.mark('s6-end')
    return {times:window.frameTimes, end:performance.now()}
  })
  const bounds = growth ? [['growth',0,18000]] : idle === 0 ? [['motion',0,count*1000]] :
    [['idleBefore',0,idle],['motion',idle,motionEnd],['idleAfter',motionEnd,motionEnd+idle]]
  row.window = {start,end,times,scheduledMotionEnd:idle + count*1000,motionEnd}
  row.phases = bounds.map(([phase,from,to],i) => {
    const intervals = []
    for (let j=1; j<times.length; j++) {
      const at = times[j-1]-start
      if (at >= from && (at < to || i === bounds.length-1)) intervals.push(times[j]-times[j-1])
    }
    if (!intervals.length) row.failures.push('missing frames ' + phase)
    return {phase, from, to, intervals, frames:stats(intervals),
      crossedByMs:times.find(t => t >= start + to) - start - to}
  })
}

export async function timed(page, row, monitor) {
  const growth = row.stage === 'growth'
  await drive(page,row,growth ? 18 : 10,growth ? 0 : 10000,growth,monitor)
  await page.evaluate(async () => {
    await window.s6.inspect()
    await window.s6.search()
    await window.s6.toggle()
    await window.s6.toggle()
  })
  row.samples = await page.evaluate(() => window.s6.samples)
  const samples = row.samples
  const byKind = name => samples.filter(x => x.kind === name)
  const updates = byKind('update')
  const gestures = growth ? 18 : 10
  for (const [k,n] of Object.entries({startup:1, update:growth ? 18 : 0, pan:gestures*5, wheel:gestures, reset:gestures,
    select:1, inspect:1, search:1, toggle:2})) {
    const seen = byKind(k).length
    if (seen < n) row.failures.push('missing ' + k + ' (' + seen + '/' + n + ')')
  }
  const initial = byKind('startup')[0]
  if (initial?.nodes !== row.size || initial?.edges !== row.size/50*67-1 || initial?.labelsOn !== (row.labels === 'on'))
    row.failures.push('initial fixture count or label mode')
  if (samples.some((s,i) => s.epoch !== i+1 || !Number.isFinite(s.ms))) row.failures.push('missing epoch or timing')
  if (samples.some(s => !(s.projectionMax < .02))) row.failures.push('native projection mismatch')
  if (samples.some(s => s.labels !== (s.labelsOn ? s.lines : 0))) row.failures.push('caption count mismatch')
  if (growth && (row.releases.length !== 18 || row.releases.some((r,i) => r.index !== i+1)))
    row.failures.push('delta release count or order')
  if (updates.some((u,i) => u.index !== i+1 || u.nodes !== 500+(i+1)*250 || u.edges !== u.nodes/50*67-1))
    row.failures.push('fixture count or order')
  if (updates.some(u => u.mean !== 0 || u.max !== 0 || u.missing !== 0 || u.screenMax > .01 ||
    !u.cameraStable || !u.selectionStable || !u.focusStable)) row.failures.push('layout, camera or selection changed')
  row.latency = {}
  for (const [kind,limit] of Object.entries({startup:1000,update:2000,search:1000,select:100,wheel:100,toggle:100})) {
    row.latency[kind] = stats(byKind(kind).map(s => s.ms))
    if (row.latency[kind].max > limit) row.failures.push(kind + ' exceeded ' + limit + 'ms')
  }
  for (const [i,p] of row.phases.entries()) {
    const work = samples.filter(s => s.at >= row.window.start+p.from &&
      (i === row.phases.length-1 ? s.at < row.window.end : s.at < row.window.start+p.to))
    for (const k of ['admissionMs','glyphMs','labelMs']) p[k] = stats(work.map(s => s[k]))
    p.updates = stats(work.filter(s => s.kind === 'update').map(s => s.ms))
  }
}

export async function parity(browser,page,row,out) {
  const base = 's6-' + row.candidate + '-' + row.size + '-labels-' + row.labels + '-' + row.theme
  const name = base + (row.view === 'whole' ? '-whole' : '')
  row.shots = []
  async function shot(suffix) {
    const file = name + suffix + '.png'
    await page.screenshot({path:out + '/' + file})
    row.shots.push(file)
  }
  await shot('')
  await page.evaluate(() => window.s6.toggle())
  await page.evaluate(() => window.s6.toggle())
  await page.evaluate(() => window.s6.inspect())
  await page.evaluate(() => window.s6.search())
  row.checks = [await page.evaluate(() => window.s6.parity())]
  if (row.size === 5000 && row.theme === 'dark' && row.view === 'focused') {
    await browser.startTracing(page,{ screenshots:true, categories:[
      'blink.user_timing','devtools.timeline','cc','viz','benchmark','disabled-by-default-devtools.screenshot',
    ] })
    await drive(page,row,3,0,false)
    const trace = await browser.stopTracing()
    row.trace = name + '.json.gz'
    writeFileSync(out + '/' + row.trace, gzipSync(trace))
    const {traceEvents} = JSON.parse(trace)
    row.events = {}
    for (const event of traceEvents) {
      if (/Frame|Screenshot|^s6-/.test(event.name)) row.events[event.name] = (row.events[event.name] || 0)+1
    }
    row.checks.push(await page.evaluate(() => window.s6.parity()))
  }
  if (row.size === 500) {
    for (const mode of ['normal','cards','compact','low','expanded','hover']) {
      await page.evaluate(m => window.s6.scenario(m), mode)
      await shot('-' + mode)
      row.checks.push({mode,...await page.evaluate(() => window.s6.parity())})
    }
  }
  row.samples = await page.evaluate(() => window.s6.samples)
  if (row.checks.some(check => !check.pass)) row.failures.push('parity')
}
