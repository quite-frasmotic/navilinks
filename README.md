# navilinks

Link handlers for a self-hosted Navidrome, aimed at Discord. One Go binary, two modules:

- **fxdrome** (port 3000) gives Navidrome share links a Discord embed with cover art and a player:
  `navidrome.example.com/share/AbC123` → `fxdrome.example.com/share/AbC123`.
  People are redirected to the real share. `?direct` forces that; `?t=N` picks an album track.
- **grabsong** (port 3001) turns song links into Navidrome shares. If Navidrome lacks the song, it
  is downloaded with [Sockseek](https://github.com/fiso64/sockseek). The embed shows the progress.

| Source | Links | On grabsong |
|---|---|---|
| Apple Music | songs, albums with `?i=` | `grabsong.example.com/us/song/x/1798345540` |
| Spotify | tracks | `grabsong.example.com/track/<id>` |
| YouTube, YouTube Music | videos, albums, playlists | `grabsong.example.com/watch?v=<id>` |
| Bandcamp | tracks, albums | `grabsong.example.com/artist.bandcamp.com/album/x` |

## Deploying

```sh
cp .env.example .env        # fill in
set -a; . ./.env; set +a
mkdir -p "$DOCKER_DATA_DIR/navilinks/quarantine" "$GRABBED_DIR"
sudo chown -R "$PUID:$PGID" "$DOCKER_DATA_DIR/navilinks" "$GRABBED_DIR"
docker compose pull && docker compose up -d
```

- **Network:** share a Docker network with Navidrome, Sockseek and the reverse proxy
  (`networks:` in `compose.yaml`).
- **Sockseek:** needs 4.0.0-beta.4 or later. Create a key with `sockseek auth keys create navilinks`
  and mount `$DOCKER_DATA_DIR/navilinks/quarantine` at `/quarantine` in its container.
- **User:** run Sockseek as the same user as navilinks, or in a group that can write its files.
- **HTTPS:** Discord must be able to reach both hosts from the internet.
- **Navidrome:** do not point `ND_SHAREURL` at fxdrome; it does not serve the player's audio.

Traefik labels, one router per port:

```yaml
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

Check with `curl -A Discordbot https://fxdrome.example.com/share/<id>`.

CI publishes `ghcr.io/quite-frasmotic/navilinks` as `latest` and `sha-<short>` on every push to
`master`, and rebuilds it weekly for a new `yt-dlp`.

## How downloads work

- **Quarantine:** Sockseek saves outside the library. grabsong checks each file's path, type, size,
  streams and length before moving it in. It never overwrites library files.
- **Albums:** missing tracks go to `<Artist> - <Album>/<NN> - <Title>.<ext>`. They get matching
  tags, so Navidrome shows one album; WAV and AIFF become FLAC.
- **YouTube fallback:** songs from YouTube links that Soulseek lacks are downloaded with `yt-dlp`.
- **YouTube cookies:** if YouTube asks to "confirm you're not a bot", set `YOUTUBE_COOKIES` to a
  [cookies export](https://github.com/yt-dlp/yt-dlp/wiki/Extractors#exporting-youtube-cookies).
  Use a spare account, as YouTube may block it.

Album tags and the YouTube fallback need the quarantine.

## Configuration

Set in `.env`; `.env.example` has the usual setup. Invalid settings stop start-up.

| Variable | Default | |
|---|---|---|
| `MODULES` | both | `fxdrome`, `grabsong` |
| `NAVIDROME_URL`, `NAVIDROME_PUBLIC_URL` | required | Internal and public address |
| `NAVIDROME_USER`, `NAVIDROME_PASSWORD` | for grabsong | Owns the shares |
| `FXDROME_PUBLIC_URL`, `GRABSONG_PUBLIC_URL` | from headers | Set both: clients can fake headers |
| `SITE_NAME`, `THEME_COLOR` | `Navidrome`, `#5b5fd5` | Embed branding |
| `EMBED_MODE` | `audio` | `audio`, `video` (MP4), `audio-video`, `image` |
| `FXDROME_PREWARM` | `false` | Encode new shares in advance (video mode) |
| `VIDEO_SIZE`, `AUDIO_BITRATE` | `640`, `128k` | Video output |
| `MAX_DURATION_S`, `MAX_VIDEO_MB` | `600`, `10` | Video limits |
| `FFMPEG_JOBS`, `CACHE_TTL_HOURS` | `2`, `168` | Parallel encodes, MP4 cache lifetime |
| `GRABSONG_API_KEY` | unset | The API is off without it |
| `GRABSONG_REDIRECT_TO_FXDROME` | `false` | Use fxdrome's embed once shared |
| `START_ON_HUMAN_VISIT` | `false` | Let browsers start downloads too |
| `MAX_NEW_JOBS_PER_HOUR` | `30` | An album is one job |
| `SOCKSEEK_URL`, `SOCKSEEK_API_KEY` | `http://sockseek:5030`, unset | Daemon |
| `SOCKSEEK_PROFILE` | unset | Profile in `sockseek.conf` to apply |
| `SOCKSEEK_OUTPUT_DIR` | unset | Quarantine, as Sockseek sees it |
| `GRABSONG_QUARANTINE_DIR` | unset | Quarantine, as navilinks sees it |
| `GRABSONG_LIBRARY_DIR` | unset | Where checked files go |
| `ALLOWED_EXTENSIONS`, `MAX_FILE_MB` | audio types, `500` | Quarantine limits |
| `DURATION_TOLERANCE_S` | `8` | Allowed difference in song length |
| `YOUTUBE_FALLBACK`, `YOUTUBE_COOKIES` | `true`, unset | See above |
| `DOWNLOAD_TIMEOUT_S`, `SCAN_TIMEOUT_S` | `600`, `180` | |
| `RETRY_AFTER_S` | `300` | Wait before a link retries a failed job |

Ports, data folders, polling and test URLs are set in each module's `Configure` function.

## API

Send `Authorization: Bearer <GRABSONG_API_KEY>`.

- `POST /api/grab` with `{"url": "..."}`. `?wait=N` waits up to 120 s; `?retry=1` retries now.
- `GET /api/jobs/<id>`, or `GET /api/jobs` for the latest 25.

Jobs have `state`, `message`, `track`, `shareUrl`, `error` and, for albums, `tracks`.

For an Apple Shortcut, accept URLs from the share sheet, POST the **Shortcut Input** as `url` to
`/api/grab?wait=45`, then show `message` as a notification.

## Development

Needs Go 1.27 and ffmpeg. The mocks need no accounts; their API key is `dev`.

```sh
go run ./dev       # mocks, fxdrome on :3001, grabsong on :3002
go test ./...      # add -race for the race detector
curl -A Discordbot http://localhost:3001/share/demo1
curl -A Discordbot http://localhost:3002/us/song/x/222222222
docker compose -f dev/compose.yaml run --rm --build test    # all tests in Linux
```

More links to try are in `internal/mocks/seed.go`.

## Limitations

- Anyone who knows the grabsong host can fake Discord's User-Agent and use up the hourly job limit.
- Albums have at most 100 tracks. Spotify albums and Bandcamp's custom domains do not work.
- Library matching ignores "(feat. …)", "Remaster" and accents, so another edition can match.
- Discord caches embeds, so they can be out of date; the link itself is always current.
- Navidrome's share page, the music sites' pages and Sockseek's API are unofficial or experimental,
  and may change.
