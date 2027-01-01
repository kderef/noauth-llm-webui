# AGENTS.md — project context for agents

Read `PLAN.md` first for design, architecture, and milestone history. This file holds current state and hard-won facts only — check `git log` for the change history.

## What this is

Simple LLM Interface: a ChatGPT-style web UI (no auth, LAN-only) served on `0.0.0.0:6969`, proxying an OpenAI-compatible endpoint. Goals checklist lives in `README.md`. M1–M4 complete; M5 (web search and reading pages), the calculator, the weather, date and public transport tools are complete. M6 is half done: attached PDFs work, and so do attached Word documents. **Next: PDF links in `fetch_url`**, below.

## Behavior invariants (break these and things silently fail)

- **Server injects stored history** — the browser sends only the newest user message plus `conversation_id`; SSE `done` is emitted *after* persistence so a sidebar refresh can't race the save.
- **Truncated upstream** (broken connection, in-stream `error` chunk, or no `[DONE]`/`finish_reason`) → `/api/chat` emits `event: error` and stops (no `done`). A turn with any reply text is saved, also on Stop; with none, nothing is saved and the UI puts the prompt back in the composer. UI keeps the partial reply and shows an inline notice. Use the `apiError(res)` helper to extract `{"error":...}` bodies from upstream responses.
- **"New chat" eagerly POSTs `/api/conversations`** (empty record, server-side UUID). First-turn detection (`isNewConv`) must treat a zero-message record as new — file-absence detection was the old broken approach and would silently disable auto-title + `title_pending`. Deleting a conversation does *not* create one eagerly.
- **Auto titles:** first persisted turn of a new conversation spawns `generateTitle()` in a goroutine (`context.Background()`, 60 s timeout — request ctx is already dead; never delays SSE `done`). Server emits `event: meta {"title_pending":true}` before `done`; frontend polls `/api/conversations/<id>` and refreshes the sidebar when the title lands.
- **Change stored conversations only through `store.update()`** (one lock across read, change and write). Separate `load` + `save` loses turns and revives deleted chats.
- **Streams are per conversation** (`streams` in `app.js`): the user may switch chats mid-reply, so stream code must use its own captured id, never the global `convId`, without checking they match.
- **Empty-chat greeting is CSS-driven:** it shows when `#log` has no child nodes at all (`:empty`), so never leave whitespace or placeholders in `#log`. `body.booting` hides it until the last chat is restored.
- **Rendering replaces everything inside a reply:** add notices and the row with the copy and regenerate icons (`appendActions`) only after the final `renderAssistant()`.
- **Message times:** `time` (user: arrived, reply: finished), `duration_ms` (whole turn, with searches and model loading) and `tokens_per_second` are stored per message and never sent upstream. The speed is stored only, by the user's choice "for now": don't show it unasked. During a live turn `app.js` measures time and duration itself; after a reload the stored values show. Older messages have none.
- **Thinking and tool times:** `reasoning_ms` on the reply, `duration_ms` on each step (at least 1, so 0 means unknown). Thinking runs from the first thought until text or a tool call; `stopThinking` in `chat.go` and `setActivity()` in `app.js` must keep the same rule, or the number changes on reload. The wait before the first thought (model loading) is not counted. Live times are updated by `tick()`, which must only touch the time label.
- **Context ring:** `context_tokens` (stored on the reply, and sent as `event: context` after each round) is `cache_n + prompt_n + predicted_n` of the *last* round that reported timings, never a sum: each prompt includes the earlier rounds. The limit is the selected model's `max_model_len` from `/models`. `placeContext()` moves the one ring between composer and top bar (768px, as in the CSS). It is hidden when either is unknown (new chat, older chats). The next turn can be lower, since thinking and old pages aren't resent. `cache_n` was 0 in every test, also for repeated prompts, so that `prompt_n` excludes it is llama.cpp's definition, not verified on Radiance.
- **Regenerate** works on any turn, from the user message or its reply, and replaces everything after that user message (the UI asks first when later turns would go). It sends `regenerate_turn` (that message's number), `seen_turns` (how many user messages the page shows) and no messages. The server answers 409 if the chat has a different number of turns, and `replaceReply()` re-checks under the lock; the old messages stay until the new reply has text. Turns from before files were stored may be marked `lost_images` and are refused.
- **People online** (`online.go`): each page POSTs `/api/online` every 20 s and gets the count back; a client id counts for 90 s, because background tabs are slowed to one timer a minute. Polling on purpose: a stream per tab would use up the 6 connections a browser allows over plain HTTP. In memory only, and successful calls are left out of the request log. `placeOnline()` moves the one label between sidebar and top bar, like the context ring.
- **The sidebar DOM is a filtered view:** search hides rows, so ask `findConv(id)` whether a chat exists, never the DOM.
- **Model warm/cold state goes stale:** `refreshModelStates()` re-reads it after each turn without touching the selection; `loadModels()` also picks a model, so don't use it for a refresh.
- **ResponseWriter wrappers must forward `Flush()`** or SSE streaming breaks silently (this bit `logRequests` in `newMux()`). Test helpers take `http.Handler`.
- **Unsent attachments are ephemeral:** `/api/upload` keeps an in-memory map; read on chat send via `getUpload()` and released by `dropUploads()` only once the turn is kept, so a failed send can be retried. Unsent uploads expire after an hour and share a total size cap.
- **Sent files are stored** (`files.go`) in `<conversation id>.files/` next to the chat's JSON, which lists only id, name, type and size; `content` is just the typed text. They are deleted with the chat, or when regenerating an earlier turn drops their message. `userContent()` builds what upstream gets, for new and stored messages alike. Only the newest `maxHistoryImages` (4) images are resent, but always all of the newest message; the model gets a note in place of the others. Text files are always resent in full. Chats from before this have file text inside `content`.
- **Showing stored files:** `GET /api/conversations/{id}/files/{file}` needs `X-Client-ID`, which an `<img>` can't send, so `app.js` fetches it and makes a data URI. Never served as HTML or SVG, since uploads name their own type.
- **All attachments go through `attachFiles()`** (picked, pasted, dropped). A chip is in `uploadingChips` until its upload is done, and Send is off meanwhile. Pasted office text also carries a picture of itself; the paste handler keeps the text.
- **Images are shrunk in the browser** (`shrinkImage()`): at most 1920x1080 pixels in total, whatever the shape, so tall screenshots stay readable. JPEG and PNG within the limits go through untouched; everything else becomes JPEG on white. The CSP blocks `blob:` images, so decode with `createImageBitmap()`, not an `<img>`.
- Mux serves the embedded `static/` dir at `/`, so assets are `/app.js` and `/vendor/*` — there is no `/static/` prefix. Verify served paths against the mux before assuming JS is broken.

## M5: web search

Decisions by the user: SearXNG through plain `docker compose` (not Podman), stdlib only preferred, no MCP and no skills, UI stays simple.

- [x] SearXNG service (`docker-compose.yml`)
- [x] Server-side tool loop in `chat.go`, storage of tool steps, `web_search` (request field `web_search: true`)
- [x] `fetch_url` on the server (`fetch.go`, `htmltext.go`)
- [x] UI for `fetch_url`; wording per tool is in `toolLabels` (`app.js`), so a new tool needs an entry there
- [x] UI: Search button (on at every page load, not remembered, by the user's choice), collapsible search block with source links

How it works:

- **With Search on, round 1 forces a choice** (`tool_choice: "required"`) between the tools and `answer_directly`; the latter is internal, never stored or shown. Don't replace this with prompt wording: left free, the model skipped the search in up to 10 of 10 tries and invented detailed answers. Forced, it searched 48 of 48 times where needed.
- At most `maxToolRounds` model calls per turn; the last has `tool_choice: "none"` and `lastRoundNote` on the final results. Without the note the model wrote a raw `<tool_call>` block as its answer in 21 of 24 tries, with it in 0 of 24.
- **Steps are stored inside the assistant message** (`steps`), so a turn stays one user and one assistant message (regenerate counts on that). `toolMessages()` expands them for upstream.
- **`fetch_url` can't reach the home network:** `checkAddr` runs in the dialer, on the address really connected to, so DNS tricks and redirects are covered. Ports 80 and 443 only, no proxy. Don't move the check to the URL.
- **`fetch_url` opens only addresses already seen** in user messages or successful tool results (`pageReader.knows`). Otherwise a malicious page could have the model put parts of the chat into an address. So never `note()` model text, and never repeat the address in an error.
- **Page length:** 15,000 characters per page, 30,000 per reply. The latest reply keeps its pages in full in the history; for older ones upstream gets the first 1,500 (`clipOldPages`), the stored copy stays whole.
- **`htmltext.go` is a hand-written tag reader**, because Go's HTML parser is not in the stdlib. It prefers `<main>` and drops menus. Pages that need JavaScript, PDFs and encodings other than UTF-8 and Western European give a clear error.
- **A failed search is a tool result**, not a failed turn. SearXNG answers 200 with zero results when engines block it; `unresponsive_engines` tells that apart from "nothing found".
- SSE: `event: tool`, `{"tool": {id, name, arguments, done, failed, sources, duration_ms}}`, sent before and after each call; `result` too, for `calculate` and `date_calculator` only.

Facts, tested on `qwen4-radiance`:

- **Thinking `none` can ignore results about unknown names** (6 of 12 tries with an invented company, 0 of 24 on ordinary questions); `low` used them every time. Extra prompt wording did not clearly help.
- **Don't load-test real search engines:** a few dozen searches within minutes got DuckDuckGo and Google to block this network. Point `SEARXNG_URL` at a fake server instead.

- **`fetch_url` in practice:** 42 turns over 7 kinds of question (thinking `none` and `low`): a pasted link was opened 12 of 12 times, vague snippets led to reading the page 6 of 6, a haiku used no tools 6 of 6, and no raw `<tool_call>` appeared.
- **SearXNG:** `GET http://127.0.0.1:8888/search?q=...&format=json` → `results[]` with `title`, `url`, `content` (a snippet); about 25 results in under 1 s. JSON is off by default (403), the compose file enables it. Startup log errors about wikipedia/wikidata/openstreetmap are harmless: those engines want a `SEARXNG_CONTACT_URL`, left unset for privacy.
- **Tool calls:** arrive as `delta.tool_calls[]` fragments grouped by `index` (id and name first, then argument pieces), several per reply possible, ending with `finish_reason: "tool_calls"`. `role: "tool"` results work, and `tool_choice: "none"` forces a text answer.
- **`app.js` ignores SSE event names** and treats a top-level `error` as a failed reply, so new events need their own top-level key, like `tool`.
- **Live status:** `setActivity()` in `streamReply` moves the dots between the thinking and search blocks; `createSearchBlock()` renders both live and stored steps.
- **Engines:** the compose file adds `duckduckgo web` and `yahoo` to SearXNG's two defaults. When tried, `google` returned links without a host, and `brave`, `qwant`, `yep` and `bing` returned nothing.

## Layout of answers

- Answers with several rows (departures, journeys, forecasts, prices) should be a markdown table, by the user's wish; single facts stay a sentence. `searchPrompt` says so in general, and `layoutNotes` (`tools.go`) add it per tool to the end of successful results, where it also works with Search off (no system prompt).
- `toolMessages()` adds the notes for upstream only: they are never stored or shown. A new tool that returns several rows needs an entry.
- Tested on `qwen4-35B-uncensored`, thinking `none` and `low`: a table in 14 of 14 answers with several rows, none in 10 of 10 single facts and haikus. Once a "will it rain now" answer added a short list of the next hours.
- Radiance refused more than 5 requests at once with a 429 (seen 2026-12-31), so keep parallel tests below that.

## Calculator

- `calculate` (`calc.go`) is offered in **every** turn, also with Search off (`tool_choice: "auto"`, no system prompt) and after `answer_directly`. So every chat request now carries `tools`.
- Exact fractions (`big.Rat`); a rounded result starts with `≈`. Length and power size are limited, because a page could steer the expression.
- `%` is refused with a hint, because `200 + 10%` has two meanings.
- Results are never `note()`d as seen addresses (`noteStep`): the model picks them, and a plain number can be an IP address.
- Tested on `qwen4-radiance`, thinking `none` and `low`, Search on and off: used and correct in 18 of 18 maths questions, unused for 4 of 4 haikus. After rewording `lastRoundNote` and `directTool`: no raw `<tool_call>` in 12 forced last rounds, and 8 of 8 current-facts questions still searched.
- `qwen3.8-27b` (seen 2026-12-31) refused every prompt: it fills the graphics memory, leaving a 48-token context. Not a fault of this app.

## Weather

- `get_weather` (`weather.go`) uses Open-Meteo: no key, but its licence asks for the link shown as the source. Offered only with Search on, because it uses the internet.
- `WEATHER_HOME` (optional, "Utrecht, NL") is used when the user names no place. Without it the tool answers that the model must ask. Keep `place` optional: when it was required, the model guessed a town.
- **Places are looked up in English and in Dutch**, and the larger best match wins. In English "Den Haag" is only a village in South Africa, in Dutch "Cologne" is one in Italy. "Den Bosch" is not found in either; "'s-Hertogenbosch" is.
- Rain and weather codes from Open-Meteo cover the hour *before* each time; `span()` shifts them, so "15:00" means 15:00 to 16:00.
- Dates carry weekdays and day parts carry hours ("night 0-6h"), so the model needn't work out what "Monday night" is. A result is about 4,000 characters and stays in the history.
- Open-Meteo sometimes answers 503 for a moment, so each request is tried twice.
- Tested on `qwen4-radiance`, thinking `none` and `low`: every question naming a town used it. With no town and no home set, it asked for one in 9 of 10 tries; once (`low`) it chose `answer_directly` and said it had no weather access. Haikus, sums and searches still went to the right tool.

## Dates

- `date_calculator` (`dates.go`) is offered in every turn, like `calculate`. With Search off it is the only way the model learns today's date.
- `time/tzdata` is embedded, because the `scratch` image has no time zone files. "Here" is the server's time zone.
- Plain days are kept in UTC, so clock changes can't shift them; only values with a time use a real zone. Adding months stops at the end of the month (31 January + 1 month = 28 February).
- A date without a year (`12-25`) means the next one. Before the description said so, the model tried past years first.
- The time difference is spelled out in the result ("6 hours behind"): from the two times alone the model once answered 10 am instead of 9.
- `noteStep` now only accepts `web_search` and `fetch_url`, so results of new tools don't count as seen addresses.
- Tested on `qwen4-35B-uncensored`, thinking `none` and `low`, Search on and off: right tool in 42 of 42 turns over 12 questions, including sums, haikus, searches and weather. After the changes above, 64 of 64 answers on countdowns and time zones were correct. With Search on and thinking `none` it may still count the days to a date it searched for by itself.

## Public transport

- `get_public_transport` (`transit.go`) uses Transitous (MOTIS API, `/v1/geocode`, `/v6/plan`, `/v6/stoptimes`): no key. Dutch data is OpenOV, with live times. With `to` it plans a journey, without it lists departures. Offered only with Search on.
- **Its terms:** open source, non-commercial, a User-Agent with name, version and contact (the repo's address, agreed with the user, never their email), a visible link to its sources, and contact them above roughly 720 journey requests a day. So don't load-test it.
- **`from` is required but may be `unknown`**, unlike the weather's `place`. When it could be left out, the model without thinking made one up in 5 of 12 tries, once trying ten cities. Now it asks in 21 of 24, and makes one up in 3 of 18 without thinking, 0 of 6 with `low`. A station name as an example in the description became its favourite guess, so there is none. `TRANSIT_HOME` (optional, best a street address) fills it in, and the tool definition then says so: before that, the model asked although a home was set. Without thinking it often gives the destination's own town as the start (Enschede to Enschede Centraal); `samePlace` catches that and uses the home. "Hoe laat gaan de bussen richting Enschede Centraal morgen", with a home set: 7 of 7 right with `low`; without thinking only about half, as it often lists departures from the destination too.
- The service may return a nearby house number when it does not know the exact one (100 became 107).
- **Towns become their main station** (`findSpot`): the service would start with a walk from the centre. "Den Bosch" has to be looked up as "'s-Hertogenbosch". Postcodes don't work.
- A station's bus stops are separate stops, hence the 250 m radius. The service can't filter by line, so `line` fetches 90 minutes and filters here.
- The default walk of at most 15 minutes left train-only journeys from an address without results; it is 30 now.
- **With `vehicle` set, the journey is also planned with all transport** (one extra request), and `betterJourney` adds the best other one if it saves 15 minutes: a later departure with `arrive_by`, else an earlier arrival. Asked for a bus where the train was better, the model named both in 10 of 10 tries; without thinking it sometimes calls the train option a bus.
- Notices are sent for weeks ahead; only those that apply at the time of travel are passed on. They are third-party text.
- Tested on `qwen4-35B-uncensored`, thinking `none` and `low`: right tool in 20 of 20 over 10 kinds of question, including sums, dates, weather, haikus and searches. With `low` it sometimes works out the date first and asks for the starting point without calling this tool.

## Widgets

Chosen by the user (2027-01-01): a tool, fixed kinds as JSON rather than HTML, used whenever the model thinks it fits.

- [x] `show_widget` (`tools/widget.go`): kinds `stats`, `bars`, `progress`, `timeline`, `facts`; items of `label`, `value`, `note`, and `max` for progress. `parseWidget` checks and tidies them and its errors go back to the model; the result is stored as `widget` on the step and sent in the `tool` event.
- [x] UI: `createWidget()` in `app.js` draws them with `textContent` only, never HTML, since a page can steer what the model writes. They go between the search block and the text, live and stored, and widget steps are left out of the search block (`isWidgetStep`), so they need no `toolLabels` entry. Bars use `--cold`, as amber is kept for warm things.
- Checked in headless Firefox at 1280 and 390 pixels wide with a fake upstream that sends all five kinds: same result live and after a reload, and HTML in a label shows as text.
- [x] Tested on `qwen4-35B-uncensored`, thinking `none` and `low`, Search on and off, 104 turns:
  - With the final wording, a widget in 26 of 28 turns that suit one (budget, savings, Apollo timeline, Eiffel Tower, city sizes). The kinds were always the fitting ones. None in 28 of 28 haikus, code, single facts and sums. Departures (4 of 4) and searches (4 of 4) stayed tables or text; one of 4 forecasts added bars to its table.
  - **The tool result says not to repeat the widget as a table or list.** Before that, the model without thinking did so in about a third of the turns; after it, 3 of 26.
  - Facts values need room: at 40 characters a third of the Eiffel Tower cards failed, so the limit is 80. Over-long text is fixed by the model itself on the retry.
  - Seen, not caused by widgets: a budget question can make 10 or more `calculate` calls, one per percentage, and hit `maxCallsPerRound`; a widget then sometimes doesn't fit in the rounds left. Once a haiku with Search on called `get_weather` in the forced round.
- Offered in every turn **except the forced first round with Search on**: there it would be a way to answer with invented numbers instead of searching. After `answer_directly` it is offered again.
- `value` is declared as a string, in case the grammar for tool calls can't handle a type list; numbers and numeric text are both accepted.

## Code layout

| Path | Role |
|---|---|
| `main.go` | `newMux()` (returns `http.Handler`) builds all routes + request logging; `main()` loads `.env`, checks `API_KEY`, listens |
| `chat.go` | `/api/models`, `/api/chat` SSE proxy: delta normalization, effort whitelist, history injection, persistence, auto-title |
| `tools.go` | `web_search` via SearXNG, tool definitions, system prompt, running calls and formatting them for upstream |
| `fetch.go`, `htmltext.go` | `fetch_url`: address checks, download, limits; HTML to text |
| `calc.go` | `calculate`: expression parser and number formatting |
| `dates.go` | `date_calculator`: reading, moving and comparing dates, time zones |
| `weather.go` | `get_weather`: finding the place, fetching and wording the forecast |
| `transit.go` | `get_public_transport`: finding stops, journeys, departures, notices |
| `widget.go` | `show_widget`: checking the widget the model sends |
| `files.go` | files sent with messages: storing, serving, and building the message content for upstream |
| `store.go` | per-client conversation JSON files (`<DATA_DIR\|data>/<client-id>/conversations/<id>.json`), atomic temp+rename writes under a mutex, `/api/conversations*` incl. create, title derivation |
| `wake.go` | waking the AI computer: the check before a chat, the `wake-helper` program, the saved model list |
| `online.go` | `/api/online`: counts the browsers that have the page open |
| `upload.go` | `/api/upload`: base64 JSON decode, 2 MB cap, in-memory store |
| `keepawake/` | separate program for the PC with Radiance, not part of the app or its image: see NAS |
| `docker-compose.yml`, `Dockerfile` | the app plus SearXNG (loopback only, settings inline). The image is `scratch` with one static binary; `.dockerignore` is an allow-list, so new non-Go build inputs must be added there |
| `static/` | embedded UI: `index.html`, `app.js`, `pdf.js` (reads PDFs), `docx.js` (reads Word documents); vendored PDF.js, marked/DOMPurify/highlight.js in `static/vendor/` — no CDN at runtime. Client identity = UUID from localStorage sent as `X-Client-ID` (plain-HTTP LAN origins need a `getRandomValues` fallback; `crypto.randomUUID()` requires secure context) |
| `main_test.go`, `store_test.go`, `regenerate_test.go`, `timing_test.go`, `tools_test.go`, `fetch_test.go`, `calc_test.go`, `dates_test.go`, `weather_test.go`, `transit_test.go`, `files_test.go`, `online_test.go`, `wake_test.go` | handler tests via httptest + fake upstream — never open sockets to real hosts (sandbox blocks it, see quirks) |

## Upstream endpoint — VERIFIED

- `http://localhost:8000/v1`, OpenAI-compatible, Bearer key from the required `API_KEY` env var (server-side only; never commit it). Radiance v2.13.0, llama.cpp-style.
- **Models** (last seen 2026-12-31, the list changes often): `qwen4-35B-uncensored` (resident, 65k ctx), `qwen4-35B` (cold), `qwen3.8-27b`. `qwen4-radiance`, used for most tests in this file, was gone by the end of that day. `muse15` is no longer listed. Every page load selects `DEFAULT_MODEL` (`app.js`, `qwen4-35B-uncensored`), even when cold, by the user's choice; another pick is not remembered. If it is not listed, a resident model is used. All report `image: true` and native `reasoning_efforts: [none, minimal, low, high, xhigh]`.
- **Reasoning:** arrives as per-chunk `delta.reasoning_content` (mapped); `delta.reasoning` is a duplicate and ignored. No inline `<think>` tags; no `chat_template_kwargs`.
- **Speed:** the chunk with `finish_reason` carries `timings` (`predicted_n` tokens including thinking, `predicted_ms`), without asking for usage. Summed over tool rounds. A stopped reply never gets them.
- **Thinking param:** native `reasoning_effort` string, whitelisted server-side, omitted when empty/invalid to avoid 400s.
- **Vision:** multimodal `content[]` with `image_url` data URIs works end-to-end (verified with a red PNG). Undecodable image bytes → upstream 400 "the media could not be used: decoding failed"; server passes bytes through unvalidated.

## UI checks

Headless Firefox works for screenshots and clicks with no extra packages: `firefox --headless --no-remote --profile <tmp> --remote-debugging-port N`, then speak WebDriver BiDi from Node 22's built-in `WebSocket` (`ws://127.0.0.1:N/session`). Use a fake upstream, a spare port and a temp `DATA_DIR`. Check that the port is free first: a leftover test server once answered instead of the new build. Firefox opens the Fedora start page first, so ignore its console errors. Scripted `ClipboardEvent`s arrive empty in Firefox: test pasting with `navigator.clipboard.write()` (`userActivation: true`) and a real Ctrl+V through `input.performActions`.

## Sandbox quirks (already hit — don't rediscover)

- **Go build cache is read-only:** prefix Go commands with `GOCACHE=/tmp/go-cache`.
- **No loopback/network from sandbox:** Radiance and any live bind test need `unsandboxed: true`; otherwise validate handlers in-process. Fallback if client devices can't resolve `.local`: `API_BASE_URL=http://<ip>:8000/v1`.
- **`pkill -f <pattern>` kills the invoking shell too** (exit 143). For bounded smoke tests use `(timeout N cmd &)`.
- Don't leave servers running; keep smoke tests bounded with `timeout`. If port 6969 is occupied by a stale `go run .`, smoke test on a spare port (`ss -tlnp | grep :6969` first) — don't kill the user's process.

## Conventions

- BREAK PROBLEMS DOWN INTO SMALLER PROBLEMS: break work into explicit sub-tasks and STOP AFTER EACH SUB-TASK (report + commit) rather than long unbroken runs
- gofmt clean; stdlib only; opening braces on same line.
- Before committing: `GOCACHE=/tmp/go-cache go build ./... && GOCACHE=/tmp/go-cache go vet ./... && GOCACHE=/tmp/go-cache go test ./...` and `gofmt -l .` (must be empty).
- Commit after each completed milestone; never include unrelated changes. Tick the matching `README.md` checkbox when a goal lands, and record anything learned here before or as part of that commit — don't rely on conversation history.
- Trust `ls`/git over search indexes: a grep index once returned a phantom file with plausible content. Verify filenames against the working tree before writing docs about them.
- **The repo is public** (`kderef/noauth-llm-webui`, MIT, history scrubbed 2026-12-31): never commit keys, the user's real domain, computer name or email. Commit with the GitHub no-reply address. Never push to or merge from `old-private`: its history holds the API key.
- Security posture: no auth by design (LAN); API key never reaches the browser; all rendered markdown through DOMPurify.

## M6: PDFs

The user chose both uploads and links (2026-12-31), as separate steps.

- [x] Attached PDFs, read in the browser
- [ ] **Next:** PDF links in `fetch_url`, which now refuses them. Needs a hand-written text reader in Go (stdlib only): text only, no scans. PDF.js can't help there, as it runs in the browser.

How uploads work:

- `static/pdf.js` wraps PDF.js and is loaded with `import()` on the first PDF (`documentReaders` in `app.js`). The PDF itself never reaches the server: `uploadDocument()` sends its text as one text file and scanned pages as JPEGs through the normal `/api/upload`.
- A page with under 100 letters and digits is also drawn as an image, unless blank. This covers scans with only a page number as text.
- Limits: 50 MB, 60,000 characters (about 20,000 tokens, resent every turn), 10 scanned pages (about 20,000 tokens). When something is cut, the user sees a `.msg.notice` and the model reads the same at the start and end of the text.
- **One chip can hold several uploads:** `pendingAttachments` maps a chip to `{name, files}`.
- **Pages of a scan stay together in the history:** page images carry `doc`, the document's name (also for pictures from Word documents). `oldImages()` sends a scan whole or not at all, so follow-ups can send more than `maxHistoryImages`. The page name goes before each such image, so the model knows the numbers.
- **`useWasm: false`** makes PDF.js use its JavaScript decoders, so the CSP needs no `wasm-unsafe-eval`. `intent: "print"` is needed too: drawing for the screen stops in a background tab.
- Vendored in `static/vendor/pdfjs/` (4.7 MB): the `legacy` build of `pdfjs-dist` 6.5.438 (Apache-2.0), checked against npm's checksum; from `wasm/` only the two `*_nowasm_fallback.js` files. To update, replace the same files.
- Tested in headless Firefox: text, JPEG, JPEG 2000, JBIG2 and CCITT scans, a mixed PDF, a form, blank, broken, protected, 68 pages of text, 12 scanned pages. On `qwen4-35B-uncensored` all answers were right, also on a follow-up about a scan, and it said which pages were missing. Not tried on phones, or in Chrome or Safari.
- For making test PDFs: `libreoffice`, `gs`, `magick` and Python PIL are installed (PIL saves RGBA as JPEG 2000 and mode `1` as CCITT); `qpdf` is not.

## Word documents

Text and pictures together, by the user's choice (2026-12-31). `static/docx.js` reads them in the browser without a library (`DecompressionStream`, `DOMParser`) and returns files like `pdf.js` does. `.docx` links in `fetch_url` would need separate Go code.

- **Elements are matched by local name**, because "strict" documents use other namespaces.
- **Heading styles are recognised by name, not id:** the id is translated ("Kop1"), the name in the file is always "heading 1".
- **List numbers aren't in the file**, so `readNumbering()` counts along as Word does, also for empty paragraphs. Contracts refer to these numbers.
- **`AlternateContent` holds the same thing twice** (newer and older programs): only the first version with content is used.
- Pictures are marks (`\uE000n\uE001`) in the text until it is known which are sent; then `[image 3: alt text]`, matching the name before the image. Copies are recognised by the zip's checksum and reuse the number.
- Limits: 50 MB, 60,000 characters, 10 pictures. Pictures shown under 6 mm or under 32 pixels are dropped silently, also those in headers and footers; their text is kept.
- Charts, SmartArt, EMF/WMF and pictures that are only linked are reported as unreadable. Chart numbers could be added as text later. Cropped pictures are sent uncropped.
- Tested in headless Firefox with hand-made files (normal, strict, 13 pictures, too long, picture only, empty, broken, cut off, password) and LibreOffice exports; `qwen4-35B-uncensored` answered from the pictures, list numbers and comments correctly. Not tried: files saved by Word itself, phones, Chrome or Safari.

## Later ideas (discussed, not agreed)

Tools suggested on 2026-12-31, best first: currency rates (ECB, no key), searching old chats, notes the model remembers, a shared shopping list. `.odt`, `.xlsx` and `.pptx` could reuse the zip code in `docx.js`.

Suggested to the user: family profiles or shared lists. Open questions: do they use Home Assistant or a shared online calendar, and would people switch devices enough to want profiles? Add tools one at a time and test that the model still picks the right one.

## Docker

- `docker compose up -d --build` runs everything on 6969. To test beside the user's instance: `PORT=6970 SEARXNG_PORT=8889 DATA_DIR=<temp copy> docker compose -p sli-test up -d --build`, then `down` with the same variables and `-p`.
- The AI server is reached as `host.docker.internal:8000`; the `.local` name also resolved from a container.
- `./data` is a bind mount and must exist (`create_host_path: false`): Docker would create it as root and saving would fail. The container runs as uid 1000 on a read-only file system, so only `/data` is writable.
- `/etc/localtime` is mounted because the search prompt states today's date.
- `scratch` has no CA certificates, so the Dockerfile copies them in for `fetch_url`.

## HTTPS

Chosen by the user: own domain, `chat.example.com`, DNS in the registrar's portal (no Caddy plugin for it).

- [x] `caddy` service, only with `COMPOSE_PROFILES=https`. Tested with `tls internal` beside the live app: proxying, redirect from 80, SSE arrives piece by piece. Live since 2026-12-31 with a real certificate; Caddy renews it about a month before it expires.
- **Port 6969 stays plain HTTP, without a redirect**, by the user's choice: the old chats can only be opened there.
- **Chats are not carried over**, by the user's choice: `localStorage` belongs to one origin, so at the HTTPS address every browser starts with a new client id. The old chats stay in `data/`.
- The certificate check is delegated: `_acme-challenge.chat` is a CNAME to a DuckDNS name (`override_domain`), so the stored token can't change the real domain, which also carries the user's email. deSEC stopped giving out new `dedyn.io` names on 2026-09-21.
- Behind Caddy the request log shows Caddy's address, not the device's.
- `caddy/Dockerfile` downloads Go modules. Image builds failed on DNS when the computer had only an IPv6 DNS server (seen 2026-12-31, IPv4 DNS left empty in GNOME); running containers were fine. `docker build --network host` gets around it.

## NAS (in progress)

The user wants the app on their Synology DS223 (RTD1619B, arm64, 2 GB RAM), so the family can always reach it, while Radiance stays on the PC. Decided 2026-12-31 for convenience: it saves no electricity.

- [x] `nas/`: own compose file, SearXNG settings and `build.sh` (arm64 images built on the PC)
- [x] Wake-on-LAN, set up by the user and tested from a phone app on 2026-12-31. Radiance answered after waking.
- [x] `keepawake/`: a service on the PC that blocks suspend while Radiance answers and for 15 minutes after. Installed on 2026-12-31 (`./keepawake/install.sh`, also for updates).
- [x] `wake.go`: sending a message wakes the PC. Tested with containers and a stand-in for the PC; **not yet on the NAS or with the real PC**, which needs `nas/deploy.sh`.
- [x] The app runs on the NAS as a Container Manager project, over HTTP (2026-12-31); chats are saved.
- [x] Caddy runs there on 8443 with a valid certificate (2026-12-31).
- [x] An address without a port, through DSM's reverse proxy (chosen by the user, live since 2026-12-31): 443 to `localhost:6969`, 80 to Caddy on 8080, which redirects to HTTPS. Checked from the PC: certificate, redirect, and replies streaming piece by piece.
- [x] `nas/renew-certificate.sh` gives DSM the certificates Caddy renews; the user pastes it into Task Scheduler as root. Tested on the PC with a stand-in for DSM (replace, refuse, restore); set up on the NAS by the user, who reported that it works (2026-12-31). A real renewal hasn't happened yet: the first is due around 2027-03-01, and the current certificate ends 2027-03-31.
- The script is pasted, not run from the shared folder, because that folder is writable by others and the script runs as root. It replaces the files in DSM's own folders (`_archive` and `ReverseProxy`), checks what port 443 serves, and restores them if that is wrong. No DSM password or undocumented API.
- Replies carry `X-Accel-Buffering: no`, or DSM's nginx could hold them back; nginx removes that header itself, so look for it on port 6969.

Facts:

- Compose 2.20.1 rejects the inline `configs` of `docker-compose.yml` (tested) and accepts `nas/docker-compose.yml`. The NAS has 2.20.1 (seen 2026-12-31).
- `nas/settings.yml` repeats the inline SearXNG settings: change both.
- Both Dockerfiles compile on the build platform (`BUILDPLATFORM`), so no emulation is needed. Keep `RUN` out of their final stages.
- `TZ` replaces the `/etc/localtime` mount there; the embedded `time/tzdata` makes it work on `scratch`.
- Tested on the PC with amd64 images: search, chat, saving, time zone. The arm64 app image runs on the NAS (chat and saving seen by the user); the arm64 Caddy image hasn't been run yet.
- **`nas/deploy.sh`** builds, copies and restarts over `ssh nas`. Docker there needs `sudo` with a password, so only the user can run it. Tried with stand-ins for ssh and docker; **not yet run against the NAS**.
- `docker` isn't in the PATH of an SSH command there; it is in `/usr/local/bin`.
- Saving first failed with "internal": the app has only group `users`, while the account may get its access to the folder through `administrators`. `data` now belongs to 1026:100 with mode 700.
- Idle memory: app under 10 MB, Caddy 15 MB, SearXNG 100-130 MB.
- The PC's firewall (Fedora Workstation default) already allows ports 1025-65535, and Radiance listens on all addresses, so the NAS can reach port 8000.
- Wake-on-LAN is set in NetworkManager (`802-3-ethernet.wake-on-lan magic`), so it survives restarts. The PC uses real suspend (`deep`), from which the network card wakes it.
- After waking, the containers kept running and the first answer took 7.9 s, nearly all of it loading a cold model. The kernel's `amdgpu ... MODE1 reset` lines appeared on that successful wake too, so they alone don't mean a fault.
- **With a model loaded, suspending can fail** (seen 2026-12-31, 4 of 5 tries), depending on the free RAM: graphics memory has to be copied to RAM, but Radiance locks 12.5 GB of the 32 GB. The log says `Buffer eviction failed` and `Failed to put system to sleep`, and the PC comes straight back, which looks like being woken up. The network drops for a few seconds, so a chat then gets "upstream unreachable". The one that worked, at 18:35, had a model loaded too.
- So Radiance unloads idle models: `defaults: {ttl: 10m, park: unload}` in its own config (`~/radiance-compose/tp1.radiance.yaml`, outside this repo, since 2026-12-31). The next question then waits about 8 s. For suspending by hand sooner than that, see `sleep.go` below.
- **Not tested yet:** a sleep of hours.

### Waking the PC

- Wake packets are broadcasts, which can't leave Docker's network. So a second container of the same image (`/app wake-helper`) runs on the NAS's own network. The app reaches it through a socket in a shared in-memory volume, so nothing extra listens on the network. The address to wake is fixed in the helper.
- On only with `WAKE_MAC` and `WAKE_SOCKET` set. Without them everything behaves as before.
- `ensureAwake()` runs before the first model call of a turn: a 1.5 s connection check, then a wake packet every 5 s for up to 90 s. A refused connection means the PC is awake without Radiance; it gives up after 20 s.
- `event: waking` starts the reply before there is an upstream answer, so later failures in that turn go into the stream instead of a 502.
- `/api/models` never wakes the PC. While it sleeps, the last list (`DATA_DIR/models.json`) is served with every model cold, or the page would hide the composer and no message could be sent.
- A message sent in the seconds while the PC is falling asleep can still hang or fail.

### Keep-awake service

- Every 5 s it reads Radiance's `/admin/fleet` (requests running, or waiting for a model to load) and `/metrics` (`request_success_total`, for replies shorter than that). Both need the key. Requests for `/v1/models` aren't in there, so open pages don't count.
- **`/metrics` only lists the loaded model.** The counts vanish when it unloads and start from zero later. So any change counts as use, not only a higher number, but vanishing doesn't: with `ttl` models unload by themselves.
- The block is GNOME's own (`gnome-session-inhibit --inhibit suspend`), which gives way when the user suspends by hand. It needs a logged-in GNOME session: at the login screen after a restart nothing blocks suspend.
- A refused key ends the service and systemd retries after a minute, because Radiance logs every refusal.
- The key is copied to `~/.config/keepawake.env`: after changing it in `.env`, delete that file and run the installer again. `KEEPAWAKE_HOLD` and `KEEPAWAKE_URL` can be set there too.
- **`sleep.go`: before every sleep it stops the container in `KEEPAWAKE_CONTAINER`** (`radiance-tp1` here) and starts it after waking, because Radiance has no command to only unload. A logind delay lock (5 s at most) makes the PC wait; stopping took 0.9 s with a model loaded, and Radiance answered 0.2 s after the start.
- A marker in `~/.local/state/keepawake/` says that the service stopped it, so a container the user stopped stays stopped. After a power cut during sleep it is started at the next login, not at boot.
- Stopping was tested with a fake sleep signal, real Radiance and a real lock; **not yet with a real suspend**.
- Tested against Radiance with short holds: block appears after an answer, not after a model list, and goes away again. **Not tested:** a real 30 minutes without input, and that GNOME suspends once the block ends.

## Run / deploy

```sh
# Option 0: Docker, see above and README.md
# Option 1: use .env (git-ignored, copy from template)
cp .env.example .env   # then edit API_KEY=...
go run .

# Option 2: inline env var (takes precedence over .env)
API_KEY=... go run .    # http://localhost:6969 , healthz at /healthz
# LAN access (needs root, user runs it):
sudo firewall-cmd --add-port=6969/tcp --permanent && sudo firewall-cmd --reload
```