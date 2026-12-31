"use strict";

const log = document.getElementById("log");
const modelSel = document.getElementById("model");
const effortBtn = document.getElementById("effortBtn");
const effortWrap = effortBtn.closest(".effort-wrap");
const effortLabel = document.getElementById("effortLabel");
const effortMenu = document.getElementById("effortMenu");
const topEffortBtn = document.getElementById("topEffortBtn");
const topEffortWrap = topEffortBtn.closest(".effort-wrap");
const topEffortLabel = document.getElementById("topEffortLabel");
const topEffortMenu = document.getElementById("topEffortMenu");
const form = document.getElementById("composer");
const input = document.getElementById("input");
const sendBtn = document.getElementById("send");
const stopBtn = document.getElementById("stop");
const attachBtn = document.getElementById("attachBtn");
const fileInput = document.getElementById("fileInput");
const attachRow = document.getElementById("attachRow");
const convList = document.getElementById("convList");
const offlineNotice = document.getElementById("offlineNotice");
const newChatBtn = document.getElementById("newChat");
const menuBtn = document.getElementById("menuBtn");
const headerTitle = document.getElementById("headerTitle");

let controller = null;
// pending uploads: attachment_id -> {name, is_text}
const pendingAttachments = new Map();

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
  for (const c of effortControls) c.btn.disabled = offline;
}

marked.setOptions({ gfm: true, breaks: true });

hljs.configure({ ignoreUnescapedHTML: true });

function renderMarkdown(text) {
  const raw = marked.parse(text);
  return DOMPurify.sanitize(raw, { USE_PROFILES: { html: true } });
}

// Adds copy buttons and highlights code blocks in a freshly rendered element.
function decorateCodeBlocks(container) {
  for (const pre of container.querySelectorAll("pre")) {
    const code = pre.querySelector("code");
    if (!code) continue;
    hljs.highlightElement(code);

    if (pre.parentElement.querySelector(".code-header")) continue;

    const header = document.createElement("div");
    header.className = "code-header";
    const langEl = document.createElement("span");
    const match = code.className.match(/language-(\S+)/);
    langEl.textContent = match ? match[1] : "";
    const copyBtn = document.createElement("button");
    copyBtn.type = "button";
    copyBtn.className = "copy-btn";
    copyBtn.textContent = "Copy";
    copyBtn.addEventListener("click", () => {
      navigator.clipboard.writeText(code.textContent).then(() => {
        copyBtn.textContent = "Copied!";
        setTimeout(() => (copyBtn.textContent = "Copy"), 1500);
      });
    });
    // Prepend the header inside a relative wrapper so absolute-positioned
    // code (highlight.js) doesn't overlap the language label.
    const wrap = document.createElement("div");
    wrap.style.position = "relative";
    pre.parentNode.insertBefore(wrap, pre);
    wrap.append(header, pre);
  }
}

async function loadModels() {
  try {
    const res = await fetch("/api/models");
    if (!res.ok) throw new Error(await apiError(res));
    const data = await res.json();
    modelSel.innerHTML = "";
    const saved = localStorage.getItem("model");
    for (const m of data.data || []) {
      const opt = document.createElement("option");
      opt.value = m.id;
      opt.textContent = m.id + (m.state === "cold" ? " (cold)" : "");
      modelSel.appendChild(opt);
    }
    // Prefer the saved choice if it still exists; otherwise default to a
    // loaded (resident) model so chat starts without a cold-load wait.
    const options = Array.from(modelSel.options);
    let pick = options.find((o) => o.value === saved);
    if (!pick) {
      const models = data.data || [];
      pick =
        options.find((o) => models.some((m) => m.id === o.value && m.state !== "cold")) ||
        pick ||
        options[0];
    }
    if (pick) modelSel.value = pick.value;
    setServerOffline(false);
  } catch (e) {
    // Upstream unreachable: keep conversations readable, swap the composer for
    // an offline notice, and poll again until it comes back.
    setServerOffline(true);
    startServerRetry();
  }
}

// Collapsed <details> block shown above a message's content inside its bubble.
function createStoredReasoningBlock(text) {
  const details = document.createElement("details");
  details.className = "reasoning";
  const summary = document.createElement("summary");
  summary.textContent = "Thought process";
  const p = document.createElement("p");
  p.textContent = text;
  details.append(summary, p);
  return details;
}

function appendMsg(role, text, reasoning) {
  const div = document.createElement("div");
  div.className = `msg ${role}`;
  if (role === "user") {
    div.textContent = text;
  } else {
    // Content first, then prepend the reasoning block above it — assigning
    // innerHTML would clobber children added before it.
    div.innerHTML = renderMarkdown(text);
    decorateCodeBlocks(div);
    if (reasoning) div.prepend(createStoredReasoningBlock(reasoning));
  }
  log.appendChild(div);
  log.scrollTop = log.scrollHeight;
  return div;
}

