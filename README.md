# navilinks

Link handlers for a self-hosted Navidrome, aimed at Discord embeds. Two modules, run by one Node
process in one container, each on its own port and hostname:

| Module | Host | Port | Purpose |
|---|---|---|---|
| [fxdrome](fxdrome.md) | fxdrome.example.com | 3000 | Discord-friendly embeds (with inline player) for Navidrome share links |
| [grabsong](grabsong.md) | grabsong.example.com | 3001 | Apple Music / Spotify song links that download into Navidrome via Sockseek and turn into shares |

Spotify lookups go through `spotapi`, a separate Python container (the SpotAPI library is Python-only).

## Layout

```
server.js        entry point: reads MODULES, validates config, starts the modules; --healthcheck
lib.js           shared code: bot detection, HTML escaping, Subsonic auth, HTTP helpers
fxdrome.js       fxdrome module          fxdrome.md    its documentation
grabsong.js      grabsong module         grabsong.md   its documentation
spotapi/         Python sidecar for Spotify metadata
Dockerfile       node:22-alpine + ffmpeg, runs server.js
compose.yaml     navilinks + spotapi (no reverse-proxy labels; see below)
dev/             mocks.js (fake upstreams), run.js, compose.yaml
tests/           node:test suites, unittest for spotapi/resolver.py
```

Still zero npm dependencies and no build step. `package.json` only holds scripts.

## Deploying

```sh
cp .env.example .env        # fill in
docker compose up -d --build
```

The `navilinks` container runs as `${PUID}:${PGID}` from `.env` (default `1000:1000`). That user
must be able to write `${DOCKER_DATA_DIR}/navilinks` and `GRABBED_DIR`, and delete files Sockseek
writes into the quarantine: run Sockseek as the same user, or share a group and make the folders
group-writable. If a folder is not writable, grabsong stops at start-up and says which one.

