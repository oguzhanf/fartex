import type { TimelineItem } from "../api";
import { hostText } from "../host";

/** The text that the filter of the timeline table searches. The record id is the text form: the number loses digits above 2^53. */
export const timelineRowText = (t: TimelineItem): string =>
  `${t.finding_title} ${t.finding_ref ?? ""} ${hostText(t) ?? ""} ${t.channel} ${t.event_id ?? ""} ${t.record_id_text ?? t.record_id ?? ""}`;
