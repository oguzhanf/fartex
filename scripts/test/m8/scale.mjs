// S10 simulation only. All durations and storage are virtual, one record per original.
import { createHash } from 'node:crypto'
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { parseArgs } from 'node:util'
import { blocked, distribution } from './readiness.browser.mjs'

const digest = data => 'sha256:' + createHash('sha256').update(data).digest('hex')
const sources = ['event', 'journal', 'audit', 'import']
function original(i) {
  const source = sources[i % sources.length]
  const id = source + '-' + i
  return { id, payload: JSON.stringify({ source, sequence: i, eventMs: i * 10, id }) }
}
function seal({ id, payload }) {
  return { id, bytes: Buffer.byteLength(payload), digest: digest(payload) }
}
// Freeze membership before transport. Only the generator knows the delivery order.
const expected = Array.from({ length: 8 }, (_, i) => seal(original(i)))
const oracle = new Map(expected.map(row => [row.id, row]))
// Check the complete ordered transport log, including late delivery and replay.
const invalid = seal({ id: 'invalid', payload: 'invalid' })
const attempts = {
  offered: [expected[0], expected[1], expected[3], expected[2], expected[1], ...expected.slice(4), invalid],
  retried: [expected[1]],
  rejected: [invalid],
}
function* deliveries() {
  for (const i of [0, 1, 3, 2, 1, 4, 5, 6, 7]) yield original(i)
  yield { id: 'invalid', payload: 'invalid' }
}
const size = rows => rows.reduce((sum, row) => sum + Buffer.byteLength(row.payload), 0)

export function simulate() {
  const accepted = [], committed = [], visible = [], exported = []
  const offered = [], rejected = [], retried = []
  const ids = new Set()
  const queue = []
  function publish() {
    const row = queue.shift()
    committed.push({ ...row })
    visible.push({ ...row })
  }
  for (const row of deliveries()) {
    offered.push(row)
    if (!oracle.has(row.id)) rejected.push(row)
    else if (ids.has(row.id)) retried.push(row)
    else {
      ids.add(row.id)
      accepted.push(row)
      queue.push(row)
      // Pause publication after the fourth commit until the final offer.
      if (committed.length < 4) publish()
    }
  }
  const cut = { backlogItems: queue.length, backlogBytes: size(queue), watermark: visible.length,
    oldestAgeMs: (offered.length - offered.indexOf(queue[0]) - 1) * 10 }
  let drainMs = 0
  while (queue.length) {
    publish()
    drainMs += 10
  }
  for (const row of committed) exported.push({ ...row })
  return { offered, rejected, retried, accepted, committed, visible, exported, cut, drainMs,
    watermark: visible.length }
}

function compare(rows) {
  const seen = new Set()
  let duplicates = 0, unexpected = 0, mismatches = 0
  for (const row of rows) {
    const ref = oracle.get(row.id)
    if (!ref) { unexpected++; continue }
    if (seen.has(row.id)) duplicates++
    seen.add(row.id)
    const actual = seal(row)
    if (actual.digest !== ref.digest || actual.bytes !== ref.bytes) mismatches++
  }
  return { missing: oracle.size - seen.size, duplicates, unexpected, mismatches }
}

export function reconcile(sample) {
  const totals = { missing: 0, duplicates: 0, unexpected: 0, mismatches: 0 }
  const boundaries = {}
  for (const key of ['accepted', 'committed', 'visible', 'exported']) {
    const result = compare(sample[key])
    boundaries[key] = result
    for (const name of Object.keys(totals)) totals[name] += result[name]
  }
  const pending = Number.isSafeInteger(sample.watermark) ? Math.abs(oracle.size - sample.watermark) : oracle.size
  const transportErrors = Object.entries(attempts).filter(([name, refs]) => {
    const rows = sample[name]
    return !Array.isArray(rows) || rows.length !== refs.length || refs.some((ref, i) =>
      rows[i]?.id !== ref.id || typeof rows[i].payload !== 'string' || digest(rows[i].payload) !== ref.digest)
  }).map(([name]) => name)
  const clean = !transportErrors.length && pending === 0 && Object.values(totals).every(n => n === 0)
  return { ...totals, pending, boundaries, transportErrors, clean, status: blocked, fixture: true }
}

