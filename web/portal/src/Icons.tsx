/**
 * Icons drawn for this project: simple 16px line icons. Each kind of object has
 * one icon and one shape, and the shape is the shape of its node in the graph.
 */

interface Def {
  d: string[];
  /** Circles as [cx, cy, r]. */
  c?: [number, number, number][];
}

const ICONS = {
  // Kinds. Hexagon, square, diamond, circle, triangle: as in the graph.
  case: { d: ["M8 1.5 13.5 4.75v6.5L8 14.5l-5.5-3.25v-6.5z"], c: [[8, 8, 1.2]] },
  endpoint: { d: ["M2.5 2.5h11v11h-11z", "M5.5 10.5h5", "M5.5 6.5h5"] },
  collection: { d: ["M8 1.5 14.5 8 8 14.5 1.5 8z", "M8 5.2v4.4", "M6.2 7.9 8 9.7l1.8-1.8"] },
  evidence: { d: ["M5.5 6.2h5", "M5.5 9.6h3"], c: [[8, 8, 6]] },
  finding: { d: ["M8 2 14.5 13.5h-13z", "M8 6.4v3.2", "M8 11.5v.1"] },
  group: { d: [], c: [[6, 6, 3.6], [10, 10, 3.6]] },
  // Things that evidence names. Each has a shape of its own, the shape of its node in the Activity view.
  host: { d: ["M1.5 4.5h13v7h-13z", "M4 8h.1", "M6.5 8h.1"] },
  account: { d: ["M8 1.8 14 6.3 11.7 13.7H4.3L2 6.3z"], c: [[8, 7, 1.5]] },
  process: { d: ["M6 1.8h4v4.2h4.2v4H10v4.2H6V10H1.8V6H6z"] },
  file: { d: ["M4.4 1.5h5.2l2.6 2.6v10.4H4.4z", "M6.4 8h3.4", "M6.4 10.6h3.4"] },
  address: { d: ["M5.2 3h9.3l-3.7 10H1.5z", "M6 8h.1", "M8.4 8h.1"] },
  // Navigation and actions.
  workspace: { d: ["M4.4 6.6 7 4.4", "M4.4 9.4 7 11.6", "M9.2 4.4h2.2", "M9.2 11.6h2.2"], c: [[3.4, 8, 1.7], [8, 3.8, 1.7], [8, 12.2, 1.7], [12.7, 3.8, 1.7], [12.7, 12.2, 1.7]] },
  list: { d: ["M2.5 4h11", "M2.5 8h11", "M2.5 12h11"] },
  search: { d: ["M10.2 10.2 14 14"], c: [[7, 7, 4.5]] },
  panel: { d: ["M2 2.5h12v11H2z", "M2 9.5h12"] },
  sidebar: { d: ["M2 2.5h12v11H2z", "M6 2.5v11"] },
  inspector: { d: ["M2 2.5h12v11H2z", "M10 2.5v11"] },
  chevronLeft: { d: ["M9.8 3.5 5.3 8l4.5 4.5"] },
  chevronRight: { d: ["M6.2 3.5 10.7 8l-4.5 4.5"] },
  chevronDown: { d: ["M3.5 6.2 8 10.7l4.5-4.5"] },
  close: { d: ["M3.5 3.5l9 9", "M12.5 3.5l-9 9"] },
  copy: { d: ["M5.5 5.5h8v8h-8z", "M10.5 5.5v-3h-8v8h3"] },
  download: { d: ["M8 2v8.5", "M4.7 7.4 8 10.7l3.3-3.3", "M2.5 13.5h11"] },
  upload: { d: ["M8 10.5V2", "M4.7 5.1 8 1.8l3.3 3.3", "M2.5 13.5h11"] },
  plus: { d: ["M8 3v10", "M3 8h10"] },
  signout: { d: ["M6.5 2.5h-4v11h4", "M6 8h8", "M11.2 5.2 14 8l-2.8 2.8"] },
  keyboard: { d: ["M1.5 4h13v8h-13z", "M4 6.8h.1", "M6.7 6.8h.1", "M9.3 6.8h.1", "M12 6.8h.1", "M4.5 9.4h7"] },
  fit: { d: ["M2 5.5V2h3.5", "M10.5 2H14v3.5", "M14 10.5V14h-3.5", "M5.5 14H2v-3.5"] },
  zoomIn: { d: ["M10.2 10.2 14 14", "M5 7h4", "M7 5v4"], c: [[7, 7, 4.5]] },
  zoomOut: { d: ["M10.2 10.2 14 14", "M5 7h4"], c: [[7, 7, 4.5]] },
  filter: { d: ["M2 3h12l-4.5 5.5V13l-3-1.5V8.5z"] },
  activity: { d: ["M1.5 8h3l2-5 3 10 2-5h3"] },
  legend: { d: ["M2.5 4h2", "M2.5 8h2", "M2.5 12h2", "M7 4h6.5", "M7 8h6.5", "M7 12h6.5"] },
  check: { d: ["M3 8.5 6.5 12 13 4.5"] },
  map: { d: ["M2 3.5 6 2.5v10l-4 1z", "M6 2.5l4 1v10l-4-1", "M10 3.5l4-1v10l-4 1z"] },
  maximise: { d: ["M9.5 2.5h4v4", "M13.5 2.5 9 7", "M6.5 13.5h-4v-4", "M2.5 13.5 7 9"] },
  stop: { d: ["M3.5 3.5h9v9h-9z"] },
  // The AI model and what it wrote: a four-point spark, and a speech bubble.
  spark: { d: ["M8 1.5 9.7 6.3 14.5 8 9.7 9.7 8 14.5 6.3 9.7 1.5 8 6.3 6.3z"] },
  note: { d: ["M2.5 3h11v8h-6l-3 2.5V11h-2z", "M5.5 6h5", "M5.5 8.4h3"] },
} satisfies Record<string, Def>;

export type IconName = keyof typeof ICONS;

export function Icon({ name, size = 16 }: { name: IconName; size?: number }) {
  const def: Def = ICONS[name];
  return (
    <svg
      className="icon"
      width={size}
      height={size}
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.4"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      {def.d.map((d) => (
        <path key={d} d={d} />
      ))}
      {def.c?.map(([cx, cy, r]) => (
        <circle key={`${cx}-${cy}`} cx={cx} cy={cy} r={r} />
      ))}
    </svg>
  );
}

/** The mark of the product: a hexagon with a dot, the shape of a case. */
export function Mark() {
  return (
    <svg className="mark" width="22" height="22" viewBox="0 0 22 22" aria-hidden="true" focusable="false">
      <path d="M11 1.5 19.2 6.2v9.6L11 20.5 2.8 15.8V6.2z" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
      <circle cx="11" cy="11" r="2.6" fill="currentColor" />
    </svg>
  );
}