function appendAttachmentChip(attachmentId, name) {
  const chip = document.createElement("span");
  chip.className = "chip";
  const label = document.createElement("span");
  label.textContent = name.length > 14 ? name.slice(0, 12) + "…" : name;
  const removeBtn = document.createElement("button");
  removeBtn.type = "button";
  removeBtn.className = "x";
  removeBtn.textContent = "×";
  removeBtn.title = "Remove attachment";
  removeBtn.addEventListener("click", () => {
    pendingAttachments.delete(attachmentId);
    chip.remove();
  });
  chip.append(label, removeBtn);
  attachRow.appendChild(chip);
}

attachBtn.addEventListener("click", () => fileInput.click());

fileInput.addEventListener("change", async () => {
  for (const file of fileInput.files) {
    if (file.size > 2 * 1024 * 1024) {
      appendMsg("error", `File too large: ${file.name} (>2 MB)`);
      continue;
    }
    try {
      const data = await new Promise((resolve, reject) => {
        const reader = new FileReader();
        reader.onload = () => resolve(reader.result.split(",")[1]); // strip data:...;base64, prefix
        reader.onerror = () => reject(reader.error);
        reader.readAsDataURL(file);
      });
      const res = await fetch("/api/upload", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Client-ID": clientId },
        body: JSON.stringify({ name: file.name, mime: file.type, data }),
      });
      if (!res.ok) {
        throw new Error(await apiError(res));
      }
      const info = await res.json();
      pendingAttachments.set(info.id, { name: info.name, is_text: info.is_text });
      appendAttachmentChip(info.id, info.name);
    } catch (e) {
      appendMsg("error", `Upload failed (${file.name}): ${e.message}`);
    }
  }
  fileInput.value = "";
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
  const summary = document.createElement("summary");
  summary.append(document.createTextNode("Thinking "), createDots());
  const p = document.createElement("p");
  details.append(summary, p);
  return { details, summary, p };
}

async function sendMessage(e) {
  e.preventDefault();
  const content = input.value.trim();
  if ((!content && pendingAttachments.size === 0) || controller) return;

  appendMsg("user", content || "(attachments only)");
  const attachmentIds = [...pendingAttachments.keys()];
  attachRow.innerHTML = "";
  pendingAttachments.clear();

  input.value = "";
  input.style.height = "auto";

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
  let rawText = ""; // full accumulated markdown for the assistant message
  let streamError = null; // set when the server emits an in-stream error event
  let titlePending = false; // server is rewriting this thread's title in the background

  controller = new AbortController();
  const convIdAtSend = convId; // watchForTitle must not chase a newer thread
  sendBtn.hidden = true;
  stopBtn.hidden = false; // show immediately so the button never disappears while waiting for first token

  // Throttle markdown re-renders to one per animation frame.
  let renderPending = false;
  // Rewrites the bubble's content; innerHTML clobbers children, so the
  // reasoning block (a live DOM node) must be re-attached after every render.
  const renderAssistant = () => {
    assistantDiv.innerHTML = renderMarkdown(rawText);
    if (reasoningBlock) assistantDiv.prepend(reasoningBlock.details); // keep it inside the bubble
    decorateCodeBlocks(assistantDiv);
  };
  const scheduleRender = () => {
    if (renderPending) return;
    renderPending = true;
    requestAnimationFrame(() => {
      renderPending = false;
      renderAssistant();
      // Only follow the stream when the user is already at the bottom; never
      // fight someone who scrolled up to read earlier output.
      const nearBottom = log.scrollHeight - log.scrollTop - log.clientHeight < 80;
      if (nearBottom) log.scrollTop = log.scrollHeight;
    });
  };

  try {
    const res = await fetch("/api/chat", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Client-ID": clientId },
      body: JSON.stringify({
        model: modelSel.value,
        conversation_id: convId,
        messages: [{ role: "user", content }],
        reasoning_effort: effort || undefined,
        attachment_ids: attachmentIds.length ? attachmentIds : undefined,
      }),
      signal: controller.signal,
    });

    if (!res.ok) {
      // 502 means the AI server went down between page load and this send.
      if (res.status === 502) setServerOffline(true);
      startServerRetry();
      throw new Error(await apiError(res));
    }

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
          if (delta.reasoning) {
            if (!reasoningBlock) {
              hideLoading();
              reasoningBlock = createReasoningBlock();
              assistantDiv.prepend(reasoningBlock.details);
            }
            reasoningBlock.p.textContent += delta.reasoning;
            log.scrollTop = log.scrollHeight;
          }
          if (delta.content) {
            hideLoading();
            // Reasoning is done — settle the summary label and drop the pulse.
            if (reasoningBlock) {
              reasoningBlock.summary.replaceChildren(document.createTextNode("Thought process"));
            }
            rawText += delta.content;
            scheduleRender();
          }
        } catch (e) {
          console.warn("bad SSE line:", dataStr, e);
        }
      }
    }

    // Final render without further throttling.
    renderAssistant();

    if (streamError) {
      // Keep whatever streamed so far, but surface the failure on the bubble.
      reasoningBlock = null; // detach before innerHTML rewrite clobbers it…
      assistantDiv.innerHTML = renderMarkdown(rawText);
      const errEl = document.createElement("div");
      errEl.className = "stream-error";
      errEl.textContent = `Stream error: ${streamError}`;
      assistantDiv.append(errEl);
      decorateCodeBlocks(assistantDiv);
    }
  } catch (e) {
    if (e.name !== "AbortError") {
      // If a partial reply already streamed, keep it and append the failure
      // instead of silently discarding the user's context.
      if (rawText) {
        renderAssistant();
        const errEl = document.createElement("div");
        errEl.className = "stream-error";
        errEl.textContent = `Error: ${e.message}`;
        assistantDiv.append(errEl);
      } else {
        assistantDiv.remove();
        appendMsg("error", `Error: ${e.message}`);
      }
    } else if (!rawText) {
      assistantDiv.remove(); // aborted before any content — drop the empty bubble
    }
  } finally {
    hideLoading();
    if (reasoningBlock) {
      reasoningBlock.summary.replaceChildren(document.createTextNode("Thought process"));
    }
    controller = null;
    sendBtn.hidden = false;
    stopBtn.hidden = true;
    // Server persists the turn before emitting "done", so the list is safe to
    // refresh here even on aborts/errors (title may lag one turn; harmless).
    refreshConversations().then(() => {
      if (titlePending) watchForTitle(convIdAtSend);
    });
    input.focus();
  }
}

