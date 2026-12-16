// Invoked by TestOIDCOperatorBrowser. The provider and console both use
// throwaway TLS certificates, and each engine gets its own PostgreSQL schema.
import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { canLaunchWebKit, launchBrowser } from "./launch.js";

const [, , engine, origin, issuer] = process.argv;
assert.match(origin, /^https:\/\/localhost:\d+$/);
assert.match(issuer, /^https:\/\/127\.0\.0\.1:\d+$/);
if (engine === "webkit" && !canLaunchWebKit()) process.exit(12);
const width = { chromium: 1280, firefox: 820, webkit: 320 }[engine];
const browser = await launchBrowser(engine);
try {
  const context = await browser.newContext({
    viewport: { width, height: 840 },
    colorScheme: engine === "chromium" ? "light" : "dark",
    ignoreHTTPSErrors: true,
  });
  const errors = [];
  const page = await context.newPage();
  const postResults = [];
  page.setDefaultTimeout(10500);
  page.on("pageerror", (err) => errors.push(err.name));
  page.on("console", (msg) => {
    if (
      msg.type() === "error" &&
      /content security policy|script-src|style-src/i.test(msg.text())
    )
      errors.push("CSP");
  });
  page.on("request", (req) => {
    const u = new URL(req.url());
    if (![origin, issuer].includes(u.origin)) errors.push("external request");
    if (req.headers().authorization) errors.push("unexpected bearer");
    if (u.origin === issuer && req.headers()["x-protoflow-binding"])
      errors.push("session binding sent to provider");
  });
  page.on("response", (response) => {
    const u = new URL(response.url());
    if (
      response.request().method() === "POST" &&
      !u.pathname.startsWith("/api/auth/")
    )
      postResults.push(response.status());
    if (
      response.status() >= 400 &&
      !(response.status() === 401 && u.pathname === "/api/handlers")
    )
      errors.push(u.pathname + " " + response.status());
  });
  const get = (id) => page.locator("#" + id);
  const tab = async (hash) =>
    page.locator('nav a[href="#' + hash + '"]').click();
  const inspect = async (name) => {
    assert.equal(
      await page.evaluate(
        () => document.documentElement.scrollWidth > innerWidth,
      ),
      false,
      name + " horizontal overflow",
    );
    const text = await page.locator("body").textContent();
    for (const denied of [
      "private-body",
      "private-label",
      "private-error",
      "hidden-actor",
      "stock-one",
      "handler-stock",
      "hidden-review",
      "sensitive-fake-credential",
      "secret-unrelated-membership",
    ])
      assert.ok(!text.includes(denied), name + " unauthorized metadata");
    // WebKit's Playwright screenshot helper injects inline styles. Exercise
    // the whole flow with the strict CSP intact, without that injection.
    if (process.env.PROTOFLOW_CAPTURES && engine !== "webkit") {
      const dir = process.env.PROTOFLOW_CAPTURES;
      await mkdir(dir, { recursive: true });
      await page.screenshot({
        caret: "initial",
        animations: "disabled",
        path: join(dir, "sso-" + engine + "-" + name + ".png"),
      });
    }
  };
  const submit = async (label, reason, suffix) => {
    await get("modalHeading").filter({ hasText: label }).waitFor();
    assert.ok(await get("retry").isDisabled());
    await get("reason").selectOption(reason);
    assert.ok(await get("retry").isEnabled());
    assert.match(await get("selection").textContent(), /[a-f0-9]{64}/);
    await inspect(suffix);
    const response = page.waitForResponse(
      (r) =>
        new URL(r.url()).pathname.endsWith("/" + suffix) &&
        r.request().method() === "POST",
    );
    await get("retry").click();
    const res = await response;
    assert.equal(res.status(), 200);
    const req = res.request();
    assert.equal(req.headers()["x-protoflow-reason"], reason);
    assert.match(req.headers()["x-protoflow-binding"], /^[\w-]{43}$/);
    assert.match(
      new URL(req.url()).searchParams.get("revision"),
      /^[a-f0-9]{64}$/,
    );
    await get("confirm").waitFor({ state: "hidden" });
  };

  await page.goto(origin + "/");
  await get("signin").waitFor();
  assert.ok(await get("extraLink").isHidden());
  assert.ok(await get("overview").isHidden());
  assert.ok(await get("token").isHidden());
  await inspect("locked");
  await get("signin").click();
  await page.waitForURL(origin + "/#stream");
  await get("access").filter({ hasText: "riley" }).waitFor();
  assert.ok(await get("extraLink").isVisible());
  assert.equal(await get("extraLink").getAttribute("href"), "/deliveries");
  await get("events").filter({ hasText: "visible" }).waitFor();
  assert.match(await get("access").textContent(), /Limited operator/);
  const cookies = await context.cookies(origin);
  assert.equal(cookies.length, 1);
  assert.equal(cookies[0].name, "__Host-protoflow-session");
  assert.ok(
    cookies[0].httpOnly &&
      cookies[0].secure &&
      cookies[0].sameSite === "Strict",
  );
  assert.equal(await page.evaluate(() => document.cookie), "");
  assert.equal(
    await page.evaluate(() => localStorage.length + sessionStorage.length),
    0,
  );
  assert.equal((await context.cookies(issuer)).length, 0);
  await inspect("stream");

  await tab("overview");
  await get("list").filter({ hasText: "handler-orders" }).waitFor();
  assert.ok(await get("lock").isVisible());
  assert.ok(await get("raw").isHidden());
  assert.equal(await get("list").locator("details").count(), 2);
  await page.reload();
  await get("list").filter({ hasText: "handler-orders" }).waitFor();
  await inspect("overview");

  await tab("interruptions");
  const rows = get("recordRows");
  await rows.filter({ hasText: "readonly-interruption" }).waitFor();
  assert.equal(await rows.locator("article").count(), 2);
  assert.equal(
    await rows.getByRole("button", { name: /^Hold delivery/ }).count(),
    1,
  );
  assert.deepEqual(
    await get("recordTopic")
      .locator("option")
      .evaluateAll((opts) => opts.map((o) => o.value)),
    ["", "labels", "orders"],
  );
  await get("recordTopic").selectOption("orders");
  await rows.filter({ hasText: "needs-review" }).waitFor();
  await rows.locator("summary").click();
  await rows.filter({ hasText: "Recent lease expiries" }).waitFor();
  await inspect("interruptions");
  await rows.getByRole("button", { name: /^Hold delivery/ }).click();
  await get("cancel").click();
  assert.deepEqual(postResults, []);
  await rows.getByRole("button", { name: /^Hold delivery/ }).click();
  await submit("Hold this delivery", "investigation", "hold");
  await rows.filter({ hasText: "Held" }).waitFor();
  await rows.getByRole("button", { name: /^Release delivery/ }).click();
  await submit("Release this delivery", "release-approved", "release");
  await rows.filter({ hasText: "Available" }).waitFor();
  await tab("dead-letters");
  await get("queue").filter({ hasText: "label-one" }).waitFor();
  assert.equal(await get("queue").locator("button").count(), 0);
  assert.match(await get("queue").innerText(), /Read only/);
  await get("topic").selectOption("orders");
  await get("queue").filter({ hasText: "order-one" }).waitFor();
  await get("queue")
    .getByRole("button", { name: /Review dead letter/ })
    .click();
  await submit("Replay one message", "fault-fixed", "replay");
  await get("queueCount").filter({ hasText: "0 total" }).waitFor();
  assert.deepEqual(postResults, [200, 200, 200]);

  await tab("audit");
  await rows.filter({ hasText: "Fault fixed" }).waitFor();
  await get("recordNext").click();
  await get("recordRange").filter({ hasText: "Page 2" }).waitFor();
  assert.ok(await get("recordNext").isDisabled());
  await get("recordPrev").click();
  await get("recordRange").filter({ hasText: "Page 1" }).waitFor();
  await get("recordTopic").selectOption("orders");
  await rows.filter({ hasText: "Release approved" }).waitFor();
  assert.equal(await rows.locator("article").count(), 3);
  assert.equal(
    await rows.locator("article").filter({ hasText: "riley" }).count(),
    3,
  );
  await rows.locator("summary").first().click();
  assert.ok(await rows.getByText("Reviewed revision").first().isVisible());
  await inspect("audit");
  const logout = page.waitForResponse(
    (r) => r.url() === origin + "/api/auth/logout",
  );
  await get("lock").click();
  assert.equal((await logout).status(), 204);
  await get("signin").waitFor();
  assert.equal((await context.cookies(origin)).length, 0);
  assert.ok(await get("extraLink").isHidden());
  for (const id of [
    "recordTopic",
    "recordRows",
    "access",
    "events",
    "list",
    "queue",
    "selection",
  ])
    assert.ok(
      !(await get(id).textContent()).match(
        /riley|handler-orders|needs-review|order-one|visible/,
      ),
      id + " kept scoped data",
    );
  await page.reload();
  await get("signin").waitFor();
  assert.ok(await get("records").isHidden());
  assert.deepEqual(errors, []);
  await context.close();
} finally {
  await browser.close();
}
