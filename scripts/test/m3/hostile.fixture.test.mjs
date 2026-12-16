import test from 'node:test'
import assert from 'node:assert/strict'
import { answer, CASE_ID, makeFixture } from './hostile.fixture.mjs'
import { MUTATIONS } from './hostile.mutations.mjs'

test('extended surfaces carry distinct inert-markup and direction probes', () => {
  const fx = { ...makeFixture(), extended: true }
  const get = path => answer(fx, 'GET', '/api/v1/cases/' + CASE_ID + '/' + path).json
  const probes = [get('notes').items[0]?.text, get('reach-requests').items[0]?.reason,
    get('briefs')?.claims[0].text, fx.frame, fx.updatedEvidence?.original_name, fx.uploadName]
  for (const value of probes) {
    assert.match(value, /FXH.*\u202e.*<img/)
  }
  assert.equal(new Set(probes).size, probes.length)
  assert.match(fx.frame, /^id: \d+\nevent: evidence.added\ndata: .+\n\n$/)
  assert.ok(!JSON.stringify(get('evidence')).includes(fx.updatedEvidence.original_name))
})

test('every added surface has a targeted negative control', () => {
  const steps = MUTATIONS.flatMap(m => m.steps)
  for (const step of ['notes', 'reach', 'briefs', 'liveUpdate', 'upload', 'palette']) assert.ok(steps.includes(step), step)
})
