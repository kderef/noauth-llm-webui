# Simple LLM Interface
> A simple LLM web interface like ChatGPT, but without all the hassle

No login or authentication; LAN-only web server on `0.0.0.0:6969`. Conversations are stored per client, identified client-side. Proxies the Radiance OpenAI-compatible endpoint at http://localhost:8000/v1. The API key stays server-side and comes from the `API_KEY` environment variable (or a git-excluded `.env` file), which is required. Copy the template and fill in your key:

```sh
cp .env.example .env   # then edit .env with API_KEY=...
go run .
```

Real environment variables take precedence over values from `.env`, so `API_KEY=... go run .` still works.

### Web search
The model can search the web before it answers. The Search button below the message box turns this off; it is on again after every page load. Results come from a local [SearXNG](https://docs.searxng.org/) container, reachable only from this machine. Without it, chats still work, but the model can't look things up.

```sh
docker compose up -d                          # start, on 127.0.0.1:8888
docker compose pull && docker compose up -d   # update, if results dry up
```

### Project goals
- [x] Reachable within my network through port 6969
- [x] Web interface with a chat bar, model selection, thinking menu, and file uploading
- [x] Query the Radiance OpenAI API endpoint at http://localhost:8000/v1
- [x] Inline markdown, code block, and think block support
- [x] Mobile browser support
- [x] Web search

