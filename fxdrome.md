# fxdrome

Discord-friendly embeds for Navidrome share links. Replace the host of a share
link with the fixer's host:

    https://navidrome.example.com/share/AbC123  ->  https://fxdrome.example.com/share/AbC123

Bots (Discordbot, Twitterbot, Slackbot, Telegram, Mastodon, etc.) receive a page
with OpenGraph tags: "Artist — Title" as the title, album and duration as the
description, cover art as the image, and (in `video` mode) an MP4 of cover art plus
audio so Discord shows an inline player. Everyone else gets a 302 to the real
Navidrome share page. Add `?direct` to force the redirect.

Multi-track shares (albums/playlists) list up to 10 tracks in the description.
The player uses the first track; `?t=N` selects track N (0-based).

## Setup

fxdrome runs inside the `navilinks` container with grabsong; see the [README](README.md) for deployment.

1. Route `fxdrome.example.com` to port 3000 of the container (Traefik labels are in the README), and
   put the container on a Docker network shared with Traefik and Navidrome.
2. Create a DNS record for `fxdrome.example.com` pointing at the VM.
3. Test: `curl -A Discordbot https://fxdrome.example.com/share/<id>`

fxdrome must be reachable over HTTPS from the public internet, because Discord fetches it directly.

### Why not `ND_SHAREURL`

Do not set Navidrome's `ND_SHAREURL` to fxdrome's host. Navidrome's UI uses that
setting both for the share link it copies and for the share player's audio, cover and
download URLs (`/share/s/...`, `/share/img/...`, `/share/d/...`). fxdrome does not serve
those paths, so the real share page would fail to play audio.

## Configuration

| Variable | Default | Notes |
|---|---|---|
| `NAVIDROME_PUBLIC_URL` | required | Public base URL, including any `ND_BASEURL` path |
| `NAVIDROME_URL` | public URL | Internal address, used for server-side fetches and ffmpeg input |
| `FXDROME_PORT` | `3000` | Listening port inside the container |
| `FXDROME_PUBLIC_URL` | derived | Public URL of fxdrome. Set it: when unset, it is taken from `X-Forwarded-Host`/`Host` |
| `EMBED_MODE` | `audio` | `video`: MP4 with inline player (ffmpeg, included in the image). `audio`: experimental, `og:audio` pointing at Navidrome's raw stream, no encoding. `audio-video`: experimental, same stream also as `og:video`. `image`: no player |
| `FXDROME_PREWARM` | `false` | Pre-encode new shares in `video` mode (see below). Needs `NAVIDROME_USER`, `NAVIDROME_PASSWORD` |
| `PREWARM_INTERVAL_S` | `15` | How often to poll Navidrome for new shares |
| `VIDEO_SIZE` | `640` | Square output, pixels |
| `AUDIO_BITRATE` | `128k` | AAC bitrate |
| `MAX_DURATION_S` | `600` | Longer tracks are truncated in the embed video |
| `MAX_VIDEO_MB` | `10` | Larger results fall back to an image-only embed |
| `FXDROME_WARM_WAIT_MS` | `4000` | How long the embed page waits for the first encode |
| `FFMPEG_JOBS` | `2` | Concurrent encodes |
| `FXDROME_CACHE_DIR` | `/data/fxdrome` | MP4 cache |
| `CACHE_TTL_HOURS` | `168` | Cached MP4 lifetime |
| `SITE_NAME`, `THEME_COLOR` | `Navidrome`, `#5b5fd5` | Embed branding |

## Avoiding the first-embed delay

In `video` mode the MP4 is encoded the first time a share is requested, which can be too slow
for Discord's fetch window. Two ways around it:

- **Audio modes (experimental):** `EMBED_MODE=audio` or `audio-video` skip encoding entirely and
  point the embed at Navidrome's raw stream. Whether Discord shows a player for these is
  untested; try both and use whichever works.
- **Pre-encoding:** set `FXDROME_PREWARM=true` (uses `NAVIDROME_USER`/`NAVIDROME_PASSWORD`). fxdrome polls the Subsonic
  `getShares` API and encodes each new share (first track) before the link is posted. Shares that
  already exist at startup are not encoded. Credentials are sent as a Subsonic salted-MD5 token,
  not in plain text, but they are stored in your compose environment.
  Use the account that creates your shares; `getShares` is restricted by Navidrome per user,
  and I have not verified whether an admin account sees everyone's shares.

Logs show what happened: `[video] ... encoded: ffmpeg N ms, total N ms` for encode time,
`[embed] ... video=ok|pending|fail ... in N ms` for each embed request, and
`[video] ... requested ..., waited N ms` when Discord fetches the MP4.

## Notes and limitations

- The first embed of a new share triggers an ffmpeg encode (a few seconds for a typical
  track). If Discord fetches before it finishes, the player may be missing; editing or
  reposting the message after a moment fixes it. Later requests hit the cache.
- Discord's inline-player behaviour and file-size limits are not formally documented.
  `MAX_VIDEO_MB=10` is a conservative guess; lower it if embeds stop rendering for long tracks.
- Share parsing depends on Navidrome's share page markup (`window.__SHARE_INFO__`) and public
  `/share/s/<token>` and `/share/img/<token>` endpoints. A Navidrome upgrade could change these.
- Embed pages are only served for share IDs that exist upstream, and the service only
  contacts the configured Navidrome URL.