form.addEventListener("submit", sendMessage);

stopBtn.addEventListener("click", () => {
  if (controller) controller.abort();
});

input.addEventListener("keydown", (e) => {
  // On phones/tablets Enter should insert a newline; send is the button's job.
  const touchDevice = window.matchMedia("(pointer: coarse)").matches;
  if (e.key === "Enter" && !e.shiftKey && !touchDevice) {
    e.preventDefault();
    form.requestSubmit();
  }
});

input.addEventListener("input", () => {
  input.style.height = "auto";
  input.style.height = Math.min(input.scrollHeight, 160) + "px";
});

modelSel.addEventListener("change", () => localStorage.setItem("model", modelSel.value));

// Effort control: custom button + popup menu (a <select> can't host the icon).
// "" means thinking off; the control is dimmed then. Two instances share one
// state: composer trigger (desktop/tablet) and top-bar trigger (phones only).
let effort = "low";

const effortControls = [
  { wrap: effortWrap, btn: effortBtn, label: effortLabel, menu: effortMenu },
  { wrap: topEffortWrap, btn: topEffortBtn, label: topEffortLabel, menu: topEffortMenu },
];

function setEffort(value) {
  effort = value;
  for (const c of effortControls) {
    for (const item of c.menu.querySelectorAll("button")) {
      item.setAttribute("aria-checked", String(item.dataset.value === value));
      if (item.dataset.value === value) c.label.textContent = item.textContent;
    }
    c.wrap.classList.toggle("effort-off", !value);
  }
}

function closeEffortMenu() {
  for (const c of effortControls) {
    c.menu.hidden = true;
    c.btn.setAttribute("aria-expanded", "false");
  }
}

for (const c of effortControls) {
  c.btn.addEventListener("click", (e) => {
    e.stopPropagation();
    const open = c.menu.hidden;
    closeEffortMenu(); // also guards against two open menus after a viewport change
    if (open) {
      c.menu.hidden = false;
      c.btn.setAttribute("aria-expanded", "true");
    }
  });
  for (const item of c.menu.querySelectorAll("button")) {
    item.addEventListener("click", () => {
      setEffort(item.dataset.value);
      closeEffortMenu();
    });
  }
}

// Close on outside click or Escape.
document.addEventListener("click", (e) => {
  if (!effortControls.some((c) => c.wrap.contains(e.target))) closeEffortMenu();
});
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape") closeEffortMenu();
});

// --- conversations sidebar ---

