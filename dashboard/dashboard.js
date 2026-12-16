(() => {
  "use strict";
  const $ = (id) => document.getElementById(id);
  function el(tag, css = "", text) {
    const node = document.createElement(tag);
    if (css) node.className = css;
    if (text !== undefined) node.textContent = text;
    return node;
  }
  function icon(name) {
    const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("aria-hidden", "true");
    const use = document.createElementNS(svg.namespaceURI, "use");
    use.setAttribute("href", "#" + name);
    svg.append(use);
    return svg;
  }
  function action(text, fn, label = "", cls = "") {
    const node = el("button", cls, text);
    if (label) {
      node.dataset.focusKey = label;
      // Composed buttons already expose their topic and count or timeline.
      node.setAttribute(text ? "aria-label" : "aria-description", label);
    }
    node.onclick = fn;
    return node;
  }
  const fmt = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 });
  const count = (n) => fmt.format(n ?? 0);
  const duration = (ms) =>
    !Number.isFinite(ms)
      ? "—"
      : ms < 1
        ? count(ms * 1000) + " µs"
        : ms >= 1000
          ? count(ms / 1000) + " s"
          : count(ms) + " ms";
  function clock(iso, day = false) {
    const d = new Date(iso);
    if (!Number.isFinite(d.getTime()) || d.getFullYear() < 1970) return "—";
    return d.toLocaleTimeString(undefined, {
      ...(day ? { month: "short", day: "numeric" } : {}),
      hourCycle: "h23",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    });
  }
  function pair(label, value) {
    const node = el("div");
    node.append(el("dt", "", label), el("dd", "", value));
    return node;
  }
  function matches(term, fields) {
    const words = term.trim().toLowerCase().split(/\s+/);
    const plain = fields.join(" ").toLowerCase();
    return words.every((x) => plain.includes(x));
  }
  function message(text) {
    $("error").hidden = !text;
    $("error").textContent = text;
  }
  let toastTimer;
  function notify(text) {
    $("toast").textContent = text;
    $("toast").hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      $("toast").hidden = true;
    }, 5000);
  }
  const theme = matchMedia("(prefers-color-scheme: dark)");
  const setTheme = (dark) => {
    document.documentElement.dataset.theme = dark ? "dark" : "light";
  };
  setTheme(theme.matches);
  theme.addEventListener("change", (e) => setTheme(e.matches));
  $("theme").onclick = () =>
    setTheme(document.documentElement.dataset.theme !== "dark");

  let paused = false,
    tab = "overview",
    timer,
    pending;
  function status(value, cls = "") {
    $("status").textContent = value;
    $("status").className = cls;
  }
  function pause(value) {
    paused = value;
    $("pause").replaceChildren(
      icon(paused ? "play" : "bars"),
      el("span", "", paused ? "Resume" : "Pause"),
    );
    const label = paused ? "Resume updates" : "Pause updates";
    $("pause").setAttribute("aria-label", label);
    $("pause").title = label + " (Space)";
    if (value) {
      cancelRead();
      status("Paused");
    } else refresh();
  }
  $("pause").onclick = () => pause(!paused);
  function cancelRead() {
    clearTimeout(timer);
    pending?.abort();
    pending = null;
  }
  class APIError extends Error {
    constructor(status) {
      super("Request failed");
      this.status = status;
    }
  }
  // The actual session handle is an HTTP-only cookie. A non-secret binding
  // prevents a reviewed action from running under a new login in another tab.
  const session = Symbol("SSO");
  let login = "",
    binding = "",
    expires,
    sessionTimer;
  function auth(access, headers = {}) {
    if (access === session) {
      headers["X-Protoflow-Session"] = "1";
      if (binding) headers["X-Protoflow-Binding"] = binding;
      return {
        credentials: "same-origin",
        referrerPolicy: "same-origin",
        headers,
      };
    }
    if (access) headers.Authorization = "Bearer " + access;
    return { credentials: "omit", headers };
  }
  function checkSession(response) {
    const current = response.headers.get("X-Protoflow-Binding"),
      seconds = Number(response.headers.get("X-Protoflow-TTL"));
    if (
      !current ||
      (binding && binding !== current) ||
      !Number.isInteger(seconds) ||
      seconds <= 0 ||
      seconds > 900
    )
      throw new APIError(401);
    binding = current;
    expires = Date.now() + seconds * 1000;
    clearTimeout(sessionTimer);
    sessionTimer = setTimeout(expireSession, seconds * 1000);
  }
  function expireSession() {
    if (token !== session) return;
    lock();
    message("Your session ended. Sign in again to continue.");
  }
  async function read(path, signal, access = "") {
    const response = await fetch(path, {
      signal,
      cache: "no-store",
      redirect: "error",
      ...auth(access),
    });
    if (!response.ok) throw new APIError(response.status);
    const data = await response.json();
    if (signal.aborted) return;
    if (access === session) checkSession(response);
    if (path === "/api/handlers" && !signal.aborted) {
      // Older hosts may omit the hint. Let the authenticated read decide.
      capability = response.headers.get("X-Protoflow-Operations") || "unknown";
      login = response.headers.get("X-Protoflow-Login") || "";
    }
    return data;
  }

  // Derive current activity from this browser's consecutive snapshots. A process
  // restart or a long gap starts a new series instead of producing negative rates.
  const samples = [];
  let handlers = [],
    previous,
    rowCache = new Map();
  function handlerData(list) {
    if (!Array.isArray(list)) throw Error("handlers");
    handlers = list;
    let total = 0,
      faults = 0,
      active = 0;
    for (const { stats } of list) {
      total += stats?.messages_processed || 0;
      faults += stats?.messages_failed || 0;
      active += stats?.backlog?.in_flight || 0;
    }
    $("first-message").hidden =
      total > 0 || active > 0 || !list.length || list.some((h) => !h.stats);
    $("open-flow").hidden =
      !capability || ["unknown", "off"].includes(capability);
    $("total").textContent = count(total);
    $("faults").textContent = count(faults);
    $("faults").classList.toggle("bad", faults > 0);
    $("active").textContent = count(active);
    const at = performance.now(),
      delta = previous ? (at - previous.at) / 1000 : 0;
    const valid =
      previous &&
      delta > 0 &&
      delta < 8 &&
      total >= previous.total &&
      faults >= previous.faults;
    if (!valid) samples.length = 0;
    const rate = valid ? (total - previous.total) / delta : 0;
    $("rate").textContent = valid ? count(rate) : "—";
    if (valid)
      samples.push({ at, rate, faults: (faults - previous.faults) / delta });
    else samples.push({ at, rate: 0, faults: 0 });
    previous = { at, total, faults };
    while (samples[0]?.at < at - 60000) samples.shift();
    chart(at);
    const inputs = new Set(list.map((h) => h.consume_queue).filter(Boolean));
    $("caption").textContent =
      count(list.length) +
      " registered handler" +
      (list.length === 1 ? "" : "s") +
      " · " +
      count(inputs.size) +
      " input topic" +
      (inputs.size === 1 ? "" : "s");
    showHandlers();
  }
  function chart(at) {
    const peak = Math.max(1, ...samples.map((s) => s.rate));
    const elapsed = (at - samples[0].at) / 1000;
    const windowSeconds = Math.min(60, Math.max(8, Math.ceil(elapsed / 4) * 4));
    document.querySelectorAll(".ticks span").forEach((label, i) => {
      if (i < 4) label.textContent = "−" + (windowSeconds * (4 - i)) / 4 + "s";
    });
    $("window").textContent =
      elapsed > 58 ? "Last minute" : Math.floor(elapsed) + "s observed";
    const points = samples.map((s) => ({
      x: (900 - ((at - s.at) * 0.9) / windowSeconds).toFixed(2),
      y: (115 - (107 * s.rate) / peak).toFixed(2),
      err: (115 - (107 * s.faults) / peak).toFixed(2),
    }));
    const line = (key) =>
      points.map((p, i) => (i ? "L" : "M") + p.x + " " + p[key]).join("");
    $("area").setAttribute("d", line("y") + "L900 115H" + points[0].x + "Z");
    $("trend").setAttribute("d", line("y"));
    $("loss").setAttribute(
      "d",
      samples.some((s) => s.faults > 0) ? line("err") : "",
    );
    $("peak").textContent = count(peak) + "/s";
    $("plot").setAttribute(
      "aria-label",
      "Peak rate " +
        count(Math.max(...samples.map((s) => s.rate))) +
        " handler attempts per second during " +
        Math.round((at - samples[0].at) / 1000) +
        " seconds of observations",
    );
  }
  function refreshRow(node, h) {
    const s = h.stats || {},
      lat = s.latency || {};
    let summary = node.querySelector("summary");
    if (!summary) {
      summary = el("summary", "row");
      const lead = el("div");
      const route = el("div", "route");
      route.append(el("span", "", h.consume_queue || "No input"));
      if (h.publish_queue)
        route.append(icon("right"), el("span", "", h.publish_queue));
      lead.append(el("strong", "", h.name), route);
      summary.append(lead);
      for (const label of ["Handled", "Failed", "p95"]) {
        const cell = el("span");
        cell.dataset.label = label;
        summary.append(cell);
      }
      summary.append(icon("down"));
      node.append(summary, el("dl", "detail"));
    }
    summary.children[1].textContent = h.stats
      ? count(s.messages_processed)
      : "—";
    summary.children[2].textContent = h.stats ? count(s.messages_failed) : "—";
    summary.children[2].classList.toggle("bad", s.messages_failed > 0);
    summary.children[3].textContent = lat.sample_size
      ? duration(lat.p95_ns / 1e6)
      : "—";
    const e = s.errors || {};
    const detail = node.lastElementChild;
    detail.replaceChildren(
      pair("Last handled", clock(s.last_processed_at, true)),
      pair("In flight", count(s.backlog?.in_flight)),
      pair("p50 latency", lat.sample_size ? duration(lat.p50_ns / 1e6) : "—"),
      pair("p99 latency", lat.sample_size ? duration(lat.p99_ns / 1e6) : "—"),
      pair("Validation failures", count(e.validation)),
      pair("Transport failures", count(e.transport)),
      pair("Downstream failures", count(e.downstream)),
      pair("Other failures", count(e.other)),
    );
  }
  function showHandlers() {
    const state = $("state").value,
      term = $("query").value;
    const listed = handlers.filter((h) => {
      if (!matches(term, [h.name, h.consume_queue, h.publish_queue]))
        return false;
      const s = h.stats || {};
      return (
        !state ||
        (state === "idle" && !s.messages_processed) ||
        (state === "faults" && s.messages_failed) ||
        (state === "busy" && s.backlog?.in_flight)
      );
    });
    $("count").textContent =
      listed.length === handlers.length
        ? listed.length
        : listed.length + " / " + handlers.length;
    const next = new Map(),
      list = $("list");
    list.querySelector(".empty")?.remove();
    for (const h of listed) {
      const k = JSON.stringify([h.name, h.consume_queue, h.publish_queue]);
      const node = rowCache.get(k) || el("details");
      next.set(k, node);
      refreshRow(node, h);
      if (!node.isConnected) list.append(node);
    }
    for (const [key, node] of rowCache) if (!next.has(key)) node.remove();
    rowCache = next;
    if (!listed.length)
      list.append(
        el(
          "div",
          "empty",
          handlers.length
            ? "No matching handlers. Clear the filters to see all routes."
            : "No handlers registered yet. Register a consumer to see its route and latency.",
        ),
      );
  }
  $("query").oninput = $("state").onchange = showHandlers;

  // The token is deliberately held in a closure. Never put it in a query string,
  // platform storage, error message or exported event bundle.
  let capability = "",
    token = "",
    auditing = false,
    events = [],
    visible = [],
    correlation = "",
    offset = 0,
    selection,
    snapshot,
    filter,
    pendingTopic,
    chooseMatch = false,
    groupedSearch = false,
    reviewable = new Set(),
    busy = false;
  const lookupLabels = {
    correlation_id: "Correlation ID",
    message_id: "Message ID",
    id: "Queue ID",
  };
  const pageSize = 20;
  function recordView() {
    return tab === "audit" || tab === "interruptions";
  }
  // Only offer credentials when the service can use them. A direct link
  // to a protected panel must check the same capability as Overview.
  function showAccess() {
    const off = capability === "off";
    const unavailable =
      off || (tab === "dead-letters" && capability === "flow");
    const overview = tab === "overview" && (!login || !!token);
    const parent = overview ? $("overviewHead") : $("opsHead");
    if ($("role").parentNode !== parent) parent.append($("role"));
    $("overview").hidden = !overview;
    $("ops").hidden = overview;
    $("raw").hidden = !!login;
    $("role").hidden = !token || (overview && !login);
    $("account").hidden = !login;
    $("unlockForm").hidden =
      $("access-guide").hidden =
      $("gateNote").hidden =
        login === "oidc";
    $("gate-title").textContent = login
      ? "Sign in to your console"
      : tab === "stream" && correlation
        ? "Unlock to follow this request"
        : "Unlock message activity";
    $("inactive").hidden = !unavailable;
    $("replay-guide").hidden = login === "oidc" || tab !== "dead-letters";
    $("token").setAttribute(
      "aria-describedby",
      tab === "dead-letters"
        ? "access-guide replay-guide gateNote"
        : "access-guide gateNote",
    );
    const locked = !token || !capability || unavailable;
    $("gate").hidden = !!token || !capability || unavailable;
    // Keep an explicit way to forget a token during a network failure,
    // including before the first authenticated response is available.
    $("lock").hidden = !token;
    $("lock").textContent = token === session ? "Sign out" : "Lock console";
    $("pause").disabled = !overview && locked;
    $("stream").hidden = locked || tab !== "stream";
    $("dead-letters").hidden = locked || tab !== "dead-letters";
    $("records").hidden = locked || !recordView();
    if (overview) return false;
    if (unavailable) {
      $("inactive-title").textContent = off
        ? "Only handler statistics are enabled"
        : "No native dead-letter queue";
      $("inactive-note").textContent = off
        ? "Configure an operations read token and restart this service to follow messages. For a new Hatch service, enable read access in the dashboard settings."
        : "Queue review requires a SQLite or PostgreSQL message transport with registered consumers. A separate application database does not enable it.";
      status("Unavailable");
      $("clock").textContent = "Handler statistics available";
    } else if (capability && !token) {
      status("Locked");
      $("clock").textContent = login
        ? "Sign in required"
        : "Operations token required";
    }
    return locked;
  }
  function lock() {
    cancelRead();
    clearTimeout(sessionTimer);
    expires = undefined;
    binding = "";
    token = "";
    auditing = false;
    $("audit-link").hidden = $("interruptions-link").hidden = true;
    resetRecords(true);
    if (login) {
      $("query").value = $("state").value = "";
      handlerData([]);
      samples.length = 0;
      previous = undefined;
    }
    correlation = "";
    reviewable.clear();
    groupedSearch = false;
    pendingTopic = undefined;
    lookup("correlation_id", "");
    $("lookup").hidden = true;
    events = [];
    visible = [];
    offset = 0;
    selection = null;
    $("token").value =
      $("trace").value =
      $("eventSearch").value =
      $("kind").value =
        "";
    $("recent").hidden = $("id-help").hidden = true;
    for (const id of ["events", "queue", "selection", "topic", "requests"])
      $(id).replaceChildren();
    clearSummary();
    $("token").value = "";
    $("access").textContent = "";
    $("access").removeAttribute("title");
    if ($("extraLink")) $("extraLink").hidden = true;
    $("access").hidden = true;
    $("toast").hidden = true;
    $("toast").textContent = "";
    $("reset").hidden = true;
    $("flowTitle").textContent = "Latest events";
    $("queueCount").textContent = "";
    $("pageRange").textContent = "";
    $("position").textContent = "";
    $("tracing").textContent = "";
    $("tracing").hidden = true;
    $("confirm").close();
    $("reason").value = "";
    $("gate").hidden = false;
    $("lock").hidden = $("stream").hidden = $("dead-letters").hidden = true;
    message("");
    showAccess();
  }
  window.addEventListener("pagehide", lock);
  async function accountRequest(path) {
    const response = await fetch("/api/auth/" + path, {
      method: "POST",
      cache: "no-store",
      redirect: "error",
      signal: AbortSignal.timeout(9000),
      ...auth(session),
    });
    if (!response.ok) throw new APIError(response.status);
    return response;
  }
  $("signin").onclick = async () => {
    message("");
    $("signin").disabled = true;
    try {
      const { url } = await (await accountRequest("start")).json();
      const target = new URL(url);
      if (target.protocol !== "https:" || target.username || target.password)
        throw Error("issuer");
      location.assign(target.href);
    } catch {
      message(
        "Could not start sign-in. Check the console address or ask the service owner for help.",
      );
    } finally {
      $("signin").disabled = false;
    }
  };
  $("lock").onclick = async () => {
    const signOut = token === session;
    lock();
    if (signOut) {
      $("signin").disabled = true;
      try {
        await accountRequest("logout");
        notify("Signed out of this console.");
      } catch {
        message(
          "View cleared. Sign-out was not confirmed. Reload and sign out again before leaving this device.",
        );
      } finally {
        $("signin").disabled = false;
        $("signin").focus();
      }
    } else $("token").focus();
  };
  $("unlockForm").onsubmit = (e) => {
    e.preventDefault();
    const value = $("token").value.trim();
    $("token").value = "";
    if (!/^[!-~]{32,256}$/.test(value)) {
      message(
        "Enter the full operations token, with no spaces or line breaks.",
      );
      $("token").focus();
      return;
    }
    token = value;
    refresh(true);
  };

  function narrow(id) {
    if (!/^[!-~]{0,256}$/.test(id.trim()) || id.trim() === token) {
      message(
        "Enter a correlation ID without spaces. Use only a request ID here.",
      );
      $("trace").value = correlation;
      return;
    }
    selectRequest(id.trim());
    if (tab !== "stream") location.hash = "stream";
    else refresh(true);
  }
  function selectRequest(id) {
    correlation = id;
    $("trace").value = correlation;
    events = visible = [];
    $("events").replaceChildren();
    $("tracing").replaceChildren();
    $("requests").replaceChildren();
    $("recent").hidden = true;
    $("export").disabled = true;
    $("reset").hidden = !correlation;
    $("eventSearch").value = $("kind").value = "";
    $("tracing").hidden = true;
  }
  $("correlate").onsubmit = (e) => {
    e.preventDefault();
    narrow($("trace").value);
  };
  $("reset").onclick = () => narrow("");
  function traceAction(id) {
    return id
      ? action(id, () => narrow(id), "Follow correlation " + id, "link")
      : el("span", "id", "No correlation ID");
  }
  // Group only the operations we actually saw. A correlation ID establishes
  // a relationship, while a message ID identifies a particular delivery.
  // Never infer an unobserved hop from the order of two timestamps.
  function summarize() {
    const groups = new Map();
    const host = $("tracing");
    host.hidden = !correlation;
    if (!correlation) {
      host.replaceChildren();
      return groups;
    }
    const fragment = document.createDocumentFragment();
    for (const ev of events.slice().reverse()) {
      if (!ev.message_id) continue;
      if (!groups.has(ev.message_id)) {
        groups.set(ev.message_id, {
          number: groups.size + 1,
          topic: ev.topic,
          steps: [],
        });
      }
      groups.get(ev.message_id).steps.push(ev.kind);
    }
    const header = el("div", "trace-title");
    header.append(
      el("strong", "", correlation),
      el(
        "span",
        "",
        groups.size +
          (groups.size === 1 ? " message ID" : " message IDs") +
          " in the window",
      ),
    );
    if (groupedSearch && reviewable.size) {
      const request = correlation;
      header.append(
        action(
          "Check all queues",
          () => {
            if (!token || !groupedSearch || !request || request !== correlation)
              return;
            pendingTopic = undefined;
            lookup("correlation_id", request);
            location.hash = "dead-letters";
          },
          "Check all queues for request " + request,
        ),
      );
    }
    fragment.append(header);
    const lanes = el("div", "lanes");
    const selected = $("eventSearch").value;
    for (const [id, g] of groups) {
      const number = String(g.number).padStart(2, "0"),
        name = g.topic || "Unknown topic",
        journey = g.steps.join(" → ");
      const button = action(
        "",
        () => {
          filterMessage(id);
        },
        "Filter message " + id,
        "lane",
      );
      button.setAttribute("aria-pressed", selected === id ? "true" : "false");
      const line = el("span", "lane-title");
      line.append(el("span", "number", number), el("b", "", name));
      button.append(line, el("span", "journey", journey));
      if (g.steps.includes("failed")) button.classList.add("attempt");
      lanes.append(button);
    }
    fragment.append(lanes);
    replaceResults("tracing", fragment);
    return groups;
  }
  function filterMessage(id) {
    $("eventSearch").value = $("eventSearch").value === id ? "" : id;
    $("kind").value = "";
    showEvents();
  }
  // Events arrive newest first. Show the earliest topic we still have per
  // request and keep the latest three groups. A recorded failure can have a
  // subsequent successful delivery, so don't summarize it as a pending job.
  function recentRequests() {
    const groups = new Map();
    if (!correlation && !$("eventSearch").value.trim() && !$("kind").value) {
      for (const event of events) {
        const id = event.correlation_id;
        if (!id || id === token || !/^[!-~]{1,256}$/.test(id)) continue;
        if (!groups.has(id)) {
          if (groups.size === 3) continue;
          groups.set(id, { at: event.at, size: 0, failures: 0 });
        }
        const item = groups.get(id);
        item.size++;
        if (event.topic) item.topic = event.topic;
        if (event.kind === "failed") item.failures++;
      }
    }
    const fragment = document.createDocumentFragment();
    for (const [id, info] of groups) {
      const button = action(
        "",
        () => {
          if (!token || correlation) return;
          narrow(id);
          $("reset").focus({ preventScroll: true });
        },
        "Show request " + id,
        "request-card",
      );
      const title = el("strong", "", info.topic || "Request");
      const caption = el(
        "span",
        "",
        clock(info.at) +
          " · " +
          count(info.size) +
          (info.size === 1 ? " event" : " events"),
      );
      if (info.failures)
        caption.append(
          el(
            "span",
            "failed-attempts",
            " · " +
              count(info.failures) +
              (info.failures === 1 ? " failed attempt" : " failed attempts"),
          ),
        );
      button.append(title, el("code", "", id), caption);
      fragment.append(button);
    }
    $("recent").hidden = !groups.size;
    replaceResults("requests", fragment);
  }
  function lookupHint() {
    const key = $("lookupKind").value;
    const hint =
      key === "id"
        ? "Use the number shown as Queue ID on a waiting delivery."
        : key === "message_id"
          ? "Copy the message ID for one delivery from Live flow."
          : "Use the request ID shared by related messages. You can also browse a topic below without an ID.";
    $("id-help").textContent =
      (groupedSearch ? "" : "Search is limited to this topic. ") + hint;
    $("lookupValue").placeholder =
      key === "id"
        ? "Queue number"
        : key === "message_id"
          ? "Exact message ID"
          : "Exact request ID";
  }
  function showEvents() {
    recentRequests();
    const kind = $("kind").value,
      term = $("eventSearch").value;
    visible = events.filter(
      (e) =>
        (!kind || kind === e.kind) &&
        matches(term, [
          e.handler,
          e.topic,
          e.message_id,
          e.correlation_id,
          e.instance || "",
        ]),
    );
    if (correlation) visible.reverse();
    $("position").textContent = visible.length + " shown";
    const groups = summarize();
    // A prior failure can remain in the history after a successful replay.
    // Only offer the shortcut on a failure still awaiting a known outcome.
    const pending = new Set();
    const seen = new Set();
    for (const ev of events) {
      if (!ev.message_id || !reviewable.has(ev.topic)) continue;
      if (!["processed", "failed", "replayed", "poisoned"].includes(ev.kind))
        continue;
      const key = ev.topic + "\n" + ev.message_id;
      if (seen.has(key)) continue;
      seen.add(key);
      if (ev.kind === "failed") pending.add(ev.id);
    }
    $("trace-tip").hidden = !!correlation;
    $("flowTitle").textContent = correlation
      ? "Request timeline · oldest first"
      : "Latest events · newest first";
    $("events").classList.toggle("flow", !!correlation);
    $("export").disabled = !visible.length;
    const fragment = document.createDocumentFragment();
    for (const event of visible) {
      const item = el("div", "event");
      const source = el("div");
      source.append(
        el("strong", "", event.handler || event.topic || "Publish"),
        el(
          "div",
          "route",
          [event.handler && event.topic, event.message_id, event.instance]
            .filter(Boolean)
            .join(" · "),
        ),
      );
      if (pending.has(event.id)) {
        source.append(
          action(
            "Find in dead letters",
            () => jumpToDelivery(event.topic, event.message_id),
            "Find in dead letters for message " + event.message_id,
            "lookup-link",
          ),
        );
      }
      const when = el("time", "time", clock(event.at));
      when.dateTime = event.at;
      when.title = event.at;
      const kind = el("span", "tag " + event.kind, event.kind);
      const branch = groups.get(event.message_id);
      const label = branch
        ? "Message " + String(branch.number).padStart(2, "0")
        : "";
      item.append(
        when,
        kind,
        source,
        el(
          "span",
          "time",
          event.duration_ms > 0 ? duration(event.duration_ms) : "—",
        ),
        correlation && branch
          ? action(
              label,
              () => filterMessage(event.message_id),
              label + ", filter delivery for event " + event.id,
            )
          : traceAction(event.correlation_id),
      );
      fragment.append(item);
    }
    if (!visible.length)
      fragment.append(
        el(
          "div",
          "empty",
          events.length
            ? "No matching events. Check the filter or event type."
            : correlation
              ? "No events for this request in the recent window. Try another ID or clear the trace."
              : $("first-message").querySelector("p").textContent,
        ),
      );
    replaceResults("events", fragment);
  }
  // Avoid losing focus when an operator is using Tab in a live list.
  function replaceResults(id, fragment) {
    const list = $(id);
    const focused = list.contains(document.activeElement)
      ? document.activeElement.dataset.focusKey
      : null;
    list.replaceChildren(fragment);
    if (focused)
      Array.from(list.querySelectorAll("[data-focus-key]"))
        .find((x) => x.dataset.focusKey === focused)
        ?.focus({ preventScroll: true });
  }
  $("kind").onchange = $("eventSearch").oninput = showEvents;
  $("export").onclick = () => {
    const items = visible.map(
      ({
        id,
        at,
        kind,
        handler,
        topic,
        message_id,
        correlation_id,
        duration_ms,
      }) => ({
        id,
        at,
        kind,
        handler,
        topic,
        message_id,
        correlation_id,
        duration_ms,
      }),
    );
    download(
      { captured_at: new Date().toISOString(), items },
      "protoflow-events.json",
    );
  };
  function download(snapshot, name) {
    const link = el("a");
    link.href = URL.createObjectURL(
      new Blob([JSON.stringify(snapshot, null, 2) + "\n"], {
        type: "application/json",
      }),
    );
    link.download = name;
    link.click();
    setTimeout(() => URL.revokeObjectURL(link.href), 1000);
  }
  function resetQueue() {
    snapshot = undefined;
    $("queueExport").disabled = true;
    $("queue").replaceChildren();
    $("queueTitle").classList.toggle("filtered", !!filter);
    $("queueTitle").textContent = filter
      ? lookupLabels[filter.key] + " · " + filter.value
      : "Waiting for review";
    $("queueCount").textContent = $("pageRange").textContent = "";
    $("prev").disabled = $("next").disabled = true;
  }
  function lookup(key, value) {
    offset = 0;
    filter = value ? { key, value } : undefined;
    chooseMatch = !!value;
    clearSummary();
    $("lookupValue").value = value;
    $("lookupKind").value = key;
    lookupHint();
    $("lookupClear").hidden = !value;
    $("lookupValue").setCustomValidity("");
    resetQueue();
  }
  function jumpToDelivery(topic, id) {
    if (!token || !reviewable.has(topic) || id === token) return;
    pendingTopic = topic;
    lookup("message_id", id);
    location.hash = "dead-letters";
  }
  function validRow(text) {
    return (
      /^[1-9]\d{0,18}$/.test(text) &&
      (text.length < 19 || text <= "9223372036854775807")
    );
  }
  $("lookup").onsubmit = (e) => {
    e.preventDefault();
    const field = $("lookupValue"),
      value = field.value.trim(),
      key = $("lookupKind").value;
    if (
      value &&
      (value === token ||
        !/^[!-~]{1,256}$/.test(value) ||
        (key === "id" && !validRow(value)))
    ) {
      if (value === token) field.value = "";
      field.setCustomValidity(
        key === "id"
          ? "Enter the positive queue ID shown on a delivery."
          : "Enter a non-secret identifier without spaces.",
      );
      field.reportValidity();
      return;
    }
    lookup(key, value);
    refresh(true);
  };
  $("lookupValue").oninput = $("lookupKind").onchange = () => {
    lookupHint();
    $("lookupValue").setCustomValidity("");
    $("lookupClear").hidden = !filter && !$("lookupValue").value;
  };
  $("lookupClear").onclick = () => {
    lookup("correlation_id", "");
    $("lookupValue").focus();
    refresh(true);
  };
  $("queueExport").onclick = () => {
    if (token && snapshot) download(snapshot, "protoflow-dead-letters.json");
  };
  function showQueue(page, canReplay, checked) {
    const topic = $("topic").value;
    if (
      page.topic !== topic ||
      !Array.isArray(page.items) ||
      !Number.isSafeInteger(page.total) ||
      page.total < page.items.length ||
      page.items.length > pageSize ||
      page.items.some(
        (entry) =>
          typeof entry.id !== "string" ||
          !validRow(entry.id) ||
          (filter && entry[filter.key] !== filter.value),
      )
    )
      throw Error("topic");
    const items = page.items.map(
      ({
        id,
        message_id,
        correlation_id,
        failed_at,
        retry_count,
        revision,
      }) => ({
        id,
        message_id,
        correlation_id,
        failed_at,
        retry_count,
        ...(checked && /^[a-f0-9]{64}$/.test(revision) ? { revision } : {}),
      }),
    );
    snapshot = {
      captured_at: new Date().toISOString(),
      topic,
      filter: filter ? { [filter.key]: filter.value } : {},
      offset,
      limit: pageSize,
      total: page.total,
      items,
    };
    $("queueExport").disabled = !items.length;
    if (filter && groupedSearch)
      $("queueTitle").textContent = "Topic · " + topic;
    $("queueCount").textContent =
      count(page.total) +
      (filter ? (page.total === 1 ? " match" : " matches") : " total");
    $("pageRange").textContent = page.total
      ? count(offset + 1) +
        "–" +
        count(offset + items.length) +
        " of " +
        count(page.total)
      : filter
        ? "No matches"
        : "No pending messages";
    $("prev").disabled = !offset;
    $("next").disabled =
      offset + items.length >= page.total || offset + pageSize > 1_000_000;
    const frag = document.createDocumentFragment();
    for (const entry of items) {
      const row = el("div", "letter");
      const principal = el("div");
      principal.append(
        el("strong", "", "Message " + entry.id),
        el("div", "id", entry.message_id || "ID unavailable"),
      );
      const chain = el("div");
      chain.append(
        el("span", "time", clock(entry.failed_at, true)),
        traceAction(entry.correlation_id),
      );
      row.append(
        principal,
        chain,
        el("span", "time", "Retries " + count(entry.retry_count)),
        canReplay && (!checked || entry.revision)
          ? action(
              "Review",
              () => review(topic, entry),
              "Review dead letter " + entry.id,
            )
          : el("span", "badge", canReplay ? "ID unavailable" : "Read only"),
      );
      frag.append(row);
    }
    if (!page.items.length)
      frag.append(
        el(
          "div",
          "empty",
          filter
            ? groupedSearch && !$("backlogs").children.length
              ? "No matching delivery in the registered queues. Check the identifier or clear the search to see all waiting messages."
              : "No matching delivery on this topic. Check the identifier, another topic or a recent replay."
            : "No messages waiting for review on this topic.",
        ),
      );
    replaceResults("queue", frag);
  }
  function clearSummary() {
    $("queue-summary").hidden = true;
    $("queue-query").hidden = true;
    for (const id of ["queue-total", "queue-scope", "backlogs", "queue-query"])
      $(id).replaceChildren();
  }
  function showSummary(counts, active) {
    const waiting = Array.from(counts).filter(([, n]) => n > 0);
    const total = waiting.reduce((sum, [, n]) => sum + n, 0);
    $("queue-summary").hidden = false;
    $("queue-query").hidden = !active;
    $("queue-query").textContent = active
      ? lookupLabels[active.key] + " · " + active.value
      : "";
    const heading = active
      ? total
        ? count(total) +
          (total === 1 ? " matching delivery" : " matching deliveries")
        : "No matching deliveries"
      : total
        ? count(total) + " waiting for review"
        : "All queues clear";
    if ($("queue-total").textContent !== heading)
      $("queue-total").textContent = heading;
    $("queue-scope").textContent =
      count(waiting.length) +
      " of " +
      count(counts.size) +
      " input " +
      (counts.size === 1 ? "topic" : "topics") +
      (active ? " with matches" : " with dead letters");
    const frag = document.createDocumentFragment();
    for (const [topic, n] of waiting) {
      const button = action(
        "",
        () => {
          if ($("topic").value === topic) return;
          $("topic").value = topic;
          $("topic").onchange();
        },
        "Inspect queue " + topic,
      );
      button.setAttribute("aria-pressed", String(topic === $("topic").value));
      button.append(el("span", "", topic), el("span", "amount", count(n)));
      frag.append(button);
    }
    replaceResults("backlogs", frag);
  }
  async function loadOps(signal) {
    const path =
      (tab === "stream" ? "/api/events?limit=512" : "/api/events?limit=1") +
      (tab === "stream" && correlation
        ? "&correlation_id=" + encodeURIComponent(correlation)
        : "");
    const data = await read(path, signal, token);
    if (signal.aborted) return;
    if (!Array.isArray(data.items)) throw Error("events");
    const topics = data.dlq_topics || [];
    const writes = Array.isArray(data.replay_topics)
      ? new Set(data.replay_topics)
      : new Set(data.can_replay ? topics : []);
    auditing = data.audit === true;
    if ($("extraLink")) $("extraLink").hidden = false;
    $("audit-link").hidden = !auditing;
    $("interruptions-link").hidden = data.interruptions !== true;
    $("lock").hidden = false;
    $("access").hidden = !data.dlq_supported;
    const role = writes.size
      ? writes.size < topics.length
        ? "Limited operator"
        : "Operator"
      : "Read only";
    const actor = token === session ? data.identity?.actor : "";
    $("access").textContent = actor ? actor + " · " + role : role;
    $("access").title = actor ? data.identity.issuer + " · " + actor : role;
    $("gate").hidden = true;
    $("stream").hidden = tab !== "stream";
    $("dead-letters").hidden = tab !== "dead-letters";
    const checked = data.dlq_review === true;
    reviewable = new Set(checked ? topics : []);
    groupedSearch =
      checked && data.dlq_summary === true && data.dlq_search === true;
    if (tab === "overview") return;
    if (recordView()) {
      if ($(tab + "-link").hidden) {
        $("records").hidden = true;
        $("inactive").hidden = false;
        $("inactive-title").textContent = "This view is unavailable";
        $("inactive-note").textContent =
          "Ask the service owner about PostgreSQL queue support for this deployment.";
        return;
      }
      await loadRecords(signal, topics, writes);
      return;
    }
    if (tab === "stream") {
      events = data.items;
      $("flowNote").textContent = data.shared
        ? "Shared across replicas in PostgreSQL. Select a request to search the recent history. Up to " +
          data.capacity +
          " matches are shown. Payloads are excluded."
        : "Select a correlation ID to follow a request. This process keeps up to " +
          data.capacity +
          " recent events in memory. Payloads are excluded. Exported metadata includes identifiers.";
      showEvents();
      return;
    }
    const supported = data.dlq_supported && topics.length;
    $("lookup").hidden = !supported || !checked;
    $("lookupFind").textContent = groupedSearch ? "Find across topics" : "Find";
    $("id-help").hidden = $("lookup").hidden;
    lookupHint();
    if ((!supported || !checked) && filter) {
      lookup("correlation_id", "");
      notify("Exact lookup is unavailable. Showing the unfiltered queue.");
    }
    $("unsupported").hidden = !!supported;
    $("review").hidden = !supported;
    if (!supported) {
      clearSummary();
      $("topic").replaceChildren();
      resetQueue();
      return;
    }
    const picker = $("topic");
    const counts = new Map();
    const active = groupedSearch ? filter : undefined;
    if (data.dlq_summary) {
      const suffix = active
        ? "?" + new URLSearchParams({ [active.key]: active.value })
        : "";
      const summary = await read("/api/dlq/summary" + suffix, signal, token);
      if (signal.aborted) return;
      if (
        active
          ? summary.filter?.[active.key] !== active.value ||
            Object.keys(summary.filter).length !== 1
          : summary.filter !== undefined
      )
        throw Error("filter");
      let total = 0;
      for (const row of summary.items) {
        if (
          counts.has(row.topic) ||
          !Number.isSafeInteger(row.count) ||
          row.count < 0
        )
          throw Error("count");
        total += row.count;
        counts.set(row.topic, row.count);
      }
      if (
        !Number.isSafeInteger(total) ||
        total !== summary.total ||
        counts.size !== topics.length ||
        !topics.every((t) => counts.has(t))
      )
        throw Error("queues");
    }
    if (
      JSON.stringify(topics) !==
      JSON.stringify(Array.from(picker.options, (o) => o.value))
    ) {
      const last = picker.value;
      picker.replaceChildren(
        ...topics.map((topic) => new Option(topic, topic)),
      );
      // Start on a queue with work. Subsequent refreshes must not change
      // the operator's selection, even after its last item is replayed.
      if (topics.includes(last)) picker.value = last;
      else {
        picker.value = topics.find((t) => counts.get(t) > 0) || topics[0];
        offset = 0;
        resetQueue();
      }
    }
    if (pendingTopic) {
      if (topics.includes(pendingTopic)) picker.value = pendingTopic;
      else
        notify(
          "The source topic is no longer available. Check the selected queue.",
        );
      pendingTopic = undefined;
    } else if (active && chooseMatch && !counts.get(picker.value)) {
      // Only a new search may change the selected queue. Polling, changing
      // topics and replaying the last match must preserve that selection.
      picker.value = topics.find((t) => counts.get(t) > 0) || picker.value;
    }
    chooseMatch = false;
    for (const opt of picker.options) {
      const label = counts.size
        ? opt.value + " · " + count(counts.get(opt.value))
        : opt.value;
      if (opt.text !== label) opt.text = label;
    }
    if (counts.size) showSummary(counts, active);
    else clearSummary();
    const page = await read(
      "/api/dlq?" +
        new URLSearchParams({
          topic: picker.value,
          limit: pageSize,
          offset,
          ...(filter ? { [filter.key]: filter.value } : {}),
        }),
      signal,
      token,
    );
    if (signal.aborted) return;
    if (offset && page.total <= offset) {
      offset = Math.max(0, Math.floor((page.total - 1) / pageSize) * pageSize);
      return loadOps(signal);
    }
    showQueue(page, writes.has(picker.value), checked);
  }
  $("topic").onchange = () => {
    chooseMatch = false;
    pendingTopic = undefined;
    offset = 0;
    resetQueue();
    refresh(true);
  };
  $("prev").onclick = () => {
    offset = Math.max(0, offset - pageSize);
    resetQueue();
    refresh(true);
  };
  $("next").onclick = () => {
    offset += pageSize;
    resetQueue();
    refresh(true);
  };
  $("refresh").onclick = () => refresh(true);
  // Interruptions can leave the queue while waiting for review. Audit IDs
  // instead remain stable and make a cursor independent of newer decisions.
  let recordOffset = 0,
    cursors = [],
    nextCursor = "",
    lastRows = "";
  function resetRecords(clear = false) {
    if (clear) {
      recordOffset = 0;
      cursors = [];
      $("recordTopic").replaceChildren();
    }
    lastRows = nextCursor = "";
    $("recordRows").replaceChildren();
    $("recordsTitle").textContent =
      $("recordsCount").textContent =
      $("recordRange").textContent =
      $("recordNote").textContent =
        "";
    $("recordPrev").disabled = $("recordNext").disabled = true;
  }
  $("recordRefresh").onclick = () => refresh(true);
  $("recordTopic").onchange = () => {
    recordOffset = 0;
    cursors = [];
    resetRecords();
    refresh(true);
  };
  $("recordNext").onclick = () => {
    if (tab === "audit") cursors.push(nextCursor);
    else recordOffset += pageSize;
    resetRecords();
    refresh(true);
  };
  $("recordPrev").onclick = () => {
    if (tab === "audit") cursors.pop();
    else recordOffset = Math.max(0, recordOffset - pageSize);
    resetRecords();
    refresh(true);
  };
  function recordDetails(id, label, pairs) {
    const box = el("details", "record-details");
    box.dataset.record = id;
    const toggle = el("summary", "flex", label);
    toggle.dataset.focusKey = "record-" + id;
    toggle.append(icon("down"));
    const info = el("dl");
    info.append(...pairs);
    box.append(toggle, info);
    return box;
  }
  function auditRecord(item) {
    const row = el("article", "record"),
      summary = el("div", "record-main"),
      who = el("div", "record-meta");
    const success = ["replayed", "held", "hold_requested", "released"].includes(
      item.result,
    );
    const reason = Array.from($("reason").options).find(
      (o) => o.value === item.reason,
    );
    summary.append(
      el("strong", "", item.topic + " · " + item.action + " #" + item.queue_id),
      el("div", "id", reason?.text || "No reason supplied"),
    );
    who.append(
      el(
        "strong",
        "",
        item.issuer === "token"
          ? "Shared " + item.actor + " token"
          : item.actor || "Actor unavailable",
      ),
      el("div", "time", clock(item.at, true)),
    );
    row.append(
      summary,
      who,
      el(
        "span",
        success ? "tag processed" : "tag failed",
        item.result.replaceAll("_", " "),
      ),
      recordDetails(item.id, "Decision " + item.id, [
        pair("Service", item.service),
        pair("Issuer", item.issuer || "Unavailable"),
        pair("Recorded at", item.at),
        pair(
          "Reviewed revision",
          item.revision || "No reviewed revision recorded",
        ),
      ]),
    );
    return row;
  }
  function interruptionRecord(item, writes) {
    const row = el("article", "record interruption"),
      summary = el("div", "record-main"),
      timeline = el("div", "record-meta");
    const held = ["held", "hold_requested"].includes(item.state);
    const state = {
      held: "Held",
      hold_requested: "Hold requested",
      leased: "Leased",
      available: "Available",
    }[item.state];
    if (!state || !Array.isArray(item.recent_interruptions))
      throw Error("interruption");
    summary.append(
      el("strong", "", item.topic + " · #" + item.id),
      el("div", "id", item.message_id || "Message ID unavailable"),
    );
    timeline.append(
      el(
        "strong",
        "",
        count(item.interruptions) +
          (item.interruptions === 1 ? " interruption" : " interruptions"),
      ),
      el("div", "time", clock(item.last_interrupted_at, true)),
    );
    const allowed = item.can_manage && writes.has(item.topic);
    const details = recordDetails(item.id, "Delivery history", [
      pair("Created", clock(item.created_at, true)),
      pair("Consecutive interruptions", count(item.consecutive)),
      pair("Retries", count(item.retry_count)),
      pair(
        "Recent lease expiries, newest first",
        item.recent_interruptions.map((at) => clock(at, true)).join(" · "),
      ),
    ]);
    details.append(traceAction(item.correlation_id));
    const verb = held ? "Release" : "Hold";
    row.append(
      summary,
      timeline,
      el("span", held ? "tag failed" : "tag", state),
      allowed && /^[0-9a-f]{64}$/.test(item.revision)
        ? action(
            verb,
            () => review(item.topic, item, held ? "release" : "hold"),
            verb + " delivery " + item.id,
          )
        : el("span", "time", allowed ? "Unavailable" : "Read only"),
      details,
    );
    return row;
  }
  function showRecords(rows, writes, audit) {
    const signature = JSON.stringify([rows, [...writes]]);
    if (signature === lastRows) return;
    const opened = new Set(
      Array.from(
        $("recordRows").querySelectorAll("details[open]"),
        (node) => node.dataset.record,
      ),
    );
    const fragment = document.createDocumentFragment();
    for (const item of rows) {
      const row = audit ? auditRecord(item) : interruptionRecord(item, writes);
      if (opened.has(item.id)) row.querySelector("details").open = true;
      fragment.append(row);
    }
    if (!rows.length)
      fragment.append(
        el(
          "p",
          "empty",
          audit
            ? "No decisions recorded for these topics."
            : "No unfinished deliveries with an expired lease.",
        ),
      );
    replaceResults("recordRows", fragment);
    lastRows = signature;
  }
  async function loadRecords(signal, topics, writes) {
    const picker = $("recordTopic"),
      audit = tab === "audit";
    const options = ["", ...topics];
    if (
      JSON.stringify(options) !==
      JSON.stringify(Array.from(picker.options, (o) => o.value))
    ) {
      const previous = picker.value;
      resetRecords(true);
      picker.replaceChildren(
        ...options.map((t) => new Option(t || "All authorized topics", t)),
      );
      if (topics.includes(previous)) picker.value = previous;
    }
    const query = new URLSearchParams({
      limit: audit ? pageSize + 1 : pageSize,
    });
    if (picker.value) query.set("topic", picker.value);
    if (audit && cursors.length) query.set("before", cursors.at(-1));
    if (!audit) query.set("offset", recordOffset);
    const page = await read("/api/" + tab + "?" + query, signal, token);
    if (signal.aborted) return;
    if (
      !Array.isArray(page.items) ||
      page.items.some(
        (item) =>
          !validRow(item.id) ||
          !topics.includes(item.topic) ||
          (picker.value && item.topic !== picker.value),
      )
    )
      throw Error("records");
    if (!audit && recordOffset && page.total <= recordOffset) {
      recordOffset = Math.max(
        0,
        Math.floor((page.total - 1) / pageSize) * pageSize,
      );
      return loadRecords(signal, topics, writes);
    }
    const rows = page.items.slice(0, pageSize);
    nextCursor = page.items.length > pageSize ? rows.at(-1).id : "";
    $("recordsTitle").textContent = audit
      ? "Operator decisions"
      : "Unfinished deliveries";
    $("recordsCount").textContent = audit
      ? "Newest first"
      : count(page.total) + " total · " + count(page.held) + " held";
    $("recordRange").textContent =
      "Page " + count(1 + (audit ? cursors.length : recordOffset / pageSize));
    $("recordPrev").disabled = audit ? !cursors.length : !recordOffset;
    $("recordNext").disabled = audit
      ? !nextCursor
      : recordOffset + pageSize >= page.total ||
        recordOffset + pageSize > 1_000_000;
    $("recordNote").textContent = audit
      ? "A committed decision confirms a queue change. Check Live flow for processing results. An unconfirmed request can still commit. Match the topic, action, queue ID and revision before retrying."
      : "A hold stops the next attempt. Work already running may finish. Releasing a hold clears consecutive interruptions. Check for external side effects first.";
    showRecords(rows, writes, audit);
  }
  function review(topic, entry, verb = "replay") {
    if (busy || !token) return;
    cancelRead();
    $("toast").hidden = true;
    const replay = verb === "replay",
      hold = verb === "hold";
    selection = {
      topic,
      id: entry.id,
      revision: entry.revision,
      verb,
      auditing,
    };
    $("modalHeading").textContent = replay
      ? "Replay one message?"
      : hold
        ? "Hold this delivery?"
        : "Release this delivery?";
    $("consequence").textContent = replay
      ? "The original consumer will receive another delivery. Side effects may run again."
      : hold
        ? "Stop the next attempt. This cannot cancel a running handler or undo work that already committed."
        : "Allow the worker to try again. This clears the hold and resets consecutive interruptions. Check for external side effects first.";
    $("retry").textContent = replay
      ? "Replay message"
      : hold
        ? "Hold delivery"
        : "Release delivery";
    $("reasonWrap").hidden = !auditing;
    $("reason").value = "";
    $("retry").disabled = auditing;
    $("reviewGuard").hidden = !entry.revision;
    $("reviewGuard").textContent = replay
      ? "The queue will check the identifiers, failure time and retry count before moving this delivery."
      : "If the state or worker changes during review, the queue will reject the action.";
    $("selection").replaceChildren(
      pair("Topic", topic),
      pair("Queue ID", entry.id),
      pair("Message ID", entry.message_id || "—"),
      pair("Correlation", entry.correlation_id || "—"),
      ...(replay
        ? [
            pair("Failed at", clock(entry.failed_at, true)),
            pair("Retries", count(entry.retry_count)),
          ]
        : [
            pair("State", entry.state.replaceAll("_", " ")),
            pair("Last interruption", clock(entry.last_interrupted_at, true)),
          ]),
      ...(auditing ? [pair("Revision", entry.revision)] : []),
    );
    $("confirm").showModal();
    $("cancel").focus();
  }
  $("reason").onchange = () => {
    $("retry").disabled = busy || !$("reason").value;
  };
  $("confirm").onclose = () => {
    selection = null;
    $("reason").value = "";
    $("selection").replaceChildren();
    if (!paused) refresh();
  };
  $("confirm").oncancel = (e) => {
    if (busy) e.preventDefault();
  };
  $("cancel").onclick = () => $("confirm").close();
  $("retry").onclick = async () => {
    if (!selection || busy || !token) return;
    const pendingDecision = selection;
    const { topic, id, revision, verb, auditing } = selection;
    const replay = verb === "replay",
      reason = $("reason").value;
    if (!validRow(id) || (auditing && (!reason || !revision))) return;
    busy =
      $("retry").disabled =
      $("cancel").disabled =
      $("reason").disabled =
        true;
    $("retry").textContent = replay ? "Replaying…" : "Saving…";
    const stop = new AbortController(),
      timeout = setTimeout(() => stop.abort(), 12000);
    try {
      const path =
        (replay ? "/api/dlq/" : "/api/interruptions/") +
        id +
        "/" +
        verb +
        "?" +
        new URLSearchParams(revision ? { topic, revision } : { topic });
      const result = await fetch(path, {
        method: "POST",
        signal: stop.signal,
        redirect: "error",
        cache: "no-store",
        ...auth(token, reason ? { "X-Protoflow-Reason": reason } : {}),
      });
      if (selection !== pendingDecision) return;
      if (result.status === 401 || result.status === 403) {
        lock();
        notify("Access expired. Unlock the console again.");
        return;
      }
      if (result.status === 412) {
        notify(
          "This delivery changed after review. Nothing moved. Check the refreshed queue.",
        );
        return;
      }
      if ([404, 409].includes(result.status)) {
        notify(
          replay
            ? "Message was removed or is already active. The queue will refresh."
            : "This delivery settled or changed state. Check the refreshed list and the audit log.",
        );
        return;
      }
      if (!result.ok) throw Error("decision");
      const saved = await result.json();
      if (selection !== pendingDecision) return;
      const expected = replay
        ? ["replayed"]
        : verb === "hold"
          ? ["held", "hold_requested"]
          : ["released"];
      if (
        String(saved.id) !== String(id) ||
        saved.topic !== topic ||
        !expected.includes(saved.state)
      )
        throw Error("decision");
      if (!replay) {
        notify(
          saved.state === "hold_requested"
            ? "Hold requested for the next attempt. Active work may finish."
            : saved.state === "held"
              ? "Delivery held for review."
              : "Hold released. The worker can try again.",
        );
        return;
      }
      notify(
        "Message " +
          id +
          " returned to " +
          topic +
          ". Follow its correlation ID in Live flow.",
      );
    } catch {
      if (selection === pendingDecision)
        notify(
          auditing
            ? "Change unconfirmed. Check the audit log for queue ID " +
                id +
                " before retrying."
            : "Replay was not confirmed. Inspect the queue and live flow before trying again.",
        );
    } finally {
      clearTimeout(timeout);
      busy =
        $("retry").disabled =
        $("cancel").disabled =
        $("reason").disabled =
          false;
      if (selection === pendingDecision) {
        if (replay) resetQueue();
        else resetRecords();
        $("confirm").close();
        if (paused) refresh(true);
      }
    }
  };

  // Poll only the active view. An outstanding request loses ownership as soon
  // as the tab, topic, search or pause state changes.
  async function refresh(force = false) {
    cancelRead();
    if (document.hidden || $("confirm").open || (paused && !force)) return;
    if (capability && showAccess()) return;
    const controller = (pending = new AbortController());
    const deadline = setTimeout(() => controller.abort(), 9000);
    try {
      if (tab === "overview" || !capability) {
        const bootstrap = !capability;
        let data = await read(
          "/api/handlers",
          controller.signal,
          login ? token : "",
        );
        if (pending !== controller) return;
        if (bootstrap && login && location.hash !== "#signin-failed") {
          token = session;
          try {
            data = await read("/api/handlers", controller.signal, session);
          } catch (error) {
            if (pending !== controller) return;
            if (error.status !== 401) throw error;
            token = "";
          }
        }
        if (pending !== controller) return;
        handlerData(data);
        if (location.hash === "#signin-failed") {
          history.replaceState(null, "", "#overview");
          message(
            "Sign-in didn’t complete. Check your account and ask the service owner to confirm your access.",
          );
        }
        if (showAccess()) return;
      }
      if (tab !== "overview" || (login && token && $("access").hidden))
        await loadOps(controller.signal);
      if (pending !== controller) return;
      message("");
      $("clock").textContent = "Updated " + clock(Date.now());
      status(paused ? "Paused" : "Live", paused ? "" : "live");
    } catch (error) {
      if (pending !== controller) return;
      if (
        (tab !== "overview" || login) &&
        [401, 403, 404].includes(error.status)
      ) {
        const wasSession = token === session;
        lock();
        message(
          wasSession
            ? "Your session ended or changed. Sign in again to continue."
            : error.status === 404
              ? "Operations unavailable. Enable the operations API on this service."
              : "Access denied. Check the operations token and try again.",
        );
        return;
      }
      status("Offline", "offline");
      message(
        paused
          ? "Could not refresh the data. Resume to retry."
          : "Could not reach this service. Showing the last available sample and retrying shortly.",
      );
    } finally {
      clearTimeout(deadline);
      if (controller === pending) {
        pending = null;
        if (
          !paused &&
          !document.hidden &&
          ((tab === "overview" && !login) || token || !capability)
        )
          timer = setTimeout(
            () => refresh(),
            tab === "dead-letters" || recordView() ? 5000 : 2000,
          );
      }
    }
  }
  function navigate() {
    // Consume a short, public request ID once. Keep the fragment out of
    // subsequent navigation and require ordinary read access before lookup.
    // The limit is below the minimum length of any operations token.
    let invalidLink = false;
    if (location.hash.startsWith("#stream/")) {
      const id = location.hash.slice("#stream/".length);
      history.replaceState(null, "", "#stream");
      invalidLink = !/^[A-Za-z0-9][A-Za-z0-9_.-]{0,30}$/.test(id);
      selectRequest(invalidLink ? "" : id);
    }
    const pages = {
      overview: [
        "Message activity",
        "See handler throughput, active work and recent failures.",
      ],
      stream: [
        "Live flow",
        "Follow one request across publishers and handlers.",
      ],
      "dead-letters": [
        "Dead letters",
        "Inspect failed deliveries and replay one message at a time.",
      ],
      interruptions: [
        "Interruptions",
        "Review unfinished deliveries after workers lost their leases.",
      ],
      audit: [
        "Audit log",
        "Check who acted on a delivery and which change committed.",
      ],
    };
    const next = location.hash.slice(1);
    tab = Object.hasOwn(pages, next) ? next : "overview";
    resetRecords(true);
    for (const link of document.querySelectorAll("nav a")) {
      if (link.hash === "#" + tab) link.setAttribute("aria-current", "page");
      else link.removeAttribute("aria-current");
    }
    $("opTitle").textContent = pages[tab][0];
    $("opHint").textContent = pages[tab][1];
    if (invalidLink)
      $("opHint").textContent =
        "This link has an invalid request ID. Choose a recent request or enter its ID in Live flow.";
    message("");
    $("clock").textContent = "Waiting for data";
    status("Connecting");
    showAccess();
    $("toast").hidden = true;
    window.scrollTo(0, 0);
    refresh(true);
  }
  window.addEventListener("hashchange", navigate);
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) cancelRead();
    else if (expires && Date.now() >= expires) expireSession();
    else if (!paused) refresh();
  });
  document.addEventListener("keydown", (event) => {
    if (
      event.defaultPrevented ||
      event.ctrlKey ||
      event.metaKey ||
      event.altKey ||
      event.isComposing ||
      $("confirm").open
    )
      return;
    if (
      event.target.matches(
        "input,textarea,select,button,summary,a,[contenteditable]",
      )
    )
      return;
    if (event.key === " ") {
      if ($("pause").disabled) return;
      event.preventDefault();
      pause(!paused);
    } else if (event.key === "/") {
      event.preventDefault();
      const target =
        login && !token
          ? "signin"
          : tab === "overview"
            ? "query"
            : !token
              ? "token"
              : recordView()
                ? "recordTopic"
                : tab === "stream"
                  ? "eventSearch"
                  : !$("lookup").hidden
                    ? "lookupValue"
                    : "topic";
      $(target).focus();
    }
  });
  navigate();
})();
