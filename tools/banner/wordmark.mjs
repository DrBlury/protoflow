// Hand-lettered italic wordmark. There are no system fonts or bitmaps.
const letters = {
  P: [
    123,
    "M0 0V-145H64Q119 -145 119 -96Q119 -40 60 -40H42V0ZM42 -73H58Q78 -73 78 -93Q78 -111 58 -111H42Z",
  ],
  r: [78, "M0 0V-107H38V-90Q51 -112 76 -109V-71Q38 -75 38 -39V0Z"],
  o: [
    122,
    "M58 2C-19 2 -19 -110 58 -110C135 -110 135 2 58 2ZM58 -32C84 -32 84 -76 58 -76C32 -76 32 -32 58 -32Z",
  ],
  t: [
    77,
    "M14 -77H0V-106H14V-137H53V-106H76V-77H53V-42Q53 -28 74 -33V-2Q14 13 14 -36Z",
  ],
  f: [
    76,
    "M13 0V-77H-1V-106H13Q12 -161 73 -153V-121Q50 -124 51 -106H73V-77H51V0Z",
  ],
  l: [45, "M0 0V-152H39V0Z"],
  w: [
    176,
    "M0 -106H41L51 -54L70 -106H103L120 -54L131 -106H172L142 0H106L86 -53L66 0H30Z",
  ],
};

function wordmark(ctx) {
  ctx.save();
  ctx.translate(77, 498);
  ctx.transform(0.796, 0, -0.27, 0.915, 0, 0);
  const color = ctx.createLinearGradient(0, -150, 0, 5);
  color.addColorStop(0, "#fff6d5");
  color.addColorStop(1, "#ffdea2");
  ctx.fillStyle = color;
  for (const c of "Protoflow") {
    const [width, d] = letters[c];
    ctx.fill(new Path2D(d), "evenodd");
    ctx.translate(width + 4.5, 0);
  }
  ctx.restore();

  const fill = (d, color) => {
    ctx.fillStyle = color;
    ctx.fill(new Path2D(d));
  };
  fill("M82 352L135 256L234 235Z", "#ff7417");
  fill("M82 352L135 256L163 274Z", "#ffac46");
  fill("M108 352L181 290L264 282Z", "#20deed");
  fill("M108 352L181 290L196 303Z", "#099cbe");
  fill("M129 352L189 325L231 352Z", "#ff7715");
}
const pi = Math.PI;
const tau = 2 * pi;
function noise(seed) {
  return () => (seed = (seed * 1664525 + 1013904223) >>> 0) / 4294967296;
}
function ribbon(s, i = 0) {
  // A short train maps an event entering the stream to the lower return leg.
  const curves = [
    [
      [-65, 129],
      [247, 260],
      [345, 31],
      [581, 170],
    ],
    [
      [581, 170],
      [817, 309],
      [1087, 322],
      [1054, 445],
    ],
    [
      [1054, 445],
      [1021, 568],
      [548, 530],
      [793, 662],
    ],
    [
      [793, 662],
      [1012, 780],
      [1410, 564],
      [1691, 678],
    ],
    [
      [1691, 678],
      [1832, 735],
      [1927, 757],
      [2070, 706],
    ],
  ];
  const j = Math.min(curves.length - 1, Math.floor(s * curves.length));
  const u = s * curves.length - j,
    q = 1 - u,
    p = curves[j];
  const weights = [q ** 3, 3 * q * q * u, 3 * q * u * u, u ** 3];
  const a = p.reduce((a, k, n) => a + k[0] * weights[n], 0);
  const b = p.reduce((a, k, n) => a + k[1] * weights[n], 0);
  const width = 0.85 + 0.27 * Math.cos(4 * pi * s);
  const derivative = [
    -3 * q * q,
    3 * q * q - 6 * q * u,
    6 * q * u - 3 * u * u,
    3 * u * u,
  ];
  const dx = p.reduce((a, k, n) => a + k[0] * derivative[n], 0);
  const dy = p.reduce((a, k, n) => a + k[1] * derivative[n], 0);
  const scale =
    (i * 9.2 * width * (1 - 0.42 * Math.exp(-((s - 0.55) ** 2) / 0.001))) /
    Math.hypot(dx, dy);
  return [a - scale * dy, b + scale * dx];
}

