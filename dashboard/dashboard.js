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
    if (label) node.setAttribute("aria-label", label);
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
    return response.json();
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
  let token = "",
    events = [],
    visible = [],
    correlation = "",
    offset = 0,
    selection,
    busy = false;
  const pageSize = 20;
  const gateMessage =
    "For a generated service, use PROTOFLOW_OPERATIONS_READ_TOKEN to inspect or PROTOFLOW_OPERATIONS_TOKEN to replay. Check the private .env file.";
  function lock() {
    cancelRead();
    token = "";
    correlation = "";
    events = [];
    visible = [];
    offset = 0;
    selection = null;
    $("token").value =
      $("trace").value =
      $("eventSearch").value =
      $("kind").value =
        "";
    for (const id of ["events", "queue", "selection", "topic"])
      $(id).replaceChildren();
    $("gateNote").textContent = gateMessage;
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
    status("Locked");
  }
  $("lock").onclick = () => {
    lock();
    $("token").focus();
  };
  $("unlockForm").onsubmit = (e) => {
    e.preventDefault();
    const value = $("token").value;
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
    correlation = id.trim();
    $("trace").value = correlation;
    events = visible = [];
    $("events").replaceChildren();
    $("tracing").replaceChildren();
    $("export").disabled = true;
    $("reset").hidden = !correlation;
    $("eventSearch").value = $("kind").value = "";
    const stream = tab === "stream";
    if (!stream) location.hash = "stream";
    else refresh(true);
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
      el("span", "", groups.size + " message IDs in the window"),
    );
    fragment.append(header);
    const lanes = el("div", "lanes");
    const selected = $("eventSearch").value;
    for (const [id, g] of groups) {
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
      line.append(
        el("span", "number", String(g.number).padStart(2, "0")),
        el("b", "", g.topic || "Unknown topic"),
      );
      button.append(line, el("span", "journey", g.steps.join(" → ")));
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
  function showEvents() {
    const kind = $("kind").value,
      term = $("eventSearch").value;
    visible = events.filter(
      (e) =>
        (!kind || kind === e.kind) &&
        matches(term, [e.handler, e.topic, e.message_id, e.correlation_id]),
    );
    if (correlation) visible.reverse();
    $("position").textContent = visible.length + " shown";
    const groups = summarize();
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
          [event.handler && event.topic, event.message_id]
            .filter(Boolean)
            .join(" · "),
        ),
      );
      const when = el("time", "time", clock(event.at));
      when.dateTime = event.at;
      when.title = event.at;
      const kind = el("span", "tag " + event.kind, event.kind);
      item.append(
        when,
        kind,
        source,
        el(
          "span",
          "time",
          event.duration_ms > 0 ? duration(event.duration_ms) : "—",
        ),
        correlation && groups.has(event.message_id)
          ? action(
              "Message " +
                String(groups.get(event.message_id).number).padStart(2, "0"),
              () => filterMessage(event.message_id),
              "Match message " + event.id,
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
              : "Waiting for a message. Send an event to a registered topic.",
        ),
      );
    replaceResults("events", fragment);
  }
  // Avoid losing focus when an operator is using Tab in a live list.
  function replaceResults(id, fragment) {
    const list = $(id);
    const focused = list.contains(document.activeElement)
      ? document.activeElement.getAttribute("aria-label")
      : null;
    list.replaceChildren(fragment);
    if (focused)
      Array.from(list.querySelectorAll("button"))
        .find((x) => x.getAttribute("aria-label") === focused)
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
    const link = el("a");
    const snapshot = { captured_at: new Date().toISOString(), items };
    link.href = URL.createObjectURL(
      new Blob([JSON.stringify(snapshot, null, 2) + "\n"], {
        type: "application/json",
      }),
    );
    link.download = "protoflow-events.json";
    link.click();
    setTimeout(() => URL.revokeObjectURL(link.href), 1000);
  };
  function showQueue(page, canReplay) {
    const topic = $("topic").value;
    if (page.topic !== topic || !Array.isArray(page.items))
      throw Error("topic");
    $("queueCount").textContent = count(page.total) + " total";
    $("pageRange").textContent = page.total
      ? offset + 1 + "–" + (offset + page.items.length) + " of " + page.total
      : "No pending messages";
    $("prev").disabled = !offset;
    $("next").disabled = offset + page.items.length >= page.total;
    const frag = document.createDocumentFragment();
    for (const entry of page.items) {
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
        canReplay
          ? action(
              "Review",
              () => review(topic, entry),
              "Review dead letter " + entry.id,
            )
          : el("span", "badge", "Read only"),
      );
      frag.append(row);
    }
    if (!page.items.length)
      frag.append(
        el("div", "empty", "No messages waiting for review on this topic."),
      );
    replaceResults("queue", frag);
  }
  async function loadOps(signal) {
    const path =
      "/api/events?limit=512" +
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
    if (tab === "stream") {
      events = data.items;
      $("flowNote").textContent =
        "Select a correlation ID to follow a request. This process keeps up to " +
        data.capacity +
        " recent events in memory. Payloads are excluded. Exported metadata includes identifiers.";
      showEvents();
      return;
    }
    const topics = data.dlq_topics || [];
    const supported = data.dlq_supported && topics.length;
    $("unsupported").hidden = !!supported;
    $("review").hidden = !supported;
    if (!supported) return;
    const picker = $("topic");
    if (
      JSON.stringify(topics) !==
      JSON.stringify(Array.from(picker.options, (o) => o.value))
    ) {
      const last = picker.value;
      picker.replaceChildren(
        ...topics.map((topic) => new Option(topic, topic)),
      );
      if (topics.includes(last)) picker.value = last;
      else offset = 0;
    }
    const page = await read(
      "/api/dlq?" +
        new URLSearchParams({ topic: picker.value, limit: pageSize, offset }),
      signal,
      token,
    );
    if (signal.aborted) return;
    if (offset && page.total <= offset) {
      offset = Math.max(0, Math.floor((page.total - 1) / pageSize) * pageSize);
      return loadOps(signal);
    }
    showQueue(page, data.can_replay);
  }
  $("topic").onchange = () => {
    offset = 0;
    $("queue").replaceChildren();
    refresh(true);
  };
  $("prev").onclick = () => {
    offset = Math.max(0, offset - pageSize);
    refresh(true);
  };
  $("next").onclick = () => {
    offset += pageSize;
    refresh(true);
  };
  $("refresh").onclick = () => refresh(true);
  function review(topic, entry) {
    if (busy || !token) return;
    cancelRead();
    selection = { topic, id: entry.id };
    $("selection").replaceChildren(
      pair("Topic", topic),
      pair("Queue ID", entry.id),
      pair("Message ID", entry.message_id || "—"),
      pair("Correlation", entry.correlation_id || "—"),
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
    const { topic, id } = selection;
    if (!/^[0-9]+$/.test(String(id))) return;
    busy = $("retry").disabled = $("cancel").disabled = true;
    $("retry").textContent = "Replaying…";
    const stop = new AbortController(),
      timeout = setTimeout(() => stop.abort(), 12000);
    try {
      const path =
        "/api/dlq/" + id + "/replay?" + new URLSearchParams({ topic });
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
      $("confirm").close();
      if (paused) refresh(true);
    }
  };

  // Poll only the active view. An outstanding request loses ownership as soon
  // as the tab, topic, search or pause state changes.
  async function refresh(force = false) {
    cancelRead();
    if (document.hidden || $("confirm").open || (paused && !force)) return;
    if (tab !== "overview" && !token) {
      status("Locked");
      return;
    }
    const controller = (pending = new AbortController());
    const deadline = setTimeout(() => controller.abort(), 9000);
    try {
      if (tab === "overview") {
        const data = await read("/api/handlers", controller.signal);
        if (pending !== controller) return;
        handlerData(data);
      } else await loadOps(controller.signal);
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
        if (!paused && !document.hidden)
          timer = setTimeout(
            () => refresh(),
            tab === "dead-letters" ? 5000 : 2000,
          );
      }
    }
  }
  function navigate() {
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
    $("stream").hidden = !stream || !token;
    $("dead-letters").hidden = stream || !token;
    message("");
    $("clock").textContent = "Waiting for data";
    if (overview || token) status("Connecting");
    else $("clock").textContent = "Operator access required";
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
      if (tab !== "overview" && !token) return;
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
              : "topic";
      $(target).focus();
    }
  });
  navigate();
})();
