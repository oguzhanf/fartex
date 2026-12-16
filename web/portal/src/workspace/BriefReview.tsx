import { useState } from "react";
import { Safe } from "../ui";
import { Section } from "../uiWork";
import { showText } from "../text";
import { ClaimText } from "./BriefReports";
import { Badge, BriefHead, BriefList, Id, SupportButton, words, type Citation } from "./BriefParts";
import { Raw } from "./inspectorParts";
import type { BriefsView, ClaimView, Ref, ReviewCommand } from "./briefApi";
export { SupportButton } from "./BriefParts";

type ReviewProps = {
  view: BriefsView;
  decide: (input: ReviewCommand) => Promise<void>;
  openSupport: (ref: Ref) => void;
  checked?: readonly Ref[];
  promote?: () => void;
  citation?: Citation;
};

export function reviewCommand(view: BriefsView, claim: ClaimView, action: ReviewCommand["action"], text?: string): ReviewCommand {
  const { support, contrary, qualifiers, certainty } = claim;
  const command: ReviewCommand = {
    claim_id: claim.id, expected_work_revision: view.work_revision, expected_claim_revision: claim.revision, action,
    reason_code: action === "accept" ? "checked" : action === "reject" ? "declined" : "reworded",
    checked_support: action === "accept" ? [...support, ...contrary] : [],
  };
  if (action === "edit") command.replacement = { text: text ?? "", support, contrary, qualifiers, certainty };
  return command;
}


export function BriefReview({ view, decide, openSupport, checked = [], promote, citation }: ReviewProps) {
  const [edit, setEdit] = useState<string>();
  const pending = view.claims.filter(c => c.state === "pending").length;
  const seen = (r: Ref) => checked.some(x => x.id === r.id && x.kind === r.kind && x.revision === r.revision && x.digest === r.digest);
  return <BriefList page="claims" rows={view.claims} rowKey={c => c.id} citation={citation} onChange={() => setEdit(undefined)}
    text={c => [c.text, words(c.state), words(c.certainty), ...c.qualifiers].join(" ")}
    tools={<><span className="muted">{pending} pending review</span>
      {promote && <button type="button" className="btn small" disabled={edit !== undefined || pending > 0 || !view.claims.some(c => c.state === "accepted")}
        onClick={promote}>Promote reviewed record</button>}</>}
    columns={[
      { key: "state", header: "Review", width: 114, sort: c => c.state, render: c => <Badge code={c.state} /> },
      { key: "claim", header: "Claim", width: 310, min: 120, grow: true, sort: c => c.text, render: c => <Safe text={c.text} max={160} /> },
      { key: "certainty", header: "Certainty", width: 118, priority: 3, sort: c => c.certainty, render: c => <Safe text={words(c.certainty)} /> },
      { key: "refs", header: "References", width: 116, priority: 1, align: "right", render: c => c.support.length + c.contrary.length },
    ]}>
    {c => {
      const refs = [...c.support, ...c.contrary];
      const reason = !c.support.length ? "A supporting reference is required before accepting." :
        !refs.every(seen) ? "Open all supporting and contrary evidence before accepting." : "";
      return <>
        <BriefHead kind="Claim" name={words(c.certainty)}>
          <Badge code={c.state} />
          {c.state === "pending" && c.revision !== "1" && (c.judgement_id ? "Revised judgement" : "Edited")}
          <Id name="claim" value={c.id} />
        </BriefHead>
        <div className="brief-body">
          <Section title="Statement">
            <ClaimText claim={c} />
            {c.judgement_id && <div>Judgement <Id value={c.judgement_id} name="judgement" /></div>}
          </Section>
          <Section title="Evidence">
            {refs.map((ref, i) => <div className="brief-line" key={i}>
              <span className="muted">{i < c.support.length ? "Support" : "Contrary evidence"}</span>
              <SupportButton refValue={ref} number={i + 1} openSupport={openSupport} />
              {seen(ref) && <span>Opened</span>}
            </div>)}
            {!refs.length && <p>No evidence linked.</p>}
          </Section>
          {edit !== undefined ? <Section title="Edit claim">
            <label>Claim text<textarea value={edit} onChange={e => setEdit(e.target.value)} /></label>
            <div className="insp-actions">
              <button type="button" className="btn primary" disabled={!edit.trim() || edit === c.text}
                onClick={() => void decide(reviewCommand(view, c, "edit", edit))}>Save edit</button>
              <button type="button" className="btn" onClick={() => setEdit(undefined)}>Cancel edit</button>
            </div>
          </Section> : !!c.allowed_actions.length && <Section title="Review">
            {c.allowed_actions.includes("accept") && <p id="accept-reason">{reason || "Accept confirms you checked all support and contrary evidence."}</p>}
            <div className="insp-actions">
              {c.allowed_actions.includes("accept") && <button type="button" className="btn primary" disabled={!!reason} aria-describedby="accept-reason"
                onClick={() => { if (!reason) void decide(reviewCommand(view, c, "accept")); }}>Accept</button>}
              {c.allowed_actions.includes("edit") && !c.judgement_id && <button type="button" className="btn" disabled={Array.from(c.text).length > 4096}
                onClick={() => setEdit(showText(c.text, c.text.length))}>Edit</button>}
              {c.allowed_actions.includes("reject") && <button type="button" className="btn danger"
                onClick={() => void decide(reviewCommand(view, c, "reject"))}>Reject</button>}
            </div>
          </Section>}
          <Raw full value={{ work_revision: view.work_revision, record: view.record, claim: c }} />
        </div>
      </>;
    }}
  </BriefList>;
}