function setActiveConv() {
  for (const el of convList.children) {
    el.classList.toggle("active", el.dataset.id === convId);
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

async function refreshConversations() {
  try {
    const res = await fetch("/api/conversations", { headers: { "X-Client-ID": clientId } });
    if (!res.ok) throw new Error(await apiError(res));
    const data = await res.json();
    lastConvIds = (data.conversations || []).map((c) => c.id);
    convList.innerHTML = "";
    for (const c of data.conversations || []) {
      // After a turn (or a background title rewrite), the sidebar carries the
      // freshest title; sync the header if we're viewing that conversation.
      if (c.id === convId && c.title) setHeaderTitle(c.title);
      const item = document.createElement("div");
      item.className = "conv-item";
      item.dataset.id = c.id;
      const title = document.createElement("span");
      title.className = "title";
      title.textContent = c.title || "New chat";
      const del = document.createElement("button");
      del.type = "button";
      del.className = "del";
      del.textContent = "×";
      del.title = "Delete conversation";
      del.addEventListener("click", (e) => {
        e.stopPropagation();
        deleteConversation(c.id);
      });
      item.append(title, del);
      item.addEventListener("click", () => loadConversation(c.id));
      convList.appendChild(item);
    }
    setActiveConv();
  } catch (e) {
    appendMsg("error", `Conversation list failed: ${e.message}`);
  }
}

async function loadConversation(id) {
  try {
    const res = await fetch(`/api/conversations/${id}`, { headers: { "X-Client-ID": clientId } });
    if (!res.ok) throw new Error(await apiError(res));
    const conv = await res.json();
    convId = conv.id;
    localStorage.setItem("last_conv_id", convId);
    setHeaderTitle(conv.title); // derived first-message title; background rewrite syncs after the poll
    log.innerHTML = "";
    for (const m of conv.messages || []) {
      appendMsg(m.role, String(m.content ?? ""), m.reasoning ? String(m.reasoning) : undefined);
    }
    log.scrollTop = 0; // history loads top-down; stay at the start
    setActiveConv();
    closeSidebar();
  } catch (e) {
    appendMsg("error", `Could not load conversation: ${e.message}`);
  }
}

// Polls until the background title rewrite lands (signalled by a "title_pending"
// meta event), then refreshes the sidebar. The generated title replaces whatever
// was shown; give up after ~90 s so a stalled upstream can't leave polling forever.
async function watchForTitle(id) {
  let prev = convList.querySelector(`[data-id="${id}"] .title`)?.textContent ?? null;
  for (let i = 0; i < 45; i++) {
    await new Promise((r) => setTimeout(r, 2000));
    if (!convList.querySelector(`[data-id="${id}"]`)) return; // user navigated away or deleted it
    try {
      const res = await fetch(`/api/conversations/${id}`, { headers: { "X-Client-ID": clientId } });
      if (!res.ok) return; // conversation deleted or gone — nothing left to watch
      const conv = await res.json();
      if (conv.title && conv.title !== prev) {
        refreshConversations();
        setHeaderTitle(conv.title); // background title rewrite just landed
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
    if ((convJson["messages"] || []).length > 0) { // check if messages is not empty
      if (!confirm("Delete this conversation?")) return;
    }

    // delete
    const res = await fetch(`/api/conversations/${id}`, { method: "DELETE", headers: { "X-Client-ID": clientId } });
    if (!res.ok && res.status !== 204) throw new Error(await apiError(res));
    if (id === convId) {
      log.innerHTML = "";
      setHeaderTitle(""); // deleted the open chat: back to the app name
      convId = uuid(); // next message creates a fresh one
    }
    refreshConversations();
  } catch (e) {
    appendMsg("error", `Delete failed: ${e.message}`);
  }
}

async function startNewChat() {
  log.innerHTML = "";
  setHeaderTitle(""); // new thread starts untitled
  try {
    // Persist an empty conversation up front so it appears in the sidebar
    // (and survives a reload) before the first message is sent.
    const res = await fetch("/api/conversations", { method: "POST", headers: { "X-Client-ID": clientId } });
    if (!res.ok) throw new Error(await apiError(res));
    convId = (await res.json()).id;
  } catch (e) {
    // Server unreachable/offline: fall back to a local id; it gets created
    // server-side on the first send.
    appendMsg("error", `Could not create conversation: ${e.message}`);
    convId = uuid();
  }
  localStorage.setItem("last_conv_id", convId);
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
let lastConvIds = [];
refreshConversations().then(async () => {
  try {
    await restoreLastConversation(lastConvIds);
    setActiveConv(); // highlight the restored (or freshly created) chat in the sidebar
  } catch (e) {
    appendMsg("error", `Could not restore conversation: ${e.message}`);
  }
});
