/**
 * Node shapes for Sigma: one WebGL program per kind. Each draws its shape, a
 * status ring inside the edge, and a ring pattern for certainty (solid, dashed
 * or dotted) in the fragment shader. One draw call covers all nodes of a kind,
 * so thousands of nodes stay smooth. No worker, no blob, no inline style.
 */
import { NodeProgram, type NodeProgramType, type ProgramInfo } from "sigma/rendering";
import { floatColor } from "sigma/utils";
import type { NodeDisplayData, RenderParams } from "sigma/types";

/**
 * One shape for each kind, never shared: case hexagon, endpoint square, collection diamond, evidence circle,
 * finding triangle, host wide box, account pentagon, process cross, file tall box, address slanted box.
 */
export const SHAPE = { circle: 0, square: 1, diamond: 2, hexagon: 3, triangle: 4, wide: 5, pentagon: 6, cross: 7, tall: 8, slant: 9 } as const;
export type ShapeName = keyof typeof SHAPE;

/** Ring patterns, as the number that the shader reads. +10 makes the ring pulse. */
export const RING_STYLE = { solid: 0, dashed: 1, dotted: 2, pulse: 10 } as const;

/** What a node carries for the shader, beside the fields that Sigma knows. */
export interface ShapeData {
  ringColor?: string;
  ringStyle?: number;
}

const VERTEX = /* glsl */ `
attribute vec4 a_id;
attribute vec4 a_color;
attribute vec4 a_ring;
attribute vec2 a_position;
attribute float a_size;
attribute float a_style;
attribute float a_angle;

uniform mat3 u_matrix;
uniform float u_sizeRatio;
uniform float u_correctionRatio;

varying vec4 v_color;
varying vec4 v_ring;
varying vec2 v_diff;
varying float v_radius;
varying float v_style;

const float bias = 255.0 / 254.0;

void main() {
  float size = a_size * u_correctionRatio / u_sizeRatio * 4.0;
  vec2 diff = size * vec2(cos(a_angle), sin(a_angle));
  gl_Position = vec4((u_matrix * vec3(a_position + diff, 1)).xy, 0, 1);
  v_diff = diff;
  v_radius = size / 2.0;
  v_ring = a_ring;
  v_style = a_style;
  #ifdef PICKING_MODE
  v_color = a_id;
  #else
  v_color = a_color;
  #endif
  v_color.a *= bias;
}
`;

const fragment = (shape: number) => /* glsl */ `
precision highp float;
#define SHAPE ${shape}

varying vec4 v_color;
varying vec4 v_ring;
varying vec2 v_diff;
varying float v_radius;
varying float v_style;

uniform float u_correctionRatio;
uniform float u_time;

const vec4 transparent = vec4(0.0, 0.0, 0.0, 0.0);

// Signed distance to the shape, in units of the node radius. Every shape fits inside the unit circle.
float sdf(vec2 p) {
  vec2 q = abs(p);
  #if SHAPE == 0
  return length(p) - 0.9;
  #elif SHAPE == 1
  return max(q.x, q.y) - 0.78;
  #elif SHAPE == 2
  return (q.x + q.y - 0.95) * 0.70710678;
  #elif SHAPE == 3
  return max(q.x * 0.8660254 + q.y * 0.5, q.y) - 0.8;
  #elif SHAPE == 4
  return max(q.x * 0.8660254 + p.y * 0.5, -p.y) - 0.45;
  #elif SHAPE == 5
  return max(q.x - 0.92, q.y - 0.5);
  #elif SHAPE == 6
  float d = -1.0e9;
  for (int i = 0; i < 5; i++) {
    float a = 0.9424778 + 6.2831853 * float(i) / 5.0;
    d = max(d, dot(p, vec2(cos(a), sin(a))));
  }
  return d - 0.78;
  #elif SHAPE == 7
  return min(max(q.x - 0.3, q.y - 0.88), max(q.x - 0.88, q.y - 0.3));
  #elif SHAPE == 8
  return max(q.x - 0.56, q.y - 0.88);
  #else
  vec2 s = vec2(p.x - 0.35 * p.y, p.y);
  return max(abs(s.x) - 0.62, abs(s.y) - 0.64);
  #endif
}

void main(void) {
  float aa = u_correctionRatio * 2.0 / v_radius;
  vec2 p = v_diff / v_radius;
  float d = sdf(p);

  #ifdef PICKING_MODE
  if (d > 0.0) gl_FragColor = transparent;
  else gl_FragColor = v_color;
  #else
  float cover = clamp(0.5 - d / aa, 0.0, 1.0);
  if (cover <= 0.0) {
    gl_FragColor = transparent;
    return;
  }
  float ringMask = 0.0;
  if (v_ring.a > 0.0) {
    float pattern = mod(v_style, 10.0);
    float pulse = v_style >= 10.0 ? 0.55 + 0.45 * sin(u_time * 5.0) : 1.0;
    float band = clamp(0.5 + (d + 0.26) / aa, 0.0, 1.0);
    float t = fract(atan(p.y, p.x) / 6.2831853 + 0.5);
    float dash = 1.0;
    if (pattern > 0.5 && pattern < 1.5) dash = step(fract(t * 10.0), 0.6);
    else if (pattern > 1.5) dash = step(fract(t * 20.0), 0.35);
    ringMask = band * dash * pulse * v_ring.a;
  }
  float alpha = cover * v_color.a;
  gl_FragColor = vec4(mix(v_color.rgb, v_ring.rgb, ringMask) * alpha, alpha);
  #endif
}
`;

