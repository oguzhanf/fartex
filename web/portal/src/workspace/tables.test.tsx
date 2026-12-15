import { renderToStaticMarkup } from "react-dom/server";
import { expect, it } from "vitest";
import { evidenceColumns } from "./tables";

it("reserves the full hash chip and both cell gutters", () => {
  const columns = evidenceColumns({ collections: [], fresh: new Set(), onSelect() {} });
  expect(columns.find((column) => column.key === "hash")!.min).toBeGreaterThanOrEqual(150 + 2 * 12);
});

it("keeps the complete analysis label and message on hover when a long count is clipped", () => {
  const columns = evidenceColumns({ collections: [], fresh: new Set(), onSelect() {} });
  const analysis = columns.find((column) => column.key === "analysis")!;
  const html = renderToStaticMarkup(<>{analysis.render({
    id: "e", case_id: "c", sha256: "0".repeat(64), size_bytes: 1, kind: "file",
    original_name: "test.evtx", source: null, added_at: "", added_by: "",
    analysis: { status: "partial", findings: 12345, message: "Some events skipped.", run_id: "r" },
  })}</>);
  expect(html).toContain('title="Latest run partial · 12345 findings — Some events skipped."');
});
