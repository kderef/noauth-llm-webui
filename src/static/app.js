"use strict";

const log = document.getElementById("log");
const jumpBtn = document.getElementById("jump");
const modelSel = document.getElementById("model");
const effortBtn = document.getElementById("effortBtn");
const effortWrap = effortBtn.closest(".effort-wrap");
const effortLabel = document.getElementById("effortLabel");
const effortMenu = document.getElementById("effortMenu");
const searchBtn = document.getElementById("searchBtn");
const modelHeat = document.getElementById("modelHeat");
const modelHint = document.getElementById("modelHint");
const contextRing = document.getElementById("context");
const contextBtn = document.getElementById("contextBtn");
const contextInfo = document.getElementById("contextInfo");
const form = document.getElementById("composer");
const input = document.getElementById("input");
const sendBtn = document.getElementById("send");
const stopBtn = document.getElementById("stop");
const attachBtn = document.getElementById("attachBtn");
const fileInput = document.getElementById("fileInput");
const attachRow = document.getElementById("attachRow");
const convList = document.getElementById("convList");
const convSearch = document.getElementById("convSearch");
const offlineNotice = document.getElementById("offlineNotice");
const newChatBtn = document.getElementById("newChat");
const menuBtn = document.getElementById("menuBtn");
const headerTitle = document.getElementById("headerTitle");

// Replies in flight, by conversation id. Each entry owns its live DOM nodes, so
// the user can open another chat and come back while a reply is streaming.
const streams = new Map();
// Prompts whose send failed, by conversation id, to put back in the composer.
const failedDrafts = new Map();
// Chats (id, title, updated_at; newest first) as of the last successful list
// request. The sidebar may show fewer of them while a search is active.
let conversations = [];
// Tokens of model context in use, by conversation id, as far as known.
const contextTokens = new Map();
// Bumped on every navigation so a slow response can't replace a newer choice.
let navSeq = 0;
// Uploaded files for the next message: chip -> {name, files: [{id, name, mime, blob}]}.
// A document can take several files: its text, and its scanned pages or pictures.
const pendingAttachments = new Map();
// Chips of files still being uploaded. Send is off until this is empty, or the
// message would go without them.
const uploadingChips = new Set();

// Client identity for conversation storage. crypto.randomUUID requires a secure
// context, which plain-HTTP LAN access (http://<ip>:6969) is not — fall back to
// getRandomValues so the id works from any device on the network.
function uuid() {
  if (crypto.randomUUID) return crypto.randomUUID();
  const b = crypto.getRandomValues(new Uint8Array(16));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  const h = [...b].map((x) => x.toString(16).padStart(2, "0"));
  return `${h.slice(0, 4).join("")}-${h.slice(4, 6).join("")}-${h.slice(6, 8).join("")}-${h.slice(8, 10).join("")}-${h.slice(10, 16).join("")}`;
}

function getClientId() {
  let id = localStorage.getItem("client_id");
  if (!id || !/^[0-9a-f-]{36}$/i.test(id)) {
    id = uuid();
    localStorage.setItem("client_id", id);
  }
  return id;
}
const clientId = getClientId();

let convId = localStorage.getItem("last_conv_id") || uuid();

// --- server status ---
// The proxy returns 502 when the AI server is unreachable; while it's down,
// chatting/uploading/thinking are disabled but stored conversations stay browsable.
let serverOffline = false;
let retryTimer = null;

// Polls /api/models every 5 s until the upstream answers again, then reloads models.
function startServerRetry() {
  if (retryTimer) return;
  retryTimer = setInterval(async () => {
    const res = await fetch("/api/models", { cache: "no-store" }).catch(() => null);
    if (res && res.ok) {
      clearInterval(retryTimer);
      retryTimer = null;
      loadModels();
    }
  }, 5000);
}

function setServerOffline(offline) {
  if (serverOffline === offline) return;
  serverOffline = offline;
  document.body.classList.toggle("server-offline", offline);
  form.hidden = offline;
  offlineNotice.hidden = !offline;
}

marked.setOptions({ gfm: true, breaks: true });

hljs.configure({ ignoreUnescapedHTML: true });

function renderMarkdown(text) {
  const raw = marked.parse(text);
  return DOMPurify.sanitize(raw, { USE_PROFILES: { html: true } });
}

// Resolves to whether the copy worked. navigator.clipboard only exists in secure
// contexts, so plain-HTTP LAN access needs the execCommand fallback.
async function copyText(text) {
  if (navigator.clipboard) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // permission denied: try the fallback
    }
  }
  const area = document.createElement("textarea");
  area.value = text;
  area.style.position = "fixed";
  area.style.opacity = "0";
  document.body.appendChild(area);
  area.select();
  try {
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    area.remove();
  }
}

const icons = Object.fromEntries(
  Object.entries({
    copy: '<rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1"/>',
    check: '<path d="m5 13 4 4L19 7"/>',
    cross: '<path d="M6 6l12 12M18 6 6 18"/>',
    regenerate: '<path d="M20 11a8 8 0 0 0-14.9-3L3 11"/><path d="M3 5v6h6"/><path d="M4 13a8 8 0 0 0 14.9 3l2.1-3"/><path d="M21 19v-6h-6"/>',
  }).map(([name, shapes]) => [
    name,
    `<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${shapes}</svg>`,
  ]),
);

// The label is the tooltip and what screen readers say.
function setIcon(btn, icon, label) {
  btn.innerHTML = icons[icon];
  btn.title = label;
  btn.setAttribute("aria-label", label);
}

function createIconButton(icon, label, onClick) {
  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = "icon-btn";
  setIcon(btn, icon, label);
  btn.addEventListener("click", onClick);
  return btn;
}

function createCopyButton(label, text) {
  let timer = 0;
  const btn = createIconButton("copy", label, async () => {
    if (await copyText(text)) setIcon(btn, "check", "Copied");
    else setIcon(btn, "cross", "Copy failed");
    clearTimeout(timer);
    timer = setTimeout(() => setIcon(btn, "copy", label), 1500);
  });
  return btn;
}

// "<0.1 s", "4.2 s", "42 s" or "1 min 5 s".
function formatDuration(ms) {
  if (ms < 50) return `<${(0.1).toLocaleString()} s`;
  if (ms < 9950) return `${(ms / 1000).toLocaleString(undefined, { minimumFractionDigits: 1, maximumFractionDigits: 1 })} s`;
  const seconds = Math.round(ms / 1000);
  return seconds < 60 ? `${seconds} s` : `${Math.floor(seconds / 60)} min ${seconds % 60} s`;
}

// Running time beside "Thinking" or a tool, in whole seconds so it doesn't flicker.
// Only its text changes on a tick: a full render would restart the dots.
function showRunningTime(el, ms) {
  const seconds = Math.floor(ms / 1000);
  const text = seconds ? `· ${formatDuration(seconds * 1000).replace(/[.,]0/, "")}` : "";
  if (el.textContent !== text) el.textContent = text;
}

function createTimeLabel() {
  const el = document.createElement("span");
  el.className = "elapsed";
  return el;
}

// When a message was sent or a reply finished, and how long the reply took. The
// date is always there, because a page can stay open past midnight.
function createStamp(time, duration) {
  const date = new Date(time);
  const el = document.createElement("time");
  el.className = "stamp";
  el.dateTime = date.toISOString();
  el.title = date.toLocaleString(undefined, { dateStyle: "full", timeStyle: "medium" });
  const year = date.getFullYear() === new Date().getFullYear() ? undefined : "numeric";
  el.textContent = date.toLocaleString(undefined, { day: "numeric", month: "short", year, hour: "2-digit", minute: "2-digit" });
  if (duration !== undefined) {
    el.textContent += ` · ${formatDuration(duration)}`;
    el.title += `\nAnswered in ${formatDuration(duration)}`;
  }
  return el;
}

