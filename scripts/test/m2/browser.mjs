// Import only from a reviewed, pinned headless harness in a disposable kit.
// The harness supplies a fresh, authenticated reviewer context and a synthetic
// case with one request each for stale, cancellation and partial-read flows.
// It stages a delayed response for the stale scenario through the fixture.
// No launcher here. No files supplied by the caller count as a passed gate.
import { ok } from 'node:assert/strict'
import { performance } from 'node:perf_hooks'

const origin = 'http://127.0.0.1:7780'
const uuid = /^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/

export async function walkthrough(context, {caseId, evidenceId, sizeBytes, invalidate, finishPartial}) {
  ok(uuid.test(caseId) && uuid.test(evidenceId) && Number.isSafeInteger(sizeBytes) && sizeBytes > 0)
  ok(context.pages().length === 0)
  let upstreamVisits = 0
  await context.route('**/*', route => {
    if (new URL(route.request().url()).origin === origin) return route.continue()
    upstreamVisits++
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
    const response = page.waitForResponse(r => r.request().method() === 'POST' &&
      r.url().startsWith(origin + '/api/v1/cases/' + caseId + '/reach-requests/') &&
      r.url().endsWith('/' + action))
    await button('Yes, ' + action).click()
    ok((await response).status() === status)
  }
  await select(/Synthetic stale/)
  await button('Approve').click()
  await invalidate()
  await decide('approve', 409)
  await panel.getByText(/collection preview changed/i).waitFor()
  ok(await button('Approve').isDisabled())

  await select(/Synthetic cancel/)
  await button('Revoke').click()
  await button('Back (Esc)').click()
  await button('Revoke').click()
  await decide('revoke', 200)
  await panel.getByText(/was revoked|reads were stopped/i).first().waitFor()

  await select(/Synthetic partial/)
  const approval = performance.now()
  await button('Approve').click()
  await decide('approve', 200)
  const approvalMs = elapsed(approval)
  await finishPartial()
  const collected = performance.now()
  await panel.getByRole('list', {name:'Coverage gaps'}).waitFor()
  await panel.getByText(/partial coverage/i).first().waitFor()
  await panel.getByText(evidenceId, {exact:true}).first().click()
  const receipt = page.locator('#guided-evidence-receipt')
  await receipt.waitFor()
  const text = await receipt.innerText()
  ok(text.includes(String(sizeBytes) + ' bytes') && text.includes(evidenceId))
  ok(upstreamVisits === 0 && context.pages().length === 1)
  return {status:'incomplete', milestone:false, upstreamVisits, approvalMs,
    firstVerifiedArtifactMs:elapsed(start), collectionToVisibleMs:elapsed(collected),
    scriptedDecisionsCorrect:3, analystDecisionAccuracy:null, handoffQuality:null}
}

if (process.argv[1]?.endsWith('browser.mjs')) {
  console.error('M2 milestone exit=false, walkthrough not run. A reviewed browser harness is required.')
  process.exitCode = 3
}
