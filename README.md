# Simple LLM Interface
> A simple LLM web interface like ChatGPT, but without all the hassle

No login or authentication; LAN-only web server on `0.0.0.0:6969`. Conversations are stored per client, identified client-side. Proxies the Radiance OpenAI-compatible endpoint at http://localhost:8000/v1. The API key stays server-side and comes from the `API_KEY` environment variable (or a git-excluded `.env` file), which is required. Copy the template and fill in your key:

```sh
cp .env.example .env    # then edit .env with API_KEY=...
mkdir -p data           # chats are stored here
docker compose up -d --build
```

Then open `http://<this computer>:6969`. It starts again by itself after a reboot, together with the search service.

```sh
docker compose logs -f app                             # see what it is doing
docker compose down                                    # stop; chats are kept
docker compose pull && docker compose up -d --build    # update
```

In Docker the AI server is expected on the same computer, port 8000; set `API_BASE_URL` in `.env` if it runs elsewhere. If your user id is not 1000 (`id -u`), also set `APP_UID` and `APP_GID`.

There is no login, so don't forward the port on your router.

### HTTPS
Optional, and needs a domain. The app stays reachable only on your own network: a public DNS name points to this computer's home address, and a [Caddy](https://caddyserver.com) container gets a Let's Encrypt certificate and renews it.