// Row under a message. Copies the original markdown (trimmed, as stored), without
// reasoning.
// Add it to a reply after the last render: rendering replaces everything in it.
// CSS hides "regenerate" while this chat is streaming or the AI server is down.
// Messages from before times were stored have no time.
function appendActions(div, text, { canRegenerate, time, duration } = {}) {
  const row = document.createElement("div");
  row.className = "actions";
  if (text.trim()) row.append(createCopyButton("Copy message", text.trim()));
  if (canRegenerate) {
    const label = div.classList.contains("user") ? "Regenerate the reply to this message" : "Regenerate this reply";
    const btn = createIconButton("regenerate", label, () => regenerate(div));
    btn.classList.add("regenerate");
    row.append(btn);
  }
  // On the inner side, so the icons stay at the edge of the message.
  if (time) row[div.classList.contains("user") ? "prepend" : "append"](createStamp(time, duration));
  if (row.hasChildNodes()) div.append(row);
}

// Adds copy buttons and highlights code blocks in a freshly rendered element.
function decorateCodeBlocks(container) {
  for (const pre of container.querySelectorAll("pre")) {
    const code = pre.querySelector("code");
    if (!code) continue;
    hljs.highlightElement(code);

    if (pre.previousElementSibling?.classList.contains("code-header")) continue;

    const header = document.createElement("div");
    header.className = "code-header";
    const langEl = document.createElement("span");
    const match = code.className.match(/language-(\S+)/);
    langEl.textContent = match ? match[1] : "";
    header.append(langEl, createCopyButton("Copy code", code.textContent));
    const wrap = document.createElement("div");
    wrap.className = "code-block";
    pre.parentNode.insertBefore(wrap, pre);
    wrap.append(header, pre);
  }
}

// Marks each model as loaded or cold from a /api/models response.
function applyModelStates(models) {
  for (const opt of modelSel.options) {
    const state = models.find((m) => m.id === opt.value)?.state;
    opt.dataset.context = models.find((m) => m.id === opt.value)?.max_model_len || "";
    opt.dataset.state = !state ? "" : state === "cold" ? "cold" : "warm";
    opt.textContent = opt.value + (state === "cold" ? " (cold)" : "");
  }
  showModelState();
}

function showModelState() {
  const opt = modelSel.selectedOptions[0];
  const state = opt?.dataset.state || "";
  modelHeat.dataset.state = state;
  if (state === "warm") modelHint.textContent = `${opt.value} is loaded and ready.`;
  else if (state === "cold") modelHint.textContent = `${opt.value} is cold, so its first reply takes longer.`;
  else modelHint.textContent = "";
  showContext();
}

// Fills the ring for the open chat and the selected model, whose limits differ.
// Hidden when either number is unknown: a new chat, or one from before this was
// stored.
function showContext() {
  const used = contextTokens.get(convId);
  const limit = Number(modelSel.selectedOptions[0]?.dataset.context);
  contextRing.hidden = !used || !limit;
  if (contextRing.hidden) return setContextOpen(false);
  const share = used / limit;
  const percent = Math.round(share * 100);
  contextRing.querySelector(".used").setAttribute("stroke-dasharray", `${Math.min(100, share * 100)} 100`);
  contextRing.classList.toggle("nearly-full", share >= 0.8);
  const label = `${percent < 1 ? "<1" : percent}% of the model's context used`;
  contextBtn.setAttribute("aria-label", label);
  contextBtn.title = label;
  const lines = [
    label,
    `${used.toLocaleString()} of ${limit.toLocaleString()} tokens`,
    `Model: ${modelSel.value}`,
    share >= 0.8 ? "Nearly full. Start a new chat soon." : "",
  ];
  lines.forEach((line, i) => (contextInfo.children[i].textContent = line));
}

function setContextOpen(open) {
  contextInfo.hidden = !open;
  contextBtn.setAttribute("aria-expanded", String(open));
}

contextBtn.addEventListener("click", () => setContextOpen(contextInfo.hidden));
document.addEventListener("click", (e) => {
  if (!contextRing.contains(e.target)) setContextOpen(false);
});
document.addEventListener("keydown", (e) => {
  if (e.key !== "Escape" || contextInfo.hidden) return;
  setContextOpen(false);
  contextBtn.focus();
});

// The composer has no room to spare on a phone. Same width as in the CSS.
const narrowScreen = window.matchMedia("(max-width: 768px)");
function placeContext() {
  if (narrowScreen.matches) document.querySelector("header").append(contextRing);
  else sendBtn.before(contextRing);
}
narrowScreen.addEventListener("change", placeContext);
placeContext();

// --- people online ---
// Every open page reports itself and gets the count back. Polling rather than an
// open stream: over plain HTTP a browser allows only 6 connections per site, and
// a stream in every tab would use those up.
const onlineLabel = document.getElementById("online");

function placeOnline() {
  if (narrowScreen.matches) document.getElementById("headerTitle").after(onlineLabel);
  else document.getElementById("sidebar").append(onlineLabel);
}
narrowScreen.addEventListener("change", placeOnline);
placeOnline();

async function reportOnline() {
  const res = await fetch("/api/online", { method: "POST", headers: { "X-Client-ID": clientId } }).catch(() => null);
  const count = res?.ok ? (await res.json().catch(() => null))?.online : 0;
  onlineLabel.hidden = !count; // unknown while the server can't be reached
  if (!count) return;
  onlineLabel.textContent = `${count} online`;
  onlineLabel.title = count === 1 ? "Only you are online" : `${count} people online, including you`;
}
reportOnline();
setInterval(reportOnline, 20000);
// Phones pause pages in the background, so the number may be old.
document.addEventListener("visibilitychange", () => {
  if (!document.hidden) reportOnline();
});

// The newest reply that has a count; a stopped one may not.
function storedContextTokens(messages) {
  return messages.findLast((m) => m.context_tokens)?.context_tokens;
}

// Using a model loads it (and may evict another), so states go stale. Leaves the
// selection alone; a failure here is harmless, the next send reports real trouble.
async function refreshModelStates() {
  const res = await fetch("/api/models", { cache: "no-store" }).catch(() => null);
  const data = res?.ok ? await res.json().catch(() => null) : null;
  if (data) applyModelStates(data.data || []);
}

const DEFAULT_MODEL = "qwen4-35B-uncensored";

async function loadModels() {
  try {
    const res = await fetch("/api/models");
    if (!res.ok) throw new Error(await apiError(res));
    const data = await res.json();
    const current = modelSel.value;
    modelSel.innerHTML = "";
    for (const m of data.data || []) {
      const opt = document.createElement("option");
      opt.value = m.id;
      modelSel.appendChild(opt);
    }
    // Every page load starts with the default model, even when it is cold. After
    // a lost connection, the model that was selected stays. If neither is
    // listed, take a loaded model so the chat starts without a wait.
    const options = Array.from(modelSel.options);
    const models = data.data || [];
    const pick =
      options.find((o) => o.value === current) ||
      options.find((o) => o.value === DEFAULT_MODEL) ||
      options.find((o) => models.some((m) => m.id === o.value && m.state !== "cold")) ||
      options[0];
    if (pick) modelSel.value = pick.value;
    applyModelStates(data.data || []);
    setServerOffline(false);
  } catch (e) {
    // Upstream unreachable: keep conversations readable, swap the composer for
    // an offline notice, and poll again until it comes back.
    setServerOffline(true);
    startServerRetry();
  }
}

// Collapsed <details> block shown above a message's content inside its bubble.
function createStoredReasoningBlock(text, duration) {
  const details = document.createElement("details");
  details.className = "reasoning";
  const summary = document.createElement("summary");
  // Replies from before this was timed have no duration.
  summary.textContent = duration ? `Thought for ${formatDuration(duration)}` : "Thought process";
  const p = document.createElement("p");
  p.textContent = text;
  details.append(summary, p);
  return details;
}

