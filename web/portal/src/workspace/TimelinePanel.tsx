import { useMemo } from "react";
import type { TimelineItem } from "../api";
import { DataTable } from "../tables/DataTable";
import { ErrorLine } from "../ui";
import { timelineColumns } from "./tables";
import { timelineRowText } from "./timelineText";
import { TIMELINE_MAX_ROWS, useTimeline } from "./useTimeline";

const rowKey = (t: TimelineItem) => String(t.id);
const noSelect = () => undefined;

/** The events that rules matched, over all findings, in time order. The table windows its rows. */
export function TimelinePanel({ caseId, stamp, onSelectFinding }: { caseId: string; stamp: number; onSelectFinding: (findingId: string) => void }) {
  const timeline = useTimeline(caseId, true, stamp);
  const columns = useMemo(() => timelineColumns({ onSelectFinding }), [onSelectFinding]);
  const onRow = useMemo(
    () => (t: TimelineItem, o: { open: boolean }) => {
      if (o.open) onSelectFinding(t.finding_id);
    },
    [onSelectFinding],
  );
  return (
    <DataTable
      label="Finding timeline"
      rows={timeline.rows}
      columns={columns}
      rowKey={rowKey}
      text={timelineRowText}
      selectedKey={null}
      onSelect={timeline.rows ? onRow : noSelect}
      error={
        <>
          {timeline.error && <ErrorLine message={timeline.error} onRetry={timeline.retry} />}
          {timeline.loading && timeline.rows && timeline.rows.length > 0 && (
            <p className="muted small table-note" role="status">
              Loading more events...
            </p>
          )}
          {timeline.more && (
            <p className="muted small table-note" role="status">
              Showing the first {TIMELINE_MAX_ROWS} events. The server has more.
            </p>
          )}
        </>
      }
      empty={timeline.error ? <p>Finding timeline unavailable.</p> : <p>No finding occurrences yet. Rule matches appear here in time order.</p>}
    />
  );
}
