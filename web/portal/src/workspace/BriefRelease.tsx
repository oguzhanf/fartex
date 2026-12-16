import { useState } from "react";
import { Safe, useNow } from "../ui";
import { StatusPill } from "../StatusPill";
import { HashChip, Section } from "../uiWork";
import { formatUtc } from "../text";
import type { ApproveCommand, AudienceView, ReleasePreview, ReleaseView } from "./briefApi";
import { Product } from "./BriefReports";
import { Badge, BriefHead, Id, words } from "./BriefParts";
import { Prop, Props, Raw } from "./inspectorParts";

type Scope = { preview: ReleasePreview; accessEpoch: string; workRevision?: string; current: boolean };
type Approve = (input: ApproveCommand) => Promise<ReleaseView>;

function available({ preview, current }: Scope) {
  return current && preview.can_approve && Date.parse(preview.expires_at) > Date.now() &&
    preview.artifacts.length === 1 && preview.artifacts[0].format === "txt" && preview.audience.recipients.length > 0;
}

// Pin the entire displayed projection, including recipients, before enabling the one-shot command.
export function approvalFor(scope: Scope) {
  const { id, version, binding_digest } = scope.preview;
  const pinned = JSON.stringify(scope);
  let sent = false;
  const matches = (next: Scope) => available(next) && !sent && pinned === JSON.stringify(next);
  return {
    matches,
    submit(next: Scope, approve: Approve) {
      if (!matches(next)) return;
      sent = true;
      return approve({ preview_id: id, expected_version: version, expected_binding_digest: binding_digest });
    },
  };
}


function Actor({ id, audience, role }: { id: string; audience: AudienceView; role: string }) {
  const name = audience.recipients.find(r => r.id === id)?.display;
  return name && !name.includes(id) ? <Safe text={name} /> : <Id name={role} value={id} />;
}

export function ReleaseDetails({ item }: { item: ReleasePreview | ReleaseView }) {
  const { audience } = item;
  const issued = "issued_at" in item;
  return <>
    <BriefHead kind={issued ? "Issued release" : "Release preview"} name={words(item.view.kind)}>
      <Id value={item.id} name={issued ? "release" : "preview"} />
      {issued ? <>Issued <Safe text={formatUtc(item.issued_at)} /></> : <>Expires <Safe text={formatUtc(item.expires_at)} /></>}
    </BriefHead>
    <div className="brief-body brief-release">
      <section className="insp-section">
        <header>
          <h3>Audience</h3>
          <Id name="audience" value={audience.id} />
          <dl className="brief-line">
            <dt className="sr">Channel</dt><dd><Safe text={words(audience.channel)} /></dd>
            <dt className="muted">Handling</dt><dd><Safe text={words(audience.handling)} /></dd>
          </dl>
        </header>
        <table className="mini">
          <thead><tr><th>Recipient</th><th>Identity</th>{issued && <th>Delivery</th>}</tr></thead>
          <tbody>{audience.recipients.map(r => <tr key={r.id}>
            <td><Safe text={r.display === "Operator " + r.id || r.display === r.id ? "Operator" : r.display} /></td><td><Id name="recipient" value={r.id} /></td>
            {issued && <td><Badge code={item.delivery.find(d => d.recipient_id === r.id)?.state || "unreported"} /></td>}
          </tr>)}</tbody>
        </table>
      </section>
      {issued && <Section title="Decision">
        <Props>
          <Prop name="Approved by"><Actor id={item.approver_id} audience={audience} role="approver" /></Prop>
          <Prop name="Released by"><Actor id={item.released_by} audience={audience} role="issuer" /></Prop>
          <Prop name="Decision"><Id name="decision" value={item.decision_id} /></Prop>
          {item.supersedes_id && <Prop name="Supersedes"><Id name="prior release" value={item.supersedes_id} /></Prop>}
        </Props>
      </Section>}
      <section className="insp-section">
        <header>
          <h3>Release files</h3>
          <span className="muted">Version</span>
          <HashChip hash={item.version} name={issued ? "release version" : "preview version"} identifier />
          {item.artifacts.map((a, i) => <span key={i}><Safe text={words(a.format)} /> · {a.size} bytes</span>)}
        </header>
        <Props>
          <Prop name="Binding digest"><HashChip name="binding" hash={item.binding_digest} /></Prop>
        </Props>
        {item.artifacts.map((a, i) => <Props key={i}>
          <Prop name="Content digest"><HashChip name="content" hash={a.content_digest} /></Prop>
          <Prop name="Byte digest"><HashChip name="file" hash={a.byte_digest} /></Prop>
        </Props>)}
      </section>
      <Product product={item.view} embedded />
      <Raw full value={item} />
    </div>
  </>;
}

export function BriefRelease({ preview, accessEpoch, workRevision, current, approve }: Scope & { approve: Approve }) {
  const [gate, setGate] = useState<ReturnType<typeof approvalFor>>();
  const [sent, setSent] = useState(false);
  const now = useNow();
  const scope = { preview, accessEpoch, workRevision, current };
  const closed = !current || sent;
  if (closed || !(Date.parse(preview.expires_at) > now.getTime() && Date.parse(preview.expires_at) > Date.now())) {
    return <BriefHead kind="Release preview" name={closed ? "Preview closed" : "Preview expired"}>
      <StatusPill info={{ tone: "wait", label: "Review unavailable" }} />
      <p role="status">{closed ? "Refresh briefs to check the current release." : "Request a fresh preview."}</p>
    </BriefHead>;
  }
  const active = gate?.matches(scope);

  return <>
    {active || !preview.can_approve ? <ReleaseDetails item={preview} /> : <>
      <BriefHead kind="Release preview" name={words(preview.view.kind)}>
        <Id name="preview" value={preview.id} /> Expires <Safe text={formatUtc(preview.expires_at)} />
      </BriefHead>
      <div className="brief-body">
        <Section title="Review">
          <div className="brief-line">Audience <Id name="audience" value={preview.audience.id} /></div>
          {available(scope) ? <button type="button" className="btn primary" onClick={() => setGate(approvalFor(scope))}>Review preview</button>
            : <p>This preview cannot be approved.</p>}
        </Section>
      </div>
    </>}
    {gate && active && <div className="brief-commands">
      <button type="button" className="btn primary" onClick={() => {
        setSent(true);
        void gate.submit(scope, approve)?.catch(() => undefined);
      }}>Approve release</button>
      <button type="button" className="btn" onClick={() => setGate(undefined)}>Close preview</button>
    </div>}
  </>;
}
