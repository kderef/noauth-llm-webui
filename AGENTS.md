# AGENTS.md — project context for agents

Read `PLAN.md` first for the full design, architecture, and milestone breakdown. This file captures current state and hard-won environment facts.

## What this is

Simple LLM Interface: a ChatGPT-style web UI (no auth, LAN-only) served on `0.0.0.0:6969`, proxying an OpenAI-compatible endpoint. Goals checklist lives in `README.md`.

## Current state

- **M1 complete** (this commit, branch `main`): `/api/models` passthrough + `/api/chat` SSE proxy with delta normalization (`content`/`reasoning`) + functional chat UI (model dropdown, thinking-effort menu, streaming render). `go build`/`go vet`/`go test` pass; gofmt clean. Live smoke test against real Radiance passed.
- **Post-M1 hotfix** (commit `34308ac`): static asset path bug — mux serves the embedded `static/` dir at `/`, so `/app.js` not `/static/app.js`; browser got a 404 and all UI wiring (model dropdown, Enter-to-send) was dead. Also repaired a malformed `<option value="""low"`. Verify served paths against the mux before assuming JS is broken.
- **Radiance preflight resolved** (see below) — endpoint reachable unsandboxed, native `reasoning_effort`, separate `reasoning_content` streaming field, all models vision-capable.
- **M2 complete** — vendored marked 15.0.7 / DOMPurify 3.2.6 / highlight.js 11.11.1 (+atom-one-dark css) in `static/vendor/`; markdown+code rendering with copy buttons; collapsible reasoning `<details>`; rAF-throttled streaming re-render; `/api/upload` (base64 JSON, 2 MB cap, in-memory store consumed on chat send); attachments folded into last user message as multimodal parts (`image_url` data URIs for images, fenced text blocks otherwise). Mobile layout pass done (`100dvh`, safe-area insets, ≥16px input font).
- **M3 complete** — persistence (commits `d7c8159` backend, `de7be5b` frontend): client UUID in localStorage sent as `X-Client-ID`; conversations persisted at `<DATA_DIR|data>/<client-id>/conversations/<id>.json` (atomic temp+rename writes under a mutex). Sidebar (drawer <768px) with new/load/delete + restore-last. **Server injects stored history** — the browser sends only the newest user message; SSE `done` is emitted *after* persistence so a sidebar refresh can't race the save. Learned: `crypto.randomUUID()` requires a secure context → plain-HTTP LAN origins need a `getRandomValues` fallback.
- **Learned this round:** the persistence file is `store.go` — an earlier note here claimed it was renamed to `conversations.go`, but `ls` + `git status` prove otherwise; that stale claim (and a `validIDRe` reference) were corrected. Also hit: the grep tool's index returned a *phantom* `conversations.go` with plausible-looking content — trust `ls`/git over search indexes when they disagree. General rule: verify filenames by listing the repo before writing docs about them; a compacted-context summary can lag the working tree.
- **Mobile support complete** (commit after M3): sidebar drawer gained a tap-to-dismiss scrim + Escape close; Enter-to-send is now disabled on coarse-pointer devices (phones get newlines from the soft keyboard, send via button); streaming auto-scroll only follows when already near the bottom (won't fight scroll-up); ≥44px touch targets for conv items and menu button in the drawer. Layout basics (`100dvh`, safe-area insets, ≥16px inputs) were already in since M2.
- **Top-bar thinking control** (post-mobile pass): on phones (≤640px) the composer effort control is hidden and a compact duplicate (`#topEffortBtn`, wrapper `.effort-top`) sits top-right of the header with its menu dropping *downward*; both instances share one `effort` state via the `effortControls` array in app.js. Effort CSS was generalized from `#effortBtn/#effortMenu` selectors to shared `.effort-btn/.effort-menu` classes — desktop/tablet rendering is unchanged (same declarations, composer keeps its ids + upward-popup positioning rule).
- **UI error handling** (commit `99a5a78`): `/api/chat` now emits an SSE `event: error` (then stops — no `done`) when the upstream stream truncates mid-response; UI keeps any partial reply and appends an inline `.stream-error` notice instead of discarding it, and fetch-failures with partial text do the same. New `apiError(res)` helper extracts `{"error":...}` bodies; sidebar load/refresh/delete failures now surface in the chat log (were console.warn-only). Test: `TestChatStreamErrorOnTruncatedUpstream` hijacks+closes the upstream conn.
- **Request logging** (commit `c045e50`): `logRequests` middleware wraps the mux in `newMux()` (return type changed to `http.Handler`); logs method, path, status, duration, client IP. Gotcha: a ResponseWriter wrapper hides the underlying `http.Flusher`, which broke SSE `/api/chat` — forward `Flush()` in any wrapper. Test helpers now take `http.Handler`.
- **Offline mode** (frontend-only, commit after M3): when `/api/models` fails (proxy returns 502 for unreachable upstream), the UI swaps the composer for a "The AI Server is offline" notice (`#offlineNotice`, hidden by default) and disables both thinking-effort triggers; conversation browsing stays fully functional. `setServerOffline()` toggles state; a 5 s `startServerRetry()` poll of `/api/models` auto-recovers (also started when `/api/chat` returns non-ok mid-session, so a server that dies during use is caught too). The old "Failed to load models" error-log line was replaced by this — intentional.
- **Model-generated chat titles** (post-M4-start): after the *first* persisted turn of a new conversation, `/api/chat` spawns `generateTitle()` in a goroutine — a non-streaming upstream call asking for a ≤6-word summary of the first exchange, which rewrites the stored conversation's Title. Runs on `context.Background()` + 60 s timeout (the request ctx is already dead when the handler returns), never delays the SSE `done`, and failures just leave the derived first-message title. Covered by `TestConversationPersistence` (fakeUpstream now answers "Summarize…" prompts with a fixed JSON title; test polls for it) + new `TestChatEmitsTitlePendingOnNewConversation`. **UI refresh:** server emits an SSE `event: meta\ndata: {"title_pending":true}` before `done` on first turns of new conversations so the client can poll for the final sidebar title instead of keeping the derived one. Frontend tracks this flag (`titlePending`) and calls `watchForTitle(convId)` after `refreshConversations()` — polls `/api/conversations/<id>` every 2s up to ~90s, refreshes sidebar when title changes (or stops polling if conv deleted/gone or server unreachable).
- **"New chat" creates the conversation eagerly:** clicking ＋ New chat POSTs `/api/conversations`, which persists an empty record immediately (server-side UUID v4 from crypto/rand; title left empty so the first turn derives one, and the sidebar UI falls back to "New chat" text). Frontend then refreshes the list (newest-first → entry on top) and highlights it; on fetch failure it falls back to the old local-uuid behavior. **Gotcha:** `chat.go` detected "first turn" by file absence — pre-created records would have silently disabled auto-title + `title_pending`; `isNewConv` now also treats a record with zero messages as new. Test: `TestCreateConversationEndpoint` (create → list → first-turn title_pending → messages appended).
- **Next: M4** — polish (PLAN.md).
- README goals include a user-added fifth checkbox: **mobile browser support** — now ticked. Caveat: verified via code review + `go test` only; no real-device/iOS Safari pass yet.

## Stack (decided — don't relitigate)

- **Go stdlib only.** go1.27.5 installed. Zero external modules so it builds offline; single static binary deploy. Frontend: vanilla JS embedded via `go:embed` from `static/`; vendor libs (marked, DOMPurify, highlight.js) go into `static/vendor/` in M2 — no CDN at runtime.
- Rejected alternatives (rationale in PLAN.md): Node 22, Python FastAPI (bleeding-edge Py3.15 wheel risk), Python stdlib.

## Code layout

- `main.go` — `newMux()` builds all routes; `main()` just listens. Extend `newMux()` for new endpoints.
- `chat.go` — `/api/models` passthrough + `/api/chat` SSE proxy (delta normalization, effort whitelist; injects stored history when a valid `conversation_id` is present, persists the reply via `persistChatTurn` after streaming).
- `store.go` — persistence: per-client JSON files under the data dir, atomic writes, id validation (`validID`), title derivation, `/api/conversations*` handlers incl. `POST` create (empty conversation for the New-chat button).
- `static/index.html` + `static/app.js` — chat UI (embedded via go:embed): markdown/code/reasoning rendering, attachment chips + upload.
- `upload.go` — `/api/upload`: base64 JSON decode, 2 MB cap, in-memory map (`uploads`) consumed by `takeUpload()` when a chat request references an id. No disk persistence yet (attachments are single-message ephemeral).
- `static/vendor/` — marked, DOMPurify, highlight.js + theme css; served at `/vendor/*` via the same embedded FS.
- `main_test.go` — handler tests via `httptest.NewRecorder` + `httptest.Server` fake upstream (no sockets to real hosts — required, see sandbox quirks).
- Done in M3: `/api/conversations*`, disk persistence, `X-Client-ID` identity. Still open: persisting uploaded attachments to disk (`/api/upload` store is still in-memory). Full spec in PLAN.md.

## Upstream endpoint — VERIFIED (M1)

- `http://localhost:8000/v1`, OpenAI-compatible, Bearer key **in README.md** (server-side only; env override `RADIANCE_API_KEY`). Radiance v2.13.0 (llama.cpp-style).
- **Models:** `muse15` (cold), `qwen4-radiance` (resident, 65k ctx), `qwen4-iq3r-df2` (cold). All report `image: true` (vision) and native `reasoning_efforts: [none, minimal, low, high, xhigh]`.
- **Reasoning delivery:** separate per-chunk fields — `delta.reasoning_content` (mapped) and a duplicate `delta.reasoning` (ignored). No inline `<think>` tags; no `chat_template_kwargs` needed.
- **Thinking param:** native `reasoning_effort` string, whitelisted server-side; omitted when empty/invalid to avoid 400s. Verified accepted (`low` → 0 reasoning tokens on trivial prompt).
- Reachable from this host only when **unsandboxed** (sandbox proxy returns 511, mDNS unresolved). Live probes: `unsandboxed: true`. Fallback to `RADIANCE_BASE_URL=http://<ip>:8000/v1` if client devices can't resolve `.local`.
- **Vision verified end-to-end (M2):** multimodal `content[]` with `image_url` data URIs works on `qwen4-radiance` — model correctly identified a solid red PNG. Upstream rejects undecodable image bytes with 400 `"the media could not be used: decoding failed"`; server currently passes image bytes through unvalidated, relying on the upstream error.

## Sandbox quirks (already hit — don't rediscover)

- **Go build cache is read-only** in sandbox: prefix Go commands with `GOCACHE=/tmp/go-cache` or builds fail with "read-only file system".
- **No loopback curl**: requests to `127.0.0.1`/`localhost` are blocked by network policy (IP literals rejected, proxy answers 511). Validate handlers with in-process tests; a live bind test needs `unsandboxed: true` or the user runs `go run .`.
- **`pkill -f <pattern>` kills the invoking shell too** (its argv contains the pattern) — observed exit 143. For bounded smoke tests use `(timeout N cmd &)` instead of background+pkill.
- **Git metadata writes require `unsandboxed: true`** (init/add/commit). Git identity is configured globally, so plain `git commit` works.
- Don't leave servers running from the terminal tool; keep smoke tests bounded with `timeout`.
- Terminal commands in this environment reject shell substitutions (`$(...)`, `$VAR`) entirely — resolve values first or hardcode them.
- If port 6969 is occupied by a stale `go run .` from an earlier milestone, don't kill the user's process — smoke test on a spare port (e.g. `PORT=6970`). Check `ss -tlnp | grep :6969` first.

## Conventions

- BREAK PROBLEMS DOWN INTO SMALLER PROBLEMS: break work into explicit sub-tasks and STOP AFTER EACH SUB-TASK (report + commit) rather than long unbroken runs
- gofmt clean; stdlib only; opening braces on same line (Go default style anyway).
- Before committing: `GOCACHE=/tmp/go-cache go build ./... && GOCACHE=/tmp/go-cache go vet ./... && GOCACHE=/tmp/go-cache go test ./...` and `gofmt -l .` (must be empty).
- Commit after each completed milestone; never include unrelated changes. Tick the matching `README.md` checkbox when a goal lands.
- After ticking off a milestone, always write down what you learned in this file (upstream behavior, environment facts, quirks hit) before or as part of the milestone commit — don't rely on memory or conversation history.
- Security posture: no auth by design (LAN, per spec); API key never reaches the browser; all rendered markdown through DOMPurify (M2); strict CSP in M4.

## Run / deploy

```sh
go run .    # http://localhost:6969 , healthz at /healthz
# LAN access (needs root, user runs it):
sudo firewall-cmd --add-port=6969/tcp --permanent && sudo firewall-cmd --reload
```
