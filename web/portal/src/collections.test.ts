import { describe, expect, it } from "vitest";
import { createApi, type Collection, type Endpoint } from "./api";
import {
  ACTIVE_STATUSES,
  ALL_STATUSES,
  canCancel,
  collectionForEvidence,
  connectedWords,
  filterEndpoints,
  formatLimits,
  formatProgress,
  shortProgress,
  shortStatus,
  statusWords,
  unreachableLine,
} from "./collections";

const ep = (hostname: string, extra: Partial<Endpoint> = {}): Endpoint => ({
  id: `id-${hostname}`,
  hostname,
  os: "linux",
  last_seen_at: "2026-12-12T10:00:00Z",
  connected: true,
  ...extra,
});

const col = (id: string, flow_id: string | null, extra: Partial<Collection> = {}): Collection => ({
  id,
  case_id: "c1",
  endpoint_id: "e1",
  endpoint_hostname: "WS-01",
  profile: "triage-windows",
  status: "running",
  flow_id,
  requested_at: "2026-12-12T10:00:00Z",
  ...extra,
});

describe("statusWords", () => {
  it("has exactly one phrase for each API status", () => {
    expect(statusWords("queued")).toBe("Queued");
    expect(statusWords("waiting_endpoint")).toBe("Waiting for the endpoint");
    expect(statusWords("running")).toBe("Collecting");
    expect(statusWords("transferring")).toBe("Transferring files");
    expect(statusWords("done")).toBe("Done");
    expect(statusWords("partial")).toBe("Partly collected");
    expect(statusWords("failed")).toBe("Failed");
    expect(statusWords("cancelled")).toBe("Cancelled");
    expect(statusWords("expired")).toBe("Expired: the endpoint did not connect in time");
  });
  it("covers every status in the list and the phrases are all different", () => {
    expect(ALL_STATUSES).toHaveLength(9);
    const phrases = ALL_STATUSES.map(statusWords);
    expect(new Set(phrases).size).toBe(9);
  });
  it("does not invent a state: an unknown status is shown as escaped text", () => {
    expect(statusWords("paused\n")).toBe("paused[U+000A]");
    expect(statusWords("")).toBe("");
  });
});

describe("canCancel", () => {
  it("allows cancel only while the collection is active", () => {
    expect(ACTIVE_STATUSES).toEqual(["queued", "waiting_endpoint", "running", "transferring"]);
    for (const s of ACTIVE_STATUSES) expect(canCancel(s)).toBe(true);
    for (const s of ["done", "partial", "failed", "cancelled", "expired", "other"]) {
      expect(canCancel(s)).toBe(false);
    }
  });
});

describe("formatProgress", () => {
  it("shows files done of total, with bytes", () => {
    expect(formatProgress({ files_done: 14, files_total: 32, bytes_done: 220200960 })).toBe(
      "14 of 32 files, 210.0 MiB",
    );
  });
  it("uses the singular for one file", () => {
    expect(formatProgress({ files_done: 1, files_total: 1, bytes_done: 512 })).toBe(
      "1 of 1 file, 512 B",
    );
  });
  it("works when the total is not known", () => {
    expect(formatProgress({ files_done: 3, bytes_done: 2048 })).toBe("3 files, 2.0 KiB");
    expect(formatProgress({ files_done: 1 })).toBe("1 file");
  });
  it("says how many files failed", () => {
    expect(formatProgress({ files_done: 5, files_total: 8, files_failed: 3, bytes_done: 1024 })).toBe(
      "5 of 8 files, 1.0 KiB, 3 failed",
    );
  });
  it("says so when nothing is collected yet, and shows nothing without stats", () => {
    expect(formatProgress({ files_done: 0, files_total: 0, bytes_done: 0 })).toBe("No files yet");
    expect(formatProgress({ files_done: 0, files_total: 0, bytes_done: 0 }, "cancelled")).toBe("No files collected");
    expect(formatProgress({ files_done: 0, files_total: 0, bytes_done: 0 }, "failed")).toBe("No files collected");
    expect(formatProgress({ files_done: 0, files_total: 0, bytes_done: 0 }, "running")).toBe("No files yet");
    expect(formatProgress({ files_done: 10, files_total: 10, bytes_done: 4168 }, "done")).toBe("10 of 10 files, 4.1 KiB");
    expect(formatProgress(undefined)).toBe("");
    expect(formatProgress(null)).toBe("");
  });
  it("ignores values that are not counts", () => {
    expect(formatProgress({ files_done: -4, files_total: Number.NaN, bytes_done: "x" as unknown as number })).toBe(
      "No files yet",
    );
  });
});

