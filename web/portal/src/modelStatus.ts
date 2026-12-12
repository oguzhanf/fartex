import { ApiError, type ModelStatus } from "./api";
import type { ModelState } from "./investigations";

/** How often the app asks `GET /model` again. A change of the model on the server shows within this time. */
export const MODEL_POLL_MS = 15000;

/**
 * One read of the model status, as a state for the strip and the Investigate action. A fault of the server (5xx) is
 * "unreachable" over HTTP; anything else that fails means only that the portal does not know.
 */
export async function readModel(get: () => Promise<ModelStatus>): Promise<ModelState> {
  try {
    const s = await get();
    if (!s || typeof s !== "object" || typeof s.configured !== "boolean" || !s.qualification || typeof s.qualification.state !== "string") {
      return { kind: "unreachable", http: false };
    }
    return { kind: "ok", status: s };
  } catch (e) {
    return { kind: "unreachable", http: e instanceof ApiError && e.status >= 500 };
  }
}