Before the first start, set up the quarantine (details in [grabsong.md](grabsong.md#quarantine)):

```sh
set -a; . ./.env; set +a    # load the values from .env
mkdir -p "$DOCKER_DATA_DIR/navilinks/quarantine" "$GRABBED_DIR"
sudo chown -R "${PUID:-1000}:${PGID:-1000}" "$DOCKER_DATA_DIR/navilinks" "$GRABBED_DIR"
```

and in Sockseek's compose file, mount `$DOCKER_DATA_DIR/navilinks/quarantine` at `/quarantine`
(the `SOCKSEEK_OUTPUT_DIR` in `compose.yaml`). That folder must not be inside the Navidrome library.

`MODULES=fxdrome` or `MODULES=grabsong` runs only one module. A configuration error in either module
stops the whole process at start-up, with every error listed. A crash in one module takes the other
down too; `restart: unless-stopped` brings both back.

### Reverse proxy (Traefik)

`compose.yaml` has no labels; add your own. One container serves two hosts on two ports, so each
router names its service explicitly (without `.service=`, Traefik cannot tell which port a router uses).
Recommended, matching the entrypoint/certresolver names used on the VM:

```yaml
services:
  navilinks:
    labels:
      - traefik.enable=true
      - traefik.http.routers.fxdrome.rule=Host(`${FXDROME_HOSTNAME?}`)
      - traefik.http.routers.fxdrome.entrypoints=websecure
      - traefik.http.routers.fxdrome.tls.certresolver=letsencrypt
      - traefik.http.routers.fxdrome.service=fxdrome
      - traefik.http.services.fxdrome.loadbalancer.server.port=3000
      - traefik.http.routers.grabsong.rule=Host(`${GRABSONG_HOSTNAME?}`)
      - traefik.http.routers.grabsong.entrypoints=websecure
      - traefik.http.routers.grabsong.tls.certresolver=letsencrypt
      - traefik.http.routers.grabsong.service=grabsong
      - traefik.http.services.grabsong.loadbalancer.server.port=3001
```

Both hosts must be reachable over HTTPS from the internet (Discord fetches them directly). Do not
route anything to spotapi or Sockseek.

### Migrating from the separate fxdrome/grabsong containers

1. Stop the old containers, before pulling this version (the old folders no longer exist in it, but
   these commands work from any directory):
   `docker compose -p fxdrome down && docker compose -p grabsong down`.
   This also removes `grabsong-spotapi`, which the new compose file recreates.
2. Rename variables in your `.env` (table below) and add `GRABBED_DIR`, `PUID`, `PGID`
   (see `.env.example`). Set up the quarantine as described above; Sockseek's output moves from
   `/navidrome/grabbed` to `/quarantine`.
3. Move the data under the single mount point `${DOCKER_DATA_DIR}/navilinks` (mounted at `/data`).
   The container runs as `$PUID:$PGID` (default 1000:1000), which must own it:

   ```sh
   D=/path/to/docker/data
   mkdir -p "$D/navilinks"
   mv "$D/fxdrome" "$D/navilinks/fxdrome"      # MP4 cache (optional: it rebuilds itself)
   mv "$D/grabsong" "$D/navilinks/grabsong"    # jobs.json
   sudo chown -R "${PUID:-1000}:${PGID:-1000}" "$D/navilinks"
   ```
4. Add the reverse-proxy labels (above), then `docker compose up -d --build` here.
5. The containers are now `navilinks` and `navilinks-spotapi`, on the network `navilinks_default`.
   Traefik, Navidrome and Sockseek must share a network with `navilinks`, as before; re-attach them if they were connected to the old `fxdrome_default` /
   `grabsong_default` networks. Check with `docker network inspect`.

| Old | New |
|---|---|
| fxdrome `NAVIDROME_INTERNAL_URL` | `NAVIDROME_URL` (shared) |
| fxdrome `EMBED_PUBLIC_URL` | `FXDROME_PUBLIC_URL` |
| grabsong `EMBED_PUBLIC_URL` | `GRABSONG_PUBLIC_URL` |
| fxdrome `NAVIDROME_USER`/`PASSWORD` present → prewarm | `FXDROME_PREWARM=true` (credentials are shared) |
| fxdrome `WARM_WAIT_MS` | `FXDROME_WARM_WAIT_MS` |
| grabsong `WARM_WAIT_MS` | `GRABSONG_WARM_WAIT_MS` |
| fxdrome `CACHE_DIR` (`/data/cache`) | `FXDROME_CACHE_DIR` (`/data/fxdrome`) |
| grabsong `DATA_DIR` (`/data`) | `GRABSONG_DATA_DIR` (`/data/grabsong`) |
| grabsong `API_KEY` | `GRABSONG_API_KEY` |
| grabsong `FXDROME_URL` | `GRABSONG_REDIRECT_TO_FXDROME=true` + `FXDROME_PUBLIC_URL` |
| `PORT` | `FXDROME_PORT` (3000), `GRABSONG_PORT` (3001) |

Everything else keeps its name.

## Local development

`dev/mocks.js` fakes Navidrome, Sockseek, iTunes Lookup and spotapi (seed data in `SEED`). The fakes
follow the shapes the code parses; they are not recordings of the real services.

```sh
npm run dev                 # node --watch server.js + mocks; ffmpeg on PATH for video mode
npm run dev:docker          # same, built from the Dockerfile
curl -A Discordbot http://localhost:3001/share/demo1
curl -A Discordbot http://localhost:3002/us/song/fresh-download/222222222
curl -H 'Authorization: Bearer dev' http://localhost:3002/api/jobs
```

fxdrome is on :3001, grabsong on :3002, mock Navidrome on :4533. `EMBED_MODE=audio npm run dev`
switches the fxdrome mode. Seeded shares: `demo1`, `nocover`, `album` (12 tracks), `expired` (410).
Seeded Apple IDs: `111111111` (in the library), `222222222` (downloads, appears after a scan),
`333333333` (Sockseek finds nothing).

## Tests

```sh
npm test                    # node --test + python unittest
npm run test:docker         # same, in node:22-alpine with ffmpeg
npm run check               # syntax only
```

The module tests start `server.js` with one module enabled against in-process mocks and test it over
HTTP. fxdrome video tests are skipped without ffmpeg. Nothing has been tested against real Discord,
Navidrome, Sockseek, Apple or Spotify.

## Security

- Soulseek downloads land in a quarantine folder and only reach the library after a type, ffprobe
  and length check ([grabsong.md](grabsong.md#quarantine)).
- Share IDs, track tokens, Apple/Spotify IDs and country codes are checked with strict regexes before
  they reach a URL or ffmpeg; ffmpeg is spawned without a shell; all HTML output is escaped.
- Bot detection is by User-Agent, which anyone can fake. Anyone who knows the grabsong hostname can start
  downloads. `MAX_NEW_JOBS_PER_HOUR` is one budget shared with the API, so faked bot requests can use it
  up and block the Apple Shortcut until it frees. Anyone with a share ID can trigger fxdrome encodes
  (one per track via `?t`).
- Set `FXDROME_PUBLIC_URL` and `GRABSONG_PUBLIC_URL`. When unset, the public URL comes from the
  `X-Forwarded-Host`/`Host` header, which a client controls.