// How each tool reads in the block below: its argument, then the wording while it
// runs, when it is done, and when it failed.
const toolLabels = {
  web_search: { arg: "query", running: "Searching for", done: "Searched for", failed: "search failed" },
  fetch_url: { arg: "url", running: "Reading", done: "Read", failed: "could not be read" },
  calculate: { arg: "expression", running: "Calculating", done: "Calculated", failed: "calculation failed" },
  date_calculator: { arg: "date", running: "Working out", done: "Worked out", failed: "could not be worked out" },
  get_weather: { arg: "place", running: "Checking the weather for", done: "Checked the weather for", failed: "no weather found" },
  get_public_transport: { arg: "to", running: "Checking public transport", done: "Checked public transport", failed: "no public transport found" },
};

// Widgets the model drew with show_widget. Their text is a page's to steer, so it
// only ever goes in through textContent. They are not listed in the search block.
const isWidgetStep = (step) => step.name === "show_widget";

const widgetNumber = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 });

// "€ 950", "12 km", "35%". The server has checked that number is a number.
function withUnit(number, unit) {
  const text = widgetNumber.format(number);
  if (!unit) return text;
  if (/^[€$£¥₹]$/.test(unit)) return `${number < 0 ? "-" : ""}${unit} ${widgetNumber.format(Math.abs(number))}`;
  return unit === "%" ? `${text}%` : `${text} ${unit}`;
}

function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text) node.textContent = text;
  return node;
}

function createWidget(widget) {
  const box = el("figure", `widget widget-${widget.kind}`);
  if (widget.title) box.append(el("figcaption", "widget-title", widget.title));
  const items = widget.items || [];
  const body = el("div", "widget-body");
  if (widget.kind === "stats") {
    for (const item of items) {
      const card = el("div", "stat");
      card.append(el("div", "stat-value", item.value || "–"), el("div", "stat-label", item.label));
      if (item.note) card.append(el("div", "widget-note", item.note));
      body.append(card);
    }
  } else if (widget.kind === "bars") {
    const largest = Math.max(...items.map((i) => Math.abs(i.number))) || 1;
    for (const item of items) {
      const track = el("div", "bar-track");
      const fill = el("div", item.number < 0 ? "bar-fill negative" : "bar-fill");
      fill.style.width = `${(Math.abs(item.number) / largest) * 100}%`;
      track.append(fill);
      const label = el("div", "bar-label", item.label);
      if (item.note) label.append(el("div", "widget-note", item.note));
      body.append(label, track, el("div", "bar-value", withUnit(item.number, widget.unit)));
    }
  } else if (widget.kind === "progress") {
    for (const item of items) {
      const share = Math.max(0, Math.min(1, item.number / item.max)); // the bar; the text may say 120%
      const row = el("div", "progress");
      const head = el("div", "progress-head");
      const amount = item.max === 100 && (!widget.unit || widget.unit === "%")
        ? withUnit(item.number, "%")
        : `${withUnit(item.number, widget.unit)} / ${withUnit(item.max, widget.unit)} · ${Math.round((item.number / item.max) * 100)}%`;
      head.append(el("span", "", item.label), el("span", "progress-amount", amount));
      const track = el("div", "bar-track");
      const fill = el("div", "bar-fill");
      fill.style.width = `${share * 100}%`;
      track.append(fill);
      row.append(head, track);
      if (item.note) row.append(el("div", "widget-note", item.note));
      body.append(row);
    }
  } else if (widget.kind === "timeline") {
    const list = el("ol", "timeline");
    for (const item of items) {
      const li = el("li");
      li.append(el("div", "timeline-when", item.label));
      if (item.value) li.append(el("div", "timeline-what", item.value));
      if (item.note) li.append(el("div", "widget-note", item.note));
      list.append(li);
    }
    body.append(list);
  } else { // facts
    const list = el("dl", "facts");
    for (const item of items) {
      const value = el("dd", "", item.value);
      if (item.note) value.append(el("div", "widget-note", item.note));
      list.append(el("dt", "", item.label), value);
    }
    body.append(list);
  }
  box.append(body);
  return box;
}

// The widgets of one reply, in the order they were drawn.
function createWidgetList() {
  const details = el("div", "widgets"); // named like the other blocks for attachBlocks()
  const add = (step) => {
    if (step.widget && !step.failed) details.append(createWidget(step.widget));
  };
  return { details, add };
}

// Collapsed block listing a reply's tool calls and the pages they found. Used
// for stored steps and, through update(), for tool events of a live reply.
function createSearchBlock() {
  const details = document.createElement("details");
  details.className = "reasoning searches";
  const summary = document.createElement("summary");
  const list = document.createElement("div");
  details.append(summary, list);
  const steps = new Map(); // call id -> latest state
  const time = createTimeLabel();
  let runningSince = 0;

  const labelsOf = (step) => toolLabels[step.name] || toolLabels.web_search;
  const subjectOf = (step) => {
    let value;
    let args = {};
    try {
      args = JSON.parse(step.arguments);
      value = args[labelsOf(step).arg];
    } catch { /* cut-off arguments */ }
    if (step.name === "fetch_url") return value ? String(value).replace(/^https?:\/\//, "") : "a page";
    if (step.name === "calculate") return value ? String(value) : "a result";
    if (step.name === "date_calculator") return "a date"; // the result says which
    if (step.name === "get_weather") return value ? String(value) : "home";
    if (step.name === "get_public_transport") {
      return `from ${!args.from || args.from === "unknown" ? "home" : args.from}` + (value ? ` to ${value}` : "");
    }
    return value ? `“${value}”` : "the web";
  };

  // One part per tool, in order of first use: "Searched for “x”, read 2 pages".
  const summarize = (worked) => {
    const parts = [...new Set(worked.map(labelsOf))].map((labels) => {
      const [first, ...more] = worked.filter((s) => labelsOf(s) === labels);
      if (more.length && first.name === "fetch_url") return `${labels.done} ${more.length + 1} pages`;
      if (more.length && first.name === "date_calculator") return `${labels.done} ${more.length + 1} dates`;
      return `${labels.done} ${subjectOf(first)}` + (more.length ? ` and ${more.length} more` : "");
    });
    return parts.map((p, i) => (i ? p[0].toLowerCase() + p.slice(1) : p)).join(", ");
  };

  // Calls run one after another, so their times add up. Stored steps from before
  // they were timed have none.
  const totalTime = () => [...steps.values()].reduce((sum, s) => sum + (s.duration_ms || 0), 0);
  const tick = () => {
    if ([...steps.values()].some((s) => !s.done)) showRunningTime(time, totalTime() + performance.now() - runningSince);
  };

  // busy adds dots: a tool is running, or the model is reading the results.
  const render = (busy) => {
    const all = [...steps.values()];
    const running = all.find((s) => !s.done);
    let label;
    if (running) label = `${labelsOf(running).running} ${subjectOf(running)} `;
    else if (all.every((s) => s.failed)) {
      if (all.some((s) => s.name === "web_search")) label = "Web search failed ";
      else if (all.some((s) => s.name === "fetch_url")) label = "Page could not be read ";
      else if (all.some((s) => s.name === "get_weather")) label = "Weather check failed ";
      else if (all.some((s) => s.name === "get_public_transport")) label = "Public transport check failed ";
      else label = all.some((s) => s.name === "calculate") ? "Calculation failed " : "Date could not be worked out ";
    } else {
      label = `${summarize(all.filter((s) => !s.failed))} `;
    }
    if (running) tick();
    else time.textContent = totalTime() ? `· ${formatDuration(totalTime())}` : "";
    summary.replaceChildren(label, time, ...(busy ? [createDots()] : []));

    list.replaceChildren(...all.flatMap((step) => {
      const title = document.createElement("p");
      const dated = step.name === "date_calculator" && step.done && !step.failed;
      title.textContent = dated ? step.result : subjectOf(step);
      if (step.name === "calculate" && step.done && !step.failed) title.append(` = ${step.result}`);
      else if (step.done && !dated && !step.sources?.length) title.append(`: ${step.failed ? labelsOf(step).failed : "no results"}`);
      if (step.duration_ms) title.append(` · ${formatDuration(step.duration_ms)}`);
      const links = document.createElement("ul");
      for (const { title, url } of step.sources || []) {
        const li = document.createElement("li");
        const a = document.createElement("a");
        a.href = url; // the server only passes on http(s) addresses
        a.textContent = title || url;
        const host = document.createElement("span");
        host.className = "host";
        host.textContent = url.split("/")[2] || "";
        li.append(a, host);
        links.append(li);
      }
      return links.children.length ? [title, links] : [title];
    }));
  };
  const update = (step, busy) => {
    steps.set(step.id, step);
    if (!step.done) runningSince = performance.now();
    render(busy);
  };
  return { details, update, render, tick };
}

// SVG is text, and goes to the model as such.
const isImage = (mime) => mime.startsWith("image/") && !mime.startsWith("image/svg");

function dataUrl(blob) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result);
    reader.onerror = () => reject(reader.error);
    reader.readAsDataURL(blob);
  });
}