1. Give this computer a fixed address in your router.
2. Sign in at [duckdns.org](https://www.duckdns.org) and add a name. It is only used to prove to Let's Encrypt that the domain is yours.
3. Add two DNS records to your domain:

   | Type | Name | Content |
   |---|---|---|
   | `A` | `chat` | this computer's home address |
   | `CNAME` | `_acme-challenge.chat` | `<your name>.duckdns.org` |
4. Fill in the HTTPS settings in `.env` (see `.env.example`) and run `docker compose up -d --build`.

If it doesn't work, look at `docker compose logs caddy`. Keep the DuckDNS token private: whoever has it can get a certificate for the same name.

### On a Synology NAS
For a NAS with a 64-bit ARM processor and Container Manager, such as the DS223, while the AI server stays on another computer. Give that computer a fixed address in your router.

1. On that computer, run `./nas/build.sh`. It builds the images and packs them in `nas/images.tar.gz`.
2. Run `cp nas/.env.example nas/.env` and fill it in. `id` on the NAS (over SSH) shows the numbers for `APP_UID` and `APP_GID`.
3. Copy the `nas` folder to the NAS, including the hidden `.env`, and create a folder `data` in it. To keep existing chats, stop the old app first and copy the contents of its `data`. The user from step 2 must own `data` and everything in it.
4. On the NAS, in that folder:

   ```sh
   sudo docker load -i images.tar.gz
   sudo docker compose up -d    # older versions: docker-compose
   ```

To update, repeat steps 1 and 4 with the new files, or let `./nas/deploy.sh` do it all: it tests, builds, copies and restarts over SSH, and asks for your NAS password once. It expects the NAS as `nas` in `~/.ssh/config`, an SSH key, and the folder `/volume1/docker/simple-llm-interface` with `data` in it (`NAS_HOST` and `NAS_DIR` change these). `nas/.env` replaces the one on the NAS, so change settings only on this computer.

With `WAKE_MAC` in `nas/.env`, sending a message wakes the AI computer when it sleeps; opening the page doesn't. It needs Wake-on-LAN on that computer and the NAS on the same network. The page has to have reached the AI server once before, because it then shows the model list from last time.

#### An address without a port
DSM uses ports 80 and 443 itself, but can pass one name on to the app. This needs the `HTTPS_*` and `DUCKDNS_*` settings and `COMPOSE_PROFILES=https` in `nas/.env`, so that Caddy gets the certificate.

1. In Control Panel > Security > Certificate, import Caddy's certificate and key once. They are in the volume `simple-llm-interface_caddy-data`, under `caddy/certificates`.
2. In Control Panel > Login Portal > Advanced > Reverse Proxy, add two rules with your domain as the source hostname: HTTPS port 443 to `http://localhost:6969`, with timeouts of 600 seconds, and HTTP port 80 to `http://localhost:8080`.
3. In Security > Certificate > Settings, choose the imported certificate for your domain.
4. To pass on renewed certificates, copy `nas/renew-certificate.sh` with your domain filled in:

   ```sh
   sed "s/^domain=.*/domain=$(sed -n 's/^HTTPS_DOMAIN=//p' nas/.env)/" nas/renew-certificate.sh | wl-copy
   ```

   Then in Control Panel > Task Scheduler, create a scheduled task with a user-defined script for the user `root`, daily, and paste it there. Let it email you when the script ends abnormally.

DSM itself stays reachable at the NAS's own address, on port 5000 or 5001.

### Keeping the AI computer awake
GNOME suspends a computer after a while without keyboard or mouse, also while it is answering someone else. On the computer with the AI server, `./keepawake/install.sh` installs a small service that prevents this during answers and for 15 minutes after. It needs Go and the `API_KEY` in `.env`, but no root. An open page alone doesn't keep the computer awake, and suspending by hand still works. It only works while you are logged in to GNOME (a locked screen is fine). To remove it, see the top of the script.

With a model loaded, the computer may not have enough free memory to go to sleep. If the AI server runs in Docker, add `KEEPAWAKE_CONTAINER=<container name>` to `~/.config/keepawake.env` and run the installer again: the service then stops that container just before every sleep and starts it after waking.

### Without Docker

```sh
docker compose up -d searxng   # web search only
go run .
```

Real environment variables take precedence over values from `.env`, so `API_KEY=... go run .` works too. Use either this or the container, not both: they share the port and the data folder.

### Files
Attach photos, PDFs, Word documents (.docx) and text files with the + button, by pasting, or by dropping them on the page. They are kept with the chat, so you can ask about them later, and are deleted with it. In long chats only the 4 newest images go to the model again; for an older one, send it again.

Of a PDF, the model gets the text, and scanned pages as images. The PDF itself stays on your device. Up to about 60,000 characters and 10 scanned pages are used; you see a message when something was left out. PDFs with a password can't be read. The model can't open links to PDFs yet.

Of a Word document, the model gets the text, with headings, list numbers, tables, footnotes and comments, and up to 10 pictures. The document itself stays on your device too. Charts, diagrams and old Windows pictures (EMF, WMF) can't be read, and you see a message when that happens. Text removed with Track Changes, hidden text, very small pictures and logos in the page header are left out without a message. The old .doc format doesn't work: save it as .docx first.

### Web search
The model can search the web and read pages before it answers, also when you paste a link. It can only open public pages, nothing on your home network. The Search button below the message box turns this off; it is on again after every page load. Results come from a local [SearXNG](https://docs.searxng.org/) container, reachable only from this machine. Without it, chats still work, but the model can't look things up.

If results dry up, update as shown above: search sites change often.

### Weather
Ask about the weather now or in the next 10 days. Set `WEATHER_HOME` in `.env` to your town (for example `Utrecht, NL`), so that "will it rain tomorrow?" works without naming a place. The data comes from [Open-Meteo](https://open-meteo.com/), which needs no account and only gets the place asked about. Like web search, it is off when the Search button is off.

### Public transport
Ask how to get somewhere, when the next bus leaves, or whether your train is late. This covers trains, buses, trams, metros and ferries in the Netherlands and much of Europe, with platforms, live delays and disruption notices where the companies share them. If you ask for a bus but the train is clearly better, or the other way round, it says so. Fares are not included. Set `TRANSIT_HOME` in `.env` to your street and town without the postcode (for example `Domplein 1 Utrecht`), or to your usual stop, so that you needn't name a starting point; otherwise the model asks for one. Like web search, it is off when the Search button is off.

The data comes from [Transitous](https://transitous.org/), a free community service, and [its sources](https://transitous.org/sources/). It gets the places and times you ask about, and the address of this project as contact. It allows only open-source, non-commercial use: if you publish a changed version, put your own project's address in `transitUserAgent` (`transit.go`).

### Calculator
The model uses a built-in calculator for sums, so amounts and percentages don't depend on its own arithmetic. It always works, also with Search off. Open the "Calculated" line above a reply to see what was worked out.

### Dates
Ask for the days until something, someone's exact age, a week number, when an invoice is due, or the time in another country. Like the calculator, this always works, also with Search off. Working days are Monday to Friday; public holidays are not taken off.

### Context ring
The ring beside the Send button (on phones: in the top bar) shows how much of the selected model's context the chat used at its last reply; click it for the numbers. It turns red from 80%. By then, a new chat is the better choice. It appears after the first reply.

### People online
The number at the bottom of the sidebar (on phones: in the top bar) shows how many people have the page open, you included. It counts browsers, so someone on both a phone and a laptop counts twice, and several tabs in one browser count once. Someone who leaves disappears within about two minutes.

### Project goals
- [x] Reachable within my network through port 6969
- [x] Web interface with a chat bar, model selection, thinking menu, and file uploading
- [x] Query the Radiance OpenAI API endpoint at http://localhost:8000/v1
- [x] Inline markdown, code block, and think block support
- [x] Mobile browser support
- [x] Web search
- [x] Calculator
- [x] Weather
- [x] Dates
- [x] Public transport
- [x] PDF uploads
- [x] Word document uploads
- [ ] Reading PDFs from links
- [x] Shows how full the model's context is
- [x] Runs as a Docker container


## License

[MIT](LICENSE). The libraries in `static/vendor/` keep their own licences.
