/**
 * Shared state of the shell: what the rail shows about the open case, what the
 * status strip shows, transient notices, and the palette's items. A screen
 * publishes into it. The shell reads from it. It keeps no case data beyond the
 * counts and the stamps that the rail and the strip show.
 */
import { useSyncExternalStore } from "react";
import type { CollectorState } from "./api";
import type { LiveState } from "./events";
import type { ModelState } from "./investigations";
import type { PaletteItem } from "./palette";

export interface CaseInfo {
  id: string;
  ref: string;
  title: string;
  status: string;
  createdAt: string;
  evidence: number;
  findings: number;
  collections: number;
  /** Collections that wait or have failed. */
  attention: number;
}

export interface StripInfo {
  live: LiveState | null;
  /** When the last list of the open case arrived. */
  dataAt: Date | null;
  collector: CollectorState | null | undefined;
  running: number;
}

export interface Notice {
  id: number;
  text: string;
}

/** The Investigate action of the open case: on or off, and the plain reason when it is off. */
export interface InvestigateInfo {
  ok: boolean;
  reason: string | null;
  /** A run is queued or running. */
  active: boolean;
}

interface ShellState {
  caseInfo: CaseInfo | null;
  strip: StripInfo;
  /** What the portal knows about the AI model: read from `GET /model` by the app. */
  model: ModelState;
  investigate: InvestigateInfo | null;
  notice: Notice | null;
  paletteItems: Record<string, PaletteItem[]>;
  paletteOpen: boolean;
  helpOpen: boolean;
  /** An action that the next screen runs when it mounts, such as "newCase". */
  pending: string | null;
}

const EMPTY_STRIP: StripInfo = { live: null, dataAt: null, collector: undefined, running: 0 };

let state: ShellState = {
  caseInfo: null,
  strip: EMPTY_STRIP,
  model: { kind: "loading" },
  investigate: null,
  notice: null,
  paletteItems: {},
  paletteOpen: false,
  helpOpen: false,
  pending: null,
};
const listeners = new Set<() => void>();

function set(patch: Partial<ShellState>): void {
  state = { ...state, ...patch };
  listeners.forEach((l) => l());
}

export function useShell(): ShellState {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => state,
  );
}

export const shell = {
  get: (): ShellState => state,
  setCaseInfo: (caseInfo: CaseInfo | null) => set({ caseInfo }),
  setStrip: (strip: StripInfo | null) => set({ strip: strip ?? EMPTY_STRIP }),
  setModel: (model: ModelState) => set({ model }),
  setInvestigate(investigate: InvestigateInfo | null): void {
    const cur = state.investigate;
    if (cur && investigate && cur.ok === investigate.ok && cur.reason === investigate.reason && cur.active === investigate.active) return;
    set({ investigate });
  },
  setPaletteItems(key: string, items: PaletteItem[] | null): void {
    const next = { ...state.paletteItems };
    if (items) next[key] = items;
    else delete next[key];
    set({ paletteItems: next });
  },
  openPalette: () => set({ paletteOpen: true, helpOpen: false }),
  closePalette: () => set({ paletteOpen: false }),
  openHelp: () => set({ helpOpen: true, paletteOpen: false }),
  closeHelp: () => set({ helpOpen: false }),
  setPending: (pending: string | null) => set({ pending }),
  /** Take the pending action if it is `name`. */
  takePending(name: string): boolean {
    if (state.pending !== name) return false;
    set({ pending: null });
    return true;
  },
};

let noticeId = 0;
let noticeTimer: ReturnType<typeof setTimeout> | undefined;
export const NOTICE_MS = 4000;

/** A short message in the status strip. It never moves anything on the page. */
export function notify(text: string): void {
  noticeId += 1;
  const id = noticeId;
  set({ notice: { id, text } });
  clearTimeout(noticeTimer);
  noticeTimer = setTimeout(() => {
    if (state.notice?.id === id) set({ notice: null });
  }, NOTICE_MS);
}
