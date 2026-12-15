import { ok } from 'node:assert/strict'
import { readFileSync, writeFileSync } from 'node:fs'
import { setTimeout as delay } from 'node:timers/promises'

// A second animation frame follows the first paint opportunity for the new state.
// These observations do not measure display hardware or certify a deployment.
export const paint = page => page.evaluate(() => new Promise(resolve =>
  requestAnimationFrame(() => requestAnimationFrame(() => resolve(Date.now())))))
export const firstEvent = page => page.locator('.analysis-results [role=grid] tbody tr').first()

export async function openSearch(page, root) {
  await page.goto(root)
  await page.locator('#tab-timeline').click()
  await page.getByRole('separator',{name:'Resize the lower panel'}).press('End')
  await firstEvent(page).waitFor()
  await paint(page)
}

function metrics(values, targetMs) {
  const sorted = [...values].sort((a,b) => a-b)
  const percentile = p => sorted[Math.ceil(sorted.length*p)-1]
  return {targetMs, samplesMs:values, p50:percentile(.50), p95:percentile(.95), worst:sorted.at(-1)}
}

export async function analysis({page,root,fixture,stage,check,skip}) {
  const input = page.locator('.analysis-filters [name=contains]')
  const submit = page.getByRole('button',{name:'Search events',exact:true})
  const path = '/api/v1/cases/' + fixture.caseId + '/event-records'
  const eventRequest = r => new URL(r.url()).pathname === path
  const count = 5
  const opened = await check('m3-density',async row => {
    stage('1280x800 timeline presents a loaded event at the largest lower-panel height')
    await openSearch(page,root)
    row.value = await firstEvent(page).evaluate(el => {
      const box = el.getBoundingClientRect()
      const area = el.closest('.table-scroll').getBoundingClientRect()
      return {width:innerWidth,height:innerHeight,rowHeight:box.height,
        rowCapacity:Math.floor((area.bottom-box.top)/box.height),
        visible:box.top>=0 && box.bottom<=Math.min(area.bottom,innerHeight),
        overflow:document.documentElement.scrollWidth>innerWidth}
    })
    ok(row.value.visible && row.value.rowCapacity>=1 && !row.value.overflow)
    return row.value
  })
  if (!opened && !await input.isVisible()) {
    for (const name of ['input','request','pivot','stall']) skip('m3-' + name,'timeline unavailable')
  } else {
    await check('m3-input',async row => {
      stage('typed characters present at next paint opportunity within 100 ms')
      await input.fill('')
      const values = []
      for (const key of 'event') {
        await input.evaluate(el => {
          window.keyPaint = new Promise(resolve => {
            el.addEventListener('keydown',e => {
              requestAnimationFrame(() => requestAnimationFrame(() =>
                resolve({ms:performance.now()-e.timeStamp, value:el.value})))
            },{once:true})
          })
        })
        await input.press(key)
        const result = await page.evaluate(() => window.keyPaint)
        ok(result.value === 'event'.slice(0,values.length+1))
        values.push(Math.round(result.ms*10)/10)
        row.value = metrics(values,100)
      }
      ok(row.value.worst <= 100)
      return row.value
    })

    await check('m3-request',async row => {
      const values = []
      // Alternate a zero-match query and a populated query so stale results cannot pass.
      for (let i=0;i<count+1;i++) {
        const empty = i%2===0
        const term = empty ? 'fxbw_no_such_message' : ''
        await input.fill(term)
        stage('fresh successful event request and matching visible result state')
        let start
        const [response] = await Promise.all([
          page.waitForResponse(r => {
            if (!eventRequest(r.request()) || (new URL(r.url()).searchParams.get('contains') || '') !== term) return false
            start = r.request().timing().startTime
            return true
          }),
          submit.click()
        ])
        ok(response.ok() && start > 0)
        const body = await response.json()
        ok(empty ? body.items.length === 0 : body.items.length > 0)
        await page.locator('[aria-label="Event result coverage"]').filter({
          hasText:empty ? /0 of 0 events loaded/ : /[1-9]\d* of [1-9]\d* events loaded/
        }).waitFor()
        await firstEvent(page).waitFor({state:empty?'hidden':'visible'})
        await page.locator('[aria-label="Event search status"]').waitFor({state:'hidden'})
        values.push(Math.ceil(await paint(page) - start))
        row.value = metrics(values,1000)
        ok(values.at(-1)>=0)
      }
      stage('all event request-to-paint observations within 1000 ms')
      ok(row.value.worst <= 1000)
      return row.value
    })

    await check('m3-pivot',async () => {
      stage('event inspector opens the original evidence with matching SHA-256 and custody')
      await openSearch(page,root)
      await firstEvent(page).click()
      const detail = page.locator('.analysis-inspector')
      await detail.getByRole('button',{name:'Open evidence'}).waitFor()
      const digest = (await detail.innerText()).match(/SHA-256\s+([a-f0-9]{64})/i)?.[1]
      ok(digest)
      await detail.getByRole('button',{name:'Open evidence'}).click()
      await page.locator('.inspector .status-lines').waitFor()
      ok((await page.locator('.inspector').innerText()).includes(digest))
    })

    await check('m3-stall',async () => {
      stage('pending search marks stale data while case and command palette remain usable')
      await page.reload()
      await openSearch(page,root)
      let release
      const held = new Promise(resolve => {release=resolve})
      const pattern = url => url.pathname === path && url.searchParams.get('contains') === 'fxbw_stalled'
      await page.route(pattern,async route => {
        await held
        await route.continue().catch(() => {})
      })
      try {
        await input.fill('fxbw_stalled')
        await Promise.all([page.waitForRequest(r => pattern(new URL(r.url()))), submit.click()])
        await page.getByText('Showing stale results',{exact:true}).waitFor()
        await page.locator('.palette-field').click()
        await page.getByRole('dialog',{name:'Command palette'}).waitFor()
        await page.keyboard.press('Escape')
        await page.locator('#tab-evidence').click()
        await page.locator('#panel-body [aria-label="Evidence"][role=grid] tbody tr').first().waitFor()
      } finally {
        release()
        await page.unroute(pattern)
      }
    })
  }

  if (!fixture.findingTrigger) {
    skip('m3-finding','no live finding commit trigger')
    return
  }
  await check('m3-finding',async row => {
    stage('findings page ready for fixture commits')
    await page.goto(root + '/findings')
    const region = page.locator('.ws-section[aria-label="Findings"]')
    await region.locator('.table-empty, [role=grid]').first().waitFor()
    const values = []
    for (let i=1;i<=count;i++) {
      stage('fresh manual fixture finding ' + i + ' presented through live refresh')
      const finding = region.getByText('Synthetic observation ' + i,{exact:true})
      ok(await finding.count() === 0)
      writeFileSync('/results/ready-' + i,'ready\n',{flag:'wx'})
      await finding.waitFor({timeout:20000})
      const end = await paint(page)
      const file = '/results/commit-' + i
      let start
      for (let attempt=0;attempt<50 && !start;attempt++) {
        try { start = Number(readFileSync(file,'utf8').trim()) }
        catch (err) { if (err.code !== 'ENOENT') throw err }
        if (!start) await delay(100)
      }
      ok(Number.isSafeInteger(start) && start>0 && end>=start)
      values.push(end-start)
      row.value = {...metrics(values,2000),
        basis:'manual fixture, PostgreSQL commit timestamp to browser paint opportunity, provisional'}
    }
    stage('all manual finding commit-to-paint observations within 2000 ms')
    ok(row.value.worst<=2000)
    return row.value
  })
}
