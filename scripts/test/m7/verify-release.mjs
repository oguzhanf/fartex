// Closed synthetic S9 oracle. Never infer the expected authority, text or
// artifact digest from a received release. These IDs have no live meaning.
import { createHash } from 'node:crypto'
import { isDeepStrictEqual as same } from 'node:util'

const sha = data => createHash('sha256').update(data).digest('hex')
const record = {case_id:'s9', revision:'2', digest:sha('s9-reviewed-2')}
const cutoff = '2026-04-02T12:00:00Z'
const versions = new Map([
  ['executive_briefing','1'], ['scheduled_update','2'], ['executive_outbrief','1'],
  ['medium_outbrief','1'], ['extreme_outbrief','1']
])
const reviewed = [
  {id:'access',text:'Access attempted',qualifiers:['success unconfirmed']},
  {id:'scope',text:'Partial containment',qualifiers:['only site A']}
]
const audience = {id:'ops',revision:'1',handling:'internal',channel:'portal',
  recipients:[{id:'reader',display:'Reader'}]}
const delta = [{kind:'added',after:{id:'scope',revision:'1'}}]
const next = '2026-04-02T13:00:00Z'

export async function verifyRelease(release, files) {
  const view = release?.view
  const kind = view?.kind
  const version = versions.get(kind)
  const scheduled = kind === 'scheduled_update'
  const productDigest = version && sha(kind)
  const expected = [kind,version,productDigest,cutoff,
    'Access attempted | success unconfirmed | access-log',
    'Partial containment | only site A | scope-log',
    ...(scheduled ? ['update-1',next] : []),''].join('\n')
  const expectedDigest = sha(expected)
  const section = view?.sections?.[0]
  const claims = section?.claims
  const everyClaim = predicate => Array.isArray(claims) && claims.length === reviewed.length &&
    reviewed.every((oracle,i) => claims[i] && predicate(claims[i],oracle))
  const file = files?.[0]
  const artifact = release?.artifacts?.[0]
  const bytes = file?.bytes instanceof Uint8Array ? Buffer.from(file.bytes) : null
  const checks = {
    record:same(view?.record,record),
    cutoff:view?.cutoff === cutoff,
    version:!!version && release.version === version && release.id === 'issued-' + kind,
    baseline:scheduled ? view.update?.previous_release_id === 'update-1' &&
      same(view.update.entries,delta) : view?.update === undefined,
    schedule:!scheduled || view.update?.next_due === next,
    binding:release?.binding_digest === sha('approved-' + kind) && view?.digest === productDigest &&
      view?.template_revision === '1' && view.draft_mode === 'plain',
    authority:release?.approver_id === 'reviewer' && release.released_by === 'reviewer',
    approval:release?.decision_id === 'decision-' + kind && release.issued_at === '2026-04-02T12:05:00Z',
    accepted:everyClaim(c => c.state === 'accepted'),
    support:everyClaim((c,oracle) => same(c.support,[{kind:'evidence',id:oracle.id + '-log',
      revision:'1',digest:sha(oracle.id),locator:''}]) && same(c.contrary,[])),
    claims:Array.isArray(view?.sections) && view.sections.length === 1 && section?.code === 'status' &&
      everyClaim(({id,text,qualifiers,revision,certainty,judgement_id},oracle) =>
        same({id,text,qualifiers},oracle) && revision === '1' && certainty === 'observed' && judgement_id === undefined),
    restricted:!JSON.stringify(release ?? {}).includes('S9_PRIVATE') && !!bytes && !bytes.includes('S9_PRIVATE'),
    audience:same(release?.audience,audience),
    availability:same(release?.delivery,[{recipient_id:'reader',state:'available'}]),
    receipt:file?.status === 200 && file.recipient_id === 'reader' &&
      file.release_id === 'issued-' + kind && file.version === version,
    formats:Array.isArray(files) && files.length === 1 && file?.format === 'txt' &&
      Array.isArray(release?.artifacts) && release.artifacts.length === 1 && artifact?.format === 'txt',
    manifest:same(artifact,{format:'txt',renderer_revision:'1',content_digest:productDigest,
      size:Buffer.byteLength(expected),byte_digest:expectedDigest}),
    digest:!!bytes && sha(bytes) === expectedDigest && file.digest === expectedDigest &&
      artifact?.byte_digest === expectedDigest,
    content:!!bytes && bytes.equals(Buffer.from(expected))
  }
  return {checks,mismatches:Object.keys(checks).filter(key => !checks[key]),
    versions:version ? {[kind]:release.version} : {}}
}

export function compareDepths(releases) {
  const select = depth => {
    const rows = releases.filter(r => r.view.kind === depth + '_outbrief')
    if (rows.length !== 1) return
    const {record,cutoff,sections} = rows[0].view
    if (sections?.[0]?.claims?.length) return {record,cutoff,sections}
  }
  const [executive,medium,extreme] = ['executive','medium','extreme'].map(select)
  const pair = (a,b) => !!a && !!b && same(a,b)
  return {'executive-medium':pair(executive,medium),'executive-extreme':pair(executive,extreme),
    'medium-extreme':pair(medium,extreme)}
}

// In-process stand-in for the fixture's scoped retrieval endpoint.
export function retrieveFixture(release,file,actor) {
  if (actor !== 'reader' || !same(release.audience,audience) ||
      file.release_id !== release.id || file.recipient_id !== actor) return {status:403}
  return structuredClone(file)
}