function base(ctx) {
  const rand = noise(19);
  const bg = ctx.createRadialGradient(1253, 361, 10, 1230, 386, 1390);
  bg.addColorStop(0, "#063852");
  bg.addColorStop(0.52, "#032737");
  bg.addColorStop(1, "#001423");
  ctx.fillStyle = bg;
  ctx.fillRect(0, 0, 1984, 794);

  // Irregular stippling and a repeatable, quiet print texture.
  for (let y = 16; y < 781; y += 11)
    for (let x = 360; x < 1800; x += 11) {
      const u = (x - 1068) / 570,
        v = (y - 374) / 282;
      const h = Math.abs(Math.sqrt(u * u + v * v) - 0.93);
      const a = Math.max(0, 1 - h * 3.1 - rand() * 0.23);
      if (a < 0.14 || (x < 926 && y > 310 && y < 524)) continue;
      ctx.fillStyle = "rgba(255,235,194," + a * a * 0.85 + ")";
      ctx.beginPath();
      ctx.arc(x + rand() * 2, y + rand() * 3, 1.5 * a + 0.1, 0, tau);
      ctx.fill();
    }
  for (let i = -4; i <= 4; i++) {
    const g = ctx.createLinearGradient(0, 0, 1950, 0);
    g.addColorStop(0, "#62dcec");
    g.addColorStop(0.28, i % 2 ? "#22cce1" : "#a6eeef");
    g.addColorStop(0.42, "#027892");
    g.addColorStop(0.67, "#52dce7");
    g.addColorStop(1, "#9fefed");
    ctx.lineWidth = i === 0 ? 3.7 : Math.abs(i) === 4 ? 1.5 : 2.55;
    ctx.strokeStyle = g;
    ctx.beginPath();
    for (let k = 0; k <= 540; k++) {
      const [x, y] = ribbon(k / 540, i);

      ctx.lineTo(x, y);
    }
    ctx.stroke();
  }
  wordmark(ctx);
  const img = ctx.getImageData(0, 0, ctx.canvas.width, ctx.canvas.height),
    d = img.data;
  for (let i = 0; i < d.length; i += 4) {
    const value = (rand() - 0.5) * 8 + (rand() - 0.5) * 8;
    d[i] += value;
    d[i + 1] += value;
    d[i + 2] += value;
  }
  ctx.putImageData(img, 0, 0);
}
export function backdrop(canvas) {
  const scale = canvas.width / 1984;
  const layer = document.createElement("canvas");
  layer.width = canvas.width;
  layer.height = canvas.height;
  const ground = layer.getContext("2d", { alpha: false });
  ground.scale(scale, scale);
  base(ground);
  const ctx = canvas.getContext("2d");
  return function paint(t) {
    ctx.drawImage(layer, 0, 0);
    ctx.save();
    ctx.scale(scale, scale);
    for (const phase of [0.216, 0.634, 0.815]) {
      const s = (t + phase) % 1;
      const [x, y] = ribbon(s),
        [px, py] = ribbon(Math.max(0, s - 0.001));

      for (let i = 1; i <= 21; i++) {
        const u = s - i * 0.0014;
        if (u < 0) break;
        const [tx, ty] = ribbon(u),
          [ex, ey] = ribbon(u + 0.00155);
        ctx.strokeStyle = "rgba(255,255,200," + 0.8 * (1 - i / 22) ** 2 + ")";
        ctx.lineWidth = 7 * (1 - i / 25);
        ctx.beginPath();
        ctx.moveTo(tx, ty);
        ctx.lineTo(ex, ey);
        ctx.stroke();
      }
      ctx.save();
      ctx.translate(x, y);
      ctx.rotate(Math.atan2(y - py, x - px));
      ctx.globalAlpha = Math.max(
        0,
        Math.min(1, (s - 0.005) * 35, (0.994 - s) * 25),
      );
      ctx.shadowBlur = 28 * scale;
      ctx.shadowColor = "#ffbf48";
      ctx.fillStyle = "#ffefa6";
      ctx.fillRect(-14, -14, 28, 28);
      ctx.shadowBlur = 0;
      ctx.fillStyle = "#fffcce";
      ctx.fillRect(-11, -11, 22, 22);
      ctx.restore();
    }
    ctx.restore();
  };
}
