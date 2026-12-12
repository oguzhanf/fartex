/**
 * How big a marker is in the shapes, as a fraction of its nominal size, for a scale. It grows with the scale, but never past
 * the room that a row has: at the far zoom the markers of one column (files, say, 200 of them) stay apart as dots, and do not join
 * into one bar.
 */
import { ROW_H } from "./layout";

/** The nominal size of the largest marker: the radius of a kind in the shapes. */
export const BASE_SHAPE = 11;

/** The least, so that a marker is still a dot. */
const MIN = 0.12;

export const shapeScale = (s: number): number => {
  const room = (0.8 * ROW_H * s) / (2 * BASE_SHAPE);
  return Math.max(MIN, Math.min(1.3, Math.max(0.45, 0.45 + 1.4 * s), room));
};
