import { describe, expect, it } from "vitest";
import { doc, entity, gedge, sampleDoc } from "../fixtures";
import { entityFacts } from "./entityFacts";

describe("entityFacts", () => {
  it("returns null for a node that is not an entity of the document", () => {
    expect(entityFacts(sampleDoc(), "entity:nope")).toBeNull();
    expect(entityFacts(sampleDoc(), "finding:f1")).toBeNull();
    expect(entityFacts(null, "entity:h1")).toBeNull();
  });

  it("gives the kind, the whole name and the times", () => {
    const f = entityFacts(sampleDoc(), "entity:p2")!;
    expect(f.kind).toBe("process");
    expect(f.display).toBe("c:\\windows\\system32\\windowspowershell\\v1.0\\powershell.exe");
    expect(f.firstSeen).toBe("2021-11-03T08:15:14Z");
    expect(f.lastSeen).toBe("2021-11-03T08:21:10Z");
    expect(f.selection).toEqual({ kind: "process", id: "p2" });
  });

  it("lists the findings that involve it, with the role, strongest first", () => {
    const d = sampleDoc();
    d.edges.push(gedge("involves", "finding:f2", "entity:a1", { role: "account" }));
    const f = entityFacts(d, "entity:a1")!;
    expect(f.findings.map((x) => x.selection)).toEqual([
      { kind: "finding", id: "f2" },
      { kind: "finding", id: "f1" },
    ]);
    expect(f.findings[0].severity).toBe("critical");
    expect(f.findings[1].role).toBe("account");
    expect(f.findings[1].title).toBe("Suspicious Service Installation Script");
  });

  it("keeps the direction of an activity edge and its details", () => {
    const d = sampleDoc();
    const p1 = entityFacts(d, "entity:p1")!;
    const started = p1.neighbours.find((n) => n.kind === "process")!;
    expect(started.dir).toBe("out");
    expect(started.word).toBe("started");
    expect(started.display).toContain("powershell.exe");
    expect(started.count).toBe(2);
    expect(started.selection).toEqual({ kind: "process", id: "p2" });

    const p2 = entityFacts(d, "entity:p2")!;
    const parent = p2.neighbours.find((n) => n.selection.id === "p1")!;
    expect(parent.dir).toBe("in");
    expect(parent.word).toBe("started");
  });

  it("reports first seen, last seen and count of an edge", () => {
    const f = entityFacts(sampleDoc(), "entity:h1")!;
    const logon = f.neighbours.find((n) => n.selection.id === "a2")!;
    expect(logon.word).toBe("logged on to");
    expect(logon.dir).toBe("in");
    expect(logon.count).toBe(3);
    expect(logon.firstSeen).toBe("2021-11-03T08:15:14Z");
    expect(logon.lastSeen).toBe("2021-11-03T08:21:10Z");
  });

  it("does not list findings or provenance as neighbours", () => {
    const f = entityFacts(sampleDoc(), "entity:h1")!;
    expect(f.neighbours.every((n) => ["host", "account", "process", "file", "address"].includes(n.kind))).toBe(true);
    expect(f.neighbours.some((n) => n.selection.id === "f1")).toBe(false);
  });

  it("skips an edge whose other end is not in the document, and an entity of an unknown kind", () => {
    const d = doc(
      [entity("a", "process", "a.exe"), entity("b", "thing", "odd"), entity("c", "file", "c.txt")],
      [gedge("wrote", "entity:a", "entity:b"), gedge("wrote", "entity:a", "entity:c"), gedge("wrote", "entity:a", "entity:gone")],
    );
    const f = entityFacts(d, "entity:a")!;
    expect(f.neighbours.map((n) => n.selection.id)).toEqual(["c"]);
    expect(entityFacts(d, "entity:b")).toBeNull();
  });

  it("states the plain notes of the attributes", () => {
    expect(entityFacts(sampleDoc(), "entity:a1")!.notes).toEqual(["built-in", "domain unknown"]);
    expect(entityFacts(sampleDoc(), "entity:h1")!.notes).toEqual([]);
  });
});
