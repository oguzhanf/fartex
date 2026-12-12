import { describe, expect, it } from "vitest";
import { filterItems, GROUP_ORDER, type PaletteItem } from "./palette";

const run = () => {};
const item = (id: string, group: PaletteItem["group"], title: string, keywords: string[] = []): PaletteItem => ({
  id,
  group,
  title,
  keywords,
  run,
});

const ITEMS: PaletteItem[] = [
  item("go-cases", "Go to", "Case list"),
  item("go-ws", "Go to", "Workspace"),
  item("act-collect", "Actions", "Collect from an endpoint"),
  item("act-add", "Actions", "Add evidence"),
  item("case-1", "Cases", "C-0001 Phishing on finance", ["c-0001"]),
  item("ev-1", "Evidence", "mail-headers.txt", ["ab12cd34ef56" + "0".repeat(52)]),
  item("ev-2", "Evidence", "evil‮txt.exe", ["ff00" + "1".repeat(60)]),
  item("ep-1", "Endpoints", "FIN-WS-04", ["windows"]),
];

describe("filterItems", () => {
  it("shows everything in group order when the query is empty", () => {
    const out = filterItems(ITEMS, "");
    expect(out.map((i) => i.id)).toEqual(["go-cases", "go-ws", "act-collect", "act-add", "case-1", "ev-1", "ev-2", "ep-1"]);
    expect(GROUP_ORDER).toEqual(["Go to", "Actions", "Cases", "Evidence", "Endpoints"]);
  });
  it("matches a title prefix before a later word", () => {
    expect(filterItems(ITEMS, "ca").map((i) => i.id)).toEqual(["go-cases"]);
    expect(filterItems(ITEMS, "wo").map((i) => i.id)).toEqual(["go-ws"]);
  });
  it("matches a word start inside a title", () => {
    expect(filterItems(ITEMS, "endpoint").map((i) => i.id)).toEqual(["act-collect"]);
    expect(filterItems(ITEMS, "phish").map((i) => i.id)).toEqual(["case-1"]);
    expect(filterItems(ITEMS, "windows").map((i) => i.id)).toEqual(["ep-1"]);
  });
  it("finds evidence by hash prefix", () => {
    expect(filterItems(ITEMS, "ab12cd").map((i) => i.id)).toEqual(["ev-1"]);
    expect(filterItems(ITEMS, "ff00").map((i) => i.id)).toEqual(["ev-2"]);
  });
  it("does not match the middle of a hash", () => {
    expect(filterItems(ITEMS, "cd34ef")).toEqual([]);
  });
  it("ignores case and surrounding spaces", () => {
    expect(filterItems(ITEMS, "  WORKSPACE ").map((i) => i.id)).toEqual(["go-ws"]);
  });
  it("needs every word to match", () => {
    expect(filterItems(ITEMS, "add ev").map((i) => i.id)).toEqual(["act-add"]);
    expect(filterItems(ITEMS, "add zzz")).toEqual([]);
  });
  it("treats the query as text, not a pattern", () => {
    expect(filterItems(ITEMS, ".*")).toEqual([]);
    expect(filterItems(ITEMS, "(")).toEqual([]);
  });
  it("limits the number of results", () => {
    const many = Array.from({ length: 200 }, (_, i) => item(`x${i}`, "Evidence", `file ${i}`));
    expect(filterItems(many, "file", 30)).toHaveLength(30);
    expect(filterItems(many, "")).toHaveLength(50);
  });
  it("keeps the order of equal matches stable", () => {
    const same = [item("a", "Evidence", "log one"), item("b", "Evidence", "log two"), item("c", "Evidence", "log three")];
    expect(filterItems(same, "log").map((i) => i.id)).toEqual(["a", "b", "c"]);
  });
});
