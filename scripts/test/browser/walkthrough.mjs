// Runs only through the isolated browser harness. No mocked responses or traces.
import { ok } from 'node:assert/strict'
import { performance } from 'node:perf_hooks'
import { prepareM2 } from './m2.mjs'
import { paint } from './analysis.browser.mjs'

const uuid = /^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/
const elapsed = start => Math.round(performance.now() - start)
const enter = async locator => {
  await locator.waitFor()
  ok(await locator.isEnabled())
  await locator.press('Enter')
}

async function openPanel(page, origin, caseId) {
  ok(uuid.test(caseId))
  await page.goto(origin + '/#/cases/' + caseId + '/collections', {waitUntil:'domcontentloaded'})
  await enter(page.locator('#case-guided-collection button'))
  const panel = page.locator('#guided-collection')
  await panel.locator('summary').waitFor()
  await panel.locator('.stale-mark').waitFor({state:'hidden'})
  return panel
}

async function requestViaKeyboard(page, origin, {caseId,target_id,profile_id,window_start,window_end}) {
  const panel = await openPanel(page,origin,caseId)
  await enter(panel.getByRole('button',{name:'New request'}))
  const form = panel.getByRole('form',{name:'New collection request'})
  const target = form.getByRole('combobox',{name:'Target'})
  await target.locator('option[value="' + target_id + '"]').waitFor({state:'attached'})
  const index = await target.evaluate((el,id) => Array.from(el.options).findIndex(o => o.value === id),target_id)
  ok(index > 0)
  await target.press('Home')
  for (let i=0; i<index; i++) await page.keyboard.press('ArrowDown')
  ok(await target.inputValue() === target_id)
  ok(await form.getByRole('combobox',{name:'Profile'}).inputValue() === profile_id)
  for (const [label,value] of [[/Window start/,window_start],[/Window end/,window_end]]) {
    const field = form.getByRole('textbox',{name:label})
    await field.press('Control+a')
    await page.keyboard.type(value)
    ok(await field.inputValue() === value)
  }
  const [response] = await Promise.all([
    page.waitForResponse(r => r.request().method() === 'POST' &&
      r.url() === origin + '/api/v1/cases/' + caseId + '/reach-requests'),
    enter(form.getByRole('button',{name:'Request collection'}))
  ])
  ok(response.status() === 201)
  const row = await response.json()
  ok(uuid.test(row.id) && row.case_id === caseId && row.scope.target_id === target_id &&
    row.scope.profile_id === profile_id && row.scope.window_start === window_start && row.scope.window_end === window_end)
  await panel.getByText(/You cannot approve your own request/).waitFor()
  return row
}