describe("filterEndpoints", () => {
  const list = [ep("WS-Finance-01"), ep("ws-hr-02"), ep("srv-db"), ep("Build‮host")];
  it("keeps all rows for an empty or blank filter", () => {
    expect(filterEndpoints(list, "")).toHaveLength(4);
    expect(filterEndpoints(list, "   ")).toHaveLength(4);
  });
  it("matches part of the host name, ignoring case, keeping order", () => {
    expect(filterEndpoints(list, "WS-").map((e) => e.hostname)).toEqual(["WS-Finance-01", "ws-hr-02"]);
    expect(filterEndpoints(list, "DB").map((e) => e.hostname)).toEqual(["srv-db"]);
  });
  it("trims the typed text", () => {
    expect(filterEndpoints(list, "  srv ").map((e) => e.hostname)).toEqual(["srv-db"]);
  });
  it("matches the host name only, not the operating system", () => {
    expect(filterEndpoints(list, "linux")).toEqual([]);
  });
  it("treats the typed text as plain text, not a pattern", () => {
    expect(filterEndpoints(list, ".*")).toEqual([]);
    expect(filterEndpoints([ep("a.b")], "a.b")).toHaveLength(1);
  });
});

describe("connectedWords", () => {
  it("uses words, not only a colour", () => {
    expect(connectedWords(true)).toBe("Connected");
    expect(connectedWords(false)).toBe("Not connected");
  });
});

describe("unreachableLine", () => {
  it("is empty when the service is reachable or unknown", () => {
    expect(unreachableLine({ reachable: true, since: "2026-12-12T10:00:00Z" })).toBeNull();
    expect(unreachableLine(undefined)).toBeNull();
    expect(unreachableLine(null)).toBeNull();
  });
  it("says since when, in UTC", () => {
    expect(unreachableLine({ reachable: false, since: "2026-12-12T10:05:09Z" })).toBe(
      "Collection service is not reachable since 2026-12-12 10:05:09 UTC.",
    );
  });
  it("still says it when the time is missing", () => {
    expect(unreachableLine({ reachable: false })).toBe("Collection service is not reachable.");
    expect(unreachableLine({ reachable: false, since: "" })).toBe("Collection service is not reachable.");
  });
  it("shows an unreadable time as escaped text", () => {
    expect(unreachableLine({ reachable: false, since: "soon\n" })).toBe(
      "Collection service is not reachable since soon[U+000A].",
    );
  });
});

describe("collectionForEvidence", () => {
  const cols = [col("a", "F.AAA"), col("b", "F.BBB"), col("c", null)];
  it("finds the collection whose flow id the evidence names", () => {
    const src = { collector: "velociraptor", flow_id: "F.BBB", original_path: "/etc/passwd" };
    expect(collectionForEvidence(src, cols)?.id).toBe("b");
  });
  it("finds nothing for a source without a matching flow id", () => {
    expect(collectionForEvidence({ flow_id: "F.ZZZ" }, cols)).toBeUndefined();
    expect(collectionForEvidence({ other: 1 }, cols)).toBeUndefined();
    expect(collectionForEvidence({ flow_id: "" }, [col("x", "")])).toBeUndefined();
  });
  it("never matches a collection that has no flow id yet", () => {
    expect(collectionForEvidence({ flow_id: null }, cols)).toBeUndefined();
  });
  it("copes with sources that are not objects", () => {
    for (const s of [null, undefined, "F.AAA", 7, ["F.AAA"], { flow_id: 5 }]) {
      expect(collectionForEvidence(s, cols)).toBeUndefined();
    }
  });
  it("does not read a host-supplied name such as __proto__ as a match", () => {
    expect(collectionForEvidence(JSON.parse('{"__proto__":{"flow_id":"F.AAA"}}'), cols)).toBeUndefined();
  });
});

