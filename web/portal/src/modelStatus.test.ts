import { describe, expect, it } from "vitest";
import { ApiError, type ModelStatus } from "./api";
import { MODEL_POLL_MS, readModel } from "./modelStatus";

const status = (o: Partial<ModelStatus> = {}): ModelStatus => ({
  configured: false,
  family: null,
  model: null,
  host: null,
  stays_on_network: false,
  data_notice: "No model is connected, so no case data leaves this deployment.",
  qualification: { state: "not_checked", label: "not checked", limits: [], reasons: [], checked_at: null },
  connect_hint: "To connect a model, run: fartex model set",
  label: "not configured",
  ...o,
});

describe("readModel", () => {
  it("returns the status that the server gave", async () => {
    const s = status();
    expect(await readModel(async () => s)).toEqual({ kind: "ok", status: s });
  });
  it("says the status is unreachable over HTTP when the server answers with a fault", async () => {
    expect(await readModel(async () => Promise.reject(new ApiError(503, "unavailable", "x")))).toEqual({ kind: "unreachable", http: true });
    expect(await readModel(async () => Promise.reject(new ApiError(500, "internal", "x")))).toEqual({ kind: "unreachable", http: true });
  });
  it("says unknown when the portal could not ask at all", async () => {
    expect(await readModel(async () => Promise.reject(new ApiError(0, "network", "x")))).toEqual({ kind: "unreachable", http: false });
    expect(await readModel(async () => Promise.reject(new Error("boom")))).toEqual({ kind: "unreachable", http: false });
  });
  it("says unknown, not a fault of the gateway, for a server that has no such route", async () => {
    expect(await readModel(async () => Promise.reject(new ApiError(404, "not_found", "x")))).toEqual({ kind: "unreachable", http: false });
  });
  it("refuses a reply that is not a model status", async () => {
    expect(await readModel(async () => ({}) as ModelStatus)).toEqual({ kind: "unreachable", http: false });
    expect(await readModel(async () => null as unknown as ModelStatus)).toEqual({ kind: "unreachable", http: false });
  });
  it("asks again every 15 seconds or so", () => {
    expect(MODEL_POLL_MS).toBeGreaterThanOrEqual(10000);
    expect(MODEL_POLL_MS).toBeLessThanOrEqual(30000);
  });
});
