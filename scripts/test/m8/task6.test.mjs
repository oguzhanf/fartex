import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdtempSync, readFileSync, existsSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

const blocked = 'blocked: thresholds unset'
function run(command, ...args) {
  return spawnSync(command, args, { cwd: import.meta.dirname, encoding: 'utf8' })
}

test('readiness drives only synthetic Kit cold/warm/offline and prepared profiles', () => {
  const result = run(process.execPath, 'readiness.browser.mjs')
  assert.equal(result.status, 0, result.stderr)
  const { trials, status, fixture } = JSON.parse(result.stdout)
  assert.equal(status, blocked)
  assert.equal(fixture, true)
  assert.deepEqual(trials.map(t => t.profile + '-' + t.lane),
    ['kit-cold', 'kit-warm', 'kit-offline', 'team-prepared', 'cluster-prepared'])
  for (const t of trials) {
    assert.equal(t.totalMs, t.acquisitionMs + t.commandToOpenMs)
    assert.ok(t.acquisitionMs > 0 && t.commandToOpenMs > 0)
    assert.equal(t.limitMs, ({ cold: 900000, warm: 120000 })[t.lane] ?? null)
    assert.equal(t.observations.at(-1).Rendered, true)
    assert.equal(t.egressDenied, t.lane === 'offline')
  }
  assert.notEqual(run(process.execPath, 'readiness.browser.mjs', '--live').status, 0)
})

test('profile readiness requires complete health and fresh matching render', async () => {
  const { trace, evaluate } = await import('./readiness.browser.mjs')
  for (const profile of ['team', 'cluster']) {
    const make = () => trace(profile, 'prepared')
    const slow = make()
    slow.observations.at(-1).At += 901000 * 1e6
    assert.ok(evaluate(slow).totalMs > 900000)
    for (const edit of [
      x => x.services.pop(),
      x => x.observations.splice(3, 1),
      x => { x.observations[4].Healthy = false },
      x => { x.observations.at(-1).API = 'other' },
      x => { x.observations.at(-1).Fresh = false },
      x => { x.observations.at(-1).Rendered = false },
      x => { x.observations.at(-1).Screen = 'link' },
      x => { x.observations[2].Questions = 6 },
      x => { x.observations[3].At = 0 },
    ]) {
      const x = make()
      edit(x)
      assert.throws(() => evaluate(x), String(edit))
    }
  }
  for (const [lane, limit] of [['cold', 900000], ['warm', 120000]]) {
    const x = trace('kit', lane)
    x.observations.at(-1).At = x.observations[0].At + limit * 1e6
    assert.equal(evaluate(x).totalMs, limit)
    x.observations.at(-1).At++
    assert.throws(() => evaluate(x))
  }
  const x = trace('kit', 'offline')
  x.egressDenied = false
  assert.throws(() => evaluate(x))
})

test('readiness cannot be promoted or echo unrelated fields', async () => {
  const { trace, evaluate } = await import('./readiness.browser.mjs')
  const x = trace('kit', 'cold')
  for (const edit of [{ mode: 'qualify' }, { qualified: true }, { status: 'passed' }]) {
    assert.throws(() => evaluate({ ...x, ...edit }))
  }
  assert.equal(evaluate({ ...x, unrelated: 'unused' }).unrelated, undefined)
})

test('DG-13 reports boundary, late and missing renders separately', async () => {
  const { distribution } = await import('./readiness.browser.mjs')
  for (const [key, ms] of [['feedback', 100], ['query', 1000], ['finding', 2000]]) {
    assert.deepEqual(distribution(key, [ms + 1, null, ms, 1]), {
      samples: 4, misses: 2, exclusions: 0, p50Ms: ms, p95Ms: ms + 1, p99Ms: ms + 1, maxMs: ms + 1,
    })
    for (const invalid of [[], [-1], [NaN], ['1']]) assert.throws(() => distribution(key, invalid))
  }
})

