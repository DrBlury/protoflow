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
    fullPage: name !== "recent",
    caret: "initial",
  });
}
// Traffic may already be in the thousands on a shared CI service. A display
// such as "1,234" or "1 234" is not a JavaScript number. Keep snapshots until
// pause so an in-flight browser poll cannot race an independent API fetch.
function sampleCounts(page, origin) {
  const pending = [];
  function observe(response) {
    if (response.url() !== origin + "/api/handlers" || !response.ok()) return;
    pending.push(
      response.json().then(
        (rows) =>
          rows.reduce(
            (sum, row) => sum + (row.stats?.messages_processed ?? 0),
            0,
          ),
        // A poll can be cancelled by Pause while the body is still in flight.
        () => null,
      ),
    );
  }
  page.on("response", observe);
  return async () => {
    page.off("response", observe);
    const totals = (await Promise.all(pending)).filter((v) => v > 0);
    assert.ok(totals.length > 0, "no completed positive handler snapshots");
    const { visible, expected } = await page.evaluate((values) => {
      const fmt = new Intl.NumberFormat();
      return {
        visible: document.getElementById("total").textContent,
        expected: values.map((n) => fmt.format(n)),
      };
    }, totals);
    assert.ok(
      expected.includes(visible),
      "displayed count " + visible + " differs from " + expected.join(", "),
    );
  };
}

async function waitForHandled(page) {
  await page.waitForFunction(() => {
    const value = document.getElementById("total")?.textContent;
    return (
      value && value !== "—" && value !== new Intl.NumberFormat().format(0)
    );
  });
}

// Keep the grouping boundary deterministic even when a short run has only
// processed a few records. This extra page leaves the live checks intact.
async function groupedCount(browser, origin, engine) {
  const page = await browser.newPage({
    locale: { chromium: "de-DE", firefox: "fr-FR", webkit: "en-US" }[engine],
    viewport: { width: 320, height: 740 },
  });
  try {
    page.setDefaultTimeout(7500);
    const check = sampleCounts(page, origin);
    const response = await fetch(origin + "/api/handlers");
    assert.equal(response.status, 200);
    const rows = await response.json();
    assert.ok(rows.length > 0);
    rows.forEach(({ stats }, i) => {
      stats.messages_processed = i ? 0 : 1_234_567;
    });
    await page.route(origin + "/api/handlers", (route) =>
      route.fulfill({ json: rows }),
    );
    await page.goto(origin);
    await waitForHandled(page);
    await page.locator("#pause").click();
    await page.getByText("Paused", { exact: true }).waitFor();
    await check();
    assert.equal(
      await page.evaluate(() => document.documentElement.scrollWidth),
      320,
    );
  } finally {
    await page.close();
  }
}