export async function guidedReview({fixture,origin,open,stage,screenshot,metrics,isolation,prepared}) {
  let active, start, requested
  const begin = (name, assertion) => {
    if (active) metrics.steps[active] = 'pass'
    active = name
    metrics.steps[active] = 'fail'
    stage(assertion)
  }
  Object.assign(metrics.steps,{request:'not run',running:'not run',handoff:'not run'})
  metrics.timingBasis = 'First verified receipt from operator start. Visibility from first API observation of completion to painted receipt.'
  metrics.scriptedDecisionsExpected = 3
  metrics.scriptedHandoff = {scope:false,coverage:false,receipt:false}
  metrics.caseHttp404 = {caseDetail:0,graph:0,evidence:0,findings:0,collections:0,other:0}
  metrics.graphAlertAtReceipt = null
  const observeCase = (page,id) => {
    const base = '/api/v1/cases/' + id
    page.on('response',response => {
      if (response.status() !== 404) return
      const url = new URL(response.url())
      if (url.origin !== origin) return
      if (url.pathname === base) metrics.caseHttp404.caseDetail++
      else if (url.pathname.startsWith(base + '/')) {
        const category = ['graph','evidence','findings','collections'].find(name => url.pathname === base + '/' + name)
        metrics.caseHttp404[category ?? 'other']++
      }
    })
  }
  try {
    begin('request','operator requests the registered window by keyboard')
    ok(fixture.ssh)
    const setup = await prepareM2(fixture,origin,async details => {
      const operator = await open(fixture.cookie)
      observeCase(operator,details.caseId)
      start = performance.now()
      requested = await requestViaKeyboard(operator,origin,details)
      return requested
    })
    prepared(setup)
    const {caseId,partialSource} = setup
    begin('open','separate reviewer opens guided collection')
    const page = await open(setup.reviewerCookie)
    observeCase(page,caseId)
    const panel = await openPanel(page,origin,caseId)
    const detail = panel.locator('[aria-label="Collection request detail"]')
    const decision = detail.locator('[aria-label="Collection decision"]')
    const button = name => panel.getByRole('button',{name,exact:true})
    const select = async flow => {
      await enter(panel.locator('summary').filter({hasText:'Collection requests'}))
      const row = panel.getByRole('list',{name:'Collection requests'}).getByRole('button',{name:partialSource})
        .filter({has:page.locator('time[datetime="' + setup.created[flow] + '"]')})
      if (flow === 'cancel') await row.getByText('Running',{exact:true}).waitFor()
      await enter(row)
      await detail.getByText('fixture-' + flow,{exact:true}).waitFor()
      await detail.getByText(partialSource,{exact:true}).waitFor()
    }
    const requests = origin + '/api/v1/cases/' + caseId + '/reach-requests'
    const decide = async (flow,action,status) => {
      const [response] = await Promise.all([
        page.waitForResponse(r => r.request().method() === 'POST' &&
          r.url() === requests + '/' + setup.ids[flow] + '/' + action),
        enter(button('Yes, ' + action))
      ])
      ok(response.status() === status)
      return response
    }
    const capture = async (state,anchor) => {
      for (const theme of ['light','dark']) {
        stage('capture ' + state + ' in ' + theme)
        await page.emulateMedia({colorScheme:theme})
        await page.waitForFunction(t => getComputedStyle(document.documentElement).colorScheme === t,theme)
        await anchor.waitFor({state:'visible'})
        await anchor.evaluate(el => el.scrollIntoView({block:'center',behavior:'instant'}))
        await screenshot('m2-' + state + '-' + theme)
        await anchor.waitFor({state:'visible'})
      }
    }

    begin('stale','concurrent decision rejects the stale approval with 409 and disables Approve')
    await select('stale')
    await enter(button('Approve'))
    // Hold refresh until the rejection is visible. Both responses come from the kit.
    let release
    const held = new Promise(resolve => { release = resolve })
    await page.route(requests,async route => {
      await held
      await route.continue().catch(() => {})
    })
    await page.route(requests + '/*/approve',async route => {
      try {
        await setup.invalidate()
        await route.continue()
      } catch {
        await route.abort()
      }
    },{times:1})
    try {
      await decide('stale','approve',409)
      await panel.getByText(/collection preview changed/i).waitFor()
      ok(await button('Approve').isDisabled())
    } finally {
      release()
      await page.unroute(requests)
    }
    metrics.scriptedDecisionsCorrect++

    begin('cancel','Escape restores focus before confirmed revocation')
    await setup.approveCancel()
    await select('cancel')
    await enter(button('Revoke'))
    await panel.locator('button:focus').filter({hasText:'Back (Esc)'}).waitFor()
    await page.keyboard.press('Escape')
    await panel.locator('button:focus').filter({hasText:'Revoke'}).waitFor()
    await enter(button('Revoke'))
    const {state,outcome} = await (await decide('cancel','revoke',200)).json()
    ok(state === 'revoked')
    ok([null,'complete','empty','partial','denied','unsupported','failed','stopped','unknown_coverage'].includes(outcome))
    metrics.revokeOutcome = outcome
    const revoked = decision.getByText('Revoked',{exact:true})
    await revoked.waitFor()
    await detail.getByText('Stopping blocks further reads.',{exact:false}).waitFor()
    await detail.getByRole('heading',{name:'Evidence kept after stopping',exact:true}).waitFor()
    metrics.scriptedDecisionsCorrect++
    await capture('revocation',revoked)

    begin('approve','review requested scope and approve the matching pending request')
    await select('partial')
    for (const value of [requested.scope.target_id,requested.scope.profile_id]) {
      await detail.getByText(value,{exact:true}).waitFor()
    }
    for (const value of [requested.scope.window_start,requested.scope.window_end]) {
      await detail.locator('time[datetime="' + value + '"]').first().waitFor()
    }
    metrics.scriptedHandoff.scope = true
    const approval = performance.now()
    await enter(button('Approve'))
    const approved = await (await decide('partial','approve',200)).json()
    ok(approved.id === requested.id && approved.state === 'approved' && uuid.test(approved.collection_id))
    metrics.approvalMs = elapsed(approval)
    metrics.scriptedDecisionsCorrect++

    begin('running','leave the case, return and observe running collection')
    await decision.getByText(/^(Approved|Running)$/).waitFor()
    await page.keyboard.press('Escape')
    await panel.waitFor({state:'hidden'})
    await page.goto(origin + '/#/')
    await enter(page.locator('a.row-link[href="#/cases/' + caseId + '"]'))
    await enter(page.locator('#case-guided-collection button'))
    await select('partial')
    const running = decision.getByText('Running',{exact:true})
    await running.waitFor()
    await detail.getByText('Collection is in progress.',{exact:true}).waitFor()
    await capture('collection-running',running)

    begin('partial','completed job exposes partial coverage and verified evidence')
    const {evidenceId,sizeBytes} = await setup.finishPartial(status => {
      if (['queued','running','done','failed'].includes(status)) metrics.partialJobStatus = status
    })
    const collected = performance.now()
    ok(uuid.test(evidenceId) && Number.isSafeInteger(sizeBytes) && sizeBytes > 0)
    await decision.getByText('Done',{exact:true}).waitFor()
    const gaps = detail.getByRole('list',{name:'Coverage gaps'})
    await gaps.getByText('Partial coverage',{exact:true}).first().waitFor()
    const health = detail.getByText('The source returned partial coverage.',{exact:true})
    await health.waitFor()
    await detail.getByRole('heading',{name:'Verified evidence',exact:true}).waitFor()
    metrics.scriptedHandoff.coverage = true
    begin('receipt','painted custody receipt matches the verified evidence ID and byte count')
    await enter(detail.getByRole('button',{name:new RegExp(evidenceId)}))
    const receipt = page.locator('#guided-evidence-receipt')
    await receipt.getByText('This view shows the verified receipt. The original remains in custody.',{exact:true}).waitFor()
    const text = await receipt.innerText()
    ok(text.includes(String(sizeBytes) + ' bytes') && text.includes(evidenceId))
    await paint(page)
    metrics.firstVerifiedArtifactMs = elapsed(start)
    metrics.collectionToVisibleMs = elapsed(collected)
    metrics.scriptedHandoff.receipt = true
    metrics.graphAlertAtReceipt = await page.locator('.graph-note[role=alert]').count() > 0
    await capture('collection-finished',receipt)

    begin('handoff','reopen the same source and verify coverage, next step and receipt link')
    await enter(page.locator('#case-guided-collection button'))
    await select('partial')
    await health.waitFor()
    await gaps.getByText(/Review the covered window and the listed gaps/).first().waitFor()
    await detail.getByText(evidenceId,{exact:true}).waitFor()
    await capture('source-health',health)
    metrics.steps.handoff = 'pass'
    stage('zero upstream visits and no additional pages')
  } finally {
    const {external,extraPages,pages} = isolation()
    metrics.upstreamVisits = external
    metrics.steps.isolation = external === 0 && extraPages === 0 && pages === 1 ? 'pass' : 'fail'
  }
  ok(Object.values(metrics.steps).every(value => value === 'pass'))
  metrics.status = 'passed'
  return metrics
}