// A file just sent still has its blob; stored ones have the address in url. They
// are fetched by script because an <img> can't send the client id.
async function fileBlob(file) {
  if (file.blob) return file.blob;
  const res = await fetch(file.url, { headers: { "X-Client-ID": clientId } });
  if (!res.ok) throw new Error(await apiError(res));
  return res.blob();
}

const viewer = document.getElementById("viewer");
const viewerBody = document.getElementById("viewerBody");

function openViewer(name, content) {
  document.getElementById("viewerName").textContent = name;
  viewerBody.replaceChildren(content);
  viewer.showModal();
}
document.getElementById("viewerClose").addEventListener("click", () => viewer.close());
viewer.addEventListener("click", (e) => {
  if (e.target === viewer) viewer.close(); // the backdrop
});
viewer.addEventListener("close", () => viewerBody.replaceChildren());

// The files sent with a message: images as thumbnails, others by name. Each opens
// in the viewer.
function createFileRow(files) {
  const row = document.createElement("div");
  row.className = "files";
  for (const file of files) {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.title = file.name;
    btn.setAttribute("aria-label", `Open ${file.name}`);
    row.append(btn);
    const showName = (note = "") => {
      btn.className = "file";
      btn.textContent = file.name + note;
    };
    if (isImage(file.mime)) {
      btn.className = "thumb";
      const src = fileBlob(file).then(dataUrl);
      const createImg = async () => {
        const img = document.createElement("img");
        img.alt = file.name;
        img.src = await src;
        return img;
      };
      createImg().then((img) => btn.append(img)).catch(() => {
        showName(" (not available)");
        btn.disabled = true;
      });
      btn.addEventListener("click", async () => openViewer(file.name, await createImg()));
    } else {
      showName();
      btn.addEventListener("click", async () => {
        const pre = document.createElement("pre");
        try {
          pre.textContent = await (await fileBlob(file)).text();
        } catch (e) {
          pre.textContent = `Could not open this file: ${e.message}`;
        }
        openViewer(file.name, pre);
      });
    }
  }
  return row;
}

function appendMsg(role, text, { reasoning, reasoningTime, steps, files, ...actions } = {}) {
  const div = document.createElement("div");
  div.className = `msg ${role}`;
  if (role === "user") {
    if (files?.length) div.append(createFileRow(files));
    if (text || !files?.length) {
      const bubble = document.createElement("div");
      bubble.className = "bubble";
      bubble.textContent = text || "(attachments only)"; // from before files were stored
      div.append(bubble);
    }
    appendActions(div, text, actions);
  } else {
    // Content first, then prepend the reasoning block above it — assigning
    // innerHTML would clobber children added before it.
    div.innerHTML = renderMarkdown(text);
    decorateCodeBlocks(div);
    const widgets = steps?.filter(isWidgetStep) || [];
    if (widgets.length) {
      const list = createWidgetList();
      widgets.forEach(list.add);
      div.prepend(list.details);
    }
    const looked = steps?.filter((s) => !isWidgetStep(s)) || [];
    if (looked.length) {
      const search = createSearchBlock();
      for (const step of looked) search.update({ ...step, done: true }, false);
      div.prepend(search.details);
    }
    if (reasoning) div.prepend(createStoredReasoningBlock(reasoning, reasoningTime));
    if (role === "assistant" && text) appendActions(div, text, actions);
  }
  log.appendChild(div);
  log.scrollTop = log.scrollHeight;
  return div;
}

// Without an attachment the file is still uploading; finishChip() completes the chip.
function appendAttachmentChip(name, attachment) {
  const chip = document.createElement("span");
  chip.className = "chip";
  const label = document.createElement("span");
  label.textContent = name.length > 14 ? name.slice(0, 12) + "…" : name;
  const removeBtn = document.createElement("button");
  removeBtn.type = "button";
  removeBtn.className = "x";
  removeBtn.textContent = "×";
  removeBtn.title = "Remove attachment";
  removeBtn.setAttribute("aria-label", `Remove ${name}`);
  removeBtn.addEventListener("click", () => {
    pendingAttachments.delete(chip);
    uploadingChips.delete(chip); // attachFiles() then ignores the result
    chip.remove();
    updateComposer();
  });
  chip.append(label, removeBtn);
  if (attachment) {
    pendingAttachments.set(chip, attachment);
  } else {
    label.after(createDots());
    uploadingChips.add(chip);
  }
  attachRow.appendChild(chip);
  return chip;
}

function finishChip(chip, attachment) {
  uploadingChips.delete(chip);
  pendingAttachments.set(chip, attachment);
  chip.querySelector(".dots").remove();
}

attachBtn.addEventListener("click", () => fileInput.click());

const maxUploadBytes = 2 * 1024 * 1024; // the server's limit
// About 2,000 prompt tokens. Counted in pixels rather than by the longest side, so
// that a tall screenshot stays wide enough to read.
const maxImagePixels = 1920 * 1080;

// Returns the image as it should be uploaded: large ones scaled down, and formats
// other than JPEG and PNG converted, as the AI server may not read them.
async function shrinkImage(file) {
  let bitmap;
  try {
    bitmap = await createImageBitmap(file); // applies the camera's rotation
  } catch {
    throw new Error("this browser can't open this kind of image; try a JPEG or PNG");
  }
  try {
    const scale = Math.min(1, Math.sqrt(maxImagePixels / (bitmap.width * bitmap.height)));
    if (scale === 1 && file.size <= maxUploadBytes && /^image\/(jpeg|png)$/.test(file.type)) return file;
    const canvas = document.createElement("canvas");
    canvas.width = Math.max(1, Math.round(bitmap.width * scale));
    canvas.height = Math.max(1, Math.round(bitmap.height * scale));
    const ctx = canvas.getContext("2d");
    ctx.fillStyle = "#fff"; // JPEG has no transparency; it would turn black
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    ctx.imageSmoothingQuality = "high";
    ctx.drawImage(bitmap, 0, 0, canvas.width, canvas.height);
    const blob = await new Promise((resolve) => canvas.toBlob(resolve, "image/jpeg", 0.9));
    if (!blob) throw new Error("the image could not be made smaller");
    return blob;
  } finally {
    bitmap.close();
  }
}

