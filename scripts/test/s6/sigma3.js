import Sigma from "sigma";
import { drawStraightEdgeLabel } from "sigma/rendering";
import { sigmaRenderer } from "./sigma.js";

export const createRenderer = sigmaRenderer(Sigma, (settings, theme, draws) => {
  if (!theme) return settings;
  return {
    ...settings, defaultEdgeType:"arrow", labelSize:14, edgeLabelSize:12,
    labelColor:{color:theme.text}, edgeLabelColor:{color:theme.text},
    // A displayed ID can still end up elided or never reach fillText. Observe
    // Sigma's own Canvas program without substituting our own label painter.
    defaultDrawEdgeLabel(ctx, edge, source, target, config) {
      const fill = ctx.fillText;
      ctx.fillText = function(text, x, y) {
        const m = this.getTransform();
        const height = config.edgeLabelSize;
        draws.set(edge.key, { text, width:-2*x, height,
          x:m.e + m.c*(y-height/2), y:m.f + m.d*(y-height/2) });
        return fill.call(this, text, x, y);
      };
      try { drawStraightEdgeLabel(ctx, edge, source, target, config); }
      finally { ctx.fillText = fill; }
    },
  };
}, 3);
