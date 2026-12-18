import type { CSSProperties, ReactNode } from "react";
import type { Operator } from "../api";
import type { Route } from "../route";
import { useShell, shell } from "../shellStore";
import type { StateView, StatusResponse } from "../status";
import { formatClockSeconds } from "../time";
import { ContextBar } from "./ContextBar";
import { useLayout } from "./layout";
import { Rail } from "./Rail";
import { StatusStrip } from "./StatusStrip";
import { RAIL_NARROW, RAIL_WIDE } from "../layoutPrefs";

interface Props {
  route: Route;
  heading: string;
  operator: Operator | null | undefined;
  view: StateView | null;
  last: StatusResponse | null;
  onSignOut: () => void;
  attention?: ReactNode;
  children: ReactNode;
}

/** The persistent shell: rail, context bar, canvas and status strip. */
export function AppFrame({ route, heading, operator, view, last, onSignOut, attention, children }: Props) {
  const { prefs, update } = useLayout();
  const s = useShell();
  const railW = prefs.railCollapsed ? RAIL_NARROW : RAIL_WIDE;

  // Stale: the server is unreachable, or the stream of the open case has lost its connection.
  const liveKind = route.name === "case" ? s.strip.live?.kind : undefined;
  const unreachable = view?.label === "Cannot reach the server";
  const stale = unreachable || liveKind === "reconnecting" || liveKind === "offline";
  const staleTone = unreachable || liveKind === "offline" ? "bad" : "wait";
  const staleAt = route.name === "case" ? (s.strip.dataAt ?? view?.lastGoodAt ?? null) : (view?.lastGoodAt ?? null);

  return (
    <div className="app-frame" style={{ "--rail-w": `${railW}px` } as CSSProperties}>
      <Rail
        collapsed={prefs.railCollapsed}
        route={route}
        caseInfo={s.caseInfo}
        operator={operator}
        onToggle={() => update({ railCollapsed: !prefs.railCollapsed })}
        onSignOut={onSignOut}
      />
      <ContextBar heading={heading} caseInfo={route.name === "case" ? s.caseInfo : null} strip={s.strip} onPalette={shell.openPalette}>
        {attention}
      </ContextBar>
      <main className={stale ? "main stale" : "main"} data-tone={stale ? staleTone : undefined} id="main">
        {stale && (
          <div className="stale-label" role="status">
            {staleAt ? `Showing data from ${formatClockSeconds(staleAt)} UTC` : "Showing data that may be out of date"}
          </div>
        )}
        {children}
      </main>
      <StatusStrip view={view} last={last} strip={s.strip} notice={s.notice} model={s.model} />
    </div>
  );
}