const UNIFORMS = ["u_sizeRatio", "u_correctionRatio", "u_matrix", "u_time"] as const;
const NO_RING = "#00000000";

/** The shader reads time from here, so one clock serves every program. */
let clock: () => number = () => performance.now() / 1000;
export function setClock(fn: () => number): void {
  clock = fn;
}

export function createShapeProgram(shape: number): NodeProgramType {
  const { FLOAT, UNSIGNED_BYTE, TRIANGLES } = WebGLRenderingContext;
  class ShapeProgram extends NodeProgram<(typeof UNIFORMS)[number]> {
    getDefinition() {
      return {
        VERTICES: 3,
        VERTEX_SHADER_SOURCE: VERTEX,
        FRAGMENT_SHADER_SOURCE: fragment(shape),
        METHOD: TRIANGLES,
        UNIFORMS,
        ATTRIBUTES: [
          { name: "a_position", size: 2, type: FLOAT },
          { name: "a_size", size: 1, type: FLOAT },
          { name: "a_color", size: 4, type: UNSIGNED_BYTE, normalized: true },
          { name: "a_ring", size: 4, type: UNSIGNED_BYTE, normalized: true },
          { name: "a_style", size: 1, type: FLOAT },
          { name: "a_id", size: 4, type: UNSIGNED_BYTE, normalized: true },
        ],
        CONSTANT_ATTRIBUTES: [{ name: "a_angle", size: 1, type: FLOAT }],
        CONSTANT_DATA: [[0], [(2 * Math.PI) / 3], [(4 * Math.PI) / 3]],
      };
    }

    processVisibleItem(nodeIndex: number, i: number, data: NodeDisplayData & ShapeData): void {
      const a = this.array;
      a[i++] = data.x;
      a[i++] = data.y;
      a[i++] = data.size;
      a[i++] = floatColor(data.color);
      a[i++] = floatColor(data.ringColor ?? NO_RING);
      a[i++] = data.ringStyle ?? 0;
      a[i++] = nodeIndex;
    }

    setUniforms(params: RenderParams, { gl, uniformLocations }: ProgramInfo): void {
      gl.uniform1f(uniformLocations.u_correctionRatio, params.correctionRatio);
      gl.uniform1f(uniformLocations.u_sizeRatio, params.sizeRatio);
      gl.uniformMatrix3fv(uniformLocations.u_matrix, false, params.matrix);
      gl.uniform1f(uniformLocations.u_time, clock());
    }
  }
  return ShapeProgram as unknown as NodeProgramType;
}
