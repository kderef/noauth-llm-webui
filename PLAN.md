# Simple LLM Interface — Plan

> **Status: M1 complete** (this commit). Current state, environment quirks, and next steps: see `AGENTS.md`.

Goal: ChatGPT-style web UI on `0.0.0.0:6969`, no auth, proxying an OpenAI-compatible
endpoint (`http://localhost:8000/v1`), with markdown/code/think-block
rendering, model + thinking selection, file uploads, and per-client conversation storage.

## Stack decision

**Recommended: Go (stdlib only) backend + vanilla JS frontend embedded via `go:embed`.**

| Option | Pros | Cons | Verdict |
|---|---|---|---|
| **Go stdlib** (recommended) | Single static binary; `net/http` + reverse proxy handle SSE streaming natively; zero module downloads (builds offline); matches systems-language preference | Manual SSE line parsing (~small) | ✅ |
| Node 22, zero deps | Viable; stdlib fetch streams fine | Runtime dependency on host; less aligned with preference | fallback |
| Python + FastAPI | Fast to write | pip deps on bleeding-edge Py 3.15 (pydantic-core wheel risk); multipart/SSE boilerplate | ✗ |
| Python stdlib only | No deps | Painful SSE + multipart by hand | ✗ |

Frontend libs vendored locally (no CDN at runtime): `marked` (markdown), `DOMPurify`
(sanitize — LLM output is untrusted), `highlight.js` (code). Downloaded once during
development into `static/vendor/`. If the fetch fails, fall back to a small hand-rolled
markdown subset renderer (~150 lines).

## Architecture

```mermaid
flowchart TD
    B[Browser SPA - vanilla JS] -->|POST /api/chat + SSE stream| S[Go server :6969]
    S -->|static assets via go:embed| B
    S -->|OpenAI-compatible requests, Bearer key| R[Radiance :8000/v1]
    S --> D[(data dir - JSON per client/conversation)]
```

- Server is the only thing that sees the API key; browser never does.
- Upstream streaming (`stream: true`) is proxied and normalized into our own SSE events
  so the frontend gets clean `content` / `reasoning` deltas regardless of backend quirks.

## Backend design (Go)

### Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | `/`, `/static/*` | Embedded SPA + vendor assets |
| GET | `/api/models` | Passthrough of upstream `/v1/models` (populates dropdown) |
| POST | `/api/chat` | `{conversation_id?, model, messages[], attachment_ids[], thinking}` → SSE; persists user msg + assistant msg on completion |
| GET | `/api/conversations` | List metadata for client (id, title, updated_at) |
| GET | `/api/conversations/{id}` | Full message history |
| DELETE | `/api/conversations/{id}` | Delete one |
| POST | `/api/upload` | `{name, mime, data(base64)}` → stores file, returns attachment id (client uses FileReader; no multipart parsing server-side) |

SSE events to browser: `delta` (`{content?, reasoning?}`), `done` (`{usage}`), `error`.
Server also accumulates the full assistant reply for persistence.

### Reasoning / think blocks — backend-agnostic

Two cases, handled together:
1. Upstream sends a separate `reasoning_content` field (llama.cpp/vLLM style) → mapped to `reasoning` deltas.
2. Upstream inlines `<think>...</think>` tags in `content` → frontend splits them while streaming.

Frontend renders reasoning as a collapsible `<details>` ("Thinking…", live token count).

### Thinking menu

**Resolved by M1 preflight:** Radiance (v2.13.0, llama.cpp-style) accepts native
`reasoning_effort` with levels `["none","minimal","low","high","xhigh"]`. Reasoning streams as a
separate `delta.reasoning_content` field (a duplicate `delta.reasoning` is also sent and ignored).
No `<think>`-tag parsing or `chat_template_kwargs` needed. Server whitelists the effort values and
omits the param when empty/invalid to avoid 400s.

### Persistence & identity