// doc is the name of the document that an image comes from.
async function uploadFile(file, doc) {
  const upload = isImage(file.type) ? await shrinkImage(file) : file;
  if (upload.size > maxUploadBytes) throw new Error("larger than 2 MB");
  const data = (await dataUrl(upload)).split(",")[1]; // strip data:...;base64, prefix
  const res = await fetch("/api/upload", {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Client-ID": clientId },
    body: JSON.stringify({ name: file.name, mime: upload.type, data, doc }),
  });
  if (!res.ok) throw new Error(await apiError(res));
  const { id, name, mime } = await res.json();
  return { id, name, mime, blob: upload };
}

// Documents that are read in the browser. Each reader returns the files to upload:
// the text, and scanned pages or pictures.
const documentReaders = [
  [/\.pdf$/i, "application/pdf", async (...args) => (await import("/pdf.js")).readPdf(...args)],
  [/\.(docx|docm|dotx)$/i, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", async (...args) => (await import("/docx.js")).readDocx(...args)],
];
const documentReader = (file) => documentReaders.find(([name, type]) => file.type === type || name.test(file.name))?.[2];

// Uploads what the model can read of a document. Returns null when the chip was
// removed meanwhile.
async function uploadDocument(file, chip, read) {
  const cancelled = () => !uploadingChips.has(chip);
  const doc = await read(file, { maxPixels: maxImagePixels, maxBytes: maxUploadBytes, cancelled });
  const files = [];
  for (const part of doc?.files || []) {
    if (cancelled()) return null;
    files.push(await uploadFile(part, isImage(part.type) ? file.name : undefined));
  }
  return doc && { files, notice: doc.notice };
}

// Adds files to the next message, whether picked, pasted or dropped.
async function attachFiles(files) {
  const queue = files.map((file) => [file, appendAttachmentChip(file.name)]);
  updateComposer();
  for (const [file, chip] of queue) {
    if (!uploadingChips.has(chip)) continue; // removed while it waited
    try {
      const read = documentReader(file);
      const { files, notice } = (read ? await uploadDocument(file, chip, read) : { files: [await uploadFile(file)] }) || {};
      if (!uploadingChips.has(chip)) continue;
      finishChip(chip, { name: file.name, files });
      if (notice) appendMsg("notice", `${file.name}: ${notice}.`);
    } catch (e) {
      if (!uploadingChips.delete(chip)) continue;
      chip.remove();
      appendMsg("error", `Upload failed (${file.name}): ${e.message}`);
    } finally {
      updateComposer();
    }
  }
}

fileInput.addEventListener("change", () => {
  const files = [...fileInput.files];
  fileInput.value = ""; // so that the same file can be picked again
  attachFiles(files);
});

document.addEventListener("paste", (e) => {
  const data = e.clipboardData;
  if (!data?.files.length || serverOffline) return;
  // Office programs add a picture of the copied text; the text is what's wanted.
  // A copied image has no plain text, and a copied file no HTML.
  if (data.types.includes("text/html") && data.getData("text/plain").trim()) return;
  e.preventDefault();
  attachFiles([...data.files]);
  input.focus();
});

// Files can be dropped anywhere on the page. Always handled, because by default
// the browser would leave the page and open the file.
const hasFiles = (e) => !!e.dataTransfer?.types.includes("Files");

document.addEventListener("dragover", (e) => {
  if (!hasFiles(e)) return;
  e.preventDefault();
  e.dataTransfer.dropEffect = serverOffline ? "none" : "copy";
  document.body.classList.add("dragging");
});
document.addEventListener("dragleave", (e) => {
  if (!e.relatedTarget) document.body.classList.remove("dragging"); // left the window
});
document.addEventListener("drop", (e) => {
  document.body.classList.remove("dragging");
  if (!hasFiles(e)) return;
  e.preventDefault();
  if (serverOffline) return;
  attachFiles([...e.dataTransfer.files]);
  input.focus();
});

// Three pulsing dots (the existing dot-pulse animation), reused by the
// loading indicator and the live-reasoning summary.
function createDots() {
  const dots = document.createElement("span");
  dots.className = "dots";
  for (let i = 0; i < 3; i++) dots.appendChild(document.createElement("span"));
  return dots;
}

// Indicator shown inside the assistant bubble while waiting for the first
// token — cold models can take a while to spin up.
function createLoadingIndicator() {
  const el = document.createElement("span");
  el.className = "loading-indicator";
  el.append(document.createTextNode("Thinking "), createDots());
  return el;
}

// Collapsed by default: click the summary to watch the reasoning stream live.
function createReasoningBlock() {
  const details = document.createElement("details");
  details.className = "reasoning";
  const summary = document.createElement("summary"); // filled by setActivity()
  const p = document.createElement("p");
  details.append(summary, p);
  return { details, summary, p, time: createTimeLabel() };
}

function nearBottom() {
  return log.scrollHeight - log.scrollTop - log.clientHeight < 80;
}

// "Jump to latest" shows whenever the view isn't following the output. Content
// can grow without a scroll event, so watch the log's contents and size too.
let jumpFrame = 0;
function updateJump() {
  if (jumpFrame) return;
  jumpFrame = requestAnimationFrame(() => {
    jumpFrame = 0;
    jumpBtn.hidden = nearBottom();
  });
}
log.addEventListener("scroll", updateJump, { passive: true });
new MutationObserver(updateJump).observe(log, { childList: true, subtree: true, attributeFilter: ["open"] });
new ResizeObserver(updateJump).observe(log);

jumpBtn.addEventListener("click", () => {
  // Instant, not smooth: a reply growing mid-animation would leave us short of
  // the bottom, and following would not resume.
  log.scrollTop = log.scrollHeight;
  // The button is about to hide. Skip on touch, where focus opens the keyboard.
  if (!window.matchMedia("(pointer: coarse)").matches) input.focus();
});

// Send/Stop reflect the conversation on screen, not streams in other chats.
function updateComposer() {
  const streaming = streams.has(convId);
  sendBtn.hidden = streaming;
  sendBtn.disabled = uploadingChips.size > 0;
  sendBtn.title = sendBtn.disabled ? "Waiting for uploads" : "Send";
  stopBtn.hidden = !streaming;
  document.body.classList.toggle("streaming", streaming);
  showContext();
  markConvs();
}

// Puts a failed prompt and its attachments back in the composer. Anything typed
// in the meantime is kept below it.
function restoreFailedDraft(id) {
  const draft = failedDrafts.get(id);
  if (!draft) return;
  failedDrafts.delete(id);
  input.value = [draft.content, input.value].filter(Boolean).join("\n\n");
  input.dispatchEvent(new Event("input")); // resize
  for (const attachment of draft.attachments) appendAttachmentChip(attachment.name, attachment);
  if (draft.error) appendMsg("error", `Error: ${draft.error}`);
}

function appendStreamNotice(div, text) {
  const el = document.createElement("div");
  el.className = "stream-error";
  el.textContent = text;
  div.append(el);
}

async function sendMessage(e) {
  e.preventDefault();
  const content = input.value.trim();
  const id = convId; // the user may open another chat while this one streams
  if ((!content && pendingAttachments.size === 0) || uploadingChips.size > 0 || streams.has(id)) return;

  const attachments = [...pendingAttachments.values()];
  attachRow.innerHTML = "";
  pendingAttachments.clear();

  input.value = "";
  input.style.height = "auto";
  streamReply(id, { content, attachments });
}

// Asks for a new reply to a user message, or in place of a reply. A chat is one
// line of turns, so everything after that point goes.
function regenerate(div) {
  if (streams.has(convId) || serverOffline) return;
  const userDivs = [...log.querySelectorAll(".msg.user")];
  while (div && !div.classList.contains("user")) div = div.previousElementSibling;
  const turn = userDivs.indexOf(div) + 1;
  if (!turn) return;
  if (turn < userDivs.length && !confirm("Regenerate this reply? All messages after it will be deleted.")) return;
  streamReply(convId, { regenerateTurn: turn });
}

// Removes and returns everything on screen after user message number turn.
function cutAfterTurn(turn) {
  const nodes = [...log.children];
  const cut = nodes.slice(nodes.indexOf(log.querySelectorAll(".msg.user")[turn - 1]) + 1);
  for (const node of cut) node.remove();
  return cut;
}

// Runs one turn: a new prompt, or another go at user message number regenerateTurn.
// What that replaces comes back if the new reply fails before any text arrives
// (the server keeps it until then too).
async function streamReply(id, { content = "", attachments = [], regenerateTurn }) {
  // The server refuses if the chat has turns this page doesn't show.
  const seenTurns = regenerateTurn && log.querySelectorAll(".msg.user").length;
  // Notices from an earlier attempt are not worth restoring.
  const replaced = regenerateTurn ? cutAfterTurn(regenerateTurn).filter((n) => !n.matches(".error, .notice")) : [];
  const files = attachments.flatMap((a) => a.files);
  // Measured here as well as on the server, whose stored values show after a reload.
  const started = performance.now();
  const replyStamp = () => ({ time: Date.now(), duration: performance.now() - started });
  const userDiv = regenerateTurn ? null : appendMsg("user", content, { files, canRegenerate: true, time: Date.now() });
  const assistantDiv = appendMsg("assistant", "");
  let loadingEl = createLoadingIndicator();
  assistantDiv.appendChild(loadingEl);
  log.scrollTop = log.scrollHeight;
  // Idempotent: called when the first content/reasoning delta arrives, and on
  // abort/error paths (where the whole bubble may already be gone).
  const hideLoading = () => {
    if (loadingEl) {
      loadingEl.remove(); // no-op if the bubble was already removed
      loadingEl = null;
    }
  };
  let reasoningBlock = null;
  let searchBlock = null;
  let widgetList = null;
  let activity = null; // what the dots show: "reasoning", "search", or null
  let activitySince = 0;
  let thinkingTime = 0; // ms, without the thinking going on now
  let rawText = ""; // full accumulated markdown for the assistant message
  const contextBefore = contextTokens.get(id);
  let streamError = null; // set when the server emits an in-stream error event
  let warning = null; // reply is complete, but the server could not save it
  let titlePending = false; // server is rewriting this thread's title in the background

  const stream = { controller: new AbortController(), nodes: userDiv ? [userDiv, assistantDiv] : [assistantDiv], regenerateTurn, reattached: false, deleted: false };
  streams.set(id, stream);
  updateComposer(); // show Stop immediately, before the first token

  // Runs a DOM change and follows the output only when this chat is on screen and
  // the user was already at the bottom; never fights someone who scrolled up.
  const keepingScroll = (change) => {
    const follow = assistantDiv.isConnected && nearBottom();
    change();
    if (follow) log.scrollTop = log.scrollHeight;
  };

  // Throttle markdown re-renders to one per animation frame.
  let renderFrame = 0;
  // Rewrites the bubble's content; innerHTML clobbers children, so the
  // blocks above it (live DOM nodes) must be re-attached after every render.
  const attachBlocks = () => {
    assistantDiv.prepend(...[reasoningBlock, searchBlock, widgetList].filter(Boolean).map((b) => b.details));
  };
  // With web search the model can alternate between thinking and searching.
  const setActivity = (now) => {
    if (now === activity) return;
    if (activity === "reasoning") thinkingTime += performance.now() - activitySince;
    activity = now;
    activitySince = performance.now();
    tick();
    reasoningBlock?.summary.replaceChildren(
      ...(now === "reasoning" ? ["Thinking ", reasoningBlock.time, createDots()] : [`Thought for ${formatDuration(thinkingTime)}`]),
    );
    searchBlock?.render(now === "search");
  };
  const tick = () => {
    if (activity === "reasoning") showRunningTime(reasoningBlock.time, thinkingTime + performance.now() - activitySince);
    if (activity === "search") searchBlock.tick();
  };
  const ticker = setInterval(tick, 200);
  const renderAssistant = () => {
    // A frame still queued from the last delta would wipe notices added later.
    cancelAnimationFrame(renderFrame);
    renderFrame = 0;
    assistantDiv.innerHTML = renderMarkdown(rawText);
    attachBlocks();
    decorateCodeBlocks(assistantDiv);
  };
  const scheduleRender = () => {
    if (!renderFrame) renderFrame = requestAnimationFrame(() => keepingScroll(renderAssistant));
  };

  let aborted = false;
  try {
    const res = await fetch("/api/chat", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Client-ID": clientId },
      body: JSON.stringify({
        model: modelSel.value,
        conversation_id: id,
        messages: regenerateTurn ? undefined : [{ role: "user", content }],
        regenerate_turn: regenerateTurn,
        seen_turns: seenTurns,
        web_search: searchBtn.getAttribute("aria-pressed") === "true",
        reasoning_effort: effort || "none", // omitting it would leave thinking to the model's default
        attachment_ids: files.length ? files.map((f) => f.id) : undefined,
      }),
      signal: stream.controller.signal,
    });

    if (!res.ok) {
      // 502 means the AI server went down between page load and this send.
      if (res.status === 502) {
        setServerOffline(true);
        startServerRetry();
      }
      throw new Error(await apiError(res));
    }
    // Reopen this chat after a reload, also when it never went through "New chat".
    if (convId === id) localStorage.setItem("last_conv_id", id);

    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";

    while (true) {
      const { done, value } = await reader.read();
      if (done) break;

      buffer += decoder.decode(value, { stream: true });
      const lines = buffer.split("\n");
      buffer = lines.pop() || "";

      for (const line of lines) {
        if (!line.startsWith("data: ")) continue;
        const dataStr = line.slice(6);
        try {
          const delta = JSON.parse(dataStr);
          if (delta.title_pending) {
            titlePending = true; // background title rewrite may land after done
            continue;
          }
          if (delta.error) {
            streamError = String(delta.error);
            continue;
          }
          if (delta.waking) {
            loadingEl?.firstChild.replaceWith("Waking up the AI computer ");
            continue;
          }
          if (delta.context_tokens) {
            contextTokens.set(id, delta.context_tokens);
            showContext();
            continue;
          }
          if (delta.warning) {
            warning = String(delta.warning);
            continue;
          }
          if (delta.tool && isWidgetStep(delta.tool)) {
            if (delta.tool.done && delta.tool.widget) {
              keepingScroll(() => {
                hideLoading();
                widgetList ??= createWidgetList();
                widgetList.add(delta.tool);
                attachBlocks();
              });
            }
            continue;
          }
          if (delta.tool) {
            keepingScroll(() => {
              hideLoading();
              searchBlock ??= createSearchBlock();
              searchBlock.update(delta.tool, true);
              setActivity("search");
              attachBlocks();
            });
            continue;
          }
          if (delta.reasoning) {
            keepingScroll(() => {
              hideLoading();
              if (!reasoningBlock) {
                reasoningBlock = createReasoningBlock();
                attachBlocks();
              }
              setActivity("reasoning");
              reasoningBlock.p.textContent += delta.reasoning;
            });
          }
          if (delta.content) {
            hideLoading();
            setActivity(null); // settle the summary labels and drop the pulse
            rawText += delta.content;
            scheduleRender();
          }
        } catch (e) {
          console.warn("bad SSE line:", dataStr, e);
        }
      }
    }
    if (streamError) throw new Error(streamError);
    if (regenerateTurn && !rawText.trim()) throw new Error("The new reply was empty, so the old one was kept.");

    keepingScroll(() => {
      renderAssistant(); // final render without further throttling
      if (warning) appendStreamNotice(assistantDiv, warning);
      if (rawText) appendActions(assistantDiv, rawText, { canRegenerate: !warning, ...replyStamp() });
      if (warning) userDiv?.querySelector(".regenerate")?.remove(); // the server doesn't have it
    });
  } catch (e) {
    aborted = e.name === "AbortError";
    if (rawText.trim()) {
      // Keep what already streamed (the server saved it too) and surface the failure.
      keepingScroll(() => {
        renderAssistant();
        if (!aborted) appendStreamNotice(assistantDiv, `Error: ${e.message}`);
        appendActions(assistantDiv, rawText, { canRegenerate: true, ...replyStamp() });
      });
    } else {
      // Nothing came back, so the server saved nothing: undo the send.
      contextTokens.set(id, contextBefore);
      userDiv?.remove();
      assistantDiv.replaceWith(...replaced);
      cancelAnimationFrame(renderFrame);
      if (!stream.deleted) {
        failedDrafts.set(id, { content, attachments, error: aborted ? null : e.message });
      }
    }
  } finally {
    hideLoading();
    setActivity(null);
    clearInterval(ticker);
    streams.delete(id);
    updateComposer();
    refreshModelStates();
    // A chat that isn't in the sidebar can't be reopened, so restore right away.
    if (convId === id || !findConv(id)) restoreFailedDraft(id);
    // The server persists before it ends the stream, so the list is safe to
    // refresh here. On Stop we hang up first; give it a moment to save.
    if (aborted) await new Promise((r) => setTimeout(r, 400));
    // Reopened mid-stream: the history may have been fetched just after the save,
    // which would show the turn twice. Reload it from the server.
    if (stream.reattached && convId === id && !streams.has(id) && !aborted && !streamError && !warning) {
      loadConversation(id, { keepScroll: true });
    }
    refreshConversations().then(() => {
      if (titlePending) watchForTitle(id);
    });
    if (convId === id) input.focus();
  }
}

