import { createContext, useContext } from "react";
import type { Selection } from "../activity";
import type { InvestigationNote } from "../api";
import type { ModelState } from "../investigations";

/** What the inspectors need from the investigator: the notes of the case, the model, and a way to open what a note cites. */
export interface InvestigatorValue {
  notes: readonly InvestigationNote[];
  model: ModelState;
  /** Open the item that a citation names. */
  openItem: (s: Selection) => void;
  /** Open a run in the inspector. */
  openRun: (runId: string) => void;
}

export const InvestigatorContext = createContext<InvestigatorValue>({
  notes: [],
  model: { kind: "loading" },
  openItem: () => undefined,
  openRun: () => undefined,
});

export const useInvestigator = (): InvestigatorValue => useContext(InvestigatorContext);
