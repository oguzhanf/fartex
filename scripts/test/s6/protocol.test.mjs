import test from 'node:test'
import assert from 'node:assert/strict'
import { gesturePlan, correlateInput } from './protocol.mjs'

test('independent deadlines, alternating endpoints and wheel signs, unique IDs', () => {
  const [first, second] = gesturePlan(1280, 800, 2, 10000)
  assert.deepEqual(first.events.map(e => e.due), [10500,10540,10580,10620,10660,10700,10705,10710])
  assert.deepEqual(second.events.map(e => e.due), first.events.map(e => e.due+1000))
  assert.deepEqual(first.events.map(e => Math.round(e.x)), [640,666,691,717,742,768,768,768])
  assert.deepEqual(second.events.map(e => Math.round(e.y)), [440,432,424,416,408,400,400,400])
  assert.equal(first.events[7].deltaY, 120)
  assert.equal(second.events[7].deltaY, -120)
  assert.deepEqual([...first.events,...second.events].map(e => e.inputId), Array.from({length:16},(_,i) => i+1))
})

function fixture() {
  const gestures = gesturePlan(1280,800,1,0)
  const types = ['pointerdown',...Array(5).fill('pointermove'),'pointerup','wheel']
  const receipts = gestures[0].events.map((e,i) => {
    e.actual = e.due+3
    return {gesture:1,inputId:e.inputId,type:types[i],x:e.x,y:e.y,deltaY:e.deltaY,at:1000+e.due+200}
  })
  const renders = receipts.filter(r => ['pointermove','wheel'].includes(r.type)).map((r,i) =>
    ({inputId:r.inputId,kind:r.type === 'wheel' ? 'wheel' : 'pan',epoch:i+2,at:r.at+20,done:r.at+400}))
  return {row:{gestures,receipts,inputMode:'dom',failures:[]},renders}
}

test('late receipts and completion remain matched by ID without a time cutoff', () => {
  const {row,renders} = fixture()
  correlateInput(row,renders,1000)
  assert.deepEqual(row.failures,[])
  const wheel = row.gestures[0].events.at(-1)
  assert.equal(wheel.receiptLate,200)
  assert.equal(wheel.dispatchToRender,597)
  assert.equal(wheel.epoch,7)
})

test('missing, duplicated, misrouted or reordered inputs and epochs fail closed', () => {
  for (const breakTrace of [
    (row) => row.receipts.splice(2,1),
    (row) => row.receipts.push(row.receipts[1]),
    (row) => row.receipts.reverse(),
    (row) => row.receipts[7].deltaY *= -1,
    (_,renders) => renders.pop(),
    (_,renders) => renders[1].inputId = renders[0].inputId,
    (_,renders) => renders[1].epoch = renders[0].epoch,
    (_,renders) => renders[0].kind = 'wheel',
    (_,renders) => renders[2].done = NaN,
  ]) {
    const {row,renders} = fixture()
    breakTrace(row,renders)
    correlateInput(row,renders,1000)
    assert.ok(row.failures.length, String(breakTrace))
  }
})

test('CDP diagnostic keeps a coalesced gap and matches subsequent receipt IDs', () => {
  const {row,renders} = fixture()
  row.inputMode = 'cdp'
  row.receipts.splice(1,1)
  renders.shift()
  for (const r of [...row.receipts,...renders]) r.inputId--
  correlateInput(row,renders,1000)
  assert.ok(row.failures.length)
  assert.equal(row.gestures[0].events[1].receipt,undefined)
  assert.equal(row.gestures[0].events[2].epoch,3)
})
