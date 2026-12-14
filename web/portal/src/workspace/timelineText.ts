import type { TimelineItem } from "../api";
import { hostText } from "../host";
import { showText } from "../text";

/** The text that the filter of the timeline table searches. The record id is the text form: the number loses digits above 2^53. */
export const timelineRowText = (t: TimelineItem): string => [
  showText(t.finding_title, 256),
  showText(t.finding_ref ?? "", 40),
  showText(hostText(t) ?? "", 256),
  showText(t.channel, 256),
  t.event_id ?? "",
  showText(String(t.record_id_text ?? t.record_id ?? ""), 40),
].join(" ");
