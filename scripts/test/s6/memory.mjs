import { readFileSync } from 'node:fs'

export function counter(name) {
  try {
    const raw = readFileSync('/sys/fs/cgroup/' + name, 'utf8').trim()
    return /^\d+$/.test(raw) ? Number(raw) : raw
  } catch (e) {
    return { unavailable:e.code }
  }
}

export function memoryMonitor() {
  const origin = performance.now()
  const clock = () => performance.now() - origin
  const memory = { cgroup:[], heaps:[], unavailable:[] }
  const sample = () => memory.cgroup.push([clock(), counter('memory.current')])
  sample()
  const timer = setInterval(sample, 250)
  let session, heapTimer, pending
  const reason = e => String(e).slice(0, 180)
  async function heap(stage, gc = false) {
    try {
      if (gc) await session.send('HeapProfiler.collectGarbage')
      const {usedSize, backingStorageSize} = await session.send('Runtime.getHeapUsage')
      memory.heaps.push({ stage, at:clock(), usedSize,
        backingStorageSize:backingStorageSize ?? {unavailable:'absent in CDP'}, current:counter('memory.current') })
    } catch (e) {
      memory.unavailable.push({ stage, reason:reason(e) })
    }
  }
  function pause() {
    clearInterval(heapTimer)
    return pending
  }
  function resume() {
    heapTimer = setInterval(() => {
      if (!pending) pending = heap('running').finally(() => { pending = undefined })
    }, 250)
  }
  return {
    clock,
    async start(page) {
      session = await page.context().newCDPSession(page)
      page.on('worker', () => memory.unavailable.push({stage:'worker',reason:'worker isolate outside page CDP session'}))
      await heap('blank')
      resume()
    },
    async baseline() {
      await pause()
      await heap('shellGC', true)
      resume()
    },
    async retained(page) {
      await pause()
      await heap('finalIdle')
      await page.evaluate(() => window.s6.close())
      try { await session.send('HeapProfiler.collectGarbage') }
      catch (e) { memory.unavailable.push({stage:'gc',reason:reason(e)}) }
      await new Promise(resolve => setTimeout(resolve, 2000))
      await heap('closedGC')
    },
    stop(row) {
      pause()
      clearInterval(timer)
      sample()
      memory.containerLifetimePeak = counter('memory.peak')
      for (const [i,p] of (row.phases ?? []).entries()) {
        const within = t => t >= row.monitorStart + p.from &&
          t < row.monitorStart + (i === row.phases.length-1 ? row.window.end - row.window.start : p.to)
        const peak = values => {
          const numbers = values.filter(Number.isFinite)
          return numbers.length ? Math.max(...numbers) : null
        }
        p.peakBytes = peak(memory.cgroup.filter(([at]) => within(at)).map(([,value]) => value))
        p.peakHeap = peak(memory.heaps.filter(h => within(h.at)).map(h => h.usedSize))
        if (p.peakBytes == null || p.peakHeap == null) row.failures.push('missing memory counters ' + p.phase)
      }
      for (const key of ['current','usedSize','backingStorageSize']) {
        const values = (key === 'current' ? memory.cgroup.map(x => x[1]) : memory.heaps.map(h => h[key])).filter(Number.isFinite)
        const value = name => memory.heaps.find(h => h.stage === name)?.[key]
        const blank = value('blank'), final = value('finalIdle'), retained = value('closedGC'), baseline = value('shellGC')
        const peak = values.length ? Math.max(...values) : null
        memory[key] = { blank, peak, final, retained, baseline,
          peakDelta:peak == null ? null : peak - blank, finalDelta:final - blank, retainedDelta:retained - baseline }
      }
      return memory
    },
  }
}
