import { describe, expect, it } from "vitest";
import { ALL_STATUSES } from "./collections";
import {
  TONES,
  TONE_GLYPH,
  caseTone,
  certaintyTone,
  collectionTone,
  custodyFileTone,
  custodyRecordTone,
  endpointTone,
  liveTone,
  modelTone,
  ringTone,
  serverTone,
  serviceTone,
  severityTone,
  uploadTone,
} from "./tone";

describe("tone glyphs", () => {
  it("gives each tone its own glyph, so colour is never the only cue", () => {
    expect(TONE_GLYPH).toEqual({
      neutral: "○",
      active: "◐",
      ok: "●",
      wait: "◔",
      bad: "▲",
      critical: "◆",
    });
    expect(new Set(Object.values(TONE_GLYPH)).size).toBe(TONES.length);
  });
});

describe("collectionTone", () => {
  it("maps every server status, and none is left to a default", () => {
    const expected: Record<string, string> = {
      queued: "neutral",
      waiting_endpoint: "wait",
      running: "active",
      transferring: "active",
      done: "ok",
      partial: "wait",
      failed: "bad",
      cancelled: "neutral",
      expired: "bad",
    };
    for (const s of ALL_STATUSES) {
      expect(collectionTone(s).tone, s).toBe(expected[s]);
    }
    expect(Object.keys(expected).sort()).toEqual([...ALL_STATUSES].sort());
  });
  it("pulses only while a collection is really running", () => {
    for (const s of ALL_STATUSES) {
      const running = s === "running" || s === "transferring";
      expect(Boolean(collectionTone(s).pulse), s).toBe(running);
    }
  });
  it("keeps the words of the API status", () => {
    expect(collectionTone("running").label).toBe("Collecting");
    expect(collectionTone("waiting_endpoint").label).toBe("Waiting for the endpoint");
  });
  it("shows an unknown status as neutral escaped text", () => {
    const t = collectionTone("odd\nstatus");
    expect(t.tone).toBe("neutral");
    expect(t.label).toBe("odd[U+000A]status");
  });
});

describe("severityTone", () => {
  it("uses the one map: info and low neutral, medium wait, high bad, critical critical", () => {
    expect(severityTone("info").tone).toBe("neutral");
    expect(severityTone("low").tone).toBe("neutral");
    expect(severityTone("medium").tone).toBe("wait");
    expect(severityTone("high").tone).toBe("bad");
    expect(severityTone("critical").tone).toBe("critical");
  });
  it("says Not rated for null and escapes an unknown value", () => {
    expect(severityTone(null)).toMatchObject({ tone: "neutral", label: "Not rated" });
    expect(severityTone(undefined).label).toBe("Not rated");
    expect(severityTone("x‮y").label).toBe("x[U+202E]y");
  });
  it("is the only place that gives the critical tone", () => {
    const all = [
      ...ALL_STATUSES.map((s) => collectionTone(s)),
      ...["open", "contained", "closed", "?"].map((s) => caseTone(s)),
      ...(["live", "connecting", "reconnecting", "offline"] as const).map((k) => liveTone(k)),
      ...["Ready", "Starting", "Cannot reach the server"].map((l) => serverTone(l as never)),
      endpointTone(true),
      endpointTone(false),
      serviceTone({ reachable: true }),
      serviceTone({ reachable: false }),
      serviceTone(null),
      modelTone("not configured"),
      modelTone("m1"),
      custodyRecordTone(true),
      custodyRecordTone(false),
      ...(["verified", "failed", "never"] as const).map((s) => custodyFileTone(s)),
      ...(["queued", "uploading", "finishing", "done", "duplicate", "failed"] as const).map((s) => uploadTone(s)),
      ...(["observed", "inferred", "possible", null] as const).map((c) => certaintyTone(c)),
    ];
    for (const t of all) expect(t.tone).not.toBe("critical");
  });
});

describe("caseTone", () => {
  it("maps case states", () => {
    expect(caseTone("open")).toMatchObject({ tone: "neutral", label: "Open" });
    expect(caseTone("contained")).toMatchObject({ tone: "ok", label: "Contained" });
    expect(caseTone("closed")).toMatchObject({ tone: "neutral", label: "Closed" });
    expect(caseTone("weird").tone).toBe("neutral");
  });
});

describe("certaintyTone", () => {
  it("shows certainty with a border style, not a new colour", () => {
    expect(certaintyTone("observed")).toMatchObject({ tone: "neutral", label: "Observed", border: "solid" });
    expect(certaintyTone("inferred")).toMatchObject({ label: "Inferred", border: "dashed" });
    expect(certaintyTone("possible")).toMatchObject({ label: "Possible", border: "dotted" });
    expect(certaintyTone(null).label).toBe("Not stated");
  });
});

describe("liveTone", () => {
  it("pulses only for a live stream", () => {
    expect(liveTone("live")).toMatchObject({ tone: "active", label: "Live", pulse: true });
    expect(liveTone("connecting").pulse).toBeFalsy();
    expect(liveTone("reconnecting")).toMatchObject({ tone: "wait", label: "Reconnecting" });
    expect(liveTone("offline")).toMatchObject({ tone: "bad", label: "Offline" });
  });
});

describe("other states", () => {
  it("maps the server state", () => {
    expect(serverTone("Ready").tone).toBe("ok");
    expect(serverTone("Starting").tone).toBe("wait");
    expect(serverTone("Cannot reach the server").tone).toBe("bad");
  });
  it("maps endpoints, the collection service and the model", () => {
    expect(endpointTone(true)).toMatchObject({ tone: "ok", label: "Connected" });
    expect(endpointTone(false)).toMatchObject({ tone: "neutral", label: "Not connected" });
    expect(serviceTone({ reachable: true }).tone).toBe("ok");
    expect(serviceTone({ reachable: false }).tone).toBe("bad");
    expect(serviceTone(undefined)).toMatchObject({ tone: "neutral", label: "Unknown" });
    expect(modelTone("not configured")).toMatchObject({ tone: "neutral", label: "Not configured" });
    expect(modelTone("claude-x").tone).toBe("ok");
  });
  it("maps custody without saying intact", () => {
    expect(custodyRecordTone(true)).toMatchObject({ tone: "ok", label: "No inconsistency found" });
    expect(custodyRecordTone(false)).toMatchObject({ tone: "bad", label: "Inconsistent" });
    expect(custodyFileTone("verified").tone).toBe("ok");
    expect(custodyFileTone("failed").tone).toBe("bad");
    expect(custodyFileTone("never")).toMatchObject({ tone: "neutral", label: "Not checked yet" });
    for (const t of [custodyRecordTone(true), custodyRecordTone(false), custodyFileTone("verified")]) {
      expect(t.label.toLowerCase()).not.toContain("intact");
    }
  });
  it("maps uploads", () => {
    expect(uploadTone("uploading")).toMatchObject({ tone: "active" });
    expect(uploadTone("uploading").pulse).toBe(true);
    expect(uploadTone("done").tone).toBe("ok");
    expect(uploadTone("failed").tone).toBe("bad");
    expect(uploadTone("queued").tone).toBe("neutral");
  });
});

describe("ringTone", () => {
  it("rings only active, wait and bad", () => {
    expect(ringTone("active")).toBe("active");
    expect(ringTone("wait")).toBe("wait");
    expect(ringTone("bad")).toBe("bad");
    expect(ringTone("ok")).toBeNull();
    expect(ringTone("neutral")).toBeNull();
    expect(ringTone("critical")).toBeNull();
  });
});
