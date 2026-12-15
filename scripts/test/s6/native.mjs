import { strict as assert } from 'node:assert'
import { setTimeout as sleep } from 'node:timers/promises'
import { workload } from './generate.mjs'

// Only the API boundary is synthetic. No instrumentation of the portal bundle.
const stamp = '2026-12-12T17:00:00Z'
const id = '00000000-0000-4000-8000-000000000006'
const kase = {id,ref:'C-0006',title:'S6 synthetic case',status:'open',created_by:'fixture',
  created_by_name:'Synthetic analyst',created_at:stamp,updated_at:stamp}
const routes = {
  session:{operator:{id:'fixture',name:'Synthetic analyst'},expires_at:'2099-01-01T00:00:00Z'},
  status:{version:'fixture',profile:'dev',database:'ok',schema_version:13,model:'not configured',started_at:stamp,ready:true},
  cases:{items:[kase]},
  ['cases/'+id]:kase,
  ['cases/'+id+'/detection']:{engine:null,runs:[],waiting:[]},
}

function projection(size) {
  const nodes = [], edges = []
  const kinds = { 'has account':'logged_on_to', 'runs process':'ran_on', 'runs as':'ran_as',
    'is member of':'member_of', 'writes file':'wrote', 'connects to':'connected_to' }
  for (const row of workload()) {
    for (const n of row.nodes) nodes.push({
      id:'entity:'+n.id, kind:'entity', label:n.label,
      // Activity accepts five entity kinds. Retain the synthetic group name.
      entity_kind:({peer:'address',group:'account'})[n.kind] || n.kind,
      first_seen:stamp,last_seen:stamp,
    })
    for (const e of row.edges) {
      const reverse = ['has account','runs process'].includes(e.label)
      edges.push({id:e.id, kind:kinds[e.label], source:'entity:'+(reverse ? e.target : e.source),
        target:'entity:'+(reverse ? e.source : e.target), count:1, certainty:e.certainty,
        first_seen:stamp, last_seen:stamp})
    }
    if (nodes.length === size) break
  }
  return {case_id:id,collector:{reachable:true,since:stamp},version:1,truncated:false,dropped_nodes:0,
    endpoints_outside:0,nodes,edges}
}

export async function serveFixture(page,origin,size) {
  const doc = projection(size)
  await page.route(origin+'/api/v1/**',route => {
    const name = new URL(route.request().url()).pathname.slice('/api/v1/'.length)
    if (name.endsWith('/events')) return route.fulfill({status:204})
    if (name === 'cases/'+id+'/graph') return route.fulfill({json:doc,headers:{etag:'"g1-0-1"'}})
    return route.fulfill({json:routes[name] ?? {items:[],next_cursor:null,search_capped:false}})
  })
}

export async function nativeToggle(page,origin,row,out) {
  row.shots = []
  row.native = []
  const step = name => {
    row.nativeStep = name
    console.log('native',row.size,name)
  }
  step('case')
  await page.goto(origin+'/#/cases/'+id)
  const activity = page.locator('.graph-views button').filter({hasText:'Activity'})
  step('activity')
  await activity.evaluate(button => button.click())
  step('everything')
  await page.locator('.focus-modes button').filter({hasText:'Everything'}).evaluate(button => button.click())
  const toggle = page.locator('.graph-tools .relationship-toggle')
  step('relationships')
  await page.locator('.graph .relationship-hint').waitFor({state:'attached'})
  step('fit')
  await page.getByRole('button',{name:/Fit the whole graph/}).evaluate(button => button.click())
  for (const enabled of [true,false,true]) {
    step('toggle '+enabled)
    if ((await toggle.getAttribute('aria-pressed')) !== String(enabled)) await toggle.evaluate(button => button.click())
    await sleep(500)
    assert.equal(await toggle.getAttribute('aria-pressed'),String(enabled))
    const capture = await page.evaluate(() => {
      const canvas = document.querySelector('.graph-labels')
      const ctx = canvas.getContext('2d')
      const pixels = ctx.getImageData(0,0,canvas.width,canvas.height).data
      let painted = 0
      for (let i=3; i<pixels.length; i+=4) if (pixels[i]) painted++
      return {mode:document.querySelector('.graph').dataset.mode,
        hint:{...document.querySelector('.relationship-hint').dataset}, overlayPixels:painted,
        error:document.querySelector('.graph-note[role=alert]')?.innerText}
    })
    row.native.push({enabled,...capture})
    const file = 's6-diagnostic-'+row.size+'-labels-'+(enabled?'on':'off')+'-'+row.theme+'.png'
    if (!row.shots.includes(file)) {
      await page.screenshot({path:out+'/'+file})
      row.shots.push(file)
    }
    if (capture.error) throw Error(capture.error)
  }
  if (row.native[0].hint.zoomedOut === 'true') row.failures.push('native low-zoom relationship captions suppressed')
  if (!row.native[0].overlayPixels) row.failures.push('empty native labels canvas')
  row.nativeIdEquality = 'unavailable on untouched bundle'
}
