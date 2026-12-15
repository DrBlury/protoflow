// An articulated paper kingfisher. The rest pose is in model coordinates,
// with +X forward, +Y down and +Z towards the observer. All folds have depth.
const pi = Math.PI;
const tau = 2 * pi;
export const delta = (a, b) => a.map((n, i) => n - b[i]);
export const cross = ([x, y, z], [u, v, w]) => [
  y * w - z * v,
  z * u - x * w,
  x * v - y * u,
];
export const dot = (a, b) => a[0] * b[0] + a[1] * b[1] + a[2] * b[2];
export function unit(a) {
  const m = Math.hypot(...a);
  return a.map((x) => x / m);
}
const mix = (a, b, t) => a.map((x, i) => x + t * (b[i] - x));

// Rodrigues' rotation formula about the line through pivot along axis.
export function hinge(p, pivot, axis, angle) {
  const d = delta(p, pivot),
    side = cross(axis, d),
    along = dot(axis, d);
  const c = Math.cos(angle),
    s = Math.sin(angle);
  return pivot.map(
    (x, i) => x + d[i] * c + side[i] * s + axis[i] * along * (1 - c),
  );
}

const ink = 0x071932,
  cobalt = 0x114983,
  azure = 0x0c87b1,
  cyan = 0x12d4eb,
  linen = 0xffecc1,
  sand = 0xe3b378,
  bronze = 0x85350e,
  ember = 0xe1430e,
  orange = 0xff7110,
  gold = 0xffaa36,
  snow = 0xfff8d5;

// Each side of the folded body shares a ridge from the back to the bill.
// Seams use the same vertices so they stay shut during a turn.
function body(triangle, t) {
  const back = [1328, 374, -14],
    neck = [1445, 378, 8],
    nape = [1542, 400, 38],
    crown = [1610, 406, 65],
    brow = [1696, 459, 98],
    forehead = [1749, 546, 120],
    nose = [1757, 568, 143],
    chin = [1695, 584, 115],
    throat = [1625, 582, 103],
    chest = [1495, 549, 78],
    belly = [1360, 607, 10],
    rump = [1231, 609, -35],
    base = [1140, 652, -59],
    tail = [1189, 538, -94],
    hip = [1209, 480, -75],
    shoulder = [1447, 477, 165],
    keel = [1351, 584, 117],
    flank = [1215, 566, 24],
    rib = [1326, 509, 114],
    bib = [1496, 458, 184],
    mask = [1613, 494, 195],
    cheek = [1650, 548, 180],
    eye = [1662, 516, 198],
    ear = [1569, 537, 169],
    jaw = [1697, 561, 164],
    crest = [1614, 440, 162],
    cap = [1669, 490, 168],
    bill = [1915, 674, 218],
    lip = [1752, 598, 135],
    spine = [1409, 409, 118];
  // Dorsal ridge and the two metallic blue flashes above the eye.
  triangle(back, neck, spine, azure);
  triangle(neck, nape, spine, cobalt);
  triangle(nape, crown, spine, 0x295a84);
  triangle(spine, crown, crest, 0x102e52);
  triangle(crest, crown, brow, 0x497e9f);
  triangle(crest, brow, cap, 0x264f74);
  triangle(brow, forehead, cap, cobalt);
  triangle(brow, forehead, nose, 0x9ac4d5);
  triangle(spine, crest, cap, ink);
  triangle(cap, forehead, nose, 0x17305c);
  triangle(spine, cap, eye, 0x027eae);
  triangle(spine, eye, mask, cyan);
  triangle(eye, cap, nose, orange);
  triangle(eye, nose, jaw, ink);
  triangle(mask, eye, cheek, ink);
  triangle(cheek, eye, jaw, 0x153366);
  triangle(mask, cheek, ear, ember);
  triangle(bib, mask, ear, orange);
  triangle(spine, mask, bib, 0x17bfd8);
  triangle(spine, bib, shoulder, azure);
  triangle(shoulder, bib, ear, linen);
  triangle(shoulder, ear, chest, 0xcb3b0a);
  triangle(chest, ear, throat, 0xe2a451);
  triangle(ear, cheek, throat, linen);
  triangle(throat, cheek, jaw, snow);
  triangle(throat, jaw, chin, sand);
  triangle(jaw, nose, chin, bronze);
  triangle(nose, forehead, bill, 0x98b8d5);
  triangle(nose, bill, lip, 0x031426);
  triangle(chin, nose, lip, 0x1c3455);
  triangle(shoulder, chest, belly, sand);
  triangle(shoulder, belly, keel, 0xcf9451);
  triangle(shoulder, keel, rib, linen);
  triangle(keel, belly, rump, sand);
  triangle(keel, rump, flank, 0xffdb94);
  triangle(keel, flank, rib, snow);
  triangle(flank, rump, base, linen);
  triangle(rib, flank, tail, orange);
  triangle(rib, tail, hip, ember);
  triangle(rib, hip, back, cobalt);
  triangle(rib, back, spine, azure);
  triangle(rib, spine, shoulder, ember);
  triangle(tail, flank, base, bronze);

  // The eye is a low-poly lens with an off-axis catchlight.
  function lens(x, y, z, r, h, base, edge) {
    const ring = (a) => [x + Math.cos(a) * r, y + Math.sin(a) * r, z];
    for (let i = 0; i < 20; i++) {
      const a = (tau * i) / 20,
        b = (tau * (i + 1)) / 20;
      const color = i < 9 ? base : edge;
      triangle(ring(a), ring(b), [x, y, z + h], color, color, color, true);
    }
  }
  lens(1661, 519, 203, 21, 6, 0x041120, 0x11283a);
  lens(1662, 519, 211, 16, 6, 0x010b13, 0x03111a);
  lens(1656 + Math.sin(tau * t), 512, 219, 6.3, 1, snow, linen);
}

