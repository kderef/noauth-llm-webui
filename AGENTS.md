# AGENTS.md — project context for agents

Read `PLAN.md` first for the full design, architecture, and milestone breakdown. This file captures current state and hard-won environment facts.

## What this is

Simple LLM Interface: a ChatGPT-style web UI (no auth, LAN-only) served on `0.0.0.0:6969`, proxying an OpenAI-compatible endpoint. Goals checklist lives in `README.md`.

## Current state

- **M0 complete** — commit `f4ad997` (branch `main`): Go server scaffold with `/healthz`, embedded static placeholder page, `HOST`/`PORT` env config. `go build`/`go vet`/`go test` pass; gofmt clean.
- **Next: M1** — preflight-probe Radiance (see below), models dropdown, streaming chat proxy with SSE normalization. Then M2 rendering/uploads, M3 persistence, M4 polish (PLAN.md).
- README goals include a user-added fifth checkbox: **mobile browser support** — responsive layout + iOS Safari quirks (`100dvh`, ≥16px inputs to avoid focus-zoom, safe-area insets). Handled in PLAN.md frontend design; layout in M2, verified in M4.

## Stack (decided — don't relitigate)

- **Go stdlib only.** go1.27.5 installed. Zero external modules so it builds offline; single static binary deploy. Frontend: vanilla JS embedded via `go:embed` from `static/`; vendor libs (marked, DOMPurify, highlight.js) go into `static/vendor/` in M2 — no CDN at runtime.
- Rejected alternatives (rationale in PLAN.md): Node 22, Python FastAPI (bleeding-edge Py3.15 wheel risk), Python stdlib.

## Code layout

- `main.go` — `newMux()` builds all routes; `main()` just listens. Extend `newMux()` for new endpoints.
- `main_test.go` — handler tests via `httptest.NewRecorder` (no sockets — required, see sandbox quirks).
- Planned but not implemented: `/api/models`, `/api/chat` (SSE), `/api/conversations*`, `/api/upload`; persistence under `data/<client-id>/`; identity via `X-Client-ID` header. Full spec in PLAN.md.

## Upstream endpoint — UNVERIFIED

- `http://localhost:8000/v1`, OpenAI-compatible, Bearer key **in README.md** (keep server-side only; env override `RADIANCE_API_KEY`).
- Sandbox probes failed: HTTP proxy returned 511; `.local` mDNS unresolvable in sandbox. **First M1 step:** unsandboxed curl of `/v1/models` + one tiny completion to determine: available models (any vision?), reasoning delivery (`reasoning_content` field vs inline `<think>` tags), and accepted thinking params (`chat_template_kwargs.enable_thinking` → `reasoning_effort` → none).
- If `.local` doesn't resolve from client devices, fall back to `RADIANCE_BASE_URL=http://<ip>:8000/v1`.

## Sandbox quirks (already hit — don't rediscover)

- **Go build cache is read-only** in sandbox: prefix Go commands with `GOCACHE=/tmp/go-cache` or builds fail with "read-only file system".
- **No loopback curl**: requests to `127.0.0.1`/`localhost` are blocked by network policy (IP literals rejected, proxy answers 511). Validate handlers with in-process tests; a live bind test needs `unsandboxed: true` or the user runs `go run .`.
- **`pkill -f <pattern>` kills the invoking shell too** (its argv contains the pattern) — observed exit 143. For bounded smoke tests use `(timeout N cmd &)` instead of background+pkill.
- **Git metadata writes require `unsandboxed: true`** (init/add/commit). Git identity is configured globally, so plain `git commit` works.
- Don't leave servers running from the terminal tool; keep smoke tests bounded with `timeout`.

## Conventions

- gofmt clean; stdlib only; opening braces on same line (Go default style anyway).
- Before committing: `GOCACHE=/tmp/go-cache go build ./... && GOCACHE=/tmp/go-cache go vet ./... && GOCACHE=/tmp/go-cache go test ./...` and `gofmt -l .` (must be empty).
- Commit after each completed milestone; never include unrelated changes. Tick the matching `README.md` checkbox when a goal lands.
- Security posture: no auth by design (LAN, per spec); API key never reaches the browser; all rendered markdown through DOMPurify (M2); strict CSP in M4.

## Run / deploy

```sh
go run .    # http://localhost:6969 , healthz at /healthz
# LAN access (needs root, user runs it):
sudo firewall-cmd --add-port=6969/tcp --permanent && sudo firewall-cmd --reload
```
