import assert from "node:assert/strict";
import { test } from "node:test";
import { model, delta, cross, hinge, unit } from "./model.mjs";
import { project } from "./renderer.mjs";
const vertices = (t) =>
  model(t).flatMap((face) => face.points.map((p) => project(p, t)));

test("the wing joint is a rigid rotation", () => {
  const root = [1435, 370, -40],
    feather = [1050, 121, 458];
  const radius = Math.hypot(...delta(feather, root));
  for (let step = 0; step < 90; step++) {
    const v = hinge(feather, root, unit([1, 0.3, 0.2]), step / 10);
    assert.ok(Math.abs(Math.hypot(...delta(v, root)) - radius) < 1e-8);
  }
});

test("folds stay finite, clear of the type and within the frame", () => {
  const base = model(0);
  assert.ok(base.length > 200);
  for (let frame = 0; frame < 144; frame++) {
    const t = frame / 144,
      faces = model(t);
    assert.equal(faces.length, base.length);
    for (const [
      i,
      {
        points: [a, b, c],
        colors,
      },
    ] of faces.entries()) {
      assert.deepEqual(colors, base[i].colors);
      assert.ok(Math.hypot(...cross(delta(b, a), delta(c, a))) > 0);
      for (const p of [a, b, c]) {
        const [x, y, z] = project(p, t);
        assert.ok(
          x > 900 && x < 1950 && y > 24 && y < 745 && Number.isFinite(z),
          "a vertex left the flight area at frame " + frame,
        );
      }
    }
  }
});

test("flight has no duplicate endpoint or visible cut", () => {
  const a = vertices(0),
    b = vertices(1),
    next = vertices(1 / 144),
    prev = vertices(143 / 144);
  function distance(left, right) {
    return (
      left.reduce((n, p, i) => n + Math.hypot(...delta(p, right[i])), 0) /
      left.length
    );
  }
  assert.ok(distance(a, b) < 1e-8);
  const step = distance(a, next);
  assert.ok(
    step > 0.1 &&
      distance(a, prev) > 0.7 * step &&
      distance(a, prev) < 1.3 * step,
  );
  assert.ok(distance(a, vertices(0.25)) > 40);
});
