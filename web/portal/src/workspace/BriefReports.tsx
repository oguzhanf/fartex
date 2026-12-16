import { Safe } from "../ui";
import { HashChip, Section } from "../uiWork";
import { formatUtc } from "../text";
import { BriefList, Id, SupportButton, words, type Citation, type OpenSupport } from "./BriefParts";
import { Prop, Props, Raw } from "./inspectorParts";
import type { ClaimView, ProductView, ScheduleView } from "./briefApi";

// The display projector may expand a 4096-character claim when it escapes controls.
// Keep each Safe call bounded without hiding the end of text under review.
export function FullText({ text }: { text: string }) {
  if (text.length <= 4096) return <Safe text={text} />;
  const points = Array.from(text);
  const parts = [];
  for (let i = 0; i < points.length; i += 4096) {
    parts.push(<Safe key={i} text={points.slice(i, i + 4096).join("")} />);
  }
  return <>{parts}</>;
}


export function ClaimText({ claim }: { claim: ClaimView }) {
  return <>
    <p className="brief-copy"><FullText text={claim.text} /></p>
    {claim.qualifiers.map((q, i) => <p key={i} className="brief-copy muted">Qualifier · <FullText text={q} /></p>)}
  </>;
}

export function Product({ product, openSupport, embedded }: { product: ProductView; openSupport?: OpenSupport; embedded?: boolean }) {
  const { record, update } = product;
  return <article className="brief-product">
    <Section title="Report">
      {!embedded && <h2 className="insp-name"><Safe text={words(product.kind)} /></h2>}
      <Props>
        <Prop name="Draft"><Safe text={words(product.draft_mode)} /></Prop>
        <Prop name="Evidence cutoff"><Safe text={formatUtc(product.cutoff)} /></Prop>
      </Props>
    </Section>
    {update && <Section title="Update">
      <Props>
        <Prop name="Previous issue">{update.previous_release_id ? <Id name="previous release" value={update.previous_release_id} /> : "No prior issue"}</Prop>
        <Prop name="Next update"><Safe text={formatUtc(update.next_due)} /></Prop>
      </Props>
      {!update.entries?.length && update.previous_release_id && <p>No material change.</p>}
      {(update.entries ?? []).map((entry, i) => <div key={i} className="brief-line">
        <Safe text={words(entry.kind)} />
        {entry.before && <>Before <Id name="prior claim" value={entry.before.id} /></>}
        {entry.after && <>After <Id name="current claim" value={entry.after.id} /></>}
        {entry.reason && <>Reason <Id name="reason" value={entry.reason.id} /></>}
      </div>)}
    </Section>}
    {product.sections.map((section, i) => <section key={i} className="insp-section">
      <header><h3><Safe text={words(section.code)} /></h3></header>
      {!section.claims.length && !["changes", "next_due"].includes(section.code) && <p>No reviewed information available.</p>}
      {section.claims.map(c => <div className="brief-paragraph" key={c.id}>
        <ClaimText claim={c} />
        <div className="brief-line">
          <Safe text={words(c.certainty)} className="muted" />
          {[...c.support, ...c.contrary].map((ref, j) => <span key={j}>
            {j >= c.support.length && "Contrary · "}
            {openSupport ? <SupportButton refValue={ref} number={j + 1} openSupport={openSupport} /> :
              <><Safe text={words(ref.kind)} /> <Id name="reference" value={ref.id} /></>}
          </span>)}
        </div>
      </div>)}
    </section>)}
    <Section title="Verification">
      <Props>
        <Prop name="Record digest"><HashChip name="record" hash={record.digest} /></Prop>
        <Prop name="Report digest"><HashChip name="report" hash={product.digest} /></Prop>
      </Props>
    </Section>
  </article>;
}

export function BriefReports({ products, schedules, openSupport, citation }: {
  products: ProductView[]; schedules: readonly ScheduleView[]; openSupport: OpenSupport; citation?: Citation;
}) {
  return <>
    {schedules.length > 0 && <details className="brief-schedules">
      <summary>Update schedules ({schedules.length})</summary>
      {schedules.map(s => <div key={s.id} className="brief-line">
        <Id name="schedule" value={s.id} /> Audience <Id name="audience" value={s.audience_id} />
        {s.enabled ? "Enabled" : "Disabled"}
        {s.next_due_at && <>Next due <Safe text={formatUtc(s.next_due_at)} /></>} · Missed slots {s.missed_slots}
        <Raw full value={s} />
      </div>)}
    </details>}
    <BriefList page="reports" rows={products} rowKey={p => p.kind + p.digest} citation={citation}
      text={p => [words(p.kind), words(p.draft_mode), ...p.sections.map(s => words(s.code))].join(" ")}
      columns={[
        { key: "report", header: "Report", width: 240, min: 158, grow: true, sort: p => p.kind, render: p => <Safe text={words(p.kind)} /> },
        { key: "mode", header: "Draft", width: 182, priority: 2, render: p => <Safe text={words(p.draft_mode)} /> },
        { key: "cutoff", header: "Evidence cutoff", width: 214, priority: 3, sort: p => p.cutoff, render: p => <Safe text={formatUtc(p.cutoff)} /> },
        { key: "claims", header: "Claims", width: 84, priority: 1, align: "right", render: p => p.sections.reduce((n, s) => n + s.claims.length, 0) },
      ]}>
      {product => <div className="brief-body">
        <Product product={product} openSupport={openSupport} />
        <Raw full value={product} />
      </div>}
    </BriefList>
  </>;
}
