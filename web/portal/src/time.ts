/**
 * Time display. Everything in the portal is UTC and says so once per view.
 * Each function takes `now` as an argument, so tests do not depend on the clock.
 */
import { showText } from "./text";

const pad = (n: number) => String(n).padStart(2, "0");

/** `HH:MM:SS` of the UTC time of day. */
export function formatClockSeconds(d: Date): string {
  return `${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}:${pad(d.getUTCSeconds())}`;
}

const dateOf = (d: Date) => d.toISOString().slice(0, 10);

/** `HH:MM:SS` in UTC, with `YYYY-MM-DD` before it when the day is not today in UTC. */
export function formatClock(iso: string, now: Date): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return showText(iso);
  const clock = formatClockSeconds(d);
  return dateOf(d) === dateOf(now) ? clock : `${dateOf(d)} ${clock}`;
}

/** "3 min ago". A value that is not a time gives an empty string. */
export function formatRelative(iso: string, now: Date): string {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return "";
  return formatAgo(Math.floor((now.getTime() - t) / 1000), true);
}

/** Seconds ago as words. `soft` says "just now" for under five seconds. */
export function formatAgo(seconds: number, soft = false): string {
  const s = Math.max(0, Math.floor(seconds));
  if (soft && s < 5) return "just now";
  if (s < 60) return `${s} s ago`;
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  return `${Math.floor(s / 86400)} d ago`;
}

/** A length of time with its two largest units: "2 h 14 min". */
export function formatDuration(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.floor(s / 60)} min`;
  if (s < 86400) {
    const m = Math.floor((s % 3600) / 60);
    return m > 0 ? `${Math.floor(s / 3600)} h ${m} min` : `${Math.floor(s / 3600)} h`;
  }
  const h = Math.floor((s % 86400) / 3600);
  return h > 0 ? `${Math.floor(s / 86400)} d ${h} h` : `${Math.floor(s / 86400)} d`;
}
