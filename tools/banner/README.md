# Protoflow in flight

An orange and blue kingfisher follows three messages through the weave. The six-second animation is built from geometry, hand-drawn lettering, Bézier curves and a deterministic paper texture. Everything needed to draw the artwork lives here. The animation uses no external images or fonts.

## Run the flight study

Use Node.js 22 or newer and npm in `tools/banner`. The native Go module has no browser dependency.

```sh
npm ci --ignore-scripts
npx playwright install chromium
npm test
npm start
```

Open the printed loopback address. Pause the flight or drag the slider to inspect a pose. Reduced motion starts on the first frame. Stop the local server with Ctrl+C.

## Export and verify

To encode the banner, install FFmpeg with libx264, palettegen and paletteuse, plus FFprobe. Start with an empty `out/` directory. The scripts refuse to overwrite existing frames and exports.

```sh
npm run preview
npm run model
npm run render
npm run encode
```

| Output under `out/` | Purpose |
| --- | --- |
| `preview/` | Eight poses to check the silhouette and gaps around the lettering |
| `protoflow.glb` | A portable, animated glTF 2.0 mesh with vertex colours |
| `frames/` | 144 frames at 1,500 × 600, sampled at 24 fps |
| `protoflow.gif` | 860 × 344, 100 frames with 60 ms per frame |
| `protoflow.mp4` | Full resolution H.264 loop with no audio |

Copy the GIF to `../../assets/banner.gif` after checking the cycle. Use a high-quality JPEG of frame `0000.png` as `../../assets/banner.jpg`. In Blender, import the GLB and choose Material Preview. The model contains the bird and its flight cycle. The scene adds the studio light, fold highlights, printed paper, message paths and wordmark.

## How to change the artwork

1. Edit [model.mjs](model.mjs) to move a crease, change the fan or adjust a wing joint. The two shoulders rotate around the body axis. The leading edge guides the twist of the outer feathers.
2. [renderer.mjs](renderer.mjs) projects each triangle, resolves visibility with a software depth buffer, interpolates the vertex colours and shades the surface. The shared canvas is sampled at twice the output resolution. [wordmark.mjs](wordmark.mjs) draws the type, grain, message paths and moving packets.
3. [export.mjs](export.mjs) samples the same mesh at 36 positions and interpolates its morph targets. Keep the topology and vertex order stable across the entire flight.
4. Run `npm test` to verify hinge radii, geometry, margins and the join between frames. The last encoded frame precedes the first by one sample. A repeated endpoint would add a short pause.
