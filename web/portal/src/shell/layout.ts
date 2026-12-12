import { createContext, useContext } from "react";
import { DEFAULT_PREFS, type LayoutPrefs } from "../layoutPrefs";

export interface LayoutValue {
  prefs: LayoutPrefs;
  update: (patch: Partial<LayoutPrefs>) => void;
}

export const LayoutContext = createContext<LayoutValue>({ prefs: DEFAULT_PREFS, update: () => undefined });
export const useLayout = (): LayoutValue => useContext(LayoutContext);
