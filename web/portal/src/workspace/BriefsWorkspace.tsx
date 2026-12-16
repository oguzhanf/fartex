import type { LiveState } from "../events";
import type { BriefPage } from "../route";
import { createBriefApi } from "./briefClient";
import { BriefsPanel } from "./BriefsPanel";

const api = createBriefApi();

export default function BriefsWorkspace(props: {
  caseId: string; operatorId: string; live: LiveState; accessEpoch: string; page?: BriefPage;
}) {
  return <BriefsPanel {...props} api={api} />;
}
