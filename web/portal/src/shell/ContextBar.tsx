import { Icon } from "../Icons";
import { StatusPill } from "../StatusPill";
import { formatDuration } from "../time";
import { caseTone, liveTone } from "../tone";
import { useShell, type CaseInfo, type StripInfo } from "../shellStore";
import { RefChip, Safe, useNow } from "../ui";
import { showText } from "../text";
import { runCommand } from "../commands";

interface Props {
  children?: React.ReactNode;
  heading: string;
  caseInfo: CaseInfo | null;
  strip: StripInfo;
  onPalette: () => void;
}

/** The 44 px bar above the canvas: where you are, and the actions for it. */
export function ContextBar({ heading, caseInfo, strip, onPalette, children }: Props) {
  const now = useNow();
  const inv = useShell().investigate;
  const open = caseInfo ? Math.max(0, (now.getTime() - Date.parse(caseInfo.createdAt)) / 1000) : 0;
  return (
    <><header className="context-bar">
      {caseInfo ? (
        <div className="ctx-case">
          <RefChip text={caseInfo.ref} />
          <h1 className="ctx-title">
            <Safe text={caseInfo.title} max={120} />
          </h1>
          <StatusPill info={caseTone(caseInfo.status)} />
          {Number.isFinite(open) && <span className="muted small">open for {formatDuration(open)}</span>}
          {strip.live && <StatusPill info={liveTone(strip.live.kind)} />}
        </div>
      ) : (
        <h1 className="ctx-title">{heading}</h1>
      )}
      <span className="grow" />
      <button type="button" className="palette-field" onClick={onPalette} aria-label="Open the command palette (Ctrl+K)">
        <Icon name="search" size={14} />
        <span>Search or run a command</span>
        <kbd>Ctrl</kbd>
        <kbd>K</kbd>
      </button>
      <span id="case-guided-collection" style={{ display: "contents" }} />
      {caseInfo && (
        <>
          {inv && (
            <button
              type="button"
              className={inv.ok ? "btn" : "btn off"}
              aria-disabled={!inv.ok}
              aria-describedby={!inv.ok ? "investigate-why" : undefined}
              title={showText(inv.ok ? "Ask the AI model to read this case and write notes (i)" : (inv.reason ?? ""))}
              onClick={() => runCommand("investigate")}
            >
              <Icon name="spark" size={14} /> Investigate <kbd>i</kbd>
              {!inv.ok && (
                <span id="investigate-why" className="sr">
                  {inv.reason}
                </span>
              )}
            </button>
          )}
          <button type="button" className="btn primary" onClick={() => runCommand("collect")}>
            <Icon name="collection" size={14} /> Collect <kbd>c</kbd>
          </button>
          <button type="button" className="btn" onClick={() => runCommand("upload")}>
            <Icon name="upload" size={14} /> Add evidence <kbd>u</kbd>
          </button>
        </>
      )}
    </header>{children}</>
  );
}
