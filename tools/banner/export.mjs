// Export the same articulated model as an animated glTF 2.0 binary.
// A short sequence of poses keeps all the pleats and their phase offsets.
import { mkdir, writeFile } from "node:fs/promises";
import { dirname } from "node:path";
import { model } from "./model.mjs";
import { project } from "./renderer.mjs";

const output = process.argv[2] ?? "out/protoflow.glb";
const seconds = 6,
  samples = 36;
const mesh = {
  name: "Kingfisher",
  primitives: [],
  weights: new Array(samples - 1).fill(0),
};
const doc = {
  asset: { version: "2.0", generator: "Protoflow · Flight study" },
  scene: 0,
  scenes: [{ nodes: [0] }],
  nodes: [{ name: "Kingfisher", mesh: 0 }],
  meshes: [mesh],
  materials: [
    {
      name: "Folded paper",
      doubleSided: true,
      pbrMetallicRoughness: { metallicFactor: 0, roughnessFactor: 0.87 },
    },
  ],
  buffers: [{ byteLength: 0 }],
  bufferViews: [],
  accessors: [],
};
const chunks = [];
function attribute(data, columns = 3, vertex = true) {
  const values = new Float32Array(data);
  const buffer = doc.buffers[0];
  const view = {
    buffer: 0,
    byteOffset: buffer.byteLength,
    byteLength: values.byteLength,
  };
  if (vertex) view.target = 34962;
  const low = Array(columns).fill(Infinity),
    high = Array(columns).fill(-Infinity);
  for (let i = 0; i < values.length; i++) {
    const n = values[i],
      c = i % columns;
    if (!Number.isFinite(n)) throw Error("Non-finite coordinate");
    low[c] = Math.min(n, low[c]);
    high[c] = Math.max(n, high[c]);
  }
  chunks.push(Buffer.from(values.buffer));
  buffer.byteLength += values.byteLength;
  return (
    doc.accessors.push({
      bufferView: doc.bufferViews.push(view) - 1,
      componentType: 5126,
      count: data.length / columns,
      type: columns === 1 ? "SCALAR" : "VEC3",
      min: low,
      max: high,
    }) - 1
  );
}
function pose(t) {
  return model(t).flatMap((face) =>
    face.points.flatMap((point) => {
      const [x, y, z] = project(point, t);
      return [(x - 1430) / 530, (420 - y) / 530, z / 530];
    }),
  );
}
function linear(rgb) {
  return [16, 8, 0].map((bits) => {
    const c = ((rgb >> bits) & 255) / 255;
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
}
const start = pose(0);
const colors = model(0).flatMap((face) => face.colors.flatMap(linear));
const attributes = { POSITION: attribute(start), COLOR_0: attribute(colors) };
const targets = [];
for (let i = 1; i < samples; i++) {
  const frame = pose(i / samples);
  if (frame.length !== start.length)
    throw Error("Topology changed during flight");
  targets.push({ POSITION: attribute(frame.map((x, j) => x - start[j])) });
}
mesh.primitives.push({ attributes, targets, material: 0 });
const times = [],
  weights = [];
for (let i = 0; i <= samples; i++) {
  times.push((i * seconds) / samples);
  for (let j = 1; j < samples; j++) weights.push(i === j ? 1 : 0);
}
doc.animations = [
  {
    name: "Flight",
    channels: [{ sampler: 0, target: { node: 0, path: "weights" } }],
    samplers: [
      {
        input: attribute(times, 1, false),
        output: attribute(weights, 1, false),
        interpolation: "LINEAR",
      },
    ],
  },
];

function chunk(tag, bytes) {
  const buffer = Buffer.alloc(
    8 + bytes.length + ((4 - (bytes.length % 4)) % 4),
    32,
  );
  buffer.writeUInt32LE(buffer.length - 8, 0);
  buffer.write(tag, 4, 4, "ascii");
  bytes.copy(buffer, 8);
  return buffer;
}
const json = chunk("JSON", Buffer.from(JSON.stringify(doc)));
const bin = chunk("BIN\0", Buffer.concat(chunks));
const header = Buffer.alloc(12);
header.write("glTF");
header.writeUInt32LE(2, 4);
header.writeUInt32LE(header.length + json.length + bin.length, 8);
await mkdir(dirname(output), { recursive: true });
await writeFile(output, Buffer.concat([header, json, bin]), { flag: "wx" });
console.log("Wrote", output);
