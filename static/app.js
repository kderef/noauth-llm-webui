"use strict";

const log = document.getElementById("log");
const modelSel = document.getElementById("model");
const effortSel = document.getElementById("effort");
const form = document.getElementById("composer");
const input = document.getElementById("input");
const sendBtn = document.getElementById("send");
const stopBtn = document.getElementById("stop");
const attachBtn = document.getElementById("attachBtn");
const fileInput = document.getElementById("fileInput");
const attachRow = document.getElementById("attachRow");

let controller = null;
// pending uploads: attachment_id -> {name, is_text}
const pendingAttachments = new Map();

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
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const data = await res.json();
    modelSel.innerHTML = "";
    const saved = localStorage.getItem("model");
    for (const m of data.data || []) {
      const opt = document.createElement("option");
      opt.value = m.id;
      opt.textContent = m.id + (m.state === "cold" ? " (cold)" : "");
      if (m.id === saved) opt.selected = true;
      modelSel.appendChild(opt);
    }
  } catch (e) {
    appendMsg("error", `Failed to load models: ${e.message}`);
  }
}

function appendMsg(role, text) {
  const div = document.createElement("div");
  div.className = `msg ${role}`;
  if (role === "user") {
    div.textContent = text;
  } else {
    div.innerHTML = renderMarkdown(text);
    decorateCodeBlocks(div);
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
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ name: file.name, mime: file.type, data }),
      });
      if (!res.ok) {
        const err = await res.json().catch(() => ({}));
        throw new Error(err.error || `HTTP ${res.status}`);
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

function createReasoningBlock() {
  const details = document.createElement("details");
  details.className = "reasoning";
  const summary = document.createElement("summary");
  summary.textContent = "Thinking…";
  const p = document.createElement("p");
  details.append(summary, p);
  return { details, p };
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
  let reasoningBlock = null;
  let rawText = ""; // full accumulated markdown for the assistant message

  controller = new AbortController();
  sendBtn.hidden = true;
  stopBtn.hidden = false;

  // Throttle markdown re-renders to one per animation frame.
  let renderPending = false;
  const scheduleRender = () => {
    if (renderPending) return;
    renderPending = true;
    requestAnimationFrame(() => {
      renderPending = false;
      assistantDiv.innerHTML = renderMarkdown(rawText);
      decorateCodeBlocks(assistantDiv);
      log.scrollTop = log.scrollHeight;
    });
  };

  try {
    const res = await fetch("/api/chat", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        model: modelSel.value,
        messages: [{ role: "user", content }],
        reasoning_effort: effortSel.value || undefined,
        attachment_ids: attachmentIds.length ? attachmentIds : undefined,
      }),
      signal: controller.signal,
    });

    if (!res.ok) {
      const err = await res.json().catch(() => ({}));
      throw new Error(err.error || `HTTP ${res.status}`);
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
          if (delta.reasoning) {
            if (!reasoningBlock) {
              reasoningBlock = createReasoningBlock();
              log.insertBefore(reasoningBlock.details, assistantDiv);
            }
            reasoningBlock.p.textContent += delta.reasoning;
            log.scrollTop = log.scrollHeight;
          }
          if (delta.content) {
            rawText += delta.content;
            scheduleRender();
          }
        } catch (e) {
          console.warn("bad SSE line:", dataStr, e);
        }
      }
    }

    // Final render without further throttling.
    assistantDiv.innerHTML = renderMarkdown(rawText);
    decorateCodeBlocks(assistantDiv);
  } catch (e) {
    if (e.name !== "AbortError") {
      assistantDiv.remove();
      appendMsg("error", `Error: ${e.message}`);
    } else if (!rawText) {
      assistantDiv.remove(); // aborted before any content — drop the empty bubble
    }
  } finally {
    controller = null;
    sendBtn.hidden = false;
    stopBtn.hidden = true;
    input.focus();
  }
}

form.addEventListener("submit", sendMessage);

stopBtn.addEventListener("click", () => {
  if (controller) controller.abort();
});

input.addEventListener("keydown", (e) => {
  if (e.key === "Enter" && !e.shiftKey) {
    e.preventDefault();
    form.requestSubmit();
  }
});

input.addEventListener("input", () => {
  input.style.height = "auto";
  input.style.height = Math.min(input.scrollHeight, 160) + "px";
});

modelSel.addEventListener("change", () => localStorage.setItem("model", modelSel.value));

loadModels();