form.addEventListener("submit", sendMessage);

stopBtn.addEventListener("click", () => {
  streams.get(convId)?.controller.abort();
});

input.addEventListener("keydown", (e) => {
  // On phones/tablets Enter should insert a newline; send is the button's job.
  const touchDevice = window.matchMedia("(pointer: coarse)").matches;
  // While an input method is composing (Chinese, Japanese, Korean…), Enter only
  // confirms the candidate; Safari reports that as keyCode 229.
  const composing = e.isComposing || e.keyCode === 229;
  if (e.key === "Enter" && !e.shiftKey && !touchDevice && !composing) {
    e.preventDefault();
    form.requestSubmit();
  }
});

input.addEventListener("input", () => {
  input.style.height = "auto";
  input.style.height = Math.min(input.scrollHeight, 160) + "px";
});

modelSel.addEventListener("change", () => {
  showModelState();
});

// Effort control: custom button + popup menu (a <select> can't host the icon).
// "" means thinking off; the control is dimmed then.
let effort = "low";

function setEffort(value) {
  effort = value;
  for (const item of effortMenu.querySelectorAll("button")) {
    item.setAttribute("aria-checked", String(item.dataset.value === value));
    if (item.dataset.value === value) effortLabel.textContent = item.textContent;
  }
  effortBtn.classList.toggle("effort-off", !value);
}