// Read-only operators can locate a delivery from either direction. A search
// matches across all subscribed topics before opening one queue.
async function inspectQueue(p, tag, reader) {
  const get = (id) => p.locator("#" + id);
  const entry = get("queue").locator(".letter");
  const field = get("lookupValue");
  const search = async (kind, value) => {
    await get("lookupKind").selectOption(kind);
    await field.fill(value);
    await get("lookupFind").click();
  };
  await search("message_id", "x".repeat(257));
  assert.equal(await field.evaluate((n) => n.validity.valid), false);
  await search("id", "9223372036854775808");
  assert.equal(await field.evaluate((n) => n.validity.valid), false);
  await search("message_id", reader);
  assert.equal(await field.inputValue(), "");
  await search("id", "9007199254740993");
  await get("queueCount").filter({ hasText: "0 matches" }).waitFor();
  assert.ok(await get("queueExport").isDisabled());
  assert.equal(
    await get("queue-total").textContent(),
    "No matching deliveries",
  );
  assert.equal(
    await get("queue-scope").textContent(),
    "0 of 4 input topics with matches",
  );
  assert.equal(await get("backlogs").locator("button").count(), 0);
  await get("topic").selectOption("orders.web");
  await get("queueCount").filter({ hasText: "0 matches" }).waitFor();
  const summary = p.waitForRequest(
    (r) =>
      new URL(r.url()).pathname === "/api/dlq/summary" &&
      new URL(r.url()).searchParams.get("correlation_id") === "parcel-1001",
  );
  await search("correlation_id", "parcel-1001");
  assert.equal((await summary).method(), "GET");
  await get("queue-total").filter({ hasText: "1 matching delivery" }).waitFor();
  assert.equal(
    await get("queue-query").textContent(),
    "Correlation ID · parcel-1001",
  );
  assert.equal(await get("topic").inputValue(), "labels.print");
  // Once the first match is selected, explicit choices survive polling.
  await get("topic").selectOption("orders.shop");
  await get("queueCount").filter({ hasText: "0 matches" }).waitFor();
  await get("refresh").click();
  await get("queueCount").filter({ hasText: "0 matches" }).waitFor();
  assert.equal(await get("topic").inputValue(), "orders.shop");
  await get("backlogs")
    .getByRole("button", { name: /labels\.print/ })
    .click();
  await get("queueCount").filter({ hasText: "1 match" }).waitFor();
  await capture(p, "lookup", tag);
  const saving = p.waitForEvent("download");
  await get("queueExport").click();
  const file = await saving;
  assert.equal(file.suggestedFilename(), "protoflow-dead-letters.json");
  const content = await readFile(await file.path(), "utf8");
  assert.ok(
    !content.includes(reader) && !content.includes("missed first delivery"),
  );
  const page = JSON.parse(content);
  assert.equal(page.total, 1);
  assert.equal(page.offset, 0);
  assert.equal(page.topic, "labels.print");
  assert.deepEqual(page.filter, { correlation_id: "parcel-1001" });
  assert.equal(page.items.length, 1);
  const one = page.items[0];
  assert.deepEqual(Object.keys(one).sort(), [
    "correlation_id",
    "failed_at",
    "id",
    "message_id",
    "retry_count",
    "revision",
  ]);
  assert.match(one.revision, /^[0-9a-f]{64}$/);
  assert.equal(typeof one.id, "string");
  await search("id", one.id);
  await entry.filter({ hasText: one.message_id }).waitFor();
  await entry
    .getByRole("button", { name: "Follow correlation parcel-1001" })
    .click();
  await get("flowTitle").filter({ hasText: "timeline" }).waitFor();
  await p
    .getByRole("button", { name: "Check all queues for request parcel-1001" })
    .click();
  await get("queueCount").filter({ hasText: "1 match" }).waitFor();
  assert.equal(await get("lookupKind").inputValue(), "correlation_id");
  assert.equal(await field.inputValue(), "parcel-1001");
  await entry
    .getByRole("button", { name: "Follow correlation parcel-1001" })
    .click();
  const jump = p
    .getByRole("button", {
      name: "Find in dead letters for message " + one.message_id,
    })
    .first();
  await jump.click();
  await entry.filter({ hasText: one.message_id }).waitFor();
  assert.equal(await get("topic").inputValue(), page.topic);
  assert.equal(await get("lookupKind").inputValue(), "message_id");
  assert.equal(await field.inputValue(), one.message_id);
  await get("lookupClear").click();
  await get("queueCount").filter({ hasText: "1 total" }).waitFor();
  assert.equal(await field.inputValue(), "");
  assert.equal(await get("queue-total").textContent(), "1 waiting for review");
  assert.equal(await get("queue-query").textContent(), "");
  return one.revision;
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
  let stale = false,
    reviewed,
    replays = 0,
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
    if (req.method() === "POST" && u.pathname.endsWith("/replay")) {
      replays++;
      if (!reviewed || u.searchParams.get("revision") !== reviewed)
        errors.push("missing revision");
      if (stale) {
        stale = false;
        u.searchParams.set("revision", "0".repeat(64));
        return route.continue({ url: u.href });
      }
    }
    return route.continue();
  });
  p.setDefaultTimeout(13900);
  const get = (id) => p.locator("#" + id);
  const click = (id) => get(id).click();
  const unlock = async (value) => {
    await get("token").fill(value);
    await p.getByRole("button", { name: "Unlock", exact: true }).click();
  };
  const checkCount = sampleCounts(p, origin);
  await p.goto(origin);
  await waitForHandled(p);
  await p.waitForFunction(
    () => document.querySelector("#rate").textContent !== "—",
  );
  await click("pause");
  await get("status").filter({ hasText: "Paused" }).waitFor();
  await checkCount();
  if (width === 320) await groupedCount(browser, origin, name);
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
  await get("access-guide")
    .filter({ hasText: "PROTOFLOW_OPERATIONS_READ_TOKEN" })
    .waitFor();
  await get("replay-guide")
    .filter({ hasText: "PROTOFLOW_OPERATIONS_TOKEN" })
    .waitFor();
  await capture(p, "unlock", tag);
  await unlock("x".repeat(42));
  await get("error").filter({ hasText: "denied" }).waitFor();
  assert.equal(await get("token").inputValue(), "");
  await unlock(reader);
  await get("queue-total").filter({ hasText: "1 waiting" }).waitFor();
  assert.equal(await get("topic").inputValue(), "labels.print");
  await get("lookupKind").selectOption("id");
  assert.match(await get("id-help").innerText(), /Queue ID/);
  await get("lookupKind").selectOption("message_id");
  assert.match(await get("id-help").innerText(), /one delivery/);
  await get("lookupKind").selectOption("correlation_id");
  assert.match(await get("id-help").innerText(), /related messages/);
  await get("topic").selectOption("orders.web");
  await get("queue").filter({ hasText: "No messages waiting" }).waitFor();
  await click("refresh");
  await get("queue").filter({ hasText: "No messages waiting" }).waitFor();
  assert.equal(await get("topic").inputValue(), "orders.web");
  const backlog = get("backlogs").getByRole("button", {
    name: /labels\.print/,
  });
  await backlog.click();
  await backlog.filter({ hasText: "labels.print" }).waitFor();
  assert.equal(await get("topic").inputValue(), "labels.print");
  await get("queue").filter({ hasText: "Read only" }).waitFor();
  await backlog.focus();
  const current = await backlog.elementHandle();
  await get("refresh").evaluate((btn) => btn.click());
  await p.waitForFunction((old) => !old.isConnected, current);
  await get("backlogs").locator("button:focus").waitFor();
  await current.dispose();
  assert.equal(
    await p.getByRole("button", { name: /^Review dead letter/ }).count(),
    0,
  );
  assert.equal(await get("access").textContent(), "Read only");
  reviewed = await inspectQueue(p, tag, reader);
  await get("lookupValue").fill("forget-on-lock");
  await click("lock");
  assert.equal(await get("lookupValue").inputValue(), "");
  assert.ok(await get("queueExport").isDisabled());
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
  assert.ok(await get("reviewGuard").isVisible());
  stale = true;
  const conflict = p.waitForResponse(
    (r) => r.request().method() === "POST" && r.url().includes("/replay?"),
  );
  await click("retry");
  assert.equal((await conflict).status(), 412);
  await get("toast").filter({ hasText: "changed after review" }).waitFor();
  await review.click();
  await capture(p, "confirm", tag);
  const post = p.waitForResponse(
    (r) => r.request().method() === "POST" && r.url().includes("/replay?"),
  );
  await click("retry");
  assert.equal((await post).status(), 200);
  await get("queue").filter({ hasText: "No messages waiting" }).waitFor();
  assert.equal(replays, 2);
  assert.equal(await get("topic").inputValue(), "labels.print");
  assert.equal(await get("queue-total").textContent(), "All queues clear");
  await p.getByRole("link", { name: "Live flow" }).click();
  await p.locator("#events .replayed").first().waitFor();
  await click("pause");
  await get("status").filter({ hasText: "Paused" }).waitFor();
  const recent = get("requests").getByRole("button");
  const requestIDs = await recent.locator("code").allTextContents();
  assert.ok(requestIDs.length > 0 && requestIDs.length <= 3);
  assert.equal(new Set(requestIDs).size, requestIDs.length);
  assert.ok(requestIDs.every((id) => /^parcel-\d+$/.test(id)));
  await capture(p, "recent", tag);
  await recent.first().press("Enter");
  await get("flowTitle").filter({ hasText: "timeline" }).waitFor();
  assert.equal(await get("trace").inputValue(), requestIDs[0]);
  assert.equal(await get("requests").innerText(), "");
  assert.equal(replays, 2, "Following an ID must never move a delivery");
  await click("reset");
  await recent.first().waitFor();
  await get("eventSearch").fill("does-not-exist");
  assert.ok(await get("recent").isHidden());
  await get("eventSearch").fill("");
  await recent.first().waitFor();
  await click("pause");
  await get("status").filter({ hasText: "Live" }).waitFor();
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
  assert.equal(await p.locator("#events .lookup-link").count(), 0);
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
  assert.equal(await get("requests").innerText(), "");
  assert.equal(await get("trace").inputValue(), "");
  assert.equal(
    await p.evaluate(() => localStorage.length + sessionStorage.length),
    0,
  );
  assert.equal((await p.content()).includes(token), false);
  assert.equal((await p.content()).includes(reader), false);
  assert.equal(await get("backlogs").innerText(), "");
  // A local explorer can preselect the original submission. Consume its
  // link once, without fetching or exposing event data while locked.
  const atLock = protectedReads;
  await p.goto(origin + "/#stream/parcel-1001");
  await get("gate-title").filter({ hasText: "this request" }).waitFor();
  assert.equal(new URL(p.url()).hash, "#stream");
  assert.equal(protectedReads, atLock);
  await capture(p, "linked", tag);
  await unlock(reader);
  await get("flowTitle").filter({ hasText: "timeline" }).waitFor();
  assert.equal(await get("trace").inputValue(), "parcel-1001");
  await p.locator("#events .replayed").first().waitFor();
  await click("lock");
  assert.equal(await get("trace").inputValue(), "");
  assert.equal(await get("events").innerText(), "");
  assert.equal(await get("gate-title").textContent(), "Unlock message activity");
  assert.equal(replays, 2);
  const before = protectedReads;
  for (const bad of ["/bad", "ab%20cd", "a".repeat(32), "a?extra=1"]) {
    await p.goto(origin + "/#stream/" + bad);
    await p.waitForFunction(() => location.hash === "#stream");
    assert.match(await get("opHint").innerText(), /invalid request ID/);
    assert.equal(await get("trace").inputValue(), "");
  }
  // Simulate deployment configurations on the same dashboard. A deep link
  // must not prompt for credentials that this service cannot use.
  hint = "off";
  await p.goto(origin);
  await p.goto(origin + "/#stream/parcel-1001");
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
