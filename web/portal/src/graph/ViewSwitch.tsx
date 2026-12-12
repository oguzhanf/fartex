import { showText } from "../text";
import type { WorkView } from "./model";

/** The three views of the workspace canvas. Hosts is the overview; the other two are the detail. The key is the number on the keyboard. */
const VIEWS: { id: WorkView; word: string; key: number }[] = [
  { id: "hosts", word: "Hosts", key: 3 },
  { id: "trail", word: "Evidence trail", key: 1 },
  { id: "activity", word: "Activity", key: 2 },
];

export function ViewSwitch({ view, onView }: { view: WorkView; onView: (v: WorkView) => void }) {
  return (
    <div className="graph-views" role="group" aria-label="View">
      {VIEWS.map((v) => (
        <button key={v.id} type="button" className="chip-toggle view" aria-pressed={view === v.id} title={showText(`${v.word} (${v.key})`)} onClick={() => onView(v.id)}>
          {v.word}
        </button>
      ))}
    </div>
  );
}