function setEffortMenuOpen(open) {
  effortMenu.hidden = !open;
  effortBtn.setAttribute("aria-expanded", String(open));
}

effortBtn.addEventListener("click", () => setEffortMenuOpen(effortMenu.hidden));
for (const item of effortMenu.querySelectorAll("button")) {
  item.addEventListener("click", () => {
    setEffort(item.dataset.value);
    setEffortMenuOpen(false);
    effortBtn.focus(); // the clicked item is hidden now
  });
}

// Close on outside click or Escape.
document.addEventListener("click", (e) => {
  if (!effortWrap.contains(e.target)) setEffortMenuOpen(false);
});
document.addEventListener("keydown", (e) => {
  if (e.key !== "Escape" || effortMenu.hidden) return;
  setEffortMenuOpen(false);
  effortBtn.focus();
});

// Web search: on at every page load, deliberately not remembered.
searchBtn.addEventListener("click", () => {
  const on = searchBtn.getAttribute("aria-pressed") !== "true";
  searchBtn.setAttribute("aria-pressed", String(on));
  searchBtn.title = `Web search is ${on ? "on" : "off"}`;
});

// Links in replies open in a new tab; leaving the page would stop a reply.
log.addEventListener("click", (e) => {
  const link = e.target.closest("a[href]");
  if (!link) return;
  link.target = "_blank";
  link.rel = "noopener noreferrer";
});

// --- conversations sidebar ---

const TRASH_ICON =
  '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/></svg>';

function findConv(id) {
  return conversations.find((c) => c.id === id);
}

// Highlights the open chat and flags the ones whose reply is still streaming.
function markConvs() {
  for (const el of convList.querySelectorAll(".conv-item")) {
    const active = el.dataset.id === convId;
    el.classList.toggle("streaming", streams.has(el.dataset.id));
    el.classList.toggle("active", active);
    el.querySelector(".title").setAttribute("aria-current", String(active));
  }
}

// Extracts the server's {"error": ...} message from a failed response,
// falling back to the bare status when the body isn't JSON.
async function apiError(res) {
  const err = await res.json().catch(() => null);
  if (err && typeof err.error === "string") return err.error;
  return `HTTP ${res.status}`;
}

// Shows the active conversation's title in the header (falls back to the app
// name until the first turn derives one).
function setHeaderTitle(title) {
  headerTitle.textContent = title || "Simple LLM Interface";
}

// Sidebar heading for a chat, by calendar day in the viewer's time zone.
function dateGroup(updatedAt) {
  const midnight = (d) => new Date(d.getFullYear(), d.getMonth(), d.getDate());
  // Rounded because days are 23 or 25 hours long when the clocks change.
  const days = Math.round((midnight(new Date()) - midnight(new Date(updatedAt))) / 86400000);
  if (days <= 0) return "Today";
  if (days === 1) return "Yesterday";
  if (days <= 7) return "Previous 7 days";
  if (days <= 30) return "Previous 30 days";
  return "Older";
}

function createConvItem(c) {
  const item = document.createElement("div");
  item.className = "conv-item";
  item.dataset.id = c.id;
  const title = document.createElement("button");
  title.type = "button";
  title.className = "title";
  title.textContent = c.title || "New chat";
  title.addEventListener("click", () => loadConversation(c.id));
  const live = createDots(); // shown only while a reply is streaming
  live.title = "Replying";
  live.setAttribute("role", "img");
  live.setAttribute("aria-label", "Replying");
  const del = document.createElement("button");
  del.type = "button";
  del.className = "del";
  del.innerHTML = TRASH_ICON;
  del.title = "Delete conversation";
  del.setAttribute("aria-label", `Delete ${title.textContent}`);
  del.addEventListener("click", () => deleteConversation(c.id));
  item.append(title, live, del);
  return item;
}

// Draws the chats whose title matches the search box, under date headings.
function renderConvList() {
  convSearch.hidden = conversations.length === 0;
  if (convSearch.hidden) convSearch.value = "";
  const query = convSearch.value.trim().toLowerCase();
  const nodes = [];
  let group = null;
  for (const c of conversations) {
    if (!(c.title || "New chat").toLowerCase().includes(query)) continue;
    const name = dateGroup(c.updated_at);
    if (name !== group) {
      group = name;
      const heading = document.createElement("h2");
      heading.textContent = name;
      nodes.push(heading);
    }
    nodes.push(createConvItem(c));
  }
  if (query && !nodes.length) {
    const none = document.createElement("p");
    none.textContent = "No chat titles match.";
    nodes.push(none);
  }
  convList.replaceChildren(...nodes);
  markConvs();
}

convSearch.addEventListener("input", renderConvList);
convSearch.addEventListener("keydown", (e) => {
  if (e.key !== "Escape" || !convSearch.value) return;
  e.preventDefault();
  e.stopPropagation(); // first Escape clears the search, the next closes the drawer
  convSearch.value = "";
  renderConvList();
});

