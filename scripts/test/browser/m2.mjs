// Only called inside the isolated fixture kit. Use the same registration
// operations as scripts/test/m2/ssh_search.py, with a separate reviewer.
import { ok } from 'node:assert/strict'
import { setTimeout as delay } from 'node:timers/promises'

export async function prepareM2({cookie, reviewerCookie, ssh}, origin, requestPartial) {
  ok(origin === 'http://127.0.0.1:7780' && cookie && reviewerCookie && cookie !== reviewerCookie)
  ok(ssh && /^fxbr-ssh-[a-f0-9]{10}$/.test(ssh.name) && /^SHA256:[A-Za-z0-9+/]{43}$/.test(ssh.peer))
  ok(Number.isSafeInteger(ssh.revision) && ssh.revision > 0)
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
  const ids = {}
  const created = {}
  const partialSource = 'fxm2-linux-fixture-v1'
  const limits = {requests:4, pages:3, objects:3, bytes:65536, deadline_ns:30e9, concurrent:1}
  const window = {window_start:'2026-01-01T00:00:00Z', window_end:'2026-01-01T01:00:00Z'}
  for (const flow of ['stale', 'cancel', 'partial']) {
    const target = {
      id:'fixture-' + flow, revision:1, profile_id:'brokered:linux-ssh', profile_revision:1,
      operation:'ssh-fixed-reads', purpose:'investigate', source:partialSource,
      boundary:'Synthetic dispatcher', destination:ssh.name + ':22', peer:ssh.peer,
      credential_binding:ssh.name, credential_revision:ssh.revision
    }
    const scope = {target, limits, ...window, expires_at:ssh.expiry}
    const authority = {scope, owner:'Fixture owner', record:'Fixture authorization',
      identity_verified:true, retention_ns:3650*86400e9, expected_coverage:'Fixed fixture hour'}
    await api(base + '/collection-targets', 204, {authority})
    const common = {target_id:target.id, profile_id:target.profile_id}
    for (const [operator_id, right] of [[actor,'request'], [reviewer,'approve']]) {
      await api(base + '/collection-memberships', 204, {...common, operator_id, right})
    }
    const row = flow === 'partial' && requestPartial
      ? await requestPartial({caseId, ...common, ...window})
      : await api(requests, 201, {...common, ...window})
    ok(row.state === 'pending' && row.revision === 1)
    ids[flow] = row.id
    created[flow] = row.at
  }
  return {
    reviewerCookie, caseId, partialSource, ids, created,
    async approveCancel() {
      // Start the real job only once the reviewer is ready to exercise revoke.
      const approved = await api(requests + '/' + ids.cancel + '/approve', 200, {revision:1}, reviewerCookie)
      ok(approved.state === 'approved' && approved.collection_id)
      return approved
    },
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
          ok(row.evidence.length === 1 && sizeBytes === ssh.journalBytes && evidenceId)
          return {evidenceId, sizeBytes}
        }
        ok(['queued', 'running'].includes(row.job_status))
        await delay(500)
      }
      throw new Error('M2 partial collection did not produce a verified receipt within 30 seconds')
    }
  }
}
