import { execFileSync } from 'node:child_process'
import { readFileSync, writeFileSync } from 'node:fs'
import { ok } from 'node:assert/strict'

const [action, dir, arg] = process.argv.slice(2)
const mode = action==='verify-results' ? arg : action
// Only the keywords in the bundled manifest contract are needed here.
// The Go checker additionally verifies custody IDs and interval semantics.
function validate(value, rule, defs) {
  if (rule.$ref) return validate(value,defs[rule.$ref.split('/').at(-1)],defs)
  if (rule.enum) ok(rule.enum.includes(value))
  if (!rule.type) return
  const type=value===null?'null':Array.isArray(value)?'array':Number.isSafeInteger(value)?'integer':typeof value
  ok([rule.type].flat().includes(type))
  if (type==='object') {
    ok(rule.required.every(k=>Object.hasOwn(value,k)))
    for (const [k,v] of Object.entries(value)) {
      ok(Object.hasOwn(rule.properties,k))
      validate(v,rule.properties[k],defs)
    }
  } else if (type==='array') {
    ok(value.length >= (rule.minItems??0))
    if (rule.uniqueItems) ok(new Set(value).size===value.length)
    for (const item of value) validate(item,rule.items,defs)
  } else if (type==='integer') ok(value>=rule.minimum)
  else if (type==='string') {
    ok(value.length >= (rule.minLength??0))
    if (rule.pattern) ok(new RegExp(rule.pattern).test(value))
    if (rule.format==='date-time') ok(Number.isFinite(Date.parse(value)))
  }
}
try {
  ok(['synthetic','replay','live'].includes(mode))
  execFileSync('/check',['receipt',mode],{stdio:'ignore'})
  const t=JSON.parse(readFileSync('/input/ground-truth.json'))
  const schema=JSON.parse(readFileSync('/tests/ground-truth.schema.json'))
  validate(t,schema,schema.$defs)
  ok(t.Mode===mode && t.Case===process.env.FXM3_CASE && t.Required.length>0 &&
    t.Required.length===t.Sources.length && Array.isArray(t.Detections))
  if (action==='verify-results') {
    const read=name=>JSON.parse(readFileSync(dir+'/'+name+'.json'))
    const r=read('reconciliation'), p=read('pressure')
    ok(r.mode===mode && r.case===t.Case && r.status==='pass' && r.upstreamVisits===0 &&
       r.sources.length===t.Required.length && r.events===t.Sources.reduce((n,s)=>n+s.Rows.length,0) &&
       r.detections===t.Detections.length)
    ok(p.mode===mode && p.fixture==='synthetic' && p.status==='pass')
    for (const [key,value] of Object.entries({pilot:4,burst:48,peak_queued:8,deferred:40,
      accepted:52,processed:52,failed:0,rejected:0,visible:52})) ok(p.counts[key]===value)
    ok(p.counts.pilot_ms>0 && p.counts.burst_ms>0)
    // No browser runner is qualified yet. Never import untrusted pass files.
    const result={mode,case:t.Case,status:'incomplete',milestone:false,receipt:'pass',
      reconciliation:'pass',search:r.events,custody:r.sources.length,detections:r.detections,
      chronology:r.events,unknownTime:r.unknownTime,strictPairs:r.strictPairs,
      pressure:p.counts,hostileBrowser:'skip',chronologyBrowser:'skip',
      paintTimings:'skip',arm64:'skip',grants:r.grants}
    writeFileSync(dir+'/status.json',JSON.stringify(result))
    console.log(JSON.stringify(result))
    process.exitCode=3
  } else console.log('mode='+mode+' receipt=pass')
} catch {
  console.error('mode='+mode+' receipt or results rejected')
  process.exitCode=1
}
