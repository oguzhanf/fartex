import { expect, expectTypeOf, it } from "vitest";
import { transport } from "../api";
import * as wire from "./briefApi";

type Command = wire.ReviewCommand | wire.JudgementCommand | wire.PromoteCommand |
  wire.PreviewRequest | wire.ApproveCommand | wire.ScheduleCommand | wire.TriggerCommand |
  wire.DeadlineCommand | wire.ReceiptCommand;
type Keys<T> = T extends unknown ? keyof T : never;

it("M7 preserves exact wire revisions and scoped file URLs", async () => {
  expect(Object.keys(wire)).toEqual([]);
  expectTypeOf<wire.Revision>().toEqualTypeOf<string>();
  expectTypeOf<wire.BriefsView["work_revision"]>().toEqualTypeOf<string>();
  expectTypeOf<wire.BriefsView["previews"]>().toEqualTypeOf<wire.ReleasePreview[]>();
  expectTypeOf<wire.Ref["locator"]>().toEqualTypeOf<"">();
  expectTypeOf<wire.CitationView>().toEqualTypeOf<{ text: string }>();
  expectTypeOf<wire.PromoteCommand["expected_record_revision"]>().toEqualTypeOf<string>();
  expectTypeOf<Extract<"actor" | "actor_id" | "approver_id" | "released_by", Keys<Command>>>().toBeNever();
  expectTypeOf<wire.ExportFormat>().toEqualTypeOf<"txt">();
  expectTypeOf<wire.BriefApi["fileUrl"]>().toEqualTypeOf<(caseId: string, releaseId: string, format: "txt") => wire.BriefFileUrl>();
  expectTypeOf<wire.BriefFileUrl>().toEqualTypeOf<`/api/v1/cases/${string}/briefs/releases/${string}/files/txt`>();

  const revision = "9007199254740993";
  const input: wire.PromoteCommand = { expected_work_revision: revision, expected_record_revision: "0" };
  const calls: [string, RequestInit | undefined][] = [];
  const { request, send } = transport({
    fetchFn: async (url, init) => {
      calls.push([String(url), init]);
      return new Response(JSON.stringify({ work_revision: revision }));
    },
  });
  // Test the existing transport against the typed route contract. The portal
  // client and production URL builder are deferred to the UI task.
  const base = `/cases/${encodeURIComponent("case/a?")}/briefs` as const;
  const reply = await request<Pick<wire.BriefsView, "work_revision">>("GET", base);
  expect(reply.work_revision).toBe(revision);
  await request("POST", `${base}/records`, input);
  expect(calls[1][0]).toBe("/api/v1/cases/case%2Fa%3F/briefs/records");
  expect(JSON.parse(String(calls[1][1]?.body))).toEqual({
    expected_work_revision: revision, expected_record_revision: "0",
  });
  const format: wire.ExportFormat = "txt";
  const file = `${base}/releases/${encodeURIComponent("r/#1")}/files/${format}` as const;
  const scoped: wire.BriefFileUrl = `/api/v1${file}`;
  await send("GET", file, undefined, false);
  expect(calls[2][0]).toBe(scoped);
  expect(scoped).toBe("/api/v1/cases/case%2Fa%3F/briefs/releases/r%2F%231/files/txt");
});
