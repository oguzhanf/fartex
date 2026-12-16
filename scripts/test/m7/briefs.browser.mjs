// Stage as /tests/browser/run.mjs in the disposable browser lane. Keep the
// --inside entrypoint checks. Supply {cookie,caseId} on stdin, never argv.
import { chromium } from 'playwright-core'
import { deepStrictEqual, equal, ok } from 'node:assert/strict'
import { readFileSync, writeFileSync } from 'node:fs'

const origin = 'http://127.0.0.1:7780'
const flags = ['--disable-component-update', '--disable-background-networking']
const viewport = {width:1440, height:900}
const report = {milestone:false, fixture:'Synthetic Briefs responses, provisional, awaiting owner', checks:[], shots:[], offOriginRequests:0}
const id = n => '00000000-0000-4000-8000-' + String(n).padStart(12,'0')
const evidence = {kind:'evidence', id:'service-log', revision:'3', digest:'e'.repeat(64), locator:''}
const judgement = {kind:'judgement', id:id(4), revision:'1', digest:'a'.repeat(64), locator:''}
const titles = ['Executive briefing','Scheduled update','Executive outbrief','Medium outbrief','Extreme outbrief']
const sections = {
  claims:'Claim review', reports:'Reports', previews:'Release previews',
  deadlines:'Notification deadlines', history:'Release history'
}
const corrected = 'Two regions reported longer response times.'
const hostile = field => field + ' <img src="/m7-inert" onerror="window.m7Executed=true">' +
  '<script>window.m7Executed=true</script><a href="https://invalid.example/m7-inert">sample</a>\u202e'

function fixture(caseId, operatorId) {
  const record = {case_id:caseId, revision:'7', digest:'d'.repeat(64)}
  const shared = {id:id(1), revision:'1', text:'Service latency increased during the morning shift.',
    qualifiers:['Extent uncertain'], certainty:'possible', state:'accepted',
    support:[evidence], contrary:[], allowed_actions:[]}
  const claims = [
    {...shared, id:id(2), text:'Two regions reported delays.', contrary:[judgement],
      state:'pending', allowed_actions:['edit','accept','reject']},
    {...shared, certainty:'judgement', support:[judgement], judgement_id:judgement.id, id:id(3),
      text:'The elevated latency may affect processing times.'},
    {...shared, id:id(5), text:'All regions were unavailable.', state:'rejected'}
  ]
  const products = titles.map((title,index) => ({
    record, kind:title.toLowerCase().replace(' ','_'), cutoff:'2026-12-15T09:30:00Z',
    template_revision:'2', digest:String(index).repeat(64), draft_mode:'plain',
    sections:[{code:'impact', claims:[shared]}]
  }))
  products[1].update = {previous_release_id:id(6), next_due:'2026-12-15T10:30:00Z',
    entries:[{kind:'corrected', before:{id:id(7), revision:'3'}, after:{id:shared.id, revision:shared.revision}}]}
  const audience = {id:'operations', revision:'2', handling:'internal', channel:'portal',
    recipients:[{id:operatorId, display:'Operations lead'}]}
  const artifacts = [{format:'txt', content_digest:'f'.repeat(64), byte_digest:'9'.repeat(64),
    renderer_revision:'1', size:384}]
  const preview = {id:id(9), version:'9007199254740993', binding_digest:'b'.repeat(64),
    expires_at:'2099-12-15T11:00:00Z', view:products[0], can_approve:false, audience, artifacts}
  const release = {id:id(6), version:'3', binding_digest:'c'.repeat(64), issued_at:'2026-12-15T09:45:00Z',
    view:structuredClone(products[2]), audience:{...audience,recipients:[{id:id(8),display:'Duty manager'}]},
    artifacts, supersedes_id:id(10), decision_id:id(11), approver_id:id(12),
    released_by:id(12), delivery:[{recipient_id:id(8), state:'unknown'}]}
  const pending = {id:id(13), rule:{id:'initial_notice', revision:'1'}, decision_id:id(14), state:'pending',
    reason_code:'pending_applicability', calendar_revision:'1', tz_revision:'2',
    due:{earliest:null, latest:null, zone:'Pacific/Auckland', original_offset:'+13:00', precision:'unknown'}}
  const range = {...pending, id:id(15), rule:{id:'follow_up', revision:'2'}, decision_id:id(16),
    state:'estimate', reason_code:'trigger_range', supersedes_id:id(17),
    due:{...pending.due, earliest:'2026-12-17T08:15:00Z', latest:'2026-12-17T08:45:00Z', precision:'range'}}
  // Synthetic server label. The portal must not infer overdue from the browser clock.
  const overdue = {...pending, id:id(21), rule:{id:'response_notice', revision:'1'}, decision_id:id(22),
    state:'overdue', reason_code:'deadline_elapsed',
    due:{...pending.due, earliest:'2026-12-15T08:00:00Z', latest:'2026-12-15T08:00:00Z', precision:'exact'}}
  const view = {work_revision:'9007199254740995', record, claims, products, audiences:[audience],
    previews:[{...preview,id:id(20),version:'5',binding_digest:'5'.repeat(64)}],
    releases:[release], schedules:[], deadlines:[pending,range,overdue]}
  return {view, preview, release, claims, citations:[], reviews:[], approvals:[]}
}

