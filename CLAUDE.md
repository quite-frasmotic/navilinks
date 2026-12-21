# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

navilinks: link handlers for a self-hosted Navidrome, aimed at Discord. One Go binary runs two
modules on two ports: **fxdrome** (3000, OpenGraph embeds for Navidrome share links) and
**grabsong** (3001, Apple Music/Spotify/YouTube song or Bandcamp/YouTube album link → Sockseek download →
Navidrome share, plus an HTTP API). `internal/spotgo` reads Spotify's embed page for song metadata
(no album name), `internal/bandcamp` the ld+json in Bandcamp's pages,
`internal/youtube` the JSON in YouTube's watch pages and YouTube Music's playlist pages. README.md
covers deployment and every environment variable.

## Commands

```sh
go vet ./... && gofmt -l .
go test ./...                                    # unit tests + HTTP suite (tests/)
go test -race ./...                              # also builds the binary under test with -race
go test ./tests/ -run 'TestGrabsongQuarantine/symlink'   # one HTTP test
go test ./internal/grabsong -run TestParseLink           # one unit test
go run ./dev                                     # mocks + both modules: fxdrome :3001, grabsong :3002 (API key dev)
EMBED_MODE=video go run ./dev
docker compose -f dev/compose.yaml run --rm --build test       # everything, in Linux
docker compose -f dev/compose.yaml run --rm --build test-race
```

Go may not be installed on the host. In that case run it in Docker, for example
`docker run --rm -v "$PWD":/src -w /src golang:1.27-alpine sh -c 'apk add -q ffmpeg && go test ./...'`.
Docker Desktop cannot mount `/private/tmp`, so put scratch copies under the repo (git-ignored), not
in the scratchpad. The video and quarantine tests are skipped without ffmpeg/ffprobe.

## Architecture

- **Startup.** `cmd/navilinks` only wires signals to `internal/app.Run(ctx, getenv, args)`.
  - `app.Run` picks modules from `MODULES` and calls each module's `Configure(getenv) []string`. It
    collects every error, exits 1 if there are any, then calls `Start()` (listen and serve in the
    background) on each.
  - On SIGTERM it calls the optional `Stop()`; grabsong uses this to flush `jobs.json`.
  - `dev/main.go` calls `app.Run` in-process with a fixed env map, after starting the mocks.
- **Routing.**
  - Both modules route by hand on `r.URL.EscapedPath()` instead of using `http.ServeMux`. That keeps
    paths percent-encoded and uncleaned (ServeMux would 301 on `..` and `//`).
  - `web.Esc` is a custom replacer (`&quot;`, `&#39;`), not `html.EscapeString`. Tests depend on both.
