// Import only from a reviewed, pinned headless harness in a disposable kit.
// The harness supplies a fresh, authenticated reviewer context and a synthetic
// case with one request each for stale, cancellation and partial-read flows.
// It stages a delayed response for the stale scenario through the fixture.
// No launcher here. No files supplied by the caller count as a passed gate.
import { ok } from 'node:assert/strict'
import { performance } from 'node:perf_hooks'

const origin = 'http://127.0.0.1:7780'
const uuid = /^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/

export function observations() {
  return {status:'incomplete', milestone:false, upstreamVisits:null, approvalMs:null, firstVerifiedArtifactMs:null,
    collectionToVisibleMs:null, scriptedDecisionsCorrect:0, analystDecisionAccuracy:null, handoffQuality:null,
    steps:Object.fromEntries(['open','stale','cancel','approve','partial','receipt','isolation']
      .map(name => [name,'not run']))}
}

export async function walkthrough(context, {caseId, invalidate, finishPartial, stage = () => {}, metrics = observations()}) {
  let active
  const begin = (name, assertion) => {
    if (active) metrics.steps[active] = 'pass'
    active = name
    metrics.steps[active] = 'fail'
    stage(assertion)
  }
  begin('open','open guided collection')
  ok(uuid.test(caseId))
  ok(context.pages().length === 0)
  metrics.upstreamVisits = 0
  await context.route('**/*', route => {
    if (new URL(route.request().url()).origin === origin) return route.continue()
    metrics.upstreamVisits++
    return route.abort()
  })
  const page = await context.newPage()
  page.setDefaultTimeout(15000)
  const start = performance.now()
  const elapsed = t => Math.round(performance.now() - t)
  await page.goto(origin + '/#/cases/' + caseId + '/collections', {waitUntil:'domcontentloaded'})
  await page.locator('#case-guided-collection button').click()
  const panel = page.locator('#guided-collection')
  const button = name => panel.getByRole('button', {name, exact:true})
  const select = async source => {
    await panel.locator('summary').filter({hasText:'Collection requests'}).click()
    await panel.getByRole('list', {name:'Collection requests'}).getByRole('button', {name:source}).click()
  }
  const decide = async (action, status) => {
    const [response] = await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' &&
      r.url().startsWith(origin + '/api/v1/cases/' + caseId + '/reach-requests/') &&
      r.url().endsWith('/' + action)), button('Yes, ' + action).click()])
    ok(response.status() === status)
    return response
  }
  begin('stale','stale preview rejects approval with 409 and disables Approve')
  await select(/Synthetic stale/)
  await button('Approve').click()
  // Hold the submitted decision until the concurrent fixture decision commits.
  // Delay the follow-up list read so the rejected preview is observable before
  // the server's terminal state replaces it. Never substitute a response.
  const requests = origin + '/api/v1/cases/' + caseId + '/reach-requests'
  let release
  const held = new Promise(resolve => { release = resolve })
  await page.route(requests, async route => {
    await held
    await route.continue().catch(() => {})
  })
  await page.route(requests + '/*/approve', async route => {
    try {
      await invalidate()
      await route.continue()
    } catch {
      await route.abort()
    }
  }, {times:1})
  try {
    await decide('approve', 409)
    await panel.getByText(/collection preview changed/i).waitFor()
    ok(await button('Approve').isDisabled())
  } finally {
    release()
    await page.unroute(requests)
  }

  metrics.scriptedDecisionsCorrect++
  begin('cancel','Back cancels confirmation and Revoke stops reads')
  await select(/Synthetic cancel/)
  await button('Revoke').click()
  await button('Back (Esc)').click()
  await button('Revoke').click()
  const {state, outcome} = await (await decide('revoke', 200)).json()
  ok(state === 'revoked')
  ok([null,'complete','empty','partial','denied','unsupported','failed','stopped','unknown_coverage'].includes(outcome))
  metrics.revokeOutcome = outcome
  // The decision and retained evidence are independent of the source read outcome.
  await panel.locator('[aria-label="Collection decision"]').getByText('Revoked', {exact:true}).waitFor()
  await panel.getByText('Stopping blocks further reads.', {exact:false}).waitFor()
  await panel.getByRole('heading', {name:'Evidence kept after stopping', exact:true}).waitFor()

  metrics.scriptedDecisionsCorrect++
  begin('approve','partial read approval returns 200')
  await select(/Synthetic partial/)
  const approval = performance.now()
  await button('Approve').click()
  await decide('approve', 200)
  metrics.approvalMs = elapsed(approval)
  metrics.scriptedDecisionsCorrect++
  begin('partial','partial evidence and coverage gaps appear')
  try {
    const {evidenceId, sizeBytes} = await finishPartial(status => {
      if (['queued','running','done','failed'].includes(status)) metrics.partialJobStatus = status
    })
    ok(uuid.test(evidenceId) && Number.isSafeInteger(sizeBytes) && sizeBytes > 0)
    const collected = performance.now()
    await panel.getByRole('list', {name:'Coverage gaps'}).waitFor()
    await panel.getByText(/partial coverage/i).first().waitFor()
    begin('receipt','verified receipt shows evidence ID and byte count')
    await panel.getByText(evidenceId, {exact:true}).first().click()
    const receipt = page.locator('#guided-evidence-receipt')
    await receipt.waitFor()
    const text = await receipt.innerText()
    ok(text.includes(String(sizeBytes) + ' bytes') && text.includes(evidenceId))
    metrics.firstVerifiedArtifactMs = elapsed(start)
    metrics.collectionToVisibleMs = elapsed(collected)
    metrics.steps.receipt = 'pass'
  } finally {
    // Record isolation without replacing a partial or receipt failure and its stage.
    metrics.steps.isolation = metrics.upstreamVisits === 0 && context.pages().length === 1 ? 'pass' : 'fail'
  }
  stage('zero upstream visits and one page')
  ok(metrics.steps.isolation === 'pass')
  return metrics
}

if (process.argv[1]?.endsWith('browser.mjs')) {
  console.error('M2 milestone exit=false, walkthrough not run. A reviewed browser harness is required.')
  process.exitCode = 3
}
