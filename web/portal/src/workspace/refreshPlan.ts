/**
 * Which lists a stream event makes the workspace load again. A run of the detection service sends
 * many events: only the lists that an event can change are loaded again, and the callers throttle them.
 */
export interface RefreshPlan {
  evidence: boolean;
  collections: boolean;
  findings: boolean;
  endpoints: boolean;
  graph: boolean;
  timeline: boolean;
  /** The runs, the open run with its steps, and the notes of the investigator. */
  investigations: boolean;
  reach: boolean;
  briefs?: boolean;
}

const NONE: RefreshPlan = { evidence: false, collections: false, findings: false, endpoints: false, graph: false, timeline: false, investigations: false, reach: false };
export const ALL_REFRESH: RefreshPlan = { evidence: true, collections: true, findings: true, endpoints: true, graph: true, timeline: true, investigations: true, reach: true, briefs: true };

const PLANS: Record<string, Partial<RefreshPlan>> = {
  "graph.updated": { graph: true },
  "graph.changed": { graph: true },
  "evidence.added": { evidence: true, collections: true, graph: true },
  "finding.recorded": { findings: true, timeline: true, graph: true },
  "finding.updated": { findings: true, timeline: true },
  // The analysis state is a field of the evidence item, so the evidence list loads again too.
  "detection.updated": { evidence: true, findings: true, timeline: true, graph: true },
  "collection.updated": { collections: true, endpoints: true, evidence: true, graph: true },
  "collection.requested": { collections: true, endpoints: true, graph: true },
  "collection.flow_attached": { collections: true, endpoints: true },
  // The investigator writes run, step and note events. None of them changes a list of the case.
  "agent.run": { investigations: true },
  "agent.step": { investigations: true },
  "agent.note": { investigations: true },
  "reach.updated": { reach: true },
  "brief.invalidated": { briefs: true },
  "brief.issued": { briefs: true },
  "reach.access_changed": { ...ALL_REFRESH },
};

export function planFor(type: string): RefreshPlan {
  if (Object.prototype.hasOwnProperty.call(PLANS, type)) return { ...NONE, ...PLANS[type] };
  return { ...NONE, evidence: true, collections: true };
}