test('S10 smoke accounts for rejection, retry, pressure and verified drain without qualification', t => {
  const root = mkdtempSync(join(tmpdir(), 's10-'))
  t.after(() => rmSync(root, { recursive: true }))
  const scale = (profile, mode, out) => run('sh', 'scale.sh', '--profile', profile, '--mode', mode, '--out', out)
  let manifest
  for (const profile of ['kit', 'team', 'cluster']) {
    const out = join(root, profile)
    const result = scale(profile, 'smoke', out)
    assert.equal(result.status, 0, result.stderr)
    assert.match(result.stdout, /blocked: thresholds unset/)
    const receipt = JSON.parse(readFileSync(join(out, 'receipt.json')))
    const sizing = readFileSync(new URL('../../../docs/decisions/S10-sizing.md', import.meta.url))
    assert.equal(receipt.source.s10Revision, 'sha256:' + createHash('sha256').update(sizing).digest('hex'))
    assert.equal(receipt.profile, profile)
    assert.equal(receipt.mode, 'smoke')
    const [cut, final] = receipt.windows
    assert.ok(cut.backlogItems > 0 && cut.oldestAgeMs > 0 && cut.backlogBytes > 0)
    assert.ok(final.drainMs > 0 && final.backlogItems === 0)
    assert.ok(receipt.source.uniqueOriginalBytes > 0 && receipt.source.uniqueOriginalBytes < 100000)
    for (const [key, count] of [['originals', receipt.source.expectedOriginals],
      ['records', receipt.source.expectedRecords], ['bytes', receipt.source.uniqueOriginalBytes]]) {
      const c = final[key]
      assert.equal(c.offered, count + c.rejected + c.retried)
      assert.ok(c.rejected > 0 && c.retried > 0 && count > 0)
      assert.deepEqual([c.accepted, c.committed, c.reconciled], [count, count, count])
      assert.equal(c.missing + c.duplicates + c.mismatches + c.pending + c.unexpected, 0)
    }
    for (const link of [receipt.source.expectedManifest, receipt.committedReadback, receipt.exportReadback,
      receipt.ledgerReconciliation, ...receipt.checks.map(c => c.evidence)]) {
      const bytes = readFileSync(join(out, link.id))
      assert.equal(link.digest, 'sha256:' + createHash('sha256').update(bytes).digest('hex'))
    }
    manifest ??= receipt.source.expectedManifest.digest
    assert.equal(receipt.source.expectedManifest.digest, manifest)
    assert.equal(receipt.checks.find(c => c.name === 'scale').state, 'unrun')
    assert.notEqual(scale(profile, 'smoke', out).status, 0)
  }
  const denied = join(root, 'denied')
  const result = scale('cluster', 'qualify', denied)
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /blocked: thresholds unset/)
  assert.notEqual(scale('unknown', 'smoke', denied).status, 0)
  assert.equal(existsSync(denied), false)
})

test('S10 independently reconciles every transport attempt and disposition', async () => {
  const { simulate, reconcile } = await import('./scale.mjs')
  for (const key of ['offered', 'rejected', 'retried']) {
    for (const edit of [
      rows => rows.pop(),
      rows => rows.push({ ...rows[0] }),
      rows => { rows[0].payload += 'x' },
      rows => { rows[0].id = 'other' },
    ]) {
      const x = simulate()
      edit(x[key])
      assert.equal(reconcile(x).clean, false, key + String(edit))
    }
  }
  const x = simulate()
  ;[x.retried, x.rejected] = [x.rejected, x.retried]
  assert.equal(reconcile(x).clean, false)
})

test('S10 rejects balanced loss and duplication, stale index, changed bytes and fixture promotion', async () => {
  const { simulate, reconcile } = await import('./scale.mjs')
  const sample = simulate()
  assert.equal(reconcile(sample).clean, true)
  for (const boundary of ['accepted', 'committed', 'visible', 'exported']) {
    for (const [reason, edit] of [
      ['missing', rows => rows.pop()],
      ['duplicates', rows => { rows[0] = rows[1] }],
      ['unexpected', rows => { rows[0].id = 'foreign' }],
      ['mismatches', rows => { rows[0].payload += 'x' }],
    ]) {
      const x = structuredClone(sample)
      edit(x[boundary])
      const r = reconcile(x)
      assert.equal(r.clean, false, boundary + reason)
      assert.ok(r[reason] > 0, boundary + reason)
      if (reason === 'duplicates') assert.ok(r.missing > 0)
    }
  }
  const stale = structuredClone(sample)
  stale.watermark--
  assert.equal(reconcile(stale).clean, false)
  assert.ok(reconcile(stale).pending > 0)
  assert.equal(reconcile({ ...sample, mode: 'qualify', qualified: true }).status, blocked)
})
