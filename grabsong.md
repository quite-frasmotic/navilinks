# grabsong

Turns Apple Music and Spotify song links into Navidrome library additions.

    https://music.apple.com/us/song/mary-jane-girls-all-night-long/1798345540
    https://grabsong.example.com/us/song/mary-jane-girls-all-night-long/1798345540

## What happens

1. Discord's unfurler requests the fixed link. grabsong reads the song's metadata (Apple's iTunes
   Lookup API; for Spotify, the SpotAPI service), then checks Navidrome for a matching song.
2. If it is not in the library, grabsong submits a song download to the Sockseek daemon
   (`POST /api/jobs/downloads/song`) and polls the job.
3. When the file is downloaded, grabsong asks Navidrome to scan, waits for the song to appear,
   and creates a share with the Subsonic `createShare` call.
4. The embed shows what stage was reached within `GRABSONG_WARM_WAIT_MS` (3.5 s): a green bar with a check
   mark for "OK so far", a red bar with a cross for a failure. Discord embeds cannot colour text,
   so the colour is the side bar (`theme-color`) and the emoji in the title.
5. Anyone opening the same link in a browser is redirected to the Navidrome share once it exists.
   Before that they see a status page that refreshes every 3 seconds. If the job has not been
   started, they are sent to the original Apple Music link.

Discord caches embeds, so the embed shows the state at the time of the fetch. It will not update
from "download started" to "done". The link itself always shows the live state.

If the song is already in Navidrome, the job goes straight to creating a share. With
`GRABSONG_REDIRECT_TO_FXDROME=true` (and `FXDROME_PUBLIC_URL`) set, Discord's bot is redirected to the fxdrome embed for that share, which includes the player.
Whether Discord follows that redirect for embeds is untested.

## Setup

1. **Sockseek daemon.** Run Sockseek in daemon mode, listening on all interfaces inside its container,
   for example `sockseek daemon --server-ip 0.0.0.0 -c /config`. It must be reachable from grabsong
   (default `http://sockseek:5030`) on a shared Docker network. Its API has no authentication in the
   OpenAPI spec: do not publish the port or route it through Traefik.
