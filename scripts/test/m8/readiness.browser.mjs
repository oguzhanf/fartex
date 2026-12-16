// Fixture-only virtual browser and monotonic clock. No browser or network access.
import { pathToFileURL } from 'node:url'

export const blocked = 'blocked: thresholds unset'
const kit = ['ledger', 'api']
const team = [...kit, 'object-store', 'search', 'sso']
const required = { kit, team, cluster: [...team, 'analytics', 'workers', 'ledger-ha'] }
const limits = { cold: 900000, warm: 120000 }
const lanes = [['kit', 'cold'], ['kit', 'warm'], ['kit', 'offline'],
  ['team', 'prepared'], ['cluster', 'prepared']]
const stages = ['download', 'command', 'wizard', 'migrated', 'healthy', 'browser']

export function trace(profile, lane) {
  const observations = []
  let nanos = 0
  function observe(Stage, elapsedMs, fields = {}) {
    nanos += elapsedMs * 1e6
    observations.push({ Stage, At: nanos, ...fields })
  }
  const services = [...required[profile]]
  observe('download', 10)
  observe('command', lane === 'warm' ? 50 : 200)
  observe('wizard', 100, { Questions: 5 })
  observe('migrated', 150)
  observe('healthy', services.length * 100, { API: 'fixture-api', Healthy: true })
  observe('browser', 50, { API: 'fixture-api', Fresh: true, Rendered: true, Screen: 'sign-in' })
  return { fixture: true, profile, lane, services, observations, egressDenied: lane === 'offline' }
}

export function evaluate(trial) {
  const { profile, lane, services, observations, egressDenied } = trial
  if ('mode' in trial || 'qualified' in trial || 'status' in trial ||
      trial.fixture !== true || !lanes.some(([p, l]) => p === profile && l === lane) ||
      egressDenied !== (lane === 'offline') || services.length !== required[profile].length ||
      !required[profile].every(s => services.includes(s))) throw Error('incomplete fixture environment')
  if (observations.length !== stages.length || stages.some((stage, i) => {
    const o = observations[i]
    return o.Stage !== stage || !Number.isSafeInteger(o.At) || o.At < (observations[i - 1]?.At ?? 0) ||
      (stage === 'wizard' ? !Number.isInteger(o.Questions) || o.Questions < 0 || o.Questions > 5 :
        (o.Questions ?? 0) !== 0)
  })) throw Error('incomplete fixture trace')
  const [start, command, , , health, browser] = observations
  if (health.Healthy !== true || health.API !== 'fixture-api' || browser.API !== health.API ||
      browser.Fresh !== true || browser.Rendered !== true || browser.Screen !== 'sign-in') {
    throw Error('missing API or render')
  }
  const limitMs = limits[lane] ?? null
  const totalMs = (browser.At - start.At) / 1e6
  if (totalMs <= 0 || (limitMs !== null && totalMs > limitMs)) throw Error('invalid readiness time')
  const evidence = observations.map(({ Stage, At, Questions, API, Healthy, Fresh, Rendered, Screen }) =>
    ({ Stage, At, Questions, API, Healthy, Fresh, Rendered, Screen }))
  return { fixture: true, profile, lane, services, observations: evidence, egressDenied,
    limitMs, totalMs, acquisitionMs: (command.At - start.At) / 1e6,
    commandToOpenMs: (browser.At - command.At) / 1e6, status: blocked }
}

// A null sample represents a missing render. Quantiles use observed renders only.
export function distribution(key, values) {
  const deadline = { feedback: 100, query: 1000, finding: 2000 }[key]
  if (!Number.isFinite(deadline) || !values.length ||
      values.some(v => v !== null && (!Number.isFinite(v) || v < 0))) throw Error('invalid latency')
  const sorted = values.filter(v => v !== null).sort((a, b) => a - b)
  const p = fraction => sorted[Math.ceil(fraction * sorted.length) - 1] ?? 0
  return { samples: values.length, misses: values.filter(v => v === null || v > deadline).length,
    exclusions: 0, p50Ms: p(.5), p95Ms: p(.95), p99Ms: p(.99), maxMs: p(1) }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  if (process.argv.length !== 2) throw Error('fixture accepts no arguments')
  console.log(JSON.stringify({ fixture: true, status: blocked, policy: 'provisional, awaiting owner',
    trials: lanes.map(([profile, lane]) => evaluate(trace(profile, lane))) }))
}
