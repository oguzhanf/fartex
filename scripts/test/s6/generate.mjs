import { pathToFileURL } from 'node:url'
import { strict as assert } from 'node:assert'

const kinds = [
  [0, 'host'], [1, 'account'], [4, 'group'], [5, 'process'], [20, 'file'], [40, 'peer'],
]

export function* workload() {
  let k = 0
  for (let update = 0, g = 0; update <= 18; update++) {
    const nodes = [], edges = []
    for (; g < 10 + 5 * update; g++) {
      const base = 50 * g
      for (let i = 0; i < 50; i++) {
        const col = kinds.findLastIndex(([first]) => i >= first)
        const [first, kind] = kinds[col]
        nodes.push({
          id: 'n-' + (base + i), label: kind[0].toUpperCase() + kind.slice(1) + ' ' + (base + i), kind,
          x: 1440 * (g % 10) + 220 * col, y: 1560 * Math.floor(g / 10) + 68 * (i - first),
        })
      }
      function edge(from, to, label) {
        const certainty = k % 10 === 0 ? 'possible' : k % 10 <= 2 ? 'inferred' : 'observed'
        edges.push({
          id: 'e-' + k, source: 'n-' + (base + from), target: 'n-' + (base + to), label,
          certainty, evidence: 'ev-' + k,
          ...(certainty === 'observed' ? {} : { reasoning: 'r-' + k, explanation: 'Synthetic relationship ' + k }),
          path: g === 1 && ((from === 0 && to === 5) || (from === 5 && to === 40) || (from === 40 && to === -50)),
        })
        k++
      }
      for (let a = 1; a <= 3; a++) {
        edge(0, a, 'has account')
        edge(a, 4, 'is member of')
      }
      for (let p = 0; p < 15; p++) {
        edge(0, 5 + p, 'runs process')
        edge(5 + p, 1 + p % 3, 'runs as')
      }
      for (let f = 0; f < 20; f++) edge(5 + f % 15, 20 + f, 'writes file')
      for (let q = 0; q < 10; q++) edge(5 + q, 40 + q, 'connects to')
      if (g > 0) edge(40, -50, 'connects to')
    }
    assert.equal(k, 67 * g - 1)
    yield { nodes, edges }
  }
}

export const canonical = () => Array.from(workload(), row => JSON.stringify(row) + '\n').join('')
if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) process.stdout.write(canonical())

export const extra = {
  nodes: [
    { id:'n-5000', label:'Host <A> & "B"', kind:'host', x:1020, y:1490 },
    { id:'n-5001', label:'Account > C', kind:'account', x:1540, y:1490 },
  ],
  edges: [0,1].map(i => ({
    id:'e-' + (6699 + i), source:'n-5000', target:'n-5001',
    label:i ? 'has <account>' : 'owns & uses', certainty:'observed', evidence:'ev-' + (6699 + i),
    path:false, earliest:100 + i, latest:110 + i,
  })),
}
