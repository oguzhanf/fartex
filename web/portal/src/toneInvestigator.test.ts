import { describe, expect, it } from "vitest";
import type { InvestigationRun, ModelStatus } from "./api";
import type { ModelState } from "./investigations";
import { gatewayNote, modelPill, runTone, TONES } from "./tone";

const model = (state: string, o: Partial<ModelStatus> = {}): ModelState => ({
  kind: "ok",
  status: {
    configured: true,
    family: "openai_compatible",
    model: "demo/model",
    host: "models.example:8443",
    stays_on_network: false,
    data_notice: "",
    qualification: { state, label: state.replace(/_/g, " "), limits: [], reasons: [], checked_at: null },
    connect_hint: null,
    label: "demo/model",
    ...o,
  },
});

describe("modelPill: the AI model pill of the status strip", () => {
  it("is neutral and says not configured when no model is connected", () => {
    expect(modelPill(model("not_checked", { configured: false, model: null, label: "not configured" }))).toMatchObject({ tone: "neutral", label: "Not configured" });
  });
  it("says configured, not checked, with the model name", () => {
    const p = modelPill(model("not_checked"));
    expect(p.tone).toBe("neutral");
    expect(p.label).toBe("demo/model, not checked");
  });
  it("is ok for a qualified model and names it", () => {
    expect(modelPill(model("qualified"))).toMatchObject({ tone: "ok", label: "demo/model (qualified)" });
  });
  it("is wait for a qualified model with limits, and for an inconclusive check", () => {
    expect(modelPill(model("qualified_with_limits"))).toMatchObject({ tone: "wait", label: "demo/model (qualified with limits)" });
    expect(modelPill(model("inconclusive"))).toMatchObject({ tone: "wait", label: "demo/model (inconclusive)" });
  });
  it("is bad for a model that did not qualify", () => {
    expect(modelPill(model("not_qualified"))).toMatchObject({ tone: "bad", label: "demo/model (not qualified)" });
  });
  it("is bad and says so when the server answered with a fault: the gateway cannot be told apart", () => {
    expect(modelPill({ kind: "unreachable", http: true })).toMatchObject({ tone: "bad", label: "Gateway unreachable" });
  });
  it("is neutral and unknown when the portal could not ask at all", () => {
    expect(modelPill({ kind: "unreachable", http: false })).toMatchObject({ tone: "neutral", label: "Unknown" });
  });
  it("is neutral while it loads", () => {
    expect(modelPill({ kind: "loading" })).toMatchObject({ tone: "neutral", label: "Checking" });
  });
  it("cuts a very long model name and makes it safe", () => {
    const p = modelPill(model("qualified", { model: "m".repeat(200) + "‮" }));
    expect(p.label.length).toBeLessThan(80);
    expect(p.label).not.toContain("‮");
  });
});

describe("modelPill and the gateway: health comes from the server, from the gateway field", () => {
  const gw = (state: string, o: Partial<ModelStatus> = {}) => model("qualified", { gateway: { state, checked_at: state === "unknown" ? null : "2026-12-13T08:00:00Z" }, ...o });
  it("says Gateway unreachable, in the bad tone, when a model is configured and the gateway is unreachable", () => {
    expect(modelPill(gw("unreachable"))).toMatchObject({ tone: "bad", label: "Gateway unreachable" });
  });
  it("keeps the model label when the gateway is reachable", () => {
    expect(modelPill(gw("reachable"))).toMatchObject({ tone: "ok", label: "demo/model (qualified)" });
  });
  it("keeps the model label when the gateway state is unknown: the strip says it in words beside the pill", () => {
    expect(modelPill(gw("unknown"))).toMatchObject({ tone: "ok", label: "demo/model (qualified)" });
    expect(gatewayNote(gw("unknown"))).toBe("gateway status unknown");
    expect(gatewayNote(gw("reachable"))).toBeNull();
    expect(gatewayNote(gw("unreachable"))).toBeNull();
  });
  it("shows no gateway problem when no model is configured: an idle gateway still answers", () => {
    const none = (state: string) => gw(state, { configured: false, model: null, family: null, label: "not configured" });
    for (const state of ["unreachable", "unknown", "reachable"]) {
      expect(modelPill(none(state))).toMatchObject({ tone: "neutral", label: "Not configured" });
      expect(gatewayNote(none(state))).toBeNull();
    }
  });
  it("ignores a server that does not send the field, and a state that it does not know", () => {
    expect(modelPill(model("qualified"))).toMatchObject({ tone: "ok", label: "demo/model (qualified)" });
    expect(gatewayNote(model("qualified"))).toBeNull();
    expect(modelPill(gw("surprise"))).toMatchObject({ tone: "ok", label: "demo/model (qualified)" });
    expect(gatewayNote(gw("surprise"))).toBeNull();
    expect(gatewayNote({ kind: "loading" })).toBeNull();
    expect(gatewayNote({ kind: "unreachable", http: true })).toBeNull();
  });
});

const run = (status: string, stop_reason = ""): Pick<InvestigationRun, "status" | "stop_reason"> => ({ status, stop_reason });

describe("runTone: the states of a run, in the one tone map", () => {
  it("maps each state to a tone, a word and a pulse only while running", () => {
    expect(runTone(run("queued"))).toMatchObject({ tone: "neutral", label: "Queued" });
    expect(runTone(run("running"))).toMatchObject({ tone: "active", label: "Running", pulse: true });
    expect(runTone(run("done"))).toMatchObject({ tone: "ok", label: "Done" });
    expect(runTone(run("stopped", "turn_limit"))).toMatchObject({ tone: "wait", label: "Limit reached" });
    expect(runTone(run("stopped", "refused"))).toMatchObject({ tone: "wait", label: "Refused" });
    expect(runTone(run("failed", "gateway_down"))).toMatchObject({ tone: "bad", label: "Failed" });
    expect(runTone(run("stopped", "operator_stop"))).toMatchObject({ tone: "neutral", label: "Stopped by operator" });
  });
  it("pulses nowhere else", () => {
    for (const [s, r] of [["queued", ""], ["done", ""], ["failed", ""], ["stopped", "turn_limit"], ["stopped", "operator_stop"]] as const) {
      expect(runTone(run(s, r)).pulse ?? false).toBe(false);
    }
  });
  it("only uses tones of the map", () => {
    for (const [s, r] of [["queued", ""], ["running", ""], ["done", ""], ["failed", ""], ["stopped", "x"], ["odd", ""]] as const) expect(TONES).toContain(runTone(run(s, r)).tone);
  });
  it("shows an unknown status as itself, made safe", () => {
    expect(runTone(run("odd‮"))).toMatchObject({ tone: "neutral" });
    expect(runTone(run("odd‮")).label).not.toContain("‮");
  });
});
