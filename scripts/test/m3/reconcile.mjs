import { readFileSync, writeFileSync } from 'node:fs'
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { deepStrictEqual, ok } from 'node:assert/strict'

const [mode, path, out] = process.argv.slice(2)
const origin = process.env.FXM3_PORTAL_URL
const uuid = /^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/
const digest = /^[a-f0-9]{64}$/
const text = value => {
  ok(value.truncated === false && value.parts.every(p => typeof p.text === 'string'))
  return value.parts.map(p => p.text).join('')
}
const ref = r => ({CaseID:r.case_id, EvidenceID:r.evidence_id, SHA256:r.sha256,
  Size:r.size, Format:r.format, Locator:r.locator})
const row = e => ({ID:e.id, Source:text(e.source_id), Ref:ref(e.ref), Best:e.time.best_utc,
  First:e.time.earliest_utc, Last:e.time.latest_utc, Unknown:e.time.unknown})
// Preserve nanoseconds when comparing inclusive interval endpoints.
function instant(s) {
  const m = /^(.*T\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z$/.exec(s)
  return BigInt(Date.parse(m[1]+'Z'))*1000000n + BigInt((m[2]||'').padEnd(9,'0'))
}

async function run() {
  execFileSync('/check',['receipt',mode],{stdio:'ignore'})
  const t = JSON.parse(readFileSync(path))
  const url = new URL(origin)
  ok(url.origin === origin && ['https:', 'http:'].includes(url.protocol))
  ok(t.Mode === mode && uuid.test(t.Case) && t.Case === process.env.FXM3_CASE)
  const cookie = readFileSync('/session','utf8').trim()
  ok(/^fartex_session=[A-Za-z0-9_-]+$/.test(cookie))
  const base = '/cases/'+t.Case
  const times = []
  async function get(route, raw=false) {
    const start = performance.now()
    const res = await fetch(origin+'/api/v1'+route,{redirect:'error', signal:AbortSignal.timeout(30000),
      headers:{cookie,origin,'X-Fartex-Request':'1'}})
    ok(res.status===200)
    const hash = createHash('sha256'), chunks=[]
    let size=0
    for await (const chunk of res.body) {
      size+=chunk.length
      ok(size <= (raw ? 224 : 16)*1024*1024)
      if (raw) hash.update(chunk)
      else chunks.push(chunk)
    }
    times.push(Math.ceil(performance.now()-start))
    return raw ? [hash.digest('hex'),size] : JSON.parse(Buffer.concat(chunks))
  }
  async function pages(route, params, limit, detection=false) {
    const items=[], cursors=new Set()
    let first, cursor
    do {
      const query=new URLSearchParams({...params,limit})
      if (cursor) query.set('cursor',cursor)
      const page=await get(base+'/'+route+'?'+query)
      first ??= page
      ok(page.items.length<=limit && page.truncated===Boolean(page.next_cursor))
      if (!detection) {
        ok(first.snapshot_id && first.snapshot_token && page.snapshot_id===first.snapshot_id &&
          page.total_matches===first.total_matches && page.coverage.truncated===false)
        deepStrictEqual(page.coverage,first.coverage)
      }
      items.push(...page.items)
      cursor=page.next_cursor
      ok(items.length<=10000 && !cursors.has(cursor) && (!cursor || page.items.length))
      cursors.add(cursor)
    } while(cursor)
    if (!detection) ok(items.length===first.total_matches)
    return {items,coverage:first.coverage}
  }
  const events=(q={},n=100)=>pages('event-records',{include_unknown:true,...q},n)
  const progress=await get(base+'/analysis-progress')
  ok(['complete','partial'].includes(progress.state) && progress.covered>0 &&
    [progress.active,progress.pending,progress.failed,progress.deferred].every(n=>n===0))
  const timeline=await events({},mode==='synthetic'?1:100)
  const Timeline=timeline.items.map(row), Lake=[], Search=[], sources=[]
  for (const [i,r] of Timeline.entries()) {
    const p=Timeline[i-1]
    r.AfterPrevious=Boolean(p && !p.Unknown && !r.Unknown && instant(p.Last)<instant(r.First))
  }
  for (const s of t.Sources) {
    ok(uuid.test(s.Evidence) && digest.test(s.Hash))
    const root='/evidence/'+s.Evidence
    ok((await get(root+'/custody')).chain_valid===true)
    deepStrictEqual(await get(root+'/content',true),[s.Hash,s.Size])
    const {items,coverage:c}=await events({equal_field:'evidence_id',equal_value:s.Evidence})
    deepStrictEqual([c.parsed,c.fallback,c.skipped],[s.Parsed,s.Fallback,s.Skipped])
    ok(!s.Skipped || c.reason_codes.includes(s.Gap))
    for (const e of items) {
      ok(digest.test(e.id) && e.ref.evidence_id===s.Evidence)
      Search.push(row(e))
      Lake.push(row(await get(base+'/event-records/'+e.id)))
    }
    sources.push({index:sources.length,parsed:c.parsed,fallback:c.fallback,skipped:c.skipped,
      unknownCoverage:c.unknown,visible:items.length,custody:'pass'})
  }
  const c=timeline.coverage
  execFileSync('/check',['reconcile',mode],{input:JSON.stringify({Lake,Search,Timeline,
    Parsed:c.parsed,Fallback:c.fallback,Skipped:c.skipped,Reasons:c.reason_codes}),stdio:['pipe','ignore','ignore']})
  const known=Timeline.filter(r=>!r.Unknown)
  const point=known[0]?.Last ?? '2026-01-01T00:00:00Z'
  const bounded=await events({from:point,to:point,include_unknown:false})
  deepStrictEqual(bounded.items.map(e=>e.id),known.filter(r=>instant(r.First)<=instant(point) &&
    instant(r.Last)>=instant(point)).map(r=>r.ID))
  const found=[], seen=new Set()
  for (const o of (await pages('analysis-detections',{},100,true)).items) {
    ok(o.finding_id && o.occurrence_id && !seen.has(o.occurrence_id) && o.receipts.length && !o.receipts_truncated)
    seen.add(o.occurrence_id)
    for (const r of o.receipts) {
      const s=t.Sources.find(s=>s.Evidence===r.ref.evidence_id)
      ok(r.ref.case_id===t.Case && r.ref.sha256===s.Hash && r.ref.size===s.Size && r.ref.format===s.Format)
      ok(digest.test(r.event_id))
      if (r.engine==='yara-x') ok(!r.generation_id && !r.segment_id && r.file_offsets.length>0)
      else ok(r.generation_id && r.segment_id && Search.some(e=>e.ID===r.event_id &&
        e.Ref.EvidenceID===s.Evidence && e.Ref.Locator===r.ref.locator))
      found.push({Evidence:s.Evidence,Engine:r.engine,Version:r.engine_version,Rule:r.rule_id,
        Revision:r.rule_version,Digest:r.rule_digest,Authors:r.authors.map(text),
        Event:r.event_id,Locator:r.ref.locator,Offsets:r.file_offsets})
    }
  }
  const sortKey=r=>[r.Evidence,r.Engine,r.Rule,r.Event,r.Locator].join('/')
  const sort=(a,b)=>sortKey(a).localeCompare(sortKey(b))
  deepStrictEqual(found.sort(sort),t.Detections.sort(sort))
  const result={mode,case:t.Case,status:'pass',milestone:false,sources,events:Timeline.length,
    unknownTime:Timeline.length-known.length,strictPairs:Timeline.filter(r=>r.AfterPrevious).length,
    bounds:bounded.items.length,detections:found.length,requests:times.length,maxMs:Math.max(...times),
    upstreamVisits:0,grants:mode==='synthetic'?'explicit fixture processing and reader grants':'pre-provisioned'}
  writeFileSync(out+'/reconciliation.json',JSON.stringify(result),{flag:'wx',mode:0o600})
  console.log(JSON.stringify(result))
}
run().catch(()=>{console.error('mode='+mode+' reconciliation failed');process.exitCode=1})