// The kit serves the shell, session, case, and event stream. No brief command
// reaches it. Treat every unexpected endpoint, revision or method as a failure.
async function handle(route, base, data) {
  const req = route.request()
  const {pathname,search,searchParams} = new URL(req.url())
  const path = pathname.slice(base.length)
  const {view, claims, preview, release} = data
  const send = json => route.fulfill({json})
  if (req.method() === 'GET') {
    if (!path && !search) {
      if (data.pause) await data.pause
      if (data.status) return route.fulfill({status:data.status,json:{error:{code:'unavailable',message:'This brief or revision is unavailable.'}}})
      if (data.empty) return send({...view, [data.empty]:[]})
      return send(view)
    }
    const ref = [evidence,judgement].find(r => path === '/citations/' + r.kind + '/' + r.id)
    ok(ref)
    deepStrictEqual([...searchParams].sort(), [['digest',ref.digest],['revision',ref.revision]])
    data.citations.push(ref.kind)
    return send({text:ref === evidence ? data.evidenceText ?? 'Log sample from two regions' : 'Assessment from the duty analyst'})
  }
  equal(req.method(),'POST')
  equal(search,'')
  const body = req.postDataJSON()
  if (path === '/records') {
    deepStrictEqual(body,{expected_work_revision:view.work_revision, expected_record_revision:view.record.revision})
    ok(!view.claims.some(claim => claim.state === 'pending'))
    view.record = {...view.record,revision:'8',digest:'7'.repeat(64)}
    for (const product of view.products) product.record = view.record
    data.promoted = true
    return send({key:view.record})
  }
  if (path === '/previews') {
    ok(data.promoted)
    deepStrictEqual(body,{record:view.record, kind:preview.view.kind, audience_id:preview.audience.id, formats:['txt']})
    view.previews = [preview]
    return send(preview)
  }
  if (path === '/reviews') {
    const claim = claims[0]
    equal(body.claim_id,claim.id)
    equal(body.expected_work_revision,view.work_revision)
    equal(body.expected_claim_revision,claim.revision)
    ok(claim.allowed_actions.includes(body.action))
    equal(body.reason_code,{accept:'checked',reject:'declined',edit:'reworded'}[body.action])
    deepStrictEqual(body.checked_support,body.action === 'accept' ? [evidence,judgement] : [])
    if (body.action === 'edit') {
      equal(body.replacement.text,corrected)
      deepStrictEqual(body.replacement.support,[evidence])
      deepStrictEqual(body.replacement.contrary,[judgement])
      claim.text = corrected
      claim.revision = '2'
      view.previews = []
    } else {
      claim.state = body.action === 'accept' ? 'accepted' : 'rejected'
    }
    view.work_revision = String(BigInt(view.work_revision) + 1n)
    data.reviews.push(body.action)
    return send({work_revision:view.work_revision})
  }
  equal(path,'/releases')
  data.approvals.push(body)
  ok(preview.can_approve && view.previews.includes(preview))
  deepStrictEqual(body,{preview_id:preview.id, expected_version:preview.version, expected_binding_digest:preview.binding_digest})
  const issued = {...release, id:id(18), version:preview.version, view:preview.view, audience:preview.audience,
    released_by:preview.audience.recipients[0].id,
    delivery:[{recipient_id:preview.audience.recipients[0].id,state:'available'}],
    binding_digest:preview.binding_digest, decision_id:id(19), issued_at:'2026-12-15T10:00:00Z'}
  view.previews = []
  view.releases.unshift(issued)
  return send(issued)
}

