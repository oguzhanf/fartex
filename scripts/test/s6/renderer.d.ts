import type { View, Size, P } from "../camera";
export function createRenderer(host: HTMLElement, size: Size, color: string): {
  add(nodes: (P & { id: string; color?: string })[], edges: { id: string; source: string; target: string }[]): void;
  render(view: View): Promise<unknown>;
  close(): void;
};
