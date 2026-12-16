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
  async function read(path, signal, access = "") {
    const response = await fetch(path, {
      signal,
      cache: "no-store",
      redirect: "error",
      credentials: "omit",
      headers: access ? { Authorization: "Bearer " + access } : {},
    });
    if (!response.ok) throw new APIError(response.status);
    const data = await response.json();
    if (path === "/api/handlers" && !signal.aborted) {
      // Older hosts may omit the hint. Let the authenticated read decide.
      capability = response.headers.get("X-Protoflow-Operations") || "unknown";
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
  // Only offer credentials when the service can use them. A direct link
  // to a protected panel must check the same capability as Overview.
  function showAccess() {
    const off = capability === "off";
    const unavailable =
      off || (tab === "dead-letters" && capability === "flow");
    const overview = tab === "overview";
    $("gate-title").textContent =
      tab === "stream" && correlation
        ? "Unlock to follow this request"
        : "Unlock message activity";
    $("inactive").hidden = !unavailable;
    $("replay-guide").hidden = tab !== "dead-letters";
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
    $("pause").disabled = !overview && locked;
    $("stream").hidden = locked || tab !== "stream";
    $("dead-letters").hidden = locked || tab !== "dead-letters";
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
      $("clock").textContent = "Operations token required";
    }
    return locked;
  }
  function lock() {
    cancelRead();
    token = "";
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
    $("gate").hidden = false;
    $("lock").hidden = $("stream").hidden = $("dead-letters").hidden = true;
    message("");
    showAccess();
  }
  window.addEventListener("pagehide", lock);
  $("lock").onclick = () => {
    lock();
    $("token").focus();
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
        matches(term, [e.handler, e.topic, e.message_id, e.correlation_id, e.instance || ""]),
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
      Array.from(list.querySelectorAll("button"))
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
    $("lock").hidden = false;
    $("access").hidden = !data.dlq_supported;
    $("access").textContent = data.can_replay ? "Operator" : "Read only";
    $("gate").hidden = true;
    $("stream").hidden = tab !== "stream";
    $("dead-letters").hidden = tab !== "dead-letters";
    const topics = data.dlq_topics || [];
    const checked = data.dlq_review === true;
    reviewable = new Set(checked ? topics : []);
    groupedSearch =
      checked && data.dlq_summary === true && data.dlq_search === true;
    if (tab === "stream") {
      events = data.items;
      $("flowNote").textContent =
        data.shared
          ? "Shared across replicas in PostgreSQL. Select a request to search the recent history. Up to " + data.capacity + " matches are shown. Payloads are excluded."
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
    showQueue(page, data.can_replay, checked);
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
  function review(topic, entry) {
    if (busy || !token) return;
    cancelRead();
    $("toast").hidden = true;
    selection = { topic, id: entry.id, revision: entry.revision };
    $("reviewGuard").hidden = !entry.revision;
    $("selection").replaceChildren(
      pair("Topic", topic),
      pair("Queue ID", entry.id),
      pair("Message ID", entry.message_id || "—"),
      pair("Correlation", entry.correlation_id || "—"),
      pair("Failed at", clock(entry.failed_at, true)),
      pair("Retries", count(entry.retry_count)),
    );
    $("confirm").showModal();
    $("cancel").focus();
  }
  $("confirm").onclose = () => {
    selection = null;
    $("selection").replaceChildren();
    if (!paused) refresh();
  };
  $("confirm").oncancel = (e) => {
    if (busy) e.preventDefault();
  };
  $("cancel").onclick = () => $("confirm").close();
  $("retry").onclick = async () => {
    if (!selection || busy || !token) return;
    const { topic, id, revision } = selection;
    if (!/^[0-9]+$/.test(String(id))) return;
    busy = $("retry").disabled = $("cancel").disabled = true;
    $("retry").textContent = "Replaying…";
    const stop = new AbortController(),
      timeout = setTimeout(() => stop.abort(), 12000);
    try {
      const path =
        "/api/dlq/" +
        id +
        "/replay?" +
        new URLSearchParams(revision ? { topic, revision } : { topic });
      const result = await fetch(path, {
        method: "POST",
        signal: stop.signal,
        credentials: "omit",
        redirect: "error",
        cache: "no-store",
        headers: { Authorization: "Bearer " + token },
      });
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
          "Message was removed or is already active. The queue will refresh.",
        );
        return;
      }
      if (!result.ok) throw Error("replay");
      const saved = await result.json();
      if (
        String(saved.id) !== String(id) ||
        saved.topic !== topic ||
        saved.state !== "replayed"
      )
        throw Error("replay");
      notify(
        "Message " +
          id +
          " returned to " +
          topic +
          ". Follow its correlation ID in Live flow.",
      );
    } catch {
      notify(
        "Replay was not confirmed. Inspect the queue and live flow before trying again.",
      );
    } finally {
      clearTimeout(timeout);
      busy = $("retry").disabled = $("cancel").disabled = false;
      $("retry").textContent = "Replay message";
      resetQueue();
      $("confirm").close();
      if (paused) refresh(true);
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
        const data = await read("/api/handlers", controller.signal);
        if (pending !== controller) return;
        handlerData(data);
        if (showAccess()) return;
      }
      if (tab !== "overview") await loadOps(controller.signal);
      if (pending !== controller) return;
      message("");
      $("clock").textContent = "Updated " + clock(Date.now());
      status(paused ? "Paused" : "Live", paused ? "" : "live");
    } catch (error) {
      if (pending !== controller) return;
      if (tab !== "overview" && [401, 403, 404].includes(error.status)) {
        lock();
        message(
          error.status === 404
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
          (tab === "overview" || token || !capability)
        )
          timer = setTimeout(
            () => refresh(),
            tab === "dead-letters" ? 5000 : 2000,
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
    tab =
      { "#stream": "stream", "#dead-letters": "dead-letters" }[location.hash] ||
      "overview";
    for (const link of document.querySelectorAll("nav a")) {
      if (link.hash === "#" + tab) link.setAttribute("aria-current", "page");
      else link.removeAttribute("aria-current");
    }
    const stream = tab === "stream",
      overview = tab === "overview";
    $("overview").hidden = !overview;
    $("ops").hidden = overview;
    $("opTitle").textContent = stream ? "Live flow" : "Dead letters";
    $("opHint").textContent = stream
      ? "Follow one request across publishers and handlers."
      : "Inspect failed deliveries and replay one message at a time.";
    if (invalidLink)
      $("opHint").textContent =
        "This link has an invalid request ID. Choose a recent request or enter its ID in Live flow.";
    showAccess();
    message("");
    $("clock").textContent = "Waiting for data";
    if (overview || token) status("Connecting");
    else $("clock").textContent = "Operations token required";
    $("toast").hidden = true;
    window.scrollTo(0, 0);
    refresh(true);
  }
  window.addEventListener("hashchange", navigate);
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) cancelRead();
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
        tab === "overview"
          ? "query"
          : !token
            ? "token"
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
