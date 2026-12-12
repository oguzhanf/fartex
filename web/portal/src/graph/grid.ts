/**
 * The dots of the canvas. The dot grid is a background of one element that is a little larger than
 * the canvas. While the view pans, only the transform of the element changes (the compositor moves
 * it, nothing is painted again). The size of the tile changes only when the scale does.
 */
/** The gap of the dots in world units. */
export const DOT_GAP = 28;
/** The dots are never closer than this on the screen, in pixels. */
export const DOT_SPACING_MIN = 14;
/** How much larger than the canvas the grid element is: one tile, at its largest. */
export const GRID_OVERSCAN = 80;

/** The gap of the dots on the screen: doubled while they would be closer than the minimum. */
export function dotStep(scale: number): number {
  let step = DOT_GAP * (Number.isFinite(scale) && scale > 0 ? scale : 1);
  while (step < DOT_SPACING_MIN) step *= 2;
  return step;
}

/**
 * Where the grid element must start on one axis, so that one of its dots is at `origin`
 * (the screen position of the world origin). The result is in (-step, 0], which the overscan covers.
 */
export function gridShift(origin: number, step: number): number {
  const m = (((origin - step / 2) % step) + step) % step;
  return m === 0 ? 0 : m - step;
}
