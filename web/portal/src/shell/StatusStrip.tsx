import { StatusPill } from "../StatusPill";
import type { StateView, StatusResponse } from "../status";
import type { Notice, StripInfo } from "../shellStore";
import { formatAgo, formatClockSeconds } from "../time";
import { gatewayNote, liveTone, modelPill, serverTone, serviceTone } from "../tone";
import type { ModelState } from "../investigations";
import { showText } from "../text";
import { useTick } from "../ui";

interface Props {
  view: StateView | null;
  last: StatusResponse | null;
  strip: StripInfo;
  notice: Notice | null;
  model: ModelState;
}

const hhmm = (d: Date) => formatClockSeconds(d).slice(0, 5);

/** The strip at the bottom. Notices appear here and never move the page. */
export function StatusStrip({ view, last, strip, notice, model }: Props) {
  const now = useTick(1000);
  const unreachable = view?.label === "Cannot reach the server";
  const live = strip.live;
  let freshness = "";
  if (live?.kind === "live" && strip.dataAt) freshness = `updated ${formatAgo((now.getTime() - strip.dataAt.getTime()) / 1000, true)}`;
  else if (live?.kind === "reconnecting") freshness = "Reconnecting";
  else if (live?.kind === "offline") freshness = `Offline since ${hhmm(live.since)} UTC`;
  return (
    <footer className="status-strip" role="contentinfo">
      <div className="strip-group" role="status" aria-live="polite">
        {view && <StatusPill compact info={serverTone(view.label)} />}
        {live && (
          <>
            <StatusPill compact info={liveTone(live.kind)} />
            {freshness && <span className="strip-text">{freshness}</span>}
          </>
        )}
      </div>
      {strip.collector !== undefined && (
        <div className="strip-group">
          <span className="strip-text muted">Collection service</span>
          <StatusPill compact info={serviceTone(strip.collector)} />
        </div>
      )}
      <div className="strip-group">
        <span className="strip-text muted">AI model</span>
        <StatusPill compact info={modelPill(model)} />
        {model.kind === "ok" && model.status.configured && (
          <span className="strip-text muted" title={showText(model.status.data_notice)}>
            {model.status.stays_on_network ? "stays on this network" : "case data is sent out"}
          </span>
        )}
        {gatewayNote(model) && <span className="strip-text muted">{gatewayNote(model)}</span>}
        {unreachable && last ? <span className="strip-text muted">(last known)</span> : null}
      </div>
      {strip.running > 0 && (
        <div className="strip-group">
          <span className="strip-text">
            {strip.running} {strip.running === 1 ? "collection" : "collections"} running
          </span>
        </div>
      )}
      <span className="grow" />
      {notice && (
        <span className="strip-notice" key={notice.id} role="status">
          {notice.text}
        </span>
      )}
      <span className="strip-text mono" title="All times are UTC">
        {formatClockSeconds(now)} UTC
      </span>
      {last && <span className="strip-text muted mono">v{last.version}</span>}
    </footer>
  );
}
