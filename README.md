# navilinks

Link handlers for a self-hosted Navidrome, aimed at Discord. One Go process in one container,
two modules on their own ports and hostnames:

- **fxdrome** (port 3000): embeds for Navidrome share links. Swap the host,
  `https://navidrome.example.com/share/AbC123` → `https://fxdrome.example.com/share/AbC123`, and
  Discord shows title, artist, album, cover art and (depending on the mode) a player. People who open
  the link are redirected to the real share; `?direct` forces that, `?t=N` picks track N of an album.
- **grabsong** (port 3001): song links that end up in your library. Put its host in front of a
  Bandcamp track or album link, `https://artist.bandcamp.com/album/x` →
  `https://grabsong.example.com/artist.bandcamp.com/album/x`, or swap the host of an Apple Music
  song, Spotify track, or YouTube / YouTube Music video, album or playlist link,
  `https://music.apple.com/us/song/x/1798345540` →
  `https://grabsong.example.com/us/song/x/1798345540`. When Discord unfurls it, grabsong looks the
  song up, checks Navidrome, otherwise downloads it with the Sockseek daemon, waits for Navidrome to
  scan it and creates a share. The embed shows how far it got (green: OK so far, red: failed); the
  link itself redirects to the share once it exists. An HTTP API does the same for Apple Shortcuts.

Spotify metadata comes from Spotify's public embed page (`internal/spotgo`, no API key). It gives
title, artists, year, length and cover, but no album name. Bandcamp metadata comes from the data
embedded in its public pages (`internal/bandcamp`), YouTube metadata from its watch pages and
YouTube Music's playlist pages (`internal/youtube`). The audio comes from
Soulseek; for YouTube links, what Soulseek does not have is taken from YouTube.

**YouTube.** `/watch?v=`, `/shorts/`, `youtu.be`, `/playlist?list=` and YouTube Music's
`/browse/MPREb_…` album links work. Labels' uploads ("Artist - Topic", most of YouTube Music) name
artist, title, album and length exactly, and so do album pages. For other videos artist and title are
worked out from the video title and channel, and the length is not compared, as music videos are often
longer than the song. A video link inside a playlist means just that video.

**YouTube fallback.** When Soulseek has no usable file for a song from a YouTube link, grabsong downloads
the video's audio with `yt-dlp` (Opus, as YouTube has it, about 130 kbit/s). It goes through the same
checks as any other file. For album tracks that YouTube lists as a music video, the song itself is looked
up on YouTube Music first. Problems with Sockseek itself do not trigger the fallback. It needs the
quarantine; `YOUTUBE_FALLBACK=false` turns it off. YouTube changes often, so the image is rebuilt every
week with the newest `yt-dlp`: if downloads start failing, pull `:latest`.