- No auth: client generates a UUID once (`crypto.randomUUID()` in localStorage), sends as
  `X-Client-ID` header. Server validates uuid shape (path-safe) and scopes all data by it.
- Layout: `data/<client-id>/conversations/<conv-id>.json`, `data/<client-id>/uploads/<file>`.
- Atomic writes (temp + rename). Conversation JSON: `{id, title, model, created_at, updated_at, messages[]}`;
  title auto-derived from first user message.
- Caveat (accepted per spec): no real isolation — anyone on the LAN holding a client id can read it.

### Config (env vars, with defaults)

`HOST=0.0.0.0`, `PORT=6969`, `API_BASE_URL=http://localhost:8000/v1`,
`API_KEY` (required, no default; never commit it), `DATA_DIR=./data`.

### Security notes

- API key server-side only; never in embedded frontend assets.
- All markdown through DOMPurify; strict CSP (`script-src 'self'`).
- Validate client/conversation ids before any filesystem use.

## Frontend design (single page, no framework)

- **Composer**: textarea (Enter = send, Shift+Enter = newline), attach button, send/stop
  (`AbortController` → server closes upstream stream).
- **Model dropdown**: from `/api/models`; every page load starts with `DEFAULT_MODEL` (`app.js`).
- **Thinking menu**: toggle per preflight result + show/hide rendered reasoning.
- **File uploads**: FileReader → base64 JSON POST. Images sent upstream as `image_url` data
  URIs (useful if a vision model is selected); text files inlined as fenced blocks.
  Caps ~2 MB/file; PDFs and Word documents are read in the browser (M6, see AGENTS.md).
- **Rendering**: marked + highlight.js (lang label, copy button) + DOMPurify; reasoning in
  collapsible details; streaming markdown re-rendered per delta (throttled via rAF).
- **Sidebar**: conversation list, new chat, delete; auto-title from first message.
- **Mobile** (README goal): responsive layout — sidebar becomes a drawer below ~768px; `100dvh` instead of `100vh` (iOS Safari); composer font-size ≥ 16px (prevents iOS focus-zoom); `env(safe-area-inset-*)` padding for notched phones; touch-friendly targets.

## Milestones

- **M0 — scaffold**: `git init`, Go module, `server.go` serving embedded static page +
  `/healthz` on `0.0.0.0:6969`. Verify LAN reachability (firewalld:
  `sudo firewall-cmd --add-port=6969/tcp --permanent && sudo firewall-cmd --reload`).
- **M1 — chat works end-to-end**: preflight probe of Radiance (`/v1/models`, then a tiny
  completion to observe reasoning field / accepted thinking params); models dropdown;
  streaming proxy with normalization. *Checkbox: reachable on 6969, queries Radiance.*
- **M2 — rendering + uploads**: vendored libs, markdown/code/think-block rendering, upload flow.
  *Checkbox: inline markdown, code block, think block support.*
- **M3 — persistence**: client id, conversation storage, sidebar UX.
- **M4 — polish**: error states, abort/regenerate, CSP headers, README run docs; tick README checkboxes.
- Mobile-browser pass lands in M2 (layout/rendering) and is verified in M4.

## Open questions / risks

1. ~~**Endpoint reachability unverified**~~ — **resolved (M1):** `http://localhost:8000/v1`
   resolves and serves from this host when unsandboxed; sandbox proxy still can't reach mDNS/loopback,
   so live probes need `unsandboxed: true`. `.local` fallback to `<ip>` remains available via
   `API_BASE_URL` if client devices can't resolve mDNS.
2. ~~**Thinking-menu semantics**~~ — **resolved (M1):** native `reasoning_effort` + separate
   `reasoning_content` streaming field (see Thinking menu above).
3. **Vision support confirmed** (M1): all three models report `image: true`, so image uploads as
   `image_url` data URIs will do real work; text-inline fallback still useful for non-images.
