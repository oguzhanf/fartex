// Synthetic S9 calibration only. No sessions, live records or external origins.
import { deepStrictEqual, equal, ok } from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { verifyRelease,compareDepths,retrieveFixture } from './verify-release.mjs'

const kinds = ['executive_briefing', 'scheduled_update', 'executive_outbrief', 'medium_outbrief', 'extreme_outbrief']
const digest = value => createHash('sha256').update(value).digest('hex')
const cutoff = '2026-04-02T12:00:00Z'
const hostile = '<img src="/unexpected" onerror="window.executed=true">'

// Construct hypothetical wire responses separately from the verifier's oracle.
function sample(kind) {
  const version = kind === 'scheduled_update' ? '2' : '1'
  const record = {case_id:'s9', revision:'2', digest:digest('s9-reviewed-2')}
  const claims = [['access','Access attempted','success unconfirmed'], ['scope','Partial containment','only site A']]
    .map(([id,text,qualifier]) => ({
      id, revision:'1', text, qualifiers:[qualifier], state:'accepted', certainty:'observed',
      support:[{id:id + '-log', revision:'1', digest:digest(id), kind:'evidence', locator:''}],
      contrary:[], allowed_actions:[]
    }))
  const view = {record, kind, cutoff, digest:digest(kind), template_revision:'1',
    draft_mode:'plain', sections:[{code:'status',claims}]}
  if (kind === 'scheduled_update') {
    view.update = {previous_release_id:'update-1', next_due:'2026-04-02T13:00:00Z',
      entries:[{kind:'added',after:{id:'scope',revision:'1'}}]}
  }
  const body = [kind, version, view.digest, cutoff,
    ...claims.map(c => [c.text,c.qualifiers[0],c.support[0].id].join(' | ')),
    ...(view.update ? ['update-1',view.update.next_due] : []), ''].join('\n')
  const bytes = new TextEncoder().encode(body)
  const artifact = {format:'txt',content_digest:view.digest,byte_digest:digest(bytes),size:bytes.length,renderer_revision:'1'}
  const release = {id:'issued-' + kind, version, view, artifacts:[artifact], issued_at:'2026-04-02T12:05:00Z',
    decision_id:'decision-' + kind, approver_id:'reviewer', released_by:'reviewer',
    binding_digest:digest('approved-' + kind), audience:{id:'ops',revision:'1',handling:'internal',
      channel:'portal',recipients:[{id:'reader',display:'Reader'}]}, delivery:[{recipient_id:'reader',state:'available'}]}
  const files = [{format:'txt', digest:artifact.byte_digest, bytes, release_id:release.id, version,
    recipient_id:'reader', status:200}]
  return {release,files}
}

async function scenarios({verify, compare, retrieve}) {
  const checks = []
  const samples = kinds.map(sample)
  const versions = {}
  const mutations = []
  async function reject(name, change, kind='executive_briefing') {
    const {release,files} = sample(kind)
    change(release,files,release.view.sections[0].claims[0])
    const result = await verify(release,files)
    equal(result.checks[name],false,'missed rejection: ' + name)
    ok(result.mismatches.includes(name),'missing diagnostic: ' + name)
    mutations.push(name)
  }

  checks.push('M7 five products share one reviewed record')
  for (const {release,files} of samples) {
    const result = await verify(release,files)
    deepStrictEqual(result.mismatches,[])
    deepStrictEqual(result.versions,{[release.view.kind]:release.version})
    Object.assign(versions,result.versions)
  }
  deepStrictEqual(Object.keys(versions), kinds)
  const releases = samples.map(s => s.release)
  const pairs = await compare(releases)
  deepStrictEqual(pairs,{'executive-medium':true,'executive-extreme':true,'medium-extreme':true})
  for (const [i,label] of [[2,'executive'],[3,'medium'],[4,'extreme']]) {
    const changed = structuredClone(releases)
    changed[i].view.sections[0].claims[1].qualifiers = []
    const actual = await compare(changed)
    for (const key of Object.keys(pairs)) equal(actual[key],!key.includes(label),key + ' qualifier loss')
    mutations.push('lost qualifier ' + label)
  }
  await reject('record',r => r.view.record.revision = '1')
  await reject('cutoff',r => r.view.cutoff = '2026-04-02T12:00:00+04:00')
  await reject('version',r => r.version = '01')
  await reject('baseline',r => r.view.update.previous_release_id = 'unissued','scheduled_update')
  await reject('schedule',r => r.view.update.next_due = cutoff,'scheduled_update')

  checks.push('M7 refuses stale or unsupported release')
  await reject('binding',r => r.binding_digest = digest('stale'))
  await reject('authority',r => r.approver_id = 'proposer')
  await reject('authority',r => r.released_by = 'worker')
  await reject('approval',r => r.decision_id = '')
  await reject('accepted',(_,__,c) => c.state = 'pending')
  await reject('support',(_,__,c) => c.support = [])
  await reject('support',(_,__,c) => c.support[0].revision = '2')
  await reject('claims',(_,__,c) => c.text = 'Access confirmed')
  await reject('claims',(_,__,c) => c.text = hostile)
  await reject('claims',(_,__,c) => c.qualifiers = [])
  await reject('claims',r => r.view.sections = [])
  await reject('restricted',(_,__,c) => c.support[0].locator = 'S9_PRIVATE')

  checks.push('M7 release recipients and exports are scoped')
  for (const {release,files} of samples) {
    const received = await retrieve(release,files[0],'reader')
    deepStrictEqual((await verify(release,[received])).mismatches,[])
    deepStrictEqual(await retrieve(release,files[0],'other'),{status:403})
  }
  await reject('audience',r => r.audience.recipients.push({id:'other',display:'Other'}))
  await reject('availability',r => r.delivery = [])
  await reject('receipt',(_,f) => f[0].recipient_id = 'other')
  await reject('receipt',(_,f) => f[0].release_id = 'other')
  await reject('receipt',(_,f) => f[0].status = 403)
  await reject('formats',(_,f) => f.pop())
  await reject('formats',(_,f) => f.push(f[0]))
  await reject('formats',(_,f) => f[0].format = 'pdf')
  await reject('manifest',r => r.artifacts[0].size++)
  await reject('digest',(_,f) => f[0].digest = digest('wrong'))
  await reject('digest',(_,f) => f[0].bytes[0] ^= 1)
  await reject('content',(r,f) => {
    const bytes = new TextEncoder().encode('Access confirmed')
    Object.assign(f[0],{bytes,digest:digest(bytes)})
    Object.assign(r.artifacts[0],{byte_digest:digest(bytes),size:bytes.length})
  })
  await reject('restricted',(_,f) => f[0].bytes = new TextEncoder().encode('S9_PRIVATE'))
  return {checks,versions,pairs,mutations,artifacts:samples.map(s => s.files[0].digest)}
}

