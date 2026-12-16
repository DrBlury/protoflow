import { test } from "node:test";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import { randomBytes } from "node:crypto";
import { mkdtemp, mkdir, rm, readFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { tmpdir, userInfo } from "node:os";
import { join } from "node:path";
import { createServer } from "node:net";
import { setTimeout as delay } from "node:timers/promises";
import assert from "node:assert/strict";
import { chromium, firefox, webkit } from "playwright";

const project = fileURLToPath(new URL("../../", import.meta.url));
const options = (process.env.PROTOFLOW_BROWSERS || "chromium").split(",");
const snapshots = process.env.PROTOFLOW_CAPTURES;
async function availablePort() {
  const listener = createServer();
  listener.listen(0, "127.0.0.1");
  await once(listener, "listening");
  const { port } = listener.address();
  await new Promise((resolve) => listener.close(resolve));
  return port;
}

async function start(t, binary) {
  const port = await availablePort();
  const origin = "http://127.0.0.1:" + port;
  const token = randomBytes(24).toString("hex"),
    reader = randomBytes(24).toString("hex");
  const proc = spawn(binary, ["--port", String(port)], {
    cwd: project,
    env: {
      ...process.env,
      PROTOFLOW_OPERATIONS_TOKEN: token,
      PROTOFLOW_OPERATIONS_READ_TOKEN: reader,
    },
    stdio: ["ignore", "ignore", "pipe"],
  });
  let leak = false;
  proc.stderr.on("data", (x) => {
    if (x.toString().includes(token) || x.toString().includes(reader))
      leak = true;
  });
  const stop = once(proc, "exit");
  t.after(async () => {
    if (proc.exitCode === null) proc.kill("SIGINT");
    await stop;
    assert.equal(leak, false);
  });
  for (let n = 0; n < 150; n++) {
    if (proc.exitCode !== null) throw Error("Parcel demo stopped");
    try {
      const r = await fetch(origin + "/api/handlers", {
        signal: AbortSignal.timeout(1000),
      });
      if (r.ok) return { origin, token, reader };
    } catch {}
    await delay(100);
  }
  throw Error("Parcel demo did not start");
}
async function capture(p, name, tag) {
  await p.evaluate(() => document.fonts.ready);
  assert.equal(
    await p.evaluate(() => document.documentElement.scrollWidth > innerWidth),
    false,
    tag + " " + name + " overflow",
  );
  // Playwright synchronizes WebKit screenshots by injecting a style element.
  // Keep the hashed stylesheet policy unchanged and capture with Chromium.
  // Every engine still checks page errors, CSP and horizontal overflow.
  if (!snapshots || !tag.startsWith("chromium-")) return;
  await mkdir(snapshots, { recursive: true });
  await p.screenshot({
    path: join(snapshots, tag + "-" + name + ".png"),
    fullPage: true,
    caret: "initial",
  });
}
async function visit(t, browser, binary, name, width, scheme) {
  const { origin, token, reader } = await start(t, binary);
  const ctx = await browser.newContext({
    viewport: { width, height: width > 640 ? 940 : 780 },
    colorScheme: scheme,
    reducedMotion: "reduce",
    acceptDownloads: true,
  });
  const tag = name + "-" + width + "-" + scheme;
  const p = await ctx.newPage();
  t.after(() => ctx.close());
  const errors = [];
  let replays = 0,
    hint = "",
    protectedReads = 0;
  p.on("pageerror", (err) => errors.push(err.name));
  p.on("console", (msg) => {
    if (
      msg.type() === "error" &&
      /content security policy|script-src|style-src/i.test(msg.text())
    )
      errors.push("CSP");
  });
  await p.route("**/*", (route) => {
    const req = route.request(),
      u = new URL(req.url());
    if (
      u.origin !== origin ||
      req.url().includes(token) ||
      req.url().includes(reader)
    ) {
      errors.push("unsafe request");
      return route.abort();
    }
    if (hint && u.pathname === "/api/handlers")
      return route.fulfill({
        json: [],
        headers: { "X-Protoflow-Operations": hint },
      });
    if (u.pathname.startsWith("/api/") && u.pathname !== "/api/handlers")
      protectedReads++;
    if (req.method() === "POST" && u.pathname.endsWith("/replay")) replays++;
    return route.continue();
  });
  p.setDefaultTimeout(13900);
  const get = (id) => p.locator("#" + id);
  const click = (id) => get(id).click();
  const unlock = async (value) => {
    await get("token").fill(value);
    await p.getByRole("button", { name: "Unlock", exact: true }).click();
  };
  await p.goto(origin);
  await p.waitForFunction(
    () => Number(document.getElementById("total").textContent) > 0,
  );
  await p.waitForFunction(
    () => document.querySelector("#rate").textContent !== "—",
  );
  await click("pause");
  await get("status").filter({ hasText: "Paused" }).waitFor();
  await get("query").fill("orders.web");
  await p.waitForFunction(
    () => document.querySelectorAll("details").length === 1,
  );
  await p.locator("summary").click();
  await click("pause");
  await get("status").filter({ hasText: "Live" }).waitFor();
  assert.equal(await p.locator("details[open]").count(), 1);
  await get("query").fill("");
  await capture(p, "overview", tag);
  await p.getByRole("link", { name: "Dead letters" }).click();
  await unlock("x".repeat(42));
  await get("error").filter({ hasText: "denied" }).waitFor();
  assert.equal(await get("token").inputValue(), "");
  await unlock(reader);
  await get("queue-total").filter({ hasText: "1 waiting" }).waitFor();
  assert.equal(await get("topic").inputValue(), "labels.print");
  await get("topic").selectOption("orders.web");
  await get("queue").filter({ hasText: "No messages waiting" }).waitFor();
  await click("refresh");
  await get("queue").filter({ hasText: "No messages waiting" }).waitFor();
  assert.equal(await get("topic").inputValue(), "orders.web");
  await p.getByRole("button", { name: "Inspect queue labels.print" }).click();
  assert.equal(await get("topic").inputValue(), "labels.print");
  await get("queue").filter({ hasText: "Read only" }).waitFor();
  assert.equal(
    await p.getByRole("button", { name: /^Review dead letter/ }).count(),
    0,
  );
  assert.equal(await get("access").textContent(), "Read only");
  await click("lock");
  await unlock(token);
  await get("topic").selectOption("labels.print");
  const review = p.getByRole("button", { name: /^Review dead letter/ }).first();
  await review.waitFor();
  await capture(p, "queue", tag);
  await review.click();
  await get("selection").filter({ hasText: "parcel-1001" }).waitFor();
  await click("cancel");
  assert.equal(replays, 0);
  await review.click();
  await capture(p, "confirm", tag);
  const post = p.waitForResponse(
    (r) => r.request().method() === "POST" && r.url().includes("/replay?"),
  );
  await click("retry");
  assert.equal((await post).status(), 200);
  await get("queue").filter({ hasText: "No messages waiting" }).waitFor();
  assert.equal(replays, 1);
  assert.equal(await get("topic").inputValue(), "labels.print");
  assert.equal(await get("queue-total").textContent(), "All queues clear");
  await p.getByRole("link", { name: "Live flow" }).click();
  await p.locator("#events .replayed").first().waitFor();
  await p
    .getByRole("button", {
      name: "Follow correlation parcel-1001",
      exact: true,
    })
    .first()
    .click();
  await get("flowTitle").filter({ hasText: "timeline" }).waitFor();
  await p.waitForFunction(() =>
    Array.from(document.querySelectorAll("#events .processed")).some((e) =>
      e.parentElement.innerText.includes("labels.print"),
    ),
  );
  assert.equal(await p.locator("#events .replayed").count(), 1);
  assert.ok((await p.locator("#events .failed").count()) > 0);
  const printer = p.locator(".lane").filter({ hasText: "labels.print" });
  await printer.filter({ hasText: "replayed → processed" }).waitFor();
  await printer.click();
  await p.waitForFunction(
    () => document.querySelectorAll("#events .event").length === 4,
  );
  await printer.click();
  assert.ok((await p.locator("#events .event").count()) > 4);
  await capture(p, "trace", tag);
  const download = p.waitForEvent("download");
  await click("export");
  const content = await readFile(await (await download).path(), "utf8");
  assert.ok(
    !content.includes(token) && !content.includes("missed first delivery"),
  );
  const rows = JSON.parse(content).items;
  assert.ok(
    rows.length >= 5 &&
      rows.every(
        (e) =>
          e.correlation_id === "parcel-1001" && !Object.hasOwn(e, "payload"),
      ),
  );
  await click("lock");
  await get("unlockForm").waitFor();
  assert.equal(await get("events").innerText(), "");
  assert.equal(
    await p.evaluate(() => localStorage.length + sessionStorage.length),
    0,
  );
  assert.equal((await p.content()).includes(token), false);
  assert.equal((await p.content()).includes(reader), false);
  assert.equal(await get("backlogs").innerText(), "");
  const before = protectedReads;
  // Simulate deployment configurations on the same dashboard. A deep link
  // must not prompt for credentials that this service cannot use.
  hint = "off";
  await p.reload();
  await get("inactive-title")
    .filter({ hasText: "Only handler statistics" })
    .waitFor();
  assert.equal(await get("token").isVisible(), false);
  assert.equal(await get("pause").isDisabled(), true);
  await p.getByRole("link", { name: "Dead letters" }).click();
  await get("inactive").waitFor();
  assert.equal(await get("token").isVisible(), false);
  hint = "flow";
  await p.reload();
  await get("inactive-title").filter({ hasText: "No native" }).waitFor();
  assert.equal(await get("token").isVisible(), false);
  await p.getByRole("link", { name: "Live flow" }).click();
  await get("token").waitFor();
  assert.equal(protectedReads, before);
  assert.deepEqual(errors, []);
}
function canLaunchWebKit() {
  if (process.platform !== "darwin") return true;
  if (process.env.CFFIXED_USER_HOME || process.env.HOME !== userInfo().homedir)
    return false;
  try {
    return !!execFileSync(
      "/usr/bin/security",
      ["default-keychain", "-d", "user"],
      { encoding: "utf8" },
    ).trim();
  } catch {
    return false;
  }
}
test(
  "Parcel dashboard with SQLite redelivery",
  { timeout: 300000 },
  async (t) => {
    const dir = await mkdtemp(join(tmpdir(), "protoflow-dash-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const file = join(
      dir,
      process.platform === "win32" ? "parcel.exe" : "parcel",
    );
    execFileSync(
      "go",
      ["build", "-buildvcs=false", "-o", file, "./examples/operations"],
      { cwd: project },
    );
    for (const name of options)
      await t.test(name, async (t) => {
        if (name === "webkit" && !canLaunchWebKit()) {
          t.skip("WebKit requires the user's normal home and default keychain");
          return;
        }
        // In the Linux GitHub container /github/home belongs to the runner,
        // which prevents Firefox starting under the container account.
        const launch = {};
        if (
          name === "firefox" &&
          process.platform === "linux" &&
          process.env.GITHUB_ACTIONS
        ) {
          launch.env = { ...process.env, HOME: userInfo().homedir };
        }
        const engine = await { chromium, firefox, webkit }[name].launch(launch);
        try {
          for (const [width, scheme] of [
            [1280, "light"],
            [320, "dark"],
          ]) {
            await t.test(String(width), (t) =>
              visit(t, engine, file, name, width, scheme),
            );
          }
        } finally {
          await engine.close();
        }
      });
  },
);
