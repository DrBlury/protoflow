// Use this after npm run render. No ffmpeg dependency in the Go library.
import { execFileSync } from "node:child_process";
import { join } from "node:path";
import { stat } from "node:fs/promises";
import assert from "node:assert/strict";

const root = process.argv[2] ?? "out/frames";
const input = ["-framerate", "24", "-i", join(root, "%04d.png")];
for (let i = 0; i < 144; i++)
  await stat(join(root, String(i).padStart(4, "0") + ".png"));
function run(args) {
  execFileSync("ffmpeg", ["-nostdin", "-v", "error", "-n", ...input, ...args], {
    stdio: "inherit",
  });
}
run([
  "-c:v",
  "libx264",
  "-crf",
  "16",
  "-preset",
  "slow",
  "-an",
  "-pix_fmt",
  "yuv420p",
  "-movflags",
  "+faststart",
  "out/protoflow.mp4",
]);
const gif =
  "[0:v]fps=50/3,scale=860:344:flags=lanczos,split[a][b];[a]palettegen=max_colors=160:stats_mode=full[p];[b][p]paletteuse=dither=none:diff_mode=rectangle";
run([
  "-filter_complex",
  gif,
  "-gifflags",
  "+offsetting+transdiff",
  "-loop",
  "0",
  "out/protoflow.gif",
]);
for (const [file, width, height, count] of [
  ["out/protoflow.mp4", 1500, 600, 144],
  ["out/protoflow.gif", 860, 344, 100],
]) {
  const stream = JSON.parse(
    execFileSync("ffprobe", [
      "-v",
      "error",
      "-select_streams",
      "v:0",
      "-show_streams",
      "-of",
      "json",
      file,
    ]),
  ).streams[0];
  assert.deepEqual(
    [stream.width, stream.height, +stream.nb_frames, +stream.duration],
    [width, height, count, 6],
  );
  console.log(file, count, "frames over six seconds");
}