// Returns whether the list loaded, so callers can tell "no chats" from "failed".
async function refreshConversations() {
  try {
    const res = await fetch("/api/conversations", { headers: { "X-Client-ID": clientId } });
    if (!res.ok) throw new Error(await apiError(res));
    const data = await res.json();
    conversations = data.conversations || [];
    // After a turn (or a background title rewrite), the list carries the
    // freshest title; sync the header if we're viewing that conversation.
    const open = findConv(convId);
    if (open?.title) setHeaderTitle(open.title);
    renderConvList();
    return true;
  } catch (e) {
    appendMsg("error", `Conversation list failed: ${e.message}`);
    return false;
  }
}

async function loadConversation(id, { keepScroll = false } = {}) {
  const seq = ++navSeq;
  const live = streams.get(id);
  try {
    const res = await fetch(`/api/conversations/${id}`, { headers: { "X-Client-ID": clientId } });
    if (!res.ok) throw new Error(await apiError(res));
    const conv = await res.json();
    if (seq !== navSeq) return; // the user has opened something else since
    // The reply finished while we were fetching: this copy may predate the save.
    if (live && streams.get(id) !== live) return loadConversation(id, { keepScroll });
    const scrollTop = log.scrollTop;
    convId = conv.id;
    localStorage.setItem("last_conv_id", convId);
    if (!live) contextTokens.set(id, storedContextTokens(conv.messages || [])); // else the stream knows better
    setHeaderTitle(conv.title); // derived first-message title; background rewrite syncs after the poll
    log.innerHTML = "";
    let prompt = null; // the user message a reply belongs to
    for (const m of conv.messages || []) {
      if (m.role === "user") prompt = m;
      appendMsg(m.role, String(m.content ?? ""), {
        reasoning: m.reasoning ? String(m.reasoning) : undefined,
        reasoningTime: m.reasoning_ms,
        steps: m.steps,
        time: m.time,
        duration: m.duration_ms,
        files: m.files?.map((f) => ({ ...f, url: `/api/conversations/${conv.id}/files/${f.id}` })),
        // Same rule as the server: not when the prompt had images that are lost.
        canRegenerate: !!(prompt?.content || prompt?.files) && !prompt.lost_images,
      });
    }
    if (live) {
      if (live.regenerateTurn) cutAfterTurn(live.regenerateTurn); // still stored until the new reply is
      live.reattached = true;
      log.append(...live.nodes); // this chat's reply is still streaming
      log.scrollTop = log.scrollHeight;
    } else {
      log.scrollTop = keepScroll ? scrollTop : 0; // history loads top-down; stay at the start
    }
    updateComposer();
    restoreFailedDraft(id);
    markConvs();
    closeSidebar();
  } catch (e) {
    appendMsg("error", `Could not load conversation: ${e.message}`);
  }
}

// Polls until the background title rewrite lands (signalled by a "title_pending"
// meta event), then refreshes the sidebar. The generated title replaces whatever
// was shown; give up after ~90 s so a stalled upstream can't leave polling forever.
async function watchForTitle(id) {
  const prev = findConv(id)?.title;
  for (let i = 0; i < 45; i++) {
    await new Promise((r) => setTimeout(r, 2000));
    if (!findConv(id)) return; // deleted. Not a DOM check: a search may be hiding the row
    try {
      const res = await fetch(`/api/conversations/${id}`, { headers: { "X-Client-ID": clientId } });
      if (!res.ok) return; // conversation deleted or gone — nothing left to watch
      const conv = await res.json();
      if (conv.title && conv.title !== prev) {
        refreshConversations();
        if (id === convId) setHeaderTitle(conv.title); // background title rewrite just landed
        return;
      }
    } catch {
      return; // server unreachable mid-poll; the next sidebar load picks it up
    }
  }
}

async function deleteConversation(id) {

  try {
    // first check if the conversation to delete is empty
    const convRes = await fetch(`/api/conversations/${id}`, { method: "GET", headers: { "X-Client-ID": clientId } });
    const convJson = await convRes.json();
    // a first turn still streaming isn't stored yet, but is worth confirming too
    if ((convJson["messages"] || []).length > 0 || streams.has(id)) {
      if (!confirm("Delete this conversation?")) return;
    }

    const live = streams.get(id);
    if (live) {
      live.deleted = true;
      live.controller.abort();
    }

    // delete
    const res = await fetch(`/api/conversations/${id}`, { method: "DELETE", headers: { "X-Client-ID": clientId } });
    if (!res.ok && res.status !== 204) throw new Error(await apiError(res));
    failedDrafts.delete(id);
    if (localStorage.getItem("last_conv_id") === id) localStorage.removeItem("last_conv_id");
    if (id === convId) {
      navSeq++;
      log.innerHTML = "";
      setHeaderTitle(""); // deleted the open chat: back to the app name
      convId = uuid(); // next message creates a fresh one
      updateComposer();
    }
    refreshConversations();
  } catch (e) {
    appendMsg("error", `Delete failed: ${e.message}`);
  }
}

async function startNewChat() {
  const seq = ++navSeq;
  let newId;
  let error = null;
  try {
    // Persist an empty conversation up front so it appears in the sidebar
    // (and survives a reload) before the first message is sent.
    const res = await fetch("/api/conversations", { method: "POST", headers: { "X-Client-ID": clientId } });
    if (!res.ok) throw new Error(await apiError(res));
    newId = (await res.json()).id;
  } catch (e) {
    // Server unreachable/offline: fall back to a local id; it gets created
    // server-side on the first send.
    error = `Could not create conversation: ${e.message}`;
    newId = uuid();
  }
  if (seq !== navSeq) {
    refreshConversations(); // the user opened another chat meanwhile; just list the new one
    return;
  }
  // Switch only now: until the id is known, the old chat is still the open one.
  convId = newId;
  log.innerHTML = "";
  setHeaderTitle(""); // new thread starts untitled
  if (error) appendMsg("error", error);
  updateComposer();
  localStorage.setItem("last_conv_id", convId);
  convSearch.value = ""; // a search would hide the new chat
  refreshConversations(); // rebuilds the list (newest-first puts it on top) and highlights it
  closeSidebar();
}

function closeSidebar() {
  document.body.classList.remove("sidebar-open");
}

newChatBtn.addEventListener("click", startNewChat);
menuBtn.addEventListener("click", () => document.body.classList.toggle("sidebar-open"));
document.getElementById("scrim").addEventListener("click", closeSidebar);
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape") closeSidebar();
});

// Restore the previously open conversation once the sidebar list is known.
// A missing one is not an error: data/<client-id> may have been wiped or the id
// rotated, so we clear the stale pointer and start a fresh empty chat silently
// instead of showing a "not found" banner on every page load. Real fetch
// failures (server down) still surface via loadConversation / the throw here.
async function restoreLastConversation(ids) {
  const last = localStorage.getItem("last_conv_id");
  if (!last) return;
  if (ids.includes(last)) {
    await loadConversation(last);
    return; // success; any fetch error is reported inside loadConversation
  }
  localStorage.removeItem("last_conv_id");
  const res = await fetch("/api/conversations", { method: "POST", headers: { "X-Client-ID": clientId } });
  if (!res.ok) throw new Error(await apiError(res));
  convId = (await res.json()).id;
  localStorage.setItem("last_conv_id", convId);
}

loadModels();
refreshConversations()
  .then(async (listed) => {
    // Without a list we can't tell whether the saved chat still exists; keep the
    // pointer so the next reload can reopen it.
    if (!listed) return;
    try {
      await restoreLastConversation(conversations.map((c) => c.id));
      markConvs(); // highlight the restored (or freshly created) chat in the sidebar
    } catch (e) {
      appendMsg("error", `Could not restore conversation: ${e.message}`);
    }
  })
  .finally(() => document.body.classList.remove("booting")); // the empty-chat greeting may show now
