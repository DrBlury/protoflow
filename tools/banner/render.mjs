import { createServer } from "node:http";
import { once } from "node:events";
import { readFile, mkdir, writeFile } from "node:fs/promises";
import { resolve, join } from "node:path";
import { chromium } from "playwright";

const mode = process.argv[2] ?? "preview";
if (!["serve", "preview", "render"].includes(mode))
  throw Error("Choose serve, preview or render");
const dir = resolve(process.argv[3] ?? "out/frames");
const inputs = ["index.html", "model.mjs", "renderer.mjs", "wordmark.mjs"];
const files = new Map(
  await Promise.all(
    inputs.map(async (name) => [
      "/" + name,
      await readFile(new URL(name, import.meta.url)),
    ]),
  ),
);
const server = createServer((req, res) => {
  let path = req.url.split("?")[0];
  if (path === "/") path = "/index.html";
  if (!files.has(path)) {
    res.writeHead(404);
    res.end();
    return;
  }
  res.setHeader(
    "Content-Type",
    path.endsWith("html") ? "text/html" : "text/javascript",
  );
  res.end(files.get(path));
});
server.listen(0, "127.0.0.1");
await once(server, "listening");
const url = "http://127.0.0.1:" + server.address().port + "/";
if (mode === "serve") console.log(url);
else {
  let browser;
  try {
    await mkdir(dir, { recursive: true });
    browser = await chromium.launch();
    const page = await browser.newPage();
    page.on("pageerror", (e) => console.error(e));
    await page.goto(url + "?render");
    await page.waitForFunction(
      () => typeof window.sample === "function",
      null,
      { timeout: 5000 },
    );
    const count = mode === "preview" ? 8 : 144;
    for (let i = 0; i < count; i++) {
      const image = await page.evaluate((t) => window.sample(t), i / count);
      await writeFile(
        join(dir, String(i).padStart(4, "0") + ".png"),
        Buffer.from(image, "base64"),
        { flag: "wx" },
      );
      if ((i + 1) % 24 === 0 || i === count - 1) console.log(i + 1, "/", count);
    }
  } finally {
    server.close();
    await browser?.close();
  }
}