If YouTube asks the server to "confirm you're not a bot", give `yt-dlp` the cookies of a YouTube session
with `YOUTUBE_COOKIES`: a cookies file in Netscape format, exported as the
[yt-dlp wiki](https://github.com/yt-dlp/yt-dlp/wiki/Extractors#exporting-youtube-cookies) describes
(from a private window you then close, so YouTube does not rotate them). Use a spare account: YouTube
may block accounts used this way. The file is read for every download and never changed, so it can
be replaced without a restart.

**Albums.** For a Bandcamp album, YouTube Music album or YouTube playlist, each track Navidrome does
not have yet is downloaded separately (three at a time) and saved as
`<Artist> - <Album>/<NN> - <Title>.<ext>` (`Various Artists - <Playlist>/…` for mixed playlists).
Tracks already on that album in the library stay where they are. One share covers the whole album. If some tracks
fail, the rest are shared and the embed says how many are there; the API's `retry=1` tries the missing
ones again. Without the quarantine, the subfolder needs `SOCKSEEK_OUTPUT_DIR` and Sockseek picks the
file names.

So that Navidrome shows one album, grabsong rewrites the tags of album tracks: title, artist, album,
album artist, track number and date come from the link, genre, composer, lyrics, track gain and cover
art stay, and everything else is dropped. If Navidrome already has the album, the new tracks get that
album's artist, date and MusicBrainz ID and join it. The audio is not re-encoded, but WAV and AIFF
become FLAC, and raw AAC goes into an M4A file. A playlist becomes an album under the playlist's name.
This needs the quarantine and Navidrome's default `PID.Album`.

## Deploying

```sh
cp .env.example .env        # fill in
docker compose pull && docker compose up -d
```

Images are built by GitHub Actions on every push to `master` (tests first), for amd64 and arm64:
`ghcr.io/quite-frasmotic/navilinks`. `latest` is `master`; each build is also tagged `sha-<short>`,
and `v*` git tags get a version tag. Pull requests into `master` run the tests only. New GitHub packages are
private: make it public in its package settings, or log the VM in once with a token that has
`read:packages` (`echo <token> | docker login ghcr.io -u quite-frasmotic --password-stdin`).

**Networks.** `navilinks` must share a Docker network with Traefik, Navidrome (`navidrome:4533`) and
Sockseek (`sockseek:5030`). Add those networks to `compose.yaml` (`networks:` with `external: true`).

**Sockseek.** Needs 4.0.0-beta.4 or later (checked with 4.0.0-beta.9); 3.x and earlier 4.0 builds have a
different API. The daemon requires sign-in: create a key in its WebUI under **System → API**, or with
`sockseek auth keys create navilinks` while the daemon is stopped, and put it in `SOCKSEEK_API_KEY`.
A daemon run with `--no-auth` needs no key, but must then not be reachable from outside the Docker network.

**Folders and user.** The container runs as `$PUID:$PGID` (default 1000:1000) and needs to write
`$DOCKER_DATA_DIR/navilinks` (MP4 cache, `jobs.json`, quarantine) and `$GRABBED_DIR` (a folder inside
the Navidrome library). It also deletes files Sockseek writes, so run Sockseek as the same user or share
a group with group-writable folders (its Docker image defaults to user 1654). grabsong refuses to start
if a folder is not writable.

```sh
set -a; . ./.env; set +a
mkdir -p "$DOCKER_DATA_DIR/navilinks/quarantine" "$GRABBED_DIR"
sudo chown -R "${PUID:-1000}:${PGID:-1000}" "$DOCKER_DATA_DIR/navilinks" "$GRABBED_DIR"
```

**Quarantine.** Sockseek writes to a folder Navidrome does not scan: mount
`$DOCKER_DATA_DIR/navilinks/quarantine` at `/quarantine` in Sockseek's compose file. grabsong checks
each download before moving it into `$GRABBED_DIR`: the path stays inside the quarantine (no `..`,
no symlinks); the extension is in `ALLOWED_EXTENSIONS` and the size under `MAX_FILE_MB`; `ffprobe` reads
it with the format forced from the extension and file access only (so a playlist renamed to `.mp3`
cannot make it open other files); exactly one audio stream (plus optional cover art); length within
`DURATION_TOLERANCE_S` of the song. Rejected files are deleted and the job fails with the reason.
Existing library files are never overwritten. This does not catch files crafted to exploit bugs in
Navidrome's or ffmpeg's parsers; keeping those updated is the defence there.

**Sockseek profile** (recommended), so wrong file types and lengths are not downloaded at all. In
`sockseek.conf`, then set `SOCKSEEK_PROFILE=navilinks` in `.env`:

```ini
[navilinks]
format = flac,mp3,m4a,ogg,opus,wav,aiff,wv
length-tol = 8
```

(`format` and `length-tol` are Sockseek 4.0 options; check with `sockseek --profile help`.)

**Traefik.** One container serves two hosts on two ports, so each router names its service:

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

Both hosts must be reachable over HTTPS from the internet; Discord fetches them directly. Do not set
Navidrome's `ND_SHAREURL` to fxdrome: Navidrome also uses it for the share player's audio and cover
URLs, which fxdrome does not serve.

Check: `curl -A Discordbot https://fxdrome.example.com/share/<id>` and
`curl -A Discordbot https://grabsong.example.com/us/song/x/<apple track id>` and
`curl -A Discordbot https://grabsong.example.com/<artist>.bandcamp.com/album/<album>`.

## Configuration

Set in `.env`, which `compose.yaml` passes to the container whole. `MODULES=fxdrome` or `grabsong`
runs one module; a configuration error stops start-up with every error listed.

| Variable | Default | |
|---|---|---|
| `NAVIDROME_URL` | required | Navidrome on the Docker network (include any `ND_BASEURL` path) |
| `NAVIDROME_PUBLIC_URL` | required | Navidrome's public URL, for links |
| `NAVIDROME_USER`, `NAVIDROME_PASSWORD` | required for grabsong | Subsonic account; shares are owned by it. `startScan` may need an admin |
| `FXDROME_PUBLIC_URL`, `GRABSONG_PUBLIC_URL` | from headers | Set both; otherwise taken from `X-Forwarded-Host`, which clients control |
| `EMBED_MODE` | `audio` | `audio`: `og:audio` on Navidrome's stream. `audio-video`: also as `og:video`. `video`: MP4 of cover + audio (ffmpeg). `image`: no player. Which ones Discord plays is untested |
| `FXDROME_PREWARM` | `false` | Video mode: poll `getShares` and encode new shares before they are posted |
| `VIDEO_SIZE`, `AUDIO_BITRATE` | `640`, `128k` | Video output |
| `MAX_DURATION_S`, `MAX_VIDEO_MB` | `600`, `10` | Longer tracks are cut; larger videos fall back to no player |
| `FFMPEG_JOBS`, `CACHE_TTL_HOURS` | `2`, `168` | Concurrent encodes; cached MP4 lifetime |
| `SITE_NAME`, `THEME_COLOR` | `Navidrome`, `#5b5fd5` | Embed branding |
| `GRABSONG_API_KEY` | unset | API disabled without it (`openssl rand -hex 32`) |
| `SOCKSEEK_URL`, `SOCKSEEK_PROFILE` | `http://sockseek:5030`, unset | Daemon address; profile to apply |
| `SOCKSEEK_API_KEY` | unset | Key for the daemon; needed unless it runs with `--no-auth` |
| `SOCKSEEK_OUTPUT_DIR` | unset | The quarantine as Sockseek sees it |
| `GRABSONG_QUARANTINE_DIR`, `GRABSONG_LIBRARY_DIR` | unset | The quarantine and the library folder as navilinks sees them. Unset: no checks, downloads go straight to the library |
| `ALLOWED_EXTENSIONS`, `MAX_FILE_MB` | audio types, `500` | Quarantine limits |
| `DURATION_TOLERANCE_S` | `8` | Library matching and the quarantine length check |
| `MAX_NEW_JOBS_PER_HOUR` | `30` | Cap on new jobs (shared by links and the API). An album is one job, of up to 100 tracks |
| `START_ON_HUMAN_VISIT` | `false` | Let browsers start downloads, not only link unfurlers |
| `GRABSONG_REDIRECT_TO_FXDROME` | `false` | Once shared, send Discord's bot to fxdrome for the player embed |
| `DOWNLOAD_TIMEOUT_S`, `SCAN_TIMEOUT_S`, `RETRY_AFTER_S` | `600`, `180`, `300` | Job timing |
| `SPOTIFY_URL` | `https://open.spotify.com` | Where the embed page is read (for tests) |
| `YOUTUBE_FALLBACK` | `true` | Take songs from YouTube links that Soulseek does not have from YouTube. Needs the quarantine |
| `YOUTUBE_COOKIES` | | Path of a YouTube cookies file (Netscape format) for `yt-dlp`, inside the container |
| `BANDCAMP_URL` | `https://{artist}.bandcamp.com` | Where Bandcamp pages are read (for tests) |
| `YOUTUBE_URL` | `https://www.youtube.com` | Where YouTube pages are read (for tests) |
| `YOUTUBE_MUSIC_URL` | `https://music.youtube.com` | Where YouTube playlists and albums are read (for tests) |

## HTTP API and Apple Shortcut

All endpoints need `Authorization: Bearer <GRABSONG_API_KEY>` (or `X-API-Key`). Bodies up to 8 KiB.

- `POST /api/grab` with JSON `{"url": "..."}`, a form field `url`, or the URL as plain text.
  `?wait=N` waits up to N seconds (max 120) for the result; `?retry=1` retries a failed job now.
- `GET /api/jobs/<id>` (e.g. `apple-1798345540`), `GET /api/jobs` (the 25 most recent).

Answers have `state`, a ready-to-show `message` (`✅ Artist — Title is in your library: <link>`),
`track`, `shareUrl` and `error`; albums also have `tracks`, with `inLibrary` and `error` for each.

Shortcut: turn on **Show in Share Sheet** (URLs). **Get Contents of URL**:
`https://grabsong.example.com/api/grab?wait=45`, POST, header `Authorization: Bearer <key>`, JSON body
with a field `url` = **Shortcut Input**. Then **Get Dictionary Value** `message` and **Show
Notification**. Untested on a device; if it times out, use `wait=0` and the song continues in the
background.

## Development

Needs Go 1.27 (`brew install go`) and ffmpeg. `internal/mocks` fakes Navidrome, Sockseek, iTunes,
Spotify's embed page, Bandcamp and YouTube (seed data in `internal/mocks/seed.go`).

```sh
go run ./dev                                    # mocks + navilinks on :3001 (fxdrome), :3002 (grabsong)
docker compose -f dev/compose.yaml up --build   # the same in Docker
curl -A Discordbot http://localhost:3001/share/demo1
curl -A Discordbot http://localhost:3002/us/song/x/222222222
curl -A Discordbot http://localhost:3002/mockingbirds.bandcamp.com/album/fixtures
go test ./...                                   # unit tests + HTTP suite (tests/); -race works too
docker compose -f dev/compose.yaml run --rm --build test   # everything, in Linux
```

Seeded: shares `demo1`, `nocover`, `album`, `expired`; Apple IDs `111111111` (in the library),
`222222222` (downloads), `333333333` (not found); Bandcamp `mockingbirds/album/fixtures` (one track of
each kind) and `mockingbirds/track/new-single`; YouTube `mockvideo01`, `mockvideo02`, playlist
`PLmockplaylist` and album `OLAK5uy_mockalbum`. API key `dev`.

## Security and limitations

- Input that reaches a URL or ffmpeg (share IDs, track tokens, Apple/Spotify IDs) is checked with
  strict patterns; ffmpeg runs without a shell; all HTML is escaped.
- Link unfurlers are recognised by User-Agent, which anyone can fake: anyone who knows the grabsong
  host can start downloads and use up the hourly cap (which also blocks the API until it frees).
  Anyone with a share ID can trigger fxdrome encodes.
- Albums only from Bandcamp and YouTube; Apple album links work only with `?i=<trackId>`,
  Spotify albums not at all.
- YouTube playlists and albums can have at most 100 tracks. Videos with unusual titles can be
  searched under the wrong artist or title. YouTube may refuse lookups from server addresses; single videos then fall back
  to its oEmbed API (title and channel only), playlists fail.
- Bandcamp artists with their own domain do not work, even through their `bandcamp.com` address when it
  redirects there: grabsong does not follow redirects to other hosts.
- Without the quarantine, album tracks keep the tags of the Soulseek users they come from, and Navidrome
  may show one album as several.
- Library matching ignores "(feat. …)" and " - Remaster" suffixes and accents, and compares artist
  words and length, so another edition can count as a match (or be missed and downloaded again).
- Discord caches embeds: the embed shows the state when it was fetched; the link shows the live state.
- Depends on unofficial or experimental interfaces: Navidrome's share page markup, Spotify's embed page
  (`internal/spotgo`), the data in Bandcamp's and YouTube's pages (`internal/bandcamp`,
  `internal/youtube`), Sockseek's daemon API.
- Nothing has been tested against real Discord, Navidrome, Sockseek, Apple or Spotify; all testing
  used the mocks. The exceptions: Bandcamp and YouTube pages were read from the real sites, and
  downloads were run through a real Sockseek 4.0.0-beta.9 daemon in its mock-files mode (no Soulseek connection).