let browser, step
const stage = name => {
  step = {name, ran:true, result:'fail'}
  report.checks.push(step)
}
const pass = () => { step.result = 'pass' }
async function contains(locator,...values) {
  const text = await locator.innerText()
  for (const value of values) ok(text.includes(value))
}

async function exercise(cookie, caseId, theme) {
  stage(theme + ' case navigation')
  const context = await browser.newContext({viewport, colorScheme:theme, acceptDownloads:false, serviceWorkers:'block'})
  context.setDefaultTimeout(10000)
  await context.addCookies([{url:origin, name:'fartex_session', value:cookie.slice('fartex_session='.length), httpOnly:true}])
  const page = await context.newPage()
  let data
  const base = '/api/v1/cases/' + caseId + '/briefs'
  const root = origin + '/#/cases/' + caseId
  let unexpected = 0
  context.on('page',() => unexpected++)
  page.on('pageerror',() => unexpected++)
  page.on('dialog',dialog => { unexpected++; return dialog.dismiss() })
  await context.route('**/*',async route => {
    const url = new URL(route.request().url())
    if (url.origin !== origin) report.offOriginRequests++
    if (url.origin === origin && url.pathname !== '/m7-inert') {
      if (!/^\/api\/v1\/cases\/[^/]+\/briefs(?:\/|$)/.test(url.pathname)) return route.continue()
      if (url.pathname === base || url.pathname.startsWith(base + '/')) {
        try { return await handle(route,base,data) } catch { /* fail closed */ }
      }
    }
    unexpected++
    await route.abort()
  })
  const panel = page.locator('.briefs-panel')
  const nav = panel.getByRole('navigation',{name:'Brief sections'})
  const grid = panel.getByRole('grid')
  const details = panel.locator('.brief-inspector')
  const button = name => panel.getByRole('button',{name,exact:true})
  const click = name => button(name).click()
  const download = panel.getByRole('link',{name:'Download TXT',exact:true})
  const waitForSnapshot = () => page.waitForResponse(r => r.url() === origin + base)
  const checkView = async section => {
    const name = sections[section]
    await panel.getByRole('grid',{name,exact:true}).waitFor()
    await panel.getByRole('complementary',{name:name + ' details',exact:true}).waitFor()
    equal(await grid.count(),1)
    equal(await details.count(),1)
    equal(await nav.getByRole('link').count(),5)
    equal(await nav.locator('[aria-current="page"]').count(),1)
    equal(await nav.getByRole('link',{name,exact:true}).getAttribute('aria-current'),'page')
    equal(await grid.locator('tr[aria-selected=true]').count(),1)
    await contains(panel,'Defaults provisional, awaiting owner')
    ok(/auto(?:matic)?[- ]release (?:is )?off/i.test(await panel.innerText()))
  }
  const visit = async (section, empty = false) => {
    const link = nav.getByRole('link',{name:sections[section],exact:true})
    ok(await link.evaluate(el => el.tabIndex >= 0))
    await link.press('Enter')
    if (empty) await panel.getByRole('combobox',{name:'Product',exact:true}).waitFor()
    else await checkView(section)
    equal(page.url(),root + '/briefs/' + section)
  }
  const refresh = async section => {
    await Promise.all([waitForSnapshot(),click('Refresh briefs')])
    await checkView(section)
  }
  const choose = async text => {
    const row = grid.getByRole('row').filter({hasText:text})
    await row.click()
    equal(await row.getAttribute('aria-selected'),'true')
  }
  const raw = async (...values) => {
    const toggle = details.locator('.raw > summary')
    ok(/Raw record/i.test(await toggle.innerText()))
    await toggle.click()
    await contains(details.locator('.raw-block'),...values)
    await toggle.click()
  }
  const chip = async value => {
    const item = details.locator('.chip.hash[title="' + value + '"]').first()
    ok(await item.getByRole('button',{name:/^Copy /}).isVisible())
    ok((await item.innerText()).trim().length < value.length)
  }
  async function shot(view, anchor = grid) {
    ok(await page.locator('.rail-user').isVisible())
    ok(await page.evaluate(t => matchMedia('(prefers-color-scheme: ' + t + ')').matches,theme))
    await page.evaluate(() => document.fonts.ready)
    await page.evaluate(() => window.getSelection()?.removeAllRanges())
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
    ok(await panel.evaluate(el => {
      const table = el.querySelector('[role=grid]').getBoundingClientRect()
      const inspector = el.querySelector('.brief-inspector').getBoundingClientRect()
      return table.right <= inspector.left + 1 && inspector.right <= innerWidth + 1 &&
        table.top < inspector.bottom && inspector.top < table.bottom && el.scrollWidth <= el.clientWidth + 1
    }))
    ok(await anchor.evaluate(el => {
      const rect = el.getBoundingClientRect()
      return rect.top >= 0 && rect.bottom <= innerHeight &&
        el.contains(document.elementFromPoint(rect.left + rect.width / 2,rect.top + rect.height / 2))
    }))
    ok(await page.evaluate(() => !/fartex_session=|#token=|\/login\b|\b[A-Za-z0-9_-]{43}\b/.test(document.body.innerText)))
    equal(await panel.locator('.raw[open]').count(),0)
    ok(!/\b[a-z]+(?:_[a-z]+)+\b|\b[a-f0-9]{64}\b|\b[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}\b|9007199/i.test(await panel.innerText()))
    if (view === 'edit') equal(await panel.locator('textarea').inputValue(),corrected)
    const textarea = view === 'edit' ? 'textarea:not(.briefs-panel textarea)' : 'textarea'
    const png = await page.screenshot({animations:'disabled', maskColor:'#697580',
      mask:[page.locator('.rail-user, input[type=password], [autocomplete=current-password]'),page.locator(textarea),
        panel.locator('bdi').filter({hasText:operatorId})]})
    equal(png.readUInt32BE(16),viewport.width)
    equal(png.readUInt32BE(20),viewport.height)
    const file = 'm7-' + view + '-' + theme + '.png'
    writeFileSync('/results/' + file,png,{flag:'wx',mode:0o600})
    report.shots.push(file)
  }
  const [session] = await Promise.all([page.waitForResponse(origin + '/api/v1/session'),page.goto(root)])
  equal(session.status(),200)
  const operatorId = (await session.json()).operator.id
  ok(/^[a-f0-9-]{36}$/.test(operatorId))
  data = fixture(caseId,operatorId)
  await page.getByRole('link',{name:'Briefs',exact:true}).click()
  await checkView('claims')
  equal(page.url(),root + '/briefs')
  for (const state of ['Pending','Accepted','Rejected']) {
    ok(await grid.locator('.pill-label').filter({hasText:state}).isVisible())
  }
  await contains(details,'Extent uncertain','Possible','Open all supporting and contrary evidence before accepting.')
  await chip(id(2))
  equal(await button('Accept').getAttribute('aria-describedby'),'accept-reason')
  ok(await button('Accept').isDisabled())
  await shot('briefs')
  await raw(id(2),'possible',judgement.id,evidence.digest)
  await visit('previews')
  await raw('5'.repeat(64))
  equal(await button('Review preview').count(),0)
  await visit('history')
  equal(await download.count(),0)
  await visit('claims')
  pass()

  stage(theme + ' scoped evidence and judgement')
  async function checkReferences(capture) {
    await click('Open evidence 1')
    await details.getByText('Log sample from two regions',{exact:true}).waitFor()
    if (capture) await shot('support',button('Close support'))
    await click('Close support')
    ok(await button('Accept').isDisabled())
    await click('Open judgement 2')
    await details.getByText('Assessment from the duty analyst',{exact:true}).waitFor()
    await click('Close support')
    ok(!(await button('Accept').isDisabled()))
  }
  await checkReferences(true)
  deepStrictEqual(data.citations,['evidence','judgement'])
  pass()

  stage(theme + ' revisioned review')
  await click('Edit')
  await panel.getByLabel('Claim text').fill(corrected)
  await shot('edit',button('Save edit'))
  await click('Save edit')
  await details.getByText(corrected,{exact:true}).waitFor()
  await contains(panel,'Edited')
  ok(await button('Accept').isDisabled())
  await checkReferences(false)
  deepStrictEqual(data.citations,['evidence','judgement','evidence','judgement'])
  const decision = theme === 'light' ? 'Accept' : 'Reject'
  await Promise.all([waitForSnapshot(),click(decision)])
  deepStrictEqual(data.reviews,['edit',decision.toLowerCase()])
  pass()

  stage(theme + ' promote reviewed record and stage TXT')
  await Promise.all([waitForSnapshot(),click('Promote reviewed record')])
  ok(data.promoted)
  await visit('previews',true)
  equal(await grid.count(),0)
  ok(!(await panel.textContent()).includes('5'.repeat(64)))
  await panel.getByRole('combobox',{name:'Product',exact:true}).selectOption(data.preview.view.kind)
  await panel.getByRole('combobox',{name:'Audience',exact:true}).selectOption('0')
  await Promise.all([waitForSnapshot(),click('Stage TXT preview')])
  equal(data.view.previews.length,1)
  await checkView('previews')
  await chip(data.preview.binding_digest)
  equal(await button('Review preview').count(),0)
  pass()

  stage(theme + ' five products and issued baseline')
  await visit('reports')
  equal(await grid.locator('tr[data-i]').count(),titles.length)
  for (const [i,title] of titles.entries()) {
    if (i > 0) await grid.locator('tr[aria-selected=true]').press('ArrowDown')
    await contains(grid.locator('tr[aria-selected=true]'),title)
    ok(await details.getByRole('heading',{name:/^Impact$/i}).isVisible())
    await contains(details,title,'Service latency increased during the morning shift.',
      'Extent uncertain','Possible','2026-12-15 09:30:00 UTC','Deterministic')
    await chip(data.view.record.digest)
    ok(await button('Open evidence 1').isVisible())
    if (i === 0) {
      await shot('reports')
      await click('Open evidence 1')
      await details.getByText('Log sample from two regions',{exact:true}).waitFor()
      await click('Close support')
      deepStrictEqual(data.citations,['evidence','judgement','evidence','judgement','evidence'])
    }
    if (i === 1) {
      await contains(details,'Corrected','2026-12-15 10:30:00 UTC')
      await raw(id(6),id(7),'corrected',id(1),data.view.record.digest)
    } else await raw(id(1),data.view.record.digest,evidence.digest)
  }
  pass()

  stage(theme + ' overdue, uncertain and pending clocks')
  await visit('deadlines')
  await contains(panel,'tracking aid')
  await contains(grid,'Response notice','Follow-up','Initial notice')
  for (const state of ['Overdue','Estimated','Pending']) {
    ok(await grid.locator('.pill-label').filter({hasText:state}).isVisible())
  }
  await contains(details,'The deadline has passed.','2026-12-15 21:00:00')
  await raw('response_notice','deadline_elapsed','2026-12-15T08:00:00Z','exact')
  await choose('Initial notice')
  await contains(details,'Applicability pending')
  equal(await details.locator('.brief-due').innerText(),'Due time not yet determined')
  await raw('initial_notice','pending_applicability')
  await choose('Follow-up')
  await contains(details,'Trigger time is a range','Pacific/Auckland','+13:00')
  equal(await details.locator('.brief-due').innerText(),'Due between 2026-12-17 21:15:00 and 21:45:00')
  await contains(grid.locator('tr[aria-selected=true]'),'2026-12-17 21:15–21:45')
  await shot('deadlines')
  await raw('follow_up','trigger_range',id(17),'2026-12-17T08:15:00Z','2026-12-17T08:45:00Z')
  pass()

  // Hold a real list request in flight, then let it finish with an empty
  // projection. A denied or failed refresh must clear the previous inspector.
  for (const [section,field] of Object.entries({
    claims:'claims', reports:'products', previews:'previews', deadlines:'deadlines', history:'releases'
  })) {
    stage(theme + ' ' + sections[section] + ' loading, empty, denied and retry')
    await visit(section)
    const state = async (role, pattern) => {
      const message = panel.locator('.brief-state[role="' + role + '"]').filter({hasText:pattern})
      await message.waitFor()
      await contains(message,sections[section])
      equal(await grid.count(),0)
      equal(await details.count(),0)
      equal(await download.count(),0)
      equal(await button('Approve release').count(),0)
      equal(page.url(),root + '/briefs/' + section)
    }
    let resume
    data.empty = field
    data.pause = new Promise(resolve => { resume = resolve })
    try {
      await click('Refresh briefs')
      await state('status',/Loading/)
    } finally {
      resume()
      data.pause = undefined
    }
    await state('status',/No /)
    data.empty = undefined
    await refresh(section)
    data.status = 403
    await click('Refresh briefs')
    await state('alert',/do not have access/)
    data.status = 503
    await click('Refresh briefs')
    await state('alert',/could not be loaded/)
    data.status = undefined
    await refresh(section)
    pass()
  }

  stage(theme + ' stale and revoked approval')
  const {view, preview} = data
  view.claims = []
  preview.can_approve = true
  await visit('previews')
  await refresh('previews')
  await click('Review preview')
  await button('Approve release').waitFor()
  view.work_revision = String(BigInt(view.work_revision) + 1n)
  await refresh('previews')
  await button('Review preview').waitFor()
  equal(await button('Approve release').count(),0)
  equal(await button('Edit').count(),0)
  await click('Review preview')
  await button('Approve release').waitFor()
  const current = view.record
  view.record = {...current,revision:'9',digest:'8'.repeat(64)}
  await refresh('previews')
  await panel.getByText(/Preview closed/).waitFor()
  equal(await button('Approve release').count(),0)
  equal(await button('Review preview').count(),0)
  await shot('stale')
  view.record = current
  await refresh('previews')
  await click('Review preview')
  await button('Approve release').waitFor()
  preview.can_approve = false
  await refresh('previews')
  await button('Approve release').waitFor({state:'detached'})
  equal(await button('Review preview').count(),0)
  equal(data.approvals.length,0)
  pass()

  stage(theme + ' exact manual release and history')
  preview.can_approve = true
  await refresh('previews')
  await click('Review preview')
  await button('Approve release').waitFor()
  await contains(details,'2099-12-15 11:00:00 UTC','Operations lead','Portal','TXT')
  ok(await button('Copy preview version').isVisible())
  for (const digest of [preview.binding_digest,'f'.repeat(64),'9'.repeat(64)]) await chip(digest)
  await shot('preview')
  await raw(preview.version,preview.binding_digest,preview.expires_at,'f'.repeat(64),'9'.repeat(64))
  equal(data.approvals.length,0)
  await Promise.all([waitForSnapshot(),button('Approve release').dblclick()])
  await visit('history')
  await contains(details,'Approved by','Released by','Delivery','Operations lead','Available')
  await contains(details.locator('dd').filter({hasText:'Operations lead'}),'Operations lead')
  await chip(id(12))
  equal(await download.count(),1)
  equal(await download.getAttribute('href'),base + '/releases/' + id(18) + '/files/txt')
  ok(await download.evaluate(el => el.hasAttribute('download')))
  await shot('history')
  await raw(id(10),id(12),operatorId,'available',preview.version)
  await choose('Executive outbrief')
  await contains(details,'Duty manager','Unknown')
  await raw(id(8),'unknown')
  equal(await download.count(),0)
  equal(data.approvals.length,1)
  pass()

  stage(theme + ' inert text and origin isolation')
  view.claims = [{...data.claims[0],text:hostile('claim'),allowed_actions:[]}]
  // Product names are fixed. The supplied section code is the section title.
  view.products[0].sections[0].code = hostile('title')
  view.products[0].sections[0].claims[0].qualifiers = [hostile('qualifier')]
  view.releases[0].audience.handling = hostile('handling')
  view.releases[0].audience.recipients[0].display = hostile('recipient')
  data.evidenceText = hostile('citation')
  const inert = async () => {
    equal(await panel.locator('img,script,iframe,a[href*="m7-inert"]').count(),0)
    equal(await page.evaluate(() => Boolean(window.m7Executed)),false)
    equal(unexpected,0)
  }
  const literal = async (field,scope) => {
    const text = details.locator(scope + ' bdi').filter({hasText:field + ' <img'})
    await text.waitFor({state:'visible'})
    equal(await text.textContent(),hostile(field).replace('\u202e','U+202E'))
    equal(await text.getAttribute('title'),hostile(field).replace('\u202e','[U+202E]'))
    equal(await text.locator('.esc').textContent(),'U+202E')
  }
  await refresh('history')
  await literal('handling','dd')
  await literal('recipient','table.mini td')
  await literal('recipient','dd')
  await inert()
  await visit('reports')
  await literal('title','.brief-product h3')
  await literal('qualifier','.brief-paragraph .brief-copy')
  await inert()
  await visit('claims')
  await literal('claim','.brief-body .brief-copy')
  await inert()
  await click('Open evidence 1')
  await literal('citation','.brief-citation .brief-copy')
  await shot('hostile',button('Close support'))
  await inert()
  equal(page.url(),root + '/briefs/claims')
  equal(data.approvals.length,1)
  pass()

  stage(theme + ' unavailable snapshot clears history and recipient links')
  await visit('history')
  await download.waitFor()
  data.status = 404
  await click('Refresh briefs')
  await panel.getByText(/unavailable|do not have access/i).first().waitFor()
  equal(await grid.count(),0)
  equal(await details.count(),0)
  equal(await download.count(),0)
  equal(await button('Approve release').count(),0)
  ok(!(await panel.textContent()).includes(preview.binding_digest))
  equal(report.offOriginRequests,0)
  equal(unexpected,0)
  await context.close()
  pass()
}

try {
  stage('disposable Chromium')
  const {cookie,caseId} = JSON.parse(readFileSync(0,'utf8'))
  ok(/^fartex_session=[A-Za-z0-9_-]+$/.test(cookie))
  ok(/^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(caseId))
  browser = await chromium.launch({headless:true, executablePath:'/usr/bin/chromium', args:['--enable-automation',...flags]})
  const cdp = await browser.newBrowserCDPSession()
  const args = (await cdp.send('Browser.getBrowserCommandLine')).arguments
  await cdp.detach()
  ok(flags.every(flag => args.includes(flag)))
  report.chromium = browser.version()
  pass()
  for (const theme of ['light','dark']) await exercise(cookie,caseId,theme)
} catch (error) {
  // Only stage and source coordinates leave the browser lane.
  step.error = error?.name === 'TimeoutError' ? 'timeout' : 'check failed'
  step.lines = [...(error?.stack ?? '').matchAll(/\/browser\/[\w.]+\.mjs:(\d+):\d+/g)].slice(0,3).map(match => Number(match[1]))
  process.exitCode = 1
} finally {
  await browser?.close()
  report.ran = report.checks.length
  report.failed = report.checks.filter(row => row.result !== 'pass').length
  writeFileSync('/results/report.json',JSON.stringify(report,null,2) + '\n',{flag:'wx',mode:0o600})
  console.log(JSON.stringify(report))
}
