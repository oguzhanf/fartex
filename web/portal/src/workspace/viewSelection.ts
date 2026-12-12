/** Which view of the graph shows a selection. It is used at the moment of a selection, never as an effect: the person can still change the view. */
import { viewOfKind, type NodeKind, type WorkView } from "../graph/model";

export function viewForSelection(current: WorkView, kind: NodeKind): WorkView {
  const v = viewOfKind(kind);
  return v === "both" ? current : v;
}