// A fan of feathers is corrugated along alternating raised and recessed
// pleats. Every primary has five triangles, a spine, and two tapered tips.
function fan(triangle, root, outline, pose, material) {
  for (let i = 0; i < outline.length - 1; i++) {
    const a = outline[i],
      b = outline[i + 1];
    const mid = mix(a, b, 0.4),
      f = i / (outline.length - 1);
    const knuckle = mix(root, mid, 0.62);
    const notch = mix(root, b, 0.82);
    const edge = mix(root, a, 0.82);
    mid[2] += 20;
    knuckle[2] += 28;
    const tip = mix(edge, mid, 0.43);
    tip[2] += 10;
    const [bright, shadow, point] = material(i);
    const fold = (p) => pose(p, f);
    const A = fold(root),
      B = fold(edge),
      C = fold(tip),
      D = fold(mid),
      E = fold(notch),
      F = fold(knuckle);
    triangle(A, B, F, bright);
    triangle(B, C, F, bright, point, bright);
    triangle(C, D, F, point, point, bright);
    triangle(A, F, E, shadow);
    triangle(F, D, E, shadow, point, bright);
  }
}

// Open wings rotate around the shoulders. The primaries follow the wrist
// a little later and twist into the return stroke.
function wings(triangle, t) {
  const theta = 2 * tau * t;
  const axis = unit([0.896, 0.06, 0.44]);
  const near = [1447, 477, 165],
    far = [1401, 390, -52];
  for (const sign of [-1, 1]) {
    const front = sign > 0;
    const shoulder = front ? near : far;
    const elbow = front ? [1281, 266, 345] : [1569, 304, -277];
    const fanRoot = front ? [1305, 359, 280] : [1497, 334, -173];
    const wrist = front ? [1184, 126, 477] : [1655, 261, -371];
    const stroke = 0.5 - 0.5 * Math.cos(theta);
    const flex = Math.sin(theta);
    function pose(p, f) {
      const extension = Math.min(1, Math.hypot(...delta(p, shoulder)) / 620);
      const roll = sign * (-0.51 * stroke + 0.035 * flex * extension);
      const point = hinge(p, shoulder, axis, roll);
      if (f === undefined || extension < 0.54) return point;
      // Small torsion around the leading edge, rooted at the shoulder.
      const spine = unit(delta(hinge(wrist, shoulder, axis, roll), shoulder));
      return hinge(
        point,
        shoulder,
        spine,
        sign * 0.15 * flex * f * (extension - 0.54),
      );
    }
    const ends = front
      ? [
          [1061, 12, 522],
          [935, 35, 497],
          [851, 72, 456],
          [830, 155, 426],
          [838, 247, 391],
          [907, 336, 360],
          [969, 402, 310],
          [1046, 444, 270],
          [1116, 487, 230],
          [1191, 508, 210],
        ]
      : [
          [1779, 35, -578],
          [1695, 39, -546],
          [1615, 45, -514],
          [1545, 80, -478],
          [1481, 110, -443],
          [1424, 160, -392],
          [1376, 221, -345],
          [1356, 295, -288],
          [1361, 355, -218],
        ];
    fan(triangle, fanRoot, ends, pose, (i) => {
      if (!front) return i < 2 ? [orange, ember, gold] : [gold, orange, linen];
      if (i === 0) return [orange, ember, orange];
      if (i < 2) return [orange, 0xc53309, gold];
      return [orange, 0xc63009, linen];
    });
    const shoulderBack = front ? [1255, 532, 125] : [1330, 380, -125];
    const corner = front ? [1322, 457, 257] : [1550, 398, -192];
    const edge = front ? [1322, 243, 302] : [1655, 275, -369];
    const tri = (a, b, c, ...palette) =>
      triangle(pose(a), pose(b), pose(c), ...palette);
    tri(shoulder, corner, shoulderBack, front ? ember : ink);
    tri(shoulderBack, corner, fanRoot, front ? 0xc6410e : 0x0b2548);
    tri(shoulderBack, fanRoot, ends.at(-1), front ? ember : gold);
    tri(fanRoot, elbow, corner, front ? 0xe65009 : 0x0f345c);
    tri(shoulder, corner, elbow, front ? orange : cobalt);
    tri(shoulder, elbow, edge, 0x0c1e39);
    tri(edge, elbow, wrist, 0x275782);
    tri(wrist, elbow, ends[0], orange);
    tri(elbow, ends[0], fanRoot, front ? ember : gold);
  }
}

export function model(t) {
  const faces = [];
  function triangle(a, b, c, one, two = one, three = one, polished = false) {
    if (Math.hypot(...cross(delta(b, a), delta(c, a))) < 1e-4) return;
    faces.push({ points: [a, b, c], colors: [one, two, three], polished });
  }
  const f = t * tau;
  const tailRoot = [1245, 511, -53];
  const tailOutline = [
    [1029, 568, -98],
    [977, 610, -112],
    [972, 673, -111],
    [1020, 724, -116],
    [1097, 704, -125],
  ];
  fan(
    triangle,
    tailRoot,
    tailOutline,
    (p) => hinge(p, tailRoot, unit([0, 0, 1]), -0.06 * Math.sin(f * 2)),
    (i) => (i === 0 ? [azure, ink, cyan] : [orange, ember, gold]),
  );
  body(triangle, t);
  wings(triangle, t);
  return faces;
}
