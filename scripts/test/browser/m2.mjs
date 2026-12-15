// Only called inside the isolated fixture kit. Use the same registration
// operations as scripts/test/m2/driver.py, with a separate reviewer.
import { ok } from 'node:assert/strict'
import { setTimeout as delay } from 'node:timers/promises'

export async function prepareM2({cookie, reviewerCookie}, origin) {
  ok(origin === 'http://127.0.0.1:7780' && cookie && reviewerCookie && cookie !== reviewerCookie)
  const api = async (path, status, body, session = cookie) => {
    const response = await fetch(origin + '/api/v1' + path, {
      method: body ? 'POST' : 'GET',
      headers: {Cookie: session, Origin: origin, 'X-Fartex-Request': '1',
        ...(body && {'Content-Type':'application/json'})},
      body: JSON.stringify(body), redirect: 'error', signal: AbortSignal.timeout(10000)
    })
    if (response.status !== status) throw new Error('M2 fixture ' + path.split('/').pop() + ' HTTP ' + response.status)
    if (status !== 204) return response.json()
  }
  const actor = (await api('/session', 200)).operator.id
  const reviewer = (await api('/session', 200, undefined, reviewerCookie)).operator.id
  ok(actor && reviewer && actor !== reviewer)
  const {id:caseId} = await api('/cases', 201, {title:'Synthetic collection review'})
  const base = '/cases/' + caseId
  const requests = base + '/reach-requests'
  await api(base + '/collection-registration', 204, {})
  const now = Date.now()
  const stamp = seconds => new Date(now + seconds * 1000).toISOString()
  const ids = {}
  for (const flow of ['stale', 'cancel', 'partial']) {
    const target = {
      id:'fixture-' + flow, revision:1, profile_id:'brokered:fixture-logs', profile_revision:1,
      operation:'read', purpose:'investigate', source:'Synthetic ' + flow, boundary:'Fixture stream',
      destination:'collection.invalid', peer:'fixture-peer', credential_binding:'fixture-binding',
      credential_revision:1
    }
    const limits = {requests:2, pages:2, objects:2, bytes:4096, deadline_ns:1e9, concurrent:1}
    const scope = {target, limits, window_start:stamp(-3600), window_end:stamp(-60), expires_at:stamp(3600)}
    const authority = {scope, owner:'Fixture owner', record:'Fixture authorization',
      identity_verified:true, retention_ns:86400e9, expected_coverage:'Fixture records'}
    await api(base + '/collection-targets', 204, {authority})
    const common = {target_id:target.id, profile_id:target.profile_id}
    for (const [operator_id, right] of [[actor,'request'], [reviewer,'approve']]) {
      await api(base + '/collection-memberships', 204, {...common, operator_id, right})
    }
    const row = await api(requests, 201, {...common, window_start:stamp(-1800), window_end:stamp(-300)})
    ok(row.state === 'pending' && row.revision === 1)
    ids[flow] = row.id
    if (flow === 'cancel') {
      const approved = await api(requests + '/' + row.id + '/approve', 200, {revision:row.revision}, reviewerCookie)
      ok(approved.state === 'approved' && approved.collection_id)
    }
  }
  return {
    reviewerCookie, caseId,
    async invalidate() {
      // A concurrent decision invalidates the open preview on the server.
      const denied = await api(requests + '/' + ids.stale + '/deny', 200, {}, reviewerCookie)
      ok(denied.state === 'denied')
    },
    async finishPartial(observeStatus) {
      // A queued job (including a disabled broker) can never supply a receipt.
      const deadline = Date.now() + 30000
      while (Date.now() < deadline) {
        const row = (await api(requests, 200)).items.find(item => item.id === ids.partial)
        observeStatus(row?.job_status)
        ok(row?.state === 'approved' && row.collection_id)
        if (row.job_status === 'done') {
          ok(row.coverage?.state === 'partial' && row.evidence.length > 0)
          const {id:evidenceId, size_bytes:sizeBytes} = row.evidence[0]
          return {evidenceId, sizeBytes}
        }
        ok(['queued', 'running'].includes(row.job_status))
        await delay(500)
      }
      throw new Error('M2 partial collection did not produce a verified receipt within 30 seconds')
    }
  }
}
