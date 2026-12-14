import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { api } from "./api";
import { timelineItem } from "./fixtures";
import codepointRanges from "./hostile-codepoints.json";
import { showParts } from "./text";
import { IconButton, Safe } from "./ui";
import { HashChip } from "./uiWork";
import * as findingInspector from "./workspace/FindingInspector";
import { evidenceColumns, timelineColumns } from "./workspace/tables";
import { timelineRowText } from "./workspace/timelineText";
import type { EvidenceItem } from "./api";

const hostile = '<img src="https://example.invalid/hostile"> \\u202E\u202e\u034f שלום🙂';

describe("M3 hostile text", () => {
  it("renders the shared Go and portal control corpus as escape tokens", () => {
    for (const [first, last] of codepointRanges) {
      for (let cp = first; cp <= last; cp++) {
        expect(showParts(String.fromCodePoint(cp))).toEqual([{ esc: `U+${cp.toString(16).toUpperCase().padStart(4, "0")}` }]);
      }
    }
  });

  it("isolates mixed-direction evidence and distinguishes a real control from its spelling", () => {
    const html = renderToStaticMarkup(<Safe text={hostile} />);
    expect(html).toMatch(/^<bdi\b/);
    expect(html).toContain("&lt;img");
    expect(html).toContain('\\u202E<span class="esc">U+202E</span>');
    expect(html).toContain('class="esc">U+034F</span>');
    expect(html).toContain("שלום🙂");
    expect(html).not.toMatch(/<img|\u202e/);
  });

  it("bounds tooltip and accessible text independently of the detail body", () => {
    const long = "🙂".repeat(10_000);
    const html = renderToStaticMarkup(<Safe text={long} />);
    const button = renderToStaticMarkup(<IconButton icon="evidence" label={long} onClick={() => {}} />);
    expect(html).toContain(` title="${"🙂".repeat(512)}…"`);
    expect(html).toContain(`>${"🙂".repeat(4096)}…</bdi>`);
    expect(button).toContain(` aria-label="${"🙂".repeat(512)}…"`);
  });

  it("keeps evidence filenames in text and download paths scoped to an encoded object ID", () => {
    const columns = evidenceColumns({ collections: [], onSelect: () => {}, fresh: new Set() });
    const item = { original_name: hostile, id: "object/42" } as EvidenceItem;
    const name = columns.find((column) => column.key === "name");
    expect(name).toBeDefined();
    const html = renderToStaticMarkup(<>{name!.render(item)}</>);
    expect(html).toContain('class="esc">U+034F');
    expect(html).not.toMatch(/<img|href=|src="https:/);
    expect(api.contentUrl(item.id)).toBe("/api/v1/evidence/object%2F42/content");
  });

  it("offers exact clipboard copying only for a valid SHA-256", () => {
    expect(renderToStaticMarkup(<HashChip hash={hostile} />)).not.toContain("<button");
    expect(renderToStaticMarkup(<HashChip hash={"aB".repeat(32)} name={hostile} />)).toContain("<button");
  });

  it("bounds timeline fields separately and projects the legacy record label", () => {
    const row = timelineItem(1, { finding_title: "x".repeat(10_000), channel: "unique-channel", record_id_text: "42\u202e" });
    const record = timelineColumns({ onSelectFinding: () => {} }).find((column) => column.key === "record");
    const html = renderToStaticMarkup(<>{record!.render(row)}</>);
    expect({ searchLength: timelineRowText(row).length < 600, channel: timelineRowText(row).includes("unique-channel"), escaped: html.includes('class="esc">U+202E') }).toEqual({
      searchLength: true, channel: true, escaped: true,
    });
  });

  it("renders typed occurrence escapes while leaving their literal spelling as text", () => {
    const row = timelineItem(1, { fields: { CommandLine: "[U+202E]\\u202e" } });
    const projected = {
      ...row,
      display_fields: {
        CommandLine: { parts: [{ text: "[U+202E]" }, { esc: "U+202E" }, { text: "x".repeat(4096) }], truncated: true },
      },
    };
    const OccurrenceRows = findingInspector.OccurrenceRows;
    expect(OccurrenceRows).toBeTypeOf("function");
    const html = renderToStaticMarkup(<OccurrenceRows rows={[projected]} />);
    expect(html).toContain('[U+202E]<span class="esc">U+202E</span>');
    expect(html).not.toContain("x".repeat(513));
    const legacy = renderToStaticMarkup(<OccurrenceRows rows={[row]} />);
    expect(legacy).toContain("[U+202E]\\u202e");
    expect(legacy).not.toContain('class="esc"');
  });
});
