"use strict";

const log = document.getElementById("log");
const modelSel = document.getElementById("model");
const effortSel = document.getElementById("effort");
const form = document.getElementById("composer");
const input = document.getElementById("input");
const sendBtn = document.getElementById("send");
const stopBtn = document.getElementById("stop");

let controller = null;

async function loadModels() {
  try {
    const res = await fetch("/api/models");
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const data = await res.json();
    modelSel.innerHTML = "";
    for (const m of data.data || []) {
      const opt = document.createElement("option");
      opt.value = m.id;
      opt.textContent = m.id + (m.state === "cold" ? " (cold)" : "");
      modelSel.appendChild(opt);
    }
  } catch (e) {
    appendMsg("assistant", `Failed to load models: ${e.message}`);
  }
}

function appendMsg(role, text) {
  const div = document.createElement("div");
  div.className = `msg ${role}`;
  div.textContent = text;
  log.appendChild(div);
  log.scrollTop = log.scrollHeight;
  return div;
}

async function sendMessage(e) {
  e.preventDefault();
  const content = input.value.trim();
  if (!content || controller) return;

  appendMsg("user", content);
  input.value = "";
  input.style.height = "auto";

  const assistantDiv = appendMsg("assistant", "");
  let reasoningDiv = null;

  controller = new AbortController();
  sendBtn.hidden = true;
  stopBtn.hidden = false;

  try {
    const res = await fetch("/api/chat", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        model: modelSel.value,
        messages: [{ role: "user", content }],
        reasoning_effort: effortSel.value || undefined,
      }),
      signal: controller.signal,
    });

    if (!res.ok) {
      throw new Error(`HTTP ${res.status}`);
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
        if (line.startsWith("event: ")) {
          continue;
        } else if (line.startsWith("data: ")) {
          const dataStr = line.slice(6);
          try {
            const delta = JSON.parse(dataStr);
            if (delta.reasoning) {
              if (!reasoningDiv) {
                reasoningDiv = document.createElement("details");
                reasoningDiv.className = "reasoning";
                reasoningDiv.innerHTML = "<summary>Thinking…</summary>";
                log.insertBefore(reasoningDiv, assistantDiv);
              }
              const p = reasoningDiv.querySelector("p") || document.createElement("p");
              p.textContent += delta.reasoning;
              if (!p.parentNode) reasoningDiv.appendChild(p);
            }
            if (delta.content) {
              assistantDiv.textContent += delta.content;
              log.scrollTop = log.scrollHeight;
            }
          } catch (e) {
            console.warn("bad SSE line:", dataStr, e);
          }
        }
      }
    }
  } catch (e) {
    if (e.name !== "AbortError") {
      assistantDiv.remove();
      appendMsg("error", `Error: ${e.message}`);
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

loadModels();