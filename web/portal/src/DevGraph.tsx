import { lazy, Suspense, useCallback, useMemo, useState } from "react";
import { allFilters, type Filters } from "./graph/filter";
import { layoutSlots } from "./graph/layout";
import { buildModel, type GraphView as ViewName, type WorkView } from "./graph/model";
import { syntheticCase } from "./graph/synthetic";
import { RelationshipInspector, useRelationshipLabels, type RelationshipDetail } from "./graph/RelationshipTools";
import { Mark } from "./Icons";

const GraphView = lazy(() => import("./graph/GraphView"));

/**
 * Development demo at `#/dev/graph?n=5000`: a synthetic case drawn by the same
 * graph component that the workspace uses. It reads no case data and is not linked from the portal.
 */
export default function DevGraph({ n, open = false }: { n: number; open?: boolean }) {
  const built = useMemo(() => {
    const t0 = performance.now();
    const s = syntheticCase(n, { open });
    const model = buildModel(s.input, { expanded: s.expanded });
    const slots = layoutSlots(model, new Map());
    return { model, slots, ms: Math.round(performance.now() - t0) };
  }, [n, open]);
  const [sel, setSel] = useState<string | null>(null);
  const [relationship, setRelationship] = useState<RelationshipDetail | null>(null);
  const relationshipLabels = useRelationshipLabels();
  const [view, setView] = useState<ViewName>("trail");
  const onView = useCallback((v: WorkView) => setView(v === "hosts" ? "trail" : v), []);
  const select = useCallback((id: string | null) => setSel(id), []);
  const [fresh] = useState<ReadonlySet<string>>(() => new Set());
  const [filters, setFilters] = useState<Filters>(allFilters);
  const noop = useCallback(() => undefined, []);
  return (
    <div className="dev-graph">
      <header className="dev-head">
        <Mark />
        <h1>Graph demo</h1>
        <span className="muted mono">
          {built.model.nodes.length} nodes, {built.model.edges.length} edges, built in {built.ms} ms. Synthetic data.
        </span>
        <span className="grow" />
        <a href="#/">Back to the portal</a>
      </header>
      <div className="dev-body">
        <Suspense fallback={<div className="graph-note quiet">Loading the graph...</div>}>
          <GraphView {...relationshipLabels} selectedRelationshipId={relationship?.id} onInspectRelationship={setRelationship}
            model={built.model} slots={built.slots} selectedId={sel} fresh={fresh} loading={false} onSelectNode={select} onSeen={noop} canFold={false} onFold={noop} view={view} onView={onView} filters={filters} onFilters={setFilters} maximised={false} onToggleMaximise={noop} />
        </Suspense>
        {relationship && <RelationshipInspector detail={relationship} onClose={() => setRelationship(null)} />}
      </div>
    </div>
  );
}