function smoke(profile, out) {
  mkdirSync(out, { mode: 0o700 })
  function artifact(id, value) {
    const data = JSON.stringify(value) + '\n'
    writeFileSync(join(out, id), data, { flag: 'wx', mode: 0o600 })
    return { id, digest: digest(data) }
  }
  const expectedManifest = artifact('expected.json', { expected, attempts })
  const sample = simulate()
  // Read the separate fixture files back before computing reconciliation.
  function readback(key) {
    const link = artifact(key + '.json', sample[key])
    sample[key] = JSON.parse(readFileSync(join(out, link.id)))
    return link
  }
  const committedReadback = readback('committed')
  const exportReadback = readback('exported')
  const reconciliation = reconcile(sample)
  const ledgerReconciliation = artifact('reconciliation.json', reconciliation)
  if (!reconciliation.clean) throw Error('fixture reconciliation failed')
  const { offered, accepted, committed, rejected, retried, cut, drainMs } = sample
  const duration = offered.length * 10
  // Cumulative windows from first offer, including the recovery interval.
  function window(drained) {
    const phase = drained ? 'recovered' : 'paused'
    const durationMs = duration + (drained ? drainMs : 0)
    const visible = drained ? sample.watermark : cut.watermark
    const done = committed.slice(0, visible)
    const rate = n => n * 1000 / durationMs
    function counts(measure) {
      return { offered: measure(offered), accepted: measure(accepted), committed: measure(done),
        reconciled: measure(done), rejected: measure(rejected), retried: measure(retried),
        duplicates: 0, missing: 0, unexpected: 0, mismatches: 0, pending: measure(accepted) - measure(done) }
    }
    const originals = counts(rows => rows.length)
    const bytes = counts(size)
    return { phase, durationMs, targetBytesPerSecond: size(offered) * 1000 / duration,
      offeredBytesPerSecond: rate(bytes.offered), acceptedBytesPerSecond: rate(bytes.accepted),
      committedBytesPerSecond: rate(bytes.committed), recordsPerSecond: rate(done.length),
      variance: 0, originals, bytes, records: originals, errors: 0, timeouts: 0,
      backlogItems: originals.pending, backlogBytes: bytes.pending,
      oldestAgeMs: drained ? 0 : cut.oldestAgeMs, drainMs: drained ? drainMs : 0,
      watermarks: artifact(phase + '.json', { accepted: accepted.length, visible, lag: originals.pending }) }
  }
  const latency = { feedback: [10, 100], query: [200, 1000], finding: [500, 2000] }
  const samples = artifact('samples.json', latency)
  const envelope = artifact('fixture.json', { profile, clock: 'virtual-ms', storage: 'logical-only',
    policy: 'provisional, awaiting owner', status: blocked, fixture: true })
  const generator = digest(readFileSync(new URL('./scale.mjs', import.meta.url)))
  const snapshot = digest(generator + digest(readFileSync(new URL('./readiness.browser.mjs', import.meta.url))))
  const bytes = size(committed)
  const receipt = {
    schema: 1, mode: 'smoke', profile, snapshot, releaseDigest: digest('fixture-' + snapshot), envelope,
    source: { generator, seed: 'sequence-v1',
      s10Revision: digest(readFileSync(new URL('../../../docs/decisions/S10-sizing.md', import.meta.url))),
      expectedManifest, oracle: expectedManifest.digest, mix: artifact('mix.json', sources),
      uniqueOriginalBytes: bytes, expectedOriginals: oracle.size, expectedRecords: oracle.size },
    windows: [window(false), window(true)],
    storage: [{ tier: 'virtual-raw', beforeBytes: 0, logicalBytes: bytes, peakAllocatedBytes: bytes,
      afterRecoveryBytes: bytes, afterTeardownBytes: 0 }],
    portal: [{ workload: 'synthetic', cache: 'cold',
      ...Object.fromEntries(Object.entries(latency).map(([key, values]) => [key, distribution(key, values)])) }],
    resourcePeaks: artifact('peaks.json', { virtualBytes: bytes, queuedBytes: cut.backlogBytes }),
    faultCuts: artifact('pause.json', cut), ledgerReconciliation, committedReadback, exportReadback,
    recovery: artifact('drain.json', { drainMs, watermark: sample.watermark }),
    residue: artifact('residue.json', { state: 'unrun' }), samples, exclusions: [],
    checks: [{ name: 'fixture-reconciliation', state: 'passed', evidence: ledgerReconciliation },
      { name: 'scale', state: 'unrun', evidence: envelope }],
  }
  artifact('receipt.json', receipt)
  console.log(blocked)
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const { profile, mode, out } = parseArgs({ options: {
    profile: { type: 'string' }, mode: { type: 'string' }, out: { type: 'string' },
  } }).values
  if (mode === 'qualify') {
    console.error(blocked)
    process.exitCode = 1
  } else if (mode !== 'smoke' || !['kit', 'team', 'cluster'].includes(profile) || !out || process.argv.length !== 8) {
    console.error('expected --profile kit|team|cluster --mode smoke --out FRESH_DIRECTORY')
    process.exitCode = 2
  } else smoke(profile, out)
}
