import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, writeFileSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { schedule, outputRoot } from './schedule.mjs'

const runs = [...schedule({mode:'benchmark',variant:'both',reps:5})]
test('isolates variants, with one warm-up per renderer, variant and label setting', () => {
  assert.equal(outputRoot('/results','both','native'),'/results/native')
  assert.equal(outputRoot('/results','overlay','overlay'),'/results')
  assert.equal(runs.length,612)
  assert.equal(new Set(runs.map(r => r.mode+'/'+r.key)).size,runs.length)
  const warm = runs.filter(r => r.warmup)
  assert.deepEqual(warm,runs.slice(0,12))
  assert.equal(new Set(warm.map(r => [r.variant,r.candidate,r.labels].join('/'))).size,12)
  for (const variant of ['native','overlay']) for (const mode of ['timing','memory']) {
    const rows = runs.filter(r => r.variant === variant && r.mode === mode && !r.warmup)
    assert.equal(rows.length,150)
    assert.deepEqual(rows.slice(0,6).map(r => r.candidate),
      ['sigma3','sigma3','sigma4','sigma4','cytoscape','cytoscape'])
    assert.deepEqual(rows.filter(r => r.rep === 2).slice(0,2).map(r => [r.candidate,r.labels]),
      [['sigma4','off'],['sigma4','on']])
  }
})

test('balances both passes at 5000, growth once, remaining 5000, growth and smaller stages', () => {
  const scored = runs.filter(r => !r.warmup)
  for (let i=0; i<scored.length; i+=24) {
    const block = scored.slice(i,i+24)
    assert.equal(new Set(block.map(r => [r.variant,r.mode,r.candidate,r.labels].join('/'))).size,24)
    assert.equal(new Set(block.map(r => [r.stage,r.size,r.view,r.rep].join('/'))).size,1)
  }
  assert.deepEqual(scored.filter((r,i) => i%24===0).slice(0,5).map(r=>[r.stage,r.size,r.view,r.rep]),[
    ['stationary',5000,'focused',1],['stationary',5000,'whole',1],['growth',500,'focused',1],
    ['stationary',5000,'focused',2],['stationary',5000,'whole',2]])
  assert.ok(scored.slice(264,360).every(r => r.stage==='growth' && r.rep>1))
  assert.ok(scored.slice(360).every(r => r.stage==='stationary' && r.size<5000))
})

test('short stills use resumable parity keys without including diagnostics or shrinking full coverage', () => {
  const short = [...schedule({variant:'native',mode:'stills'})]
  const full = [...schedule({variant:'native',mode:'parity'})]
  assert.equal(full.length,54)
  assert.equal(short.length,24)
  assert.deepEqual(short,full.filter(r=>r.mode==='parity' && r.stage==='stationary' && r.size===5000))
  assert.equal([...schedule({variant:'both',mode:'detail'})].length,12)
})

test('report isolates variants and distinguishes latency failures from missing inputs', t => {
  const out = mkdtempSync(join(tmpdir(),'s6-report-'))
  t.after(() => rmSync(out,{recursive:true,force:true}))
  writeFileSync(join(out,'environment.json'),JSON.stringify({variant:'native',inputMode:'dom'}))
  writeFileSync(join(out,'builds.json'),'[]')
  const row = runs.find(r=>r.mode==='timing' && r.variant==='native' && r.rep===1)
  const samples = Object.entries({startup:1,search:1,select:1,toggle:2,inspect:1,pan:50,wheel:10,reset:10})
    .flatMap(([kind,n])=>Array(n).fill(kind))
    .map((kind,i)=>({variant:'native',epoch:i+1,kind,at:i,ms:kind==='select'?150:1}))
  const trial = {...row,samples,inputMode:'dom',failures:['select exceeded 100ms'],
    phases:['idleBefore','motion','idleAfter'].map(phase=>({phase,intervals:[16]})),
    gestures:Array.from({length:10},()=>({events:Array.from({length:8},()=>({receipt:1,epoch:2}))}))}
  const records = [trial,{...trial,key:'off',labels:'off',gestures:[]},{...trial,key:'mixed',variant:'overlay'}]
  writeFileSync(join(out,'timing.jsonl'),records.map(r=>JSON.stringify(r)).join('\n'))
  execFileSync(process.execPath,[fileURLToPath(new URL('./report.mjs',import.meta.url)),'--out',out])
  const summary = JSON.parse(readFileSync(join(out,'summary.json')))
  assert.equal(summary.variant,'native')
  assert.equal(summary.coverage.warmup.expected,6)
  assert.equal(summary.coverage.timing.measured,1)
  assert.equal(summary.coverage.timing.failed,2)
  assert.equal(summary.coverage.timing.latencyFailed,2)
  assert.equal(summary.coverage.timing.inputIncomplete,1)
  assert.ok(summary.issues.some(s=>s.includes('variant')))
})
