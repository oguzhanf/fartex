import type { ReachLimits, ReachScope } from "../api";
import { showText } from "../text";
import { Safe } from "../ui";
import { Prop } from "./inspectorParts";
import { reachTimeText } from "./reachPresentation";

export function ReachTime({ iso }: { iso: string }) {
  return <time className="time mono" dateTime={showText(iso)}><Safe text={reachTimeText(iso)} /></time>;
}

export function ReachWindow({ start, end }: { start: string; end: string }) {
  return <><ReachTime iso={start} /> to <ReachTime iso={end} /></>;
}

export function ReachLimitsDetails({ limits }: { limits: ReachLimits }) {
  return (
    <>
      <Prop name="Requests">{limits.requests}</Prop>
      <Prop name="Pages">{limits.pages}</Prop>
      <Prop name="Objects">{limits.objects}</Prop>
      <Prop name="Bytes">{limits.bytes}</Prop>
      <Prop name="Deadline">{limits.deadline_ns / 1e9} seconds</Prop>
      <Prop name="Concurrency">{limits.concurrent}</Prop>
    </>
  );
}

export function ReachScopeDetails({ scope }: { scope: ReachScope }) {
  return (
    <>
      <Prop name="Target"><Safe text={scope.target_id} /></Prop>
      <Prop name="Profile"><Safe text={scope.profile_id} /></Prop>
      <Prop name="Source"><Safe text={scope.source} /></Prop>
      <Prop name="Boundary"><Safe text={scope.boundary} /></Prop>
      <Prop name="Operation"><Safe text={scope.operation} /></Prop>
      <Prop name="Purpose"><Safe text={scope.purpose} /></Prop>
      <Prop name="Window"><ReachWindow start={scope.window_start} end={scope.window_end} /></Prop>
      <Prop name="Expiry"><ReachTime iso={scope.expires_at} /></Prop>
    </>
  );
}
