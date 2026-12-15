import * as sigma from "sigma";
import { DEFAULT_PRIMITIVES } from "sigma/primitives";
import { extremityArrow, pathLine } from "sigma/rendering";
import { sigmaRenderer } from "./sigma.js";

export const createRenderer = sigmaRenderer(sigma.Sigma ?? sigma.default, (settings, theme) => {
  if (!theme) return { settings };
  return {
    // v4 defaults to "positions", which would apply another scale factor
    // after the common zoomToSizeRatioFunction has converted world units.
    // Forcing all 6,699 labels overwhelmed SwiftShader in the whole-case
    // pilot. Keep all lines and force the three path captions. For the rest
    // Sigma chooses edges with two named endpoints. Its 50px grid admits
    // ~75 names per cell at focused zoom but only 1–2 at whole zoom.
    // Missing captions remain parity failures, including during motion.
    settings:{ ...settings, itemSizesReference:"screen", labelRenderedSizeThreshold:0,
      edgeLabelAnchors:"nodeLabels", labelGridCellSize:50, labelDensity:1 },
    primitives: {
      ...DEFAULT_PRIMITIVES,
      edges:{
        // This fixture contains no self-loops. One path also lets Sigma
        // generate its straight-only shader without a runtime path switch.
        ...DEFAULT_PRIMITIVES.edges, paths:[pathLine()], extremities:[extremityArrow()], defaultHead:"arrow",
        // Forced IDs alone do not disable the short-edge shader fade.
        label:{ fontSizeMode:"fixed", minVisibilityThreshold:0, fullVisibilityThreshold:0.001 },
      },
    },
    styles: {
      nodes:{ ...sigma.DEFAULT_STYLES.nodes, labelVisibility:"auto", labelPosition:"below",
        labelColor:theme.text, labelSize:14 },
      edges:{ ...sigma.DEFAULT_STYLES.edges, head:"arrow", labelVisibility:{attribute:"captionPolicy"}, labelPosition:"above",
        labelColor:theme.text, labelSize:12 },
    },
  };
}, 4);
