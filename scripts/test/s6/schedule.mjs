import assert from 'node:assert/strict'

export const candidates = ['sigma3','sigma4','cytoscape']
export const variants = choice => choice === 'both' ? ['overlay','native'] : [choice]
export const outputRoot = (root,choice,variant) => choice === 'both' ? root+'/'+variant : root

export function* schedule({mode='all',variant='overlay',all=candidates,reps=5,warmup=false}) {
  const versions = variants(variant)
  assert(versions.every(v => ['overlay','native'].includes(v)))
  assert(all.length && all.every(c => candidates.includes(c)) && new Set(all).size === all.length)
  assert(Number.isInteger(reps) && reps > 0)
  assert(['all','benchmark','timing','memory','native','parity','stills','detail','diagnostic'].includes(mode))
  function row(mode,variant,fields) {
    return {mode,variant,...fields,key:[variant,mode,...Object.values(fields)].join('-')}
  }
  const large = [['stationary',5000,'focused'],['stationary',5000,'whole']]
  const small = [['stationary',500,'focused'],['stationary',2500,'focused']]
  const growth = [['growth',500,'focused']]
  if (mode === 'detail') {
    for (const candidate of all) for (const v of versions) for (const theme of ['dark','light'])
      yield row(mode,v,{candidate,theme,view:'detail',size:5000,labels:'on'})
    return
  }
  if (['native','parity','all','stills','diagnostic'].includes(mode)) {
    for (const v of versions) {
      if (!['stills','diagnostic'].includes(mode)) {
        if (mode !== 'native') for (const candidate of all)
          yield row('parity',v,{candidate,stage:'diagnostic',theme:'dark'})
        for (const size of [500,2500,5000])
          yield row('native',v,{candidate:'diagnostic',stage:'diagnostic',size,theme:'dark'})
      }
      if (mode === 'native') continue
      const cases = mode === 'diagnostic' ? large.slice(0,1) : mode === 'stills' ? large : [...large,...small]
      for (const [stage,size,view] of cases) for (const candidate of all)
        for (const theme of mode === 'diagnostic' ? ['dark'] : ['dark','light']) for (const labels of ['on','off'])
          yield row('parity',v,{candidate,stage,size,view,theme,labels})
    }
    if (mode !== 'all') return
  }
  const passes = ['benchmark','all'].includes(mode) ? ['timing','memory'] : [mode]
  function* cycle(rep,cases,lanes=passes) {
    const offset = Math.max(0,rep-1) % all.length
    const order = [...all.slice(offset),...all.slice(0,offset)]
    for (const [stage,size,view] of cases) for (const candidate of order)
      for (const pass of rep%2 ? lanes : [...lanes].reverse())
        for (const v of (rep + lanes.indexOf(pass))%2 ? versions : [...versions].reverse())
          for (const labels of rep%2 ? ['on','off'] : ['off','on'])
            yield row(pass,v,{candidate,stage,size,view,theme:'dark',labels,rep,warmup:rep===0})
  }
  // One unscored trial per renderer, variant and label state, shared by both passes.
  if (passes.includes('timing') || warmup) yield* cycle(0,large.slice(0,1),passes.slice(0,1))
  for (let rep=1; rep<=reps; rep++) {
    yield* cycle(rep,large)
    if (rep===1) yield* cycle(rep,growth)
  }
  for (let rep=2; rep<=reps; rep++) yield* cycle(rep,growth)
  for (let rep=1; rep<=reps; rep++) yield* cycle(rep,small)
}