2. **Library path.** Set up the [quarantine](#quarantine): Sockseek writes to `SOCKSEEK_OUTPUT_DIR`,
   a folder outside the library; grabsong moves checked files into `GRABSONG_LIBRARY_DIR`.
   Filename formats, preferred formats and fallbacks come from the Sockseek config or profile.
3. **Navidrome account.** `NAVIDROME_USER` and `NAVIDROME_PASSWORD` are used for Subsonic calls
   (search, scan, createShare). The share is owned by this user. Sharing must be enabled in Navidrome
   (`ND_ENABLESHARING=true`). `startScan` may require an admin account; if scanning is automatic
   (file watcher or scheduled scan), it is not needed and failures are only logged.
4. **Environment.** Put these in the `.env` next to `compose.yaml` (see `.env.example`):

       NAVIDROME_USER=...
       NAVIDROME_PASSWORD=...
       GRABSONG_API_KEY=<output of: openssl rand -hex 32>

5. **Spotify lookups** use the `spotapi` service in `compose.yaml`, built from `./spotapi`. It wraps the
   SpotAPI library, which reads Spotify's web-player endpoints without an API key or Premium account.
   It needs outbound internet access only and publishes no ports. Its first lookup after start-up is
   slow while SpotAPI discovers the current queries, so the service does a warm-up request at boot.
6. DNS record for `grabsong.example.com`, then `docker compose up -d --build` (see the [README](README.md)).
7. Check: `curl -A Discordbot https://grabsong.example.com/us/song/x/1798345540` and
   `curl -A Discordbot https://grabsong.example.com/track/<22-character-spotify-id>`

## Quarantine

Files from Soulseek come from strangers. With `GRABSONG_QUARANTINE_DIR` set, Sockseek writes into a
folder Navidrome does not scan, and grabsong checks each downloaded file before moving it into
`GRABSONG_LIBRARY_DIR`:

1. The path Sockseek reports must be inside the quarantine (no `..`, no symlinks, regular file only).
2. The extension must be in `ALLOWED_EXTENSIONS`, and the file at most `MAX_FILE_MB`.
3. `ffprobe` reads it with the demuxer forced from the extension and file access only
   (`-f <format> -protocol_whitelist file`). Without that, ffprobe recognises an ffconcat
   playlist named `.mp3` and opens the files it lists.
4. It must contain exactly one audio stream; other streams are allowed only if they are embedded
   cover art.
5. Its length must be within `DURATION_TOLERANCE_S` of the song's length. This also catches wrong
   versions.

A file that passes is hard-linked or copied into the library under the same relative path (an existing
file is never overwritten), then removed from quarantine. A file that fails is deleted and the job
fails with "Download rejected: <reason>". Empty folders left behind are removed.

Without `GRABSONG_QUARANTINE_DIR`, files go straight into the library as before, and grabsong logs a
warning at start-up. If `SOCKSEEK_OUTPUT_DIR` points into the library, the check is bypassed.

This does not detect a crafted file that exploits a bug in Navidrome's or ffmpeg's audio parsers;
keeping those images updated is the defence there. ClamAV is not used: it has little coverage for
audio files.

### Sockseek profile (recommended)

Make Sockseek refuse other file types and wrong lengths before downloading. In `sockseek.conf`:

```ini
[navilinks]
format = flac,mp3,m4a,ogg,opus,wav,aiff,wv
length-tol = 8
```

and set `SOCKSEEK_PROFILE: navilinks` in `compose.yaml`. `--format` (required formats) and
`--length-tol` are from Sockseek's 4.0 options reference; the `format =` config key is inferred from
its rule that options are written without `--`, not seen in an example. Check with
`sockseek --profile help`.

## HTTP API (for Apple Shortcuts)

All endpoints need `Authorization: Bearer <GRABSONG_API_KEY>` (or `X-API-Key`). Request bodies are limited to 8 KiB (413).

| Request | Result |
|---|---|
| `POST /api/grab` | Body: JSON `{"url": "..."}`, a form field `url`, or the URL as plain text. Accepts the original Apple Music / Spotify link or the fixed link. Query options: `wait=N` (seconds, max 120, wait for the job to finish), `retry=1` (retry a failed job now). |
| `GET /api/jobs/<id>` | Status of one job, `id` as returned by `/api/grab` (for example `apple-1798345540`). |
| `GET /api/jobs` | The 25 most recent jobs. |

Responses are JSON with `state` (`resolving`, `checking`, `downloading`, `verifying`, `scanning`, `sharing`,
`done`, `failed`), a ready-to-display `message` (for example `✅ Artist — Title is in your library: <share>`),
`track`, `shareUrl`, `fxdromeUrl` (when `GRABSONG_REDIRECT_TO_FXDROME` is on) and `error`.

### Apple Shortcut

1. Shortcuts app, new shortcut. In its settings turn on **Show in Share Sheet** and accept **URLs**.
2. Add **Get Contents of URL**:
   - URL: `https://grabsong.example.com/api/grab?wait=45`
   - Method: POST
   - Headers: `Authorization` = `Bearer <your API key>`
   - Request Body: JSON, add a Text field `url` whose value is the **Shortcut Input** variable.
3. Add **Get Dictionary Value** for the key `message` from the Contents of URL.
4. Add **Show Notification** (or **Show Result**) with that value.

I have not tested the shortcut on a device, and I do not know how long iOS keeps the request open.
If it times out, use `wait=0`: the request returns at once with a "⏳" message, and the song
continues in the background.

## Configuration

| Variable | Default | Notes |
|---|---|---|
| `NAVIDROME_URL` | required | Internal address, e.g. `http://navidrome:4533` |
| `NAVIDROME_PUBLIC_URL` | required | Share links are built as `<this>/share/<id>` |
| `NAVIDROME_USER`, `NAVIDROME_PASSWORD` | required | Subsonic account |
| `SOCKSEEK_URL` | `http://sockseek:5030` | Daemon address |
| `SOCKSEEK_OUTPUT_DIR` | unset | Output folder inside the Sockseek container (the quarantine, as Sockseek sees it) |
| `GRABSONG_QUARANTINE_DIR` | unset | The same folder inside navilinks. Enables the [quarantine](#quarantine) |
| `GRABSONG_LIBRARY_DIR` | unset | Folder inside the Navidrome library where checked files are moved |
| `ALLOWED_EXTENSIONS` | `flac,mp3,m4a,aac,ogg,oga,opus,wav,aiff,aif,wv` | Accepted file types |
| `MAX_FILE_MB` | `500` | Larger downloads are rejected |
| `FFPROBE_TIMEOUT_S` | `30` | Per file |
| `SOCKSEEK_PROFILE` | unset | Sockseek profile name to apply |
| `GRABSONG_PORT` | `3001` | Listening port inside the container |
| `GRABSONG_PUBLIC_URL` | derived | Public URL of grabsong |
| `GRABSONG_API_KEY` | unset | API is disabled without it |
| `GRABSONG_REDIRECT_TO_FXDROME` | `false` | Redirect Discord's bot to fxdrome (`FXDROME_PUBLIC_URL`) once a share exists |
| `GRABSONG_DATA_DIR` | `/data/grabsong` | Where `jobs.json` is kept |
| `SPOTAPI_URL` | `http://spotapi:8000` | Address of the SpotAPI service |
| `START_ON_HUMAN_VISIT` | `false` | If true, browsers can also start downloads |
| `MAX_NEW_JOBS_PER_HOUR` | `30` | Cap on new downloads |
| `DOWNLOAD_TIMEOUT_S` | `600` | Then the Sockseek job is cancelled |
| `SCAN_TIMEOUT_S` | `180` | How long to wait for the song to show up in Navidrome |
| `DURATION_TOLERANCE_S` | `8` | Library match tolerance |
| `GRABSONG_WARM_WAIT_MS` | `3500` | How long the embed request waits for the first stages |
| `RETRY_AFTER_S` | `300` | A failed job is retried by the next bot visit after this long |

## Security notes

- By default only requests with a link-unfurler User-Agent (Discordbot and similar) start downloads.
  The User-Agent can be spoofed, so anyone who knows the domain can still trigger downloads. The hourly
  cap limits the damage. If the domain is public, consider protecting it differently.
- The API key and the Navidrome password are in your compose environment.
- Share links are public to anyone who has them, like any Navidrome share.

## Limitations

- Single songs only. Apple Music albums and playlists, and Spotify albums and playlists, are not supported.
  Album links work only in the `?i=<trackId>` form, which points at one song.
- Apple metadata comes from the iTunes Lookup API using the ID in the link. I could not reach that API
  from my environment, so it is untested against the real service. Everything else was tested against mocks.
- Spotify lookups go through SpotAPI, an unofficial library that uses Spotify's web-player endpoints.
  Spotify can change those at any time, which breaks lookups until SpotAPI is updated (rebuild the
  `spotapi` image to upgrade). It may also conflict with Spotify's terms of service, which is your
  call to make. I could not reach Spotify from my environment, so the lookup was tested only against a
  fake of SpotAPI's `get_track` result, built from the library's real data models. The first lookup
  after a restart may take longer than the embed's 3.5 second wait, so the first embed can show
  "Reading the link"; the job continues and the link shows the result.
- Library matching compares normalised title (ignoring "(feat. ...)" and "- Remastered" suffixes), artist
  words and duration (within `DURATION_TOLERANCE_S`). A different edition of the song can count as a
  match, so it is skipped, or can be missed, so it is downloaded again.
- Soulseek may return the wrong version or nothing; failures show in the embed and the status page.
- The Sockseek HTTP API is marked experimental by its author. It was implemented from the published
  OpenAPI spec, not against a running daemon.
- Jobs are kept in `/data/grabsong/jobs.json`. A job interrupted by a restart is marked failed.
