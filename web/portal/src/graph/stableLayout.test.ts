import { expect, it } from "vitest";
import type { GraphDocNode } from "../api";
import type { GraphAssertion } from "../graphApi";
import { placeStableNodes, type SlotMap } from "./stableLayout";

const kinds = ["endpoint", "collection", "evidence", "finding", "entity"] as const;
const node = (id: string, kind: GraphDocNode["kind"] = "entity"): GraphDocNode => ({ id, kind, label: id });
function link(sourceId: string, targetId: string): GraphAssertion {
  return {
    id: sourceId + ":" + targetId, sourceId, targetId, predicate: "started", label: "started",
    certainty: "observed", review: "unreviewed", revision: "1", recordedAt: "",
    evidence: [], reason: null,
    time: { claimed: "", zone: "", basis: "", bestUtc: null, earliestUtc: null,
      latestUtc: null, observedAt: "", ingestedAt: "", precisionNs: "0" },
  };
}

function retained(before: SlotMap, after: SlotMap) {
  for (const [id, slot] of before) {
    const next = after.get(id);
    if (slot.col !== next?.col || slot.row !== next.row) throw new Error("Moved or lost " + id);
  }
}

it("keeps each existing coordinate across live growth", () => {
  const nodes = Array.from({ length: 5000 }, (_, i) => node(String(i).padStart(4, "0"), kinds[i % 5]));
  const edges = nodes.slice(1).map(n => link("0000", n.id));
  const start = performance.now();
  const full = placeStableNodes(nodes, edges, new Map());
  const elapsed = performance.now() - start;
  console.info("5,000 nodes, cold placement (ms)", elapsed);
  expect(elapsed).toBeLessThan(10000);
  expect(full.size).toBe(5000);
  expect(new Set([...full.values()].map(s => s.col + ":" + s.row)).size).toBe(5000);
  expect(new Set([...full.values()].map(s => s.col)).size).toBe(5);
  expect(full.get("4999")!.row).toBeGreaterThan(16);
  const shuffle = <T,>(a: T[]) => a.map((_, i) => a[(i * 37) % a.length]);
  retained(full, placeStableNodes(shuffle(nodes), shuffle(edges), new Map()));

  let prior: SlotMap = new Map();
  for (let size = 500; size <= nodes.length; size += 250) {
    const next = placeStableNodes(nodes.slice(0, size), edges.slice(0, size - 1), prior);
    retained(prior, next);
    expect(prior.size).toBe(size === 500 ? 0 : size - 250);
    prior = next;
  }
  retained(full, prior);
  const pinned = new Map(prior).set("0001", { col: 1, row: 6000.5 });
  const filtered = placeStableNodes([nodes[0]], [], pinned);
  const folded = placeStableNodes([nodes[0], node("group")], [link("group", "0000")], filtered);
  retained(pinned, filtered);
  retained(pinned, folded);
  expect(folded.size).toBe(5001);
  expect(new Set([...folded.values()].map(s => s.col + ":" + s.row)).size).toBe(5001);
  const reconnect = placeStableNodes([...nodes].reverse(), edges, new Map(folded));
  retained(folded, reconnect);
  retained(reconnect, placeStableNodes([...nodes, node("new")], edges, reconnect));
}, 30000);

it("uses the closest free row by a deterministic placed neighbour, including fractional pins", () => {
  const prior = new Map([["a", { col: 1, row: 70 }], ["b", { col: 2, row: 3 }],
    ["pin", { col: 4, row: 70.5 }]]);
  const edges = [link("b", "x"), link("x", "a")];
  const nodes = [node("a", "collection"), node("b", "evidence"), node("x"), node("y")];
  const result = placeStableNodes(nodes, edges, prior);
  expect(result.get("x")).toEqual({ col: 4, row: 69 });
  expect(result.get("y")).toEqual({ col: 4, row: 0 });
  retained(result, placeStableNodes(nodes.reverse(), edges.reverse(), new Map([...prior].reverse())));
});