async function browserScenarios(report) {
  const {chromium} = await import('playwright-core')
  const flags = ['--disable-component-update','--disable-background-networking']
  const browser = await chromium.launch({executablePath:'/usr/bin/chromium',headless:true,
    args:['--enable-automation',...flags]})
  try {
    const session = await browser.newBrowserCDPSession()
    const args = (await session.send('Browser.getBrowserCommandLine')).arguments
    await session.detach()
    ok(flags.every(flag => args.includes(flag)))
    report.chromium = browser.version()
    const context = await browser.newContext({serviceWorkers:'block',acceptDownloads:false})
    const origin = 'http://127.0.0.1:7780'
    let unexpected = 0
    let pending
    await context.route('**/*',route => {
      const url = route.request().url()
      if (url === origin + '/') return route.fulfill({contentType:'text/html',
        body:'<!doctype html><meta charset="utf-8"><pre></pre>'})
      if (pending && url === origin + pending.path) {
        const {receipt} = pending
        pending = undefined
        if (receipt.status === 403) return route.fulfill({status:403,body:''})
        const {bytes,...metadata} = receipt
        return route.fulfill({contentType:'text/plain',body:Buffer.from(bytes),
          headers:{'X-Fixture-Receipt':JSON.stringify(metadata)}})
      }
      unexpected++
      return route.abort()
    })
    const page = await context.newPage()
    await page.goto(origin + '/')
    await page.locator('pre').evaluate((node,text) => { node.textContent = text },hostile)
    equal(await page.locator('pre').textContent(),hostile)
    equal(await page.locator('img').count(),0)
    const retrieve = async (release,file,actor) => {
      const path = '/api/v1/cases/s9/briefs/releases/' + release.id + '/files/txt'
      pending = {path,receipt:retrieveFixture(release,file,actor)}
      const result = await page.evaluate(async url => {
        const response = await fetch(url,{cache:'no-store'})
        const bytes = new Uint8Array(await response.arrayBuffer())
        if (!response.ok && !bytes.length) return {status:response.status}
        document.querySelector('pre').textContent = new TextDecoder('utf-8',{fatal:true}).decode(bytes)
        return {...JSON.parse(response.headers.get('X-Fixture-Receipt')),status:response.status,bytes:[...bytes]}
      },path)
      equal(pending,undefined)
      if (result.bytes) {
        result.bytes = Uint8Array.from(result.bytes)
        equal(await page.locator('pre').textContent(),new TextDecoder().decode(file.bytes))
      }
      return result
    }
    const result = await scenarios({verify:verifyRelease,compare:compareDepths,retrieve})
    equal(unexpected,0)
    equal(context.pages().length,1)
    equal(page.url(),origin + '/')
    equal(await page.evaluate(() => window.executed),undefined)
    report.browser = 'synthetic document and intercepted retrieval only'
    return result
  } finally {
    await browser.close()
  }
}

// The sealed base invokes run.mjs without arguments after its startup checks.
const inside = process.argv[1] === '/tests/browser/run.mjs' && process.argv.length === 2
const mode = inside ? 'fixture' : process.argv[2]
const report = {lane:'synthetic',status:'blocked: thresholds unset',policy:'provisional, awaiting owner',
  thresholds:null,automatic_release:false,provider_calls:0,qualified:false,browser:'skipped',
  open:['owner thresholds','independent review','portal integration','live M6 exit','model qualification']}
try {
  if ((!inside && process.argv.length !== 3) || !['fixture-node','fixture'].includes(mode) ||
      'FXM7_CASE_REF' in process.env || 'FXM7_PORTAL_URL' in process.env) {
    throw new Error('refusing live or unknown lane')
  }
  if (readFileSync('/sys/class/net/lo/operstate','utf8').trim() === 'down' ||
      readFileSync('/proc/net/dev','utf8').split('\n').slice(2).some(row => row.trim() && !/^\s*lo:/.test(row))) {
    throw new Error('expected isolated network namespace')
  }
  if (mode === 'fixture-node') report.open.push('sealed Chromium')
  report.observations = mode === 'fixture-node'
    ? await scenarios({verify:verifyRelease,compare:compareDepths,retrieve:retrieveFixture})
    : await browserScenarios(report)
} catch (err) {
  process.exitCode = 1
  report.error = err.code === 'ERR_ASSERTION' ? err.message.split('\n')[0] :
    ['refusing live or unknown lane','expected isolated network namespace'].includes(err.message)
      ? err.message : 'fixture incomplete'
}
console.log(JSON.stringify(report))
