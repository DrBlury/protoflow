// Orthographic software rasterizer. Chromium supplies a canvas for the
// lettering and final image encoding. All mesh coverage, shading, depth
// tests and texture coordinates are calculated here without a 3D engine.
import { model, delta, cross, dot, unit, hinge } from "./model.mjs";
import { backdrop } from "./wordmark.mjs";

const tau = Math.PI * 2;
const sun = unit([-0.58, -0.67, 0.75]),
  eye = unit([-0.4, -0.23, 1]);
const center = [1420, 460, 0];
const vertical = [0, 1, 0],
  axle = [0, 0, 1];
const unpack = (hex) => [hex >> 16, (hex >> 8) & 255, hex & 255];

export function project(p, t) {
  const f = t * tau;
  let v = hinge(p, center, vertical, 0.056 * Math.sin(f));
  v = hinge(v, center, axle, 0.036 * Math.sin(f * 2));
  return [
    1450 -
      16 * Math.sin(f) +
      24 * (1 - Math.cos(f * 2)) +
      0.884 * (v[0] - 1420),
    455 + 18 * Math.sin(f * 2 - 0.55) + 0.916 * (v[1] - 460),
    v[2],
  ];
}

function hash(x, y) {
  let h = Math.imul(x, 42739) ^ Math.imul(y, 89521);
  h = Math.imul(h ^ (h >>> 15), 0x2c1b3c6d);
  h = Math.imul(h ^ (h >>> 12), 0x297a2d39);
  return ((h ^ (h >>> 15)) >>> 0) / 4294967296;
}

function drawTriangle(face, points, data, depth, width, height, scale) {
  const [a, b, c] = points,
    ab = delta(b, a),
    ac = delta(c, a);
  const normal = cross(ab, ac);
  const area = normal[2];
  if (Math.abs(area) < 1e-3) return;
  const n = unit(normal).map((x) => (area < 0 ? -x : x));
  const diffuse = dot(n, sun),
    gloss = Math.max(0, dot(n, eye)) ** 19;
  const lum = 0.865 + 0.23 * diffuse;
  const corners = face.colors.map(unpack);
  const [p, q, r] = face.points,
    u = delta(q, p),
    v = delta(r, p);
  const x0 = Math.max(0, Math.floor(Math.min(a[0], b[0], c[0]))),
    x1 = Math.min(width - 1, Math.ceil(Math.max(a[0], b[0], c[0])));
  const y0 = Math.max(0, Math.floor(Math.min(a[1], b[1], c[1]))),
    y1 = Math.min(height - 1, Math.ceil(Math.max(a[1], b[1], c[1])));
  const inv = 1 / area;
  const dux = ac[1] * inv,
    duy = -ac[0] * inv,
    dvx = -ab[1] * inv,
    dvy = ab[0] * inv;
  const d0 = 1 / Math.hypot(dux + dvx, duy + dvy),
    d1 = 1 / Math.hypot(dux, duy),
    d2 = 1 / Math.hypot(dvx, dvy);
  for (let y = y0; y <= y1; y++) {
    let b1 = (x0 + 0.5 - a[0]) * dux + (y + 0.5 - a[1]) * duy;
    let b2 = (x0 + 0.5 - a[0]) * dvx + (y + 0.5 - a[1]) * dvy;
    for (let x = x0; x <= x1; x++, b1 += dux, b2 += dvx) {
      const b0 = 1 - b1 - b2;
      if (b0 < 0 || b1 < 0 || b2 < 0) continue;
      const offset = y * width + x;
      const z = a[2] + ab[2] * b1 + ac[2] * b2;
      if (z < depth[offset]) continue;
      depth[offset] = z;
      // Paper fibres follow the mesh, so they never swim across a fold.
      const us = p[0] + u[0] * b1 + v[0] * b2;
      const vt = p[1] + u[1] * b1 + v[1] * b2;
      const grit = hash(Math.floor(us * 0.7), Math.floor(vt * 0.7)) - 0.5;
      const grain = hash(Math.floor(us * 1.6), Math.floor(vt * 1.6)) - 0.5;
      const fibre = hash(Math.floor(us * 0.16), Math.floor(vt * 0.85)) - 0.5;
      const border = Math.min(b0 * d0, b1 * d1, b2 * d2) / scale;
      const bevel = border < 1 ? 35 * (1 - border) : 0;
      const shade =
        (0.91 + 0.1 * b1 + 0.09 * b2) * lum +
        grit * 0.14 +
        grain * 0.115 +
        fibre * 0.063;
      const spec = face.polished
        ? 0
        : bevel + gloss * 22 + (grit > 0.465 ? 19 : 0);
      for (let j = 0; j < 3; j++) {
        const c = b0 * corners[0][j] + b1 * corners[1][j] + b2 * corners[2][j];
        data[offset * 4 + j] = c * shade + spec;
      }
      data[offset * 4 + 3] = 255;
    }
  }
}

export function renderer(canvas, supersample = 2) {
  const layer = document.createElement("canvas"),
    screen = canvas.getContext("2d", { alpha: false });
  const width = (layer.width = canvas.width * supersample);
  const height = (layer.height = canvas.height * supersample);
  const scale = width / 1984;
  const depth = new Float32Array(width * height);
  const ctx = layer.getContext("2d");
  const pixels = ctx.createImageData(width, height);
  const base = backdrop(canvas);
  return (t) => {
    base(t);
    pixels.data.fill(0);
    depth.fill(-Infinity);
    for (const face of model(t)) {
      const points = face.points.map((p) => {
        const [x, y, z] = project(p, t);
        return [x * scale, y * scale, z];
      });
      drawTriangle(face, points, pixels.data, depth, width, height, scale);
    }
    ctx.putImageData(pixels, 0, 0);
    screen.imageSmoothingEnabled = true;
    screen.imageSmoothingQuality = "high";
    screen.drawImage(layer, 0, 0, canvas.width, canvas.height);
  };
}