- **grabsong jobs** (`internal/grabsong/jobs.go`).
  - Pipeline: resolving → checking → downloading → verifying → scanning → sharing → done/failed.
  - Bandcamp albums and YouTube playlists (`album.go`, `Link.Album`) are one job: tracks are
    matched, downloaded (three at a time), checked and scanned individually, then shared together. A job with missing tracks is still
    `done`; `retry` restarts it. `Job.Tracks` is replaced on every change (`updateTrack`), never edited
    in place, because copies of the job share the slice.
  - Each job is changed only by its own pipeline (an album's has worker goroutines), through
    `store.update`/`setState` under the store mutex. Handlers get copies (`get`/`list`).
  - `setState` schedules a debounced (500 ms) save of `jobs.json`.
  - JSON field names and millisecond timestamps match the former Node version's `jobs.json`
    (`testdata/jobs-node.json`). Don't rename the JSON tags.
- **Sockseek** (`internal/grabsong/sockseek.go`). Targets the 4.0 beta API (beta.4 and later, checked
  with beta.9): `POST /api/jobs` with `job.kind` as the first field, `X-API-Key`, errors as
  `{"error","code"}`. To test against a real daemon without Soulseek, run its release binary with
  `daemon --mock-files-dir <folder>`; keep `internal/mocks/sockseek.go` in line with what it returns.
- **Quarantine** (`internal/grabsong/quarantine.go`).
  - The path Sockseek reports, under `SOCKSEEK_OUTPUT_DIR`, is mapped onto `GRABSONG_QUARANTINE_DIR`
    and confined there; symlinks are rejected.
  - `ffprobe` runs with `-f <demuxer from extension> -protocol_whitelist file`. Unforced, ffprobe
    detects an ffconcat playlist named `.mp3` and opens the files it lists. A test covers this.
  - The file is then hard-linked or copied (never overwriting) into `GRABSONG_LIBRARY_DIR`. Songs keep
    Sockseek's relative path; album tracks go to `<Artist> - <Album>/<NN> - <Title>.<ext>`.
- **YouTube fallback** (`internal/grabsong/fallback.go`). Runs `yt-dlp` when a YouTube link's song has no
  usable file on Soulseek (`canFallBack`; not for `daemonErr`s). The file goes through `checkAndMove`.
  Each download gets its own copy of `YOUTUBE_COOKIES`, since yt-dlp writes cookies back.
  Tests put a fake `yt-dlp` first in `PATH`; `dev` turns the fallback off.
- **Album tags** (`internal/grabsong/tags.go`). Navidrome groups by `musicbrainz_albumid`, else by album
  artist, album, album version and (before v0.65) release date. `writeTags` gives all tracks of an album
  the same ones, using ffmpeg with an ffmetadata file, and drops all tags not in `keptTags`. ffmpeg cannot
  write covers to Ogg or MusicBrainz IDs to M4A, so `oggPicture` and `addM4ATags` do.
- **fxdrome.**
  - Navidrome's share page embeds JSON inside a JS string literal (`window.__SHARE_INFO__`), so it
    is decoded twice, with a fallback for `\xNN` escapes.
  - Video mode encodes cover + audio with ffmpeg. Encodes go through a semaphore, and concurrent
    requests for the same track share one encode.
  - The MP4 cache key matches the former Node version; a test pins the hash.
- **Tests.**
  - `tests/` is a black-box HTTP suite. `TestMain` builds `../cmd/navilinks` (with `-race` under the
    race tag), and each test spawns the binary with an exact env against `internal/mocks`.
  - `tests/main_test.go` blank-imports `internal/app` so the Go test cache notices changes to service
    code. Keep that import.
  - `NAVILINKS_BIN` tests another binary.
  - Process output reaches the test asynchronously: use `svc.WaitLog(t, pattern)`, not `Logs()`, after
    a request. Many tests match exact log lines and error messages, so change the code and the
    assertion together.
- **Mocks.** `internal/mocks` (fake Navidrome with real Subsonic token checks, Sockseek, iTunes,
  Spotify's embed page, Bandcamp, YouTube; seed data in `seed.go`) must not import any service package, so a
  shared bug can't hide in both.
- **Images.** `.github/workflows/images.yml` runs the tests, then pushes
  `ghcr.io/quite-frasmotic/navilinks` for amd64/arm64 on every push to `master` (tagged `latest`
  and `sha-<short>`) and on `v*` tags. Every Monday it rebuilds `master` without cache, for a new
  `yt-dlp`. Pull requests into `master` run the tests only; other
  branches don't trigger CI. `compose.yaml` pulls `:latest`, while
  `dev/compose.yaml` builds locally.

## Conventions

- One dependency, `golang.org/x/text` (NFD for accent-insensitive matching). Don't add others without
  asking.
- Validate input that ends up in URLs, file paths or ffmpeg/ffprobe arguments with strict patterns.
  Run external tools without a shell.
- Shared code goes in `internal/web`, `internal/subsonic` and `internal/env`. Bot detection
  (`web.BotRE`) exists only once.
- The container runs as `PUID:PGID` with no entrypoint script; fix permission problems through host
  ownership, not an entrypoint.
- The repo is public: use `example.com` hostnames in docs and examples, never real ones.
- Nothing has been tested against real Discord, Navidrome, Apple or Spotify, only the mocks. Sockseek
  was tested only in its mock-files mode, without Soulseek.
  Say so when reporting results, and give `curl -A Discordbot https://<host>/...` checks the
  maintainer can run on the server.