describe("formatLimits", () => {
  it("states time, size and CPU limits", () => {
    expect(formatLimits({ timeout_seconds: 900, max_bytes: 1073741824, cpu_percent: 25 })).toBe(
      "Stops after 900 s, up to 1.0 GiB, 25% CPU",
    );
  });
  it("skips what is missing", () => {
    expect(formatLimits({ max_bytes: 2048 })).toBe("Up to 2.0 KiB");
    expect(formatLimits(undefined)).toBe("");
  });
});

describe("api client for collections", () => {
  function setup(status: number, body?: unknown) {
    const calls: { url: string; init: RequestInit }[] = [];
    const fetchFn = (async (url: string, init: RequestInit = {}) => {
      calls.push({ url, init });
      return new Response(body === undefined ? null : JSON.stringify(body), {
        status,
        headers: body === undefined ? {} : { "Content-Type": "application/json" },
      });
    }) as unknown as typeof fetch;
    return { calls, api: createApi({ fetchFn }) };
  }

  it("lists endpoints with the collector state", async () => {
    const body = { items: [ep("a")], collector: { reachable: false, since: "2026-12-12T10:00:00Z" } };
    const { api, calls } = setup(200, body);
    const r = await api.listEndpoints();
    expect(calls[0].url).toBe("/api/v1/endpoints");
    expect(r.items[0].hostname).toBe("a");
    expect(r.collector?.reachable).toBe(false);
  });

  it("lists profiles", async () => {
    const { api, calls } = setup(200, { items: [{ id: "triage-linux", title: "Linux triage", description: "d" }] });
    const r = await api.listProfiles();
    expect(calls[0].url).toBe("/api/v1/collection-profiles");
    expect(r[0].id).toBe("triage-linux");
  });

  it("lists the collections of a case, escaping the case id", async () => {
    const { api, calls } = setup(200, { items: [] });
    await api.listCollections("a/b");
    expect(calls[0].url).toBe("/api/v1/cases/a%2Fb/collections");
  });

  it("starts a collection with a POST and the request header", async () => {
    const { api, calls } = setup(201, col("n", null));
    await api.startCollection("c1", "e1", "triage-linux");
    expect(calls[0].url).toBe("/api/v1/cases/c1/collections");
    expect(calls[0].init.method).toBe("POST");
    expect((calls[0].init.headers as Record<string, string>)["X-Fartex-Request"]).toBe("1");
    expect(calls[0].init.body).toBe(JSON.stringify({ endpoint_id: "e1", profile: "triage-linux" }));
  });

  it("cancels with a POST, and accepts an empty answer", async () => {
    const { api, calls } = setup(204);
    await api.cancelCollection("x/1");
    expect(calls[0].url).toBe("/api/v1/collections/x%2F1/cancel");
    expect(calls[0].init.method).toBe("POST");
    expect((calls[0].init.headers as Record<string, string>)["X-Fartex-Request"]).toBe("1");
  });

  it("passes the server's plain message for a 400", async () => {
    const { api } = setup(400, { error: "bad_profile", message: "That profile does not exist." });
    await expect(api.startCollection("c1", "e1", "nope")).rejects.toMatchObject({
      status: 400,
      message: "That profile does not exist.",
    });
  });
});

describe("shortStatus and shortProgress", () => {
  it("gives a one-word state, and escapes one it does not know", () => {
    expect(shortStatus("transferring")).toBe("Transferring");
    expect(shortStatus("waiting_endpoint")).toBe("Waiting");
    expect(shortStatus("x‮y")).toBe("x[U+202E]y");
  });
  it("tells the progress in few words", () => {
    expect(shortProgress({ files_done: 4, files_total: 9, bytes_done: 1 }, "transferring")).toBe("4 of 9 files");
    expect(shortProgress({ files_done: 20, files_total: 20, bytes_done: 1 }, "done")).toBe("20 files");
    expect(shortProgress({ files_done: 1, files_total: 1, bytes_done: 1 }, "done")).toBe("1 file");
    expect(shortProgress({ files_done: 3, bytes_done: 1 }, "running")).toBe("3 files");
    expect(shortProgress(undefined, "queued")).toBe("");
    expect(shortProgress({ bytes_done: 0 }, "queued")).toBe("");
  });
});
