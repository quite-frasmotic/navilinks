'use strict';
/**
 * grabsong
 *
 * Swap the host of an Apple Music (or Spotify) song link for this service's host:
 *   - Discord's link unfurler hits it, which starts a Sockseek download into your
 *     Navidrome library (unless the song is already there);
 *   - the embed reports what happened so far (green = OK so far, red = failed);
 *   - once the song is in Navidrome, a share is created and the same link redirects there.
 * An HTTP API (POST /api/grab) lets you send songs from an Apple Shortcut.
 *
 * Pipeline per song:
 *   resolving -> checking (already in Navidrome?) -> downloading (Sockseek daemon)
 *   -> scanning (wait for Navidrome) -> sharing (Subsonic createShare) -> done
 */

const http = require('node:http');
const fs = require('node:fs');
const fsp = require('node:fs/promises');
const path = require('node:path');
const crypto = require('node:crypto');
const { spawn } = require('node:child_process');
const lib = require('./lib');
const { trim, int, bool, sleep, isBot, esc, sendText, sendJson, selfBase } = lib;

const cfg = {};

/** Reads config from env. Returns a list of errors (empty when valid). */
function configure(E) {
  Object.assign(cfg, {
    port: int(E.GRABSONG_PORT, 3001),
    selfUrl: trim(E.GRABSONG_PUBLIC_URL), // derived from request headers if empty

    navidromeUrl: trim(E.NAVIDROME_URL), // reachable from this container, e.g. http://navidrome:4533
    navidromePublicUrl: trim(E.NAVIDROME_PUBLIC_URL), // used to build share links
    navidromeUser: E.NAVIDROME_USER || '',
    navidromePassword: E.NAVIDROME_PASSWORD || '',
    siteName: E.SITE_NAME || 'Navidrome',

    sockseekUrl: trim(E.SOCKSEEK_URL || 'http://sockseek:5030'),
    sockseekOutputDir: E.SOCKSEEK_OUTPUT_DIR || '', // path *inside the Sockseek container*; empty = its default
    sockseekProfile: E.SOCKSEEK_PROFILE || '',

    // optional: bots get redirected to fxdrome's player embed once a share exists
    fxdromeUrl: bool(E.GRABSONG_REDIRECT_TO_FXDROME, false) ? trim(E.FXDROME_PUBLIC_URL) : '',
    apiKey: E.GRABSONG_API_KEY || '',
    spotapiUrl: trim(E.SPOTAPI_URL || 'http://spotapi:8000'),
    appleLookupUrl: E.APPLE_LOOKUP_URL || 'https://itunes.apple.com/lookup',

    dataDir: E.GRABSONG_DATA_DIR || '/data/grabsong',
    warmWaitMs: int(E.GRABSONG_WARM_WAIT_MS, 3500),
    downloadTimeoutMs: int(E.DOWNLOAD_TIMEOUT_S, 600) * 1000,
    scanTimeoutMs: int(E.SCAN_TIMEOUT_S, 180) * 1000,
    sockseekPollMs: int(E.SOCKSEEK_POLL_MS, 3000),
    scanPollMs: int(E.SCAN_POLL_MS, 5000),
    durationToleranceS: int(E.DURATION_TOLERANCE_S, 8),
    startOnHumanVisit: bool(E.START_ON_HUMAN_VISIT, false),
    maxNewJobsPerHour: int(E.MAX_NEW_JOBS_PER_HOUR, 30),
    retryAfterMs: int(E.RETRY_AFTER_S, 300) * 1000,

    // Quarantine: Sockseek writes to SOCKSEEK_OUTPUT_DIR (its path) = quarantineDir (our path).
    // Each file is checked with ffprobe, then moved into libraryDir. Unset = no checks.
    quarantineDir: trim(E.GRABSONG_QUARANTINE_DIR),
    libraryDir: trim(E.GRABSONG_LIBRARY_DIR),
    allowedExtensions: (E.ALLOWED_EXTENSIONS || 'flac,mp3,m4a,aac,ogg,oga,opus,wav,aiff,aif,wv')
      .split(',')
      .map((x) => x.trim().toLowerCase().replace(/^\./, ''))
      .filter(Boolean),
    maxFileBytes: int(E.MAX_FILE_MB, 500) * 1024 * 1024,
    ffprobeTimeoutMs: int(E.FFPROBE_TIMEOUT_S, 30) * 1000,
  });
  const errors = [];
  for (const [k, v] of Object.entries({
    NAVIDROME_URL: cfg.navidromeUrl,
    NAVIDROME_PUBLIC_URL: cfg.navidromePublicUrl,
    NAVIDROME_USER: cfg.navidromeUser,
    NAVIDROME_PASSWORD: cfg.navidromePassword,
  })) {
    if (!v) errors.push(`${k} is required`);
  }
  if (bool(E.GRABSONG_REDIRECT_TO_FXDROME, false) && !cfg.fxdromeUrl) errors.push('GRABSONG_REDIRECT_TO_FXDROME needs FXDROME_PUBLIC_URL');
  if (cfg.quarantineDir || cfg.libraryDir) {
    if (!cfg.quarantineDir || !cfg.libraryDir) errors.push('GRABSONG_QUARANTINE_DIR and GRABSONG_LIBRARY_DIR must be set together');
    if (!cfg.sockseekOutputDir) errors.push('GRABSONG_QUARANTINE_DIR needs SOCKSEEK_OUTPUT_DIR (the same folder, as Sockseek sees it)');
    for (const [k, v] of [['GRABSONG_QUARANTINE_DIR', cfg.quarantineDir], ['GRABSONG_LIBRARY_DIR', cfg.libraryDir]]) {
      if (v && !path.isAbsolute(v)) errors.push(`${k} must be an absolute path`);
    }
    const unknown = cfg.allowedExtensions.filter((x) => !DEMUXERS[x]);
    if (unknown.length) errors.push(`ALLOWED_EXTENSIONS: no check available for ${unknown.join(', ')}; supported: ${Object.keys(DEMUXERS).join(', ')}`);
  }
  return errors;
}

// ---------------------------------------------------------------- helpers

// 0 -> '' (lib.fmtDuration gives "0:00")
const fmtDuration = (sec) => (Math.round(sec || 0) ? lib.fmtDuration(sec) : '');

/** Error whose message is safe to show to users. `detail` goes to the logs only. */
class UserError extends Error {
  constructor(message, detail) {
    super(message);
    this.detail = detail;
  }
}

// ------------------------------------------------------------- link parsing

/**
 * Accepts the fixed link, the original Apple Music / Spotify link, or just the path.
 * Apple: /{cc}/song/{slug}/{id}, /{cc}/song/{id}, /{cc}/album/{slug}/{albumId}?i={trackId}
 * Spotify: /track/{id}, /intl-xx/track/{id}
 */
function parseLink(input) {
  let u;
  try {
    u = new URL(String(input).trim());
  } catch {
    return null;
  }
  const parts = u.pathname.split('/').filter(Boolean);

  if (/^[a-z]{2}$/i.test(parts[0] || '')) {
    const cc = parts[0].toLowerCase();
    if (parts[1] === 'song') {
      const id = parts.length >= 4 ? parts[3] : parts[2];
      if (/^\d{1,20}$/.test(id || '')) {
        const slug = parts.length >= 4 ? parts[2] : 'song';
        return { source: 'apple', id, cc, key: `apple-${id}`, origin: `https://music.apple.com/${cc}/song/${encodeURIComponent(slug)}/${id}` };
      }
    }
    const track = u.searchParams.get('i');
    if (parts[1] === 'album' && /^\d{1,20}$/.test(track || '') && /^\d{1,20}$/.test(parts[3] || '')) {
      const slug = parts[2];
      return {
        source: 'apple',
        id: track,
        cc,
        key: `apple-${track}`,
        origin: `https://music.apple.com/${cc}/album/${encodeURIComponent(slug)}/${parts[3]}?i=${track}`,
      };
    }
  }

  const i = /^intl-[a-z]{2}$/i.test(parts[0] || '') ? 1 : 0;
  if (parts[i] === 'track' && /^[A-Za-z0-9]{22}$/.test(parts[i + 1] || '')) {
    const id = parts[i + 1];
    return { source: 'spotify', id, cc: null, key: `spotify-${id}`, origin: `https://open.spotify.com/track/${id}` };
  }
  return null;
}

// ------------------------------------------------------ metadata resolvers

async function resolveApple(link) {
  const qs = new URLSearchParams({ id: link.id, country: link.cc });
  let r;
  try {
    r = await fetch(`${cfg.appleLookupUrl}?${qs}`, { signal: AbortSignal.timeout(8000) });
  } catch (e) {
    throw new UserError('Could not reach Apple Music', e.message);
  }
  if (!r.ok) throw new UserError('Apple Music lookup failed', `HTTP ${r.status}`);
  const data = await r.json();
  const t = (data.results || []).find((x) => String(x.trackId) === link.id);
  if (!t) throw new UserError(`Song not found in the ${link.cc.toUpperCase()} Apple Music storefront`);
  return {
    artist: t.artistName,
    title: t.trackName,
    album: t.collectionName || '',
    durationSec: t.trackTimeMillis ? Math.round(t.trackTimeMillis / 1000) : 0,
    year: (t.releaseDate || '').slice(0, 4),
    cover: (t.artworkUrl100 || '').replace(/\d+x\d+bb/, '600x600bb'),
  };
}

async function resolveSpotify(link) {
  // Metadata comes from the SpotAPI sidecar (unofficial web-player endpoints, no API key).
  let r;
  try {
    r = await fetch(`${cfg.spotapiUrl}/track/${link.id}`, { signal: AbortSignal.timeout(30000) });
  } catch (e) {
    throw new UserError('Could not reach the Spotify lookup service', e.message);
  }
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new UserError('Spotify lookup failed', data.error || `HTTP ${r.status}`);
  return {
    artist: data.artist || '',
    title: data.title,
    album: data.album || '',
    durationSec: data.durationSec || 0,
    year: data.year || '',
    cover: data.cover || '',
  };
}

const resolveMeta = (link) => (link.source === 'apple' ? resolveApple(link) : resolveSpotify(link));

// ------------------------------------------------------------ Navidrome

async function subsonic(method, params = {}) {
  const qs = lib.subsonicQuery({ user: cfg.navidromeUser, password: cfg.navidromePassword, client: 'grabsong' }, params);
  let r;
  try {
    r = await fetch(`${cfg.navidromeUrl}/rest/${method}?${qs}`, { signal: AbortSignal.timeout(15000) });
  } catch (e) {
    throw new UserError('Could not reach Navidrome', e.message);
  }
  if (!r.ok) throw new UserError('Navidrome request failed', `${method}: HTTP ${r.status}`);
  const body = (await r.json())['subsonic-response'];
  if (!body || body.status !== 'ok') throw new UserError('Navidrome rejected the request', `${method}: ${body?.error?.message || 'unknown error'}`);
  return body;
}

const norm = (s) =>
  String(s || '')
    .normalize('NFD')
    .replace(/[\u0300-\u036f]/g, '')
    .toLowerCase()
    .replace(/&/g, ' and ')
    .replace(/[^a-z0-9]+/g, ' ')
    .trim();

/** Title without "(feat. X)", "[Remix]" and " - 2011 Remaster" style suffixes. */
const baseTitle = (s) => norm(String(s || '').replace(/[([].*?[)\]]/g, ' ').replace(/\s[-\u2013\u2014]\s.*$/, ''));

function artistMatches(a, b) {
  const ta = new Set(norm(a).split(' ').filter(Boolean));
  const tb = new Set(norm(b).split(' ').filter(Boolean));
  if (!ta.size || !tb.size) return false;
  const shared = [...ta].filter((x) => tb.has(x)).length;
  return shared / Math.min(ta.size, tb.size) >= 0.5;
}

async function findInLibrary(meta) {
  const body = await subsonic('search3', { query: meta.title, songCount: '50', artistCount: '0', albumCount: '0' });
  const songs = body.searchResult3?.song || [];
  const want = baseTitle(meta.title);
  let best = null;
  for (const s of songs) {
    if (baseTitle(s.title) !== want || !artistMatches(meta.artist, s.artist)) continue;
    const diff = meta.durationSec && s.duration ? Math.abs(meta.durationSec - s.duration) : 0;
    if (meta.durationSec && s.duration && diff > cfg.durationToleranceS) continue;
    if (!best || diff < best.diff) best = { song: s, diff };
  }
  return best?.song || null;
}

async function createShare(song) {
  const body = await subsonic('createShare', { id: song.id });
  const share = body.shares?.share?.[0];
  if (!share?.id) throw new UserError('Navidrome did not return a share');
  // Build the URL ourselves: the URL Navidrome returns is derived from the (internal) request host.
  return { id: share.id, url: `${cfg.navidromePublicUrl}/share/${share.id}` };
}

async function waitForLibrary(job) {
  const deadline = Date.now() + cfg.scanTimeoutMs;
  let nextScan = 0;
  while (Date.now() < deadline) {
    if (Date.now() >= nextScan) {
      subsonic('startScan').catch((e) => console.warn(`[${job.key}] startScan: ${e.detail || e.message}`));
      nextScan = Date.now() + 60000;
    }
    await sleep(cfg.scanPollMs);
    const song = await findInLibrary(job.meta);
    if (song) return song;
  }
  throw new UserError(`Downloaded, but it did not appear in Navidrome within ${Math.round(cfg.scanTimeoutMs / 1000)} s`);
}

// ------------------------------------------------------------- Sockseek

async function skJson(method, p, body) {
  const r = await fetch(`${cfg.sockseekUrl}${p}`, {
    method,
    headers: body ? { 'content-type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
    signal: AbortSignal.timeout(15000),
  });
  const text = await r.text();
  let data;
  try {
    data = JSON.parse(text);
  } catch {
    /* not JSON */
  }
  if (!r.ok) throw new Error(`HTTP ${r.status} ${data?.message || text.slice(0, 200)}`);
  return data;
}

const FAILURE_TEXT = {
  NoSearchResults: 'No results on Soulseek',
  NoMatchingResults: 'Soulseek had results, but none matched this song',
  AllDownloadsFailed: 'Every download attempt failed',
  OutOfDownloadRetries: 'Ran out of download retries',
  InvalidSearchString: 'Invalid search',
  ExtractionFailed: 'Could not extract the song',
  Cancelled: 'Download was cancelled',
};

async function download(job) {
  const m = job.meta;
  const body = {
    songQuery: { artist: m.artist, title: m.title, album: m.album || null, length: m.durationSec || null },
    downloadBehavior: { default: 'Automatic' },
  };
  const options = {};
  if (cfg.sockseekOutputDir) options.outputParentDir = cfg.sockseekOutputDir;
  if (cfg.sockseekProfile) options.profileNames = [cfg.sockseekProfile];
  if (Object.keys(options).length) body.options = options;

  let summary;
  try {
    summary = await skJson('POST', '/api/jobs/downloads/song', body);
  } catch (e) {
    throw new UserError('Could not submit to the Sockseek daemon', e.message);
  }
  job.sockseekJobId = summary.jobId;

  const deadline = Date.now() + cfg.downloadTimeoutMs;
  let errors = 0;
  for (;;) {
    await sleep(cfg.sockseekPollMs);
    let d;
    try {
      d = await skJson('GET', `/api/jobs/${job.sockseekJobId}`);
      errors = 0;
    } catch (e) {
      if (++errors >= 5) throw new UserError('Lost contact with the Sockseek daemon', e.message);
      continue;
    }
    const s = d.summary;
    job.detail = s.activityPhase && s.activityPhase !== 'None' ? s.activityPhase : '';
    if (s.lifecycleState === 'Terminal') {
      const out = s.terminalOutcome;
      if (out === 'Succeeded' || out === 'PartialSuccess' || out === 'Skipped') {
        job.downloadPath = d.payload?.downloadPath || null;
        job.sockseekSkipped = out === 'Skipped';
        if (out === 'Skipped') console.log(`[${job.key}] sockseek skipped: ${s.skipReason}`);
        return;
      }
      throw new UserError(FAILURE_TEXT[s.failureReason] || s.failureMessage || `Download ${out}`, s.failureDetail || undefined);
    }
    if (Date.now() > deadline) {
      skJson('POST', `/api/jobs/${job.sockseekJobId}/cancel`).catch(() => {});
      throw new UserError(`Download did not finish within ${Math.round(cfg.downloadTimeoutMs / 1000)} s`);
    }
  }
}

// ----------------------------------------------------------- quarantine

// File extension -> ffmpeg demuxer. The demuxer is forced so a file cannot pick its own format:
// unforced, ffprobe detects an ffconcat playlist named .mp3 as concat and opens the files it lists.
const DEMUXERS = { flac: 'flac', mp3: 'mp3', m4a: 'mov', aac: 'aac', ogg: 'ogg', oga: 'ogg', opus: 'ogg', wav: 'wav', aiff: 'aiff', aif: 'aiff', wv: 'wv' };

const inside = (root, p) => p.startsWith(root.endsWith(path.sep) ? root : root + path.sep);

function ffprobe(file, demuxer) {
  return new Promise((resolve, reject) => {
    const args = ['-v', 'error', '-protocol_whitelist', 'file', '-f', demuxer, '-show_format', '-show_streams', '-of', 'json', `file:${file}`];
    const p = spawn('ffprobe', args, { stdio: ['ignore', 'pipe', 'pipe'] });
    let out = '';
    let err = '';
    p.stdout.on('data', (d) => {
      out += d;
      if (out.length > 1e6) p.kill('SIGKILL');
    });
    p.stderr.on('data', (d) => (err = (err + d).slice(-500)));
    const timer = setTimeout(() => p.kill('SIGKILL'), cfg.ffprobeTimeoutMs);
    p.on('error', (e) => {
      clearTimeout(timer);
      reject(e);
    });
    p.on('close', (code) => {
      clearTimeout(timer);
      if (code !== 0) return reject(new Error(`ffprobe exited with ${code}: ${err.trim()}`));
      try {
        resolve(JSON.parse(out));
      } catch {
        reject(new Error('ffprobe output is not JSON'));
      }
    });
  });
}

/** Removes empty folders from `dir` up to, but not including, `root`. */
async function pruneEmpty(dir, root) {
  while (inside(root, dir)) {
    try {
      await fsp.rmdir(dir);
    } catch {
      return;
    }
    dir = path.dirname(dir);
  }
}

/** Throws a UserError with `reason` after deleting the file. */
async function rejectFile(file, root, reason, detail) {
  await fsp.rm(file, { force: true }).catch(() => {});
  await pruneEmpty(path.dirname(file), root);
  throw new UserError(`Download rejected: ${reason}`, detail);
}

/**
 * Checks the downloaded file in quarantine and moves it into the library.
 * File and folder names come from Soulseek peers, so every path is confined to its root.
 */
async function verifyAndMove(job) {
  const q = await fsp.realpath(cfg.quarantineDir);
  const lib = await fsp.realpath(cfg.libraryDir);

  // Sockseek reports its own path; map it onto ours.
  const rel = path.posix.relative(cfg.sockseekOutputDir, path.posix.normalize(job.downloadPath));
  if (!rel || rel.startsWith('..') || path.posix.isAbsolute(rel)) {
    throw new UserError('Download rejected: file is outside the quarantine folder', job.downloadPath);
  }
  const file = path.join(q, ...rel.split('/'));
  if (!inside(q, file)) throw new UserError('Download rejected: file is outside the quarantine folder', job.downloadPath);

  let st;
  try {
    st = await fsp.lstat(file);
  } catch (e) {
    if (job.sockseekSkipped) {
      console.warn(`[${job.key}] Sockseek skipped the download and ${file} is not in quarantine; nothing to verify`);
      return;
    }
    throw new UserError('Downloaded file not found in quarantine', `${file}: ${e.message}`);
  }
  // A symlink is never followed or deleted through: lstat looks at the link itself.
  if (st.isSymbolicLink()) {
    await fsp.unlink(file).catch(() => {});
    throw new UserError('Download rejected: not a regular file', file);
  }
  if (!st.isFile()) throw new UserError('Download rejected: not a regular file', file);
  if (!inside(q, await fsp.realpath(file))) throw new UserError('Download rejected: file is outside the quarantine folder', file);

  const ext = path.extname(file).slice(1).toLowerCase();
  if (!cfg.allowedExtensions.includes(ext) || !DEMUXERS[ext]) return rejectFile(file, q, `.${ext || '(none)'} is not an allowed file type`, file);
  if (st.size > cfg.maxFileBytes) return rejectFile(file, q, `file is larger than ${cfg.maxFileBytes / 1048576} MB`, file);

  let info;
  try {
    info = await ffprobe(file, DEMUXERS[ext]);
  } catch (e) {
    return rejectFile(file, q, `not a valid .${ext} file`, `${file}: ${e.message}`);
  }
  const streams = info.streams || [];
  const audio = streams.filter((x) => x.codec_type === 'audio');
  const other = streams.filter((x) => x.codec_type !== 'audio' && !(x.codec_type === 'video' && x.disposition?.attached_pic === 1));
  if (audio.length !== 1) return rejectFile(file, q, `expected one audio stream, found ${audio.length}`, file);
  if (other.length) return rejectFile(file, q, `unexpected ${other.map((x) => x.codec_type).join(', ')} stream`, file);

  const duration = parseFloat(info.format?.duration ?? audio[0].duration);
  if (!Number.isFinite(duration) || duration <= 0) return rejectFile(file, q, 'could not read the duration', file);
  if (job.meta?.durationSec && Math.abs(duration - job.meta.durationSec) > cfg.durationToleranceS) {
    return rejectFile(file, q, `length ${fmtDuration(duration)} does not match ${fmtDuration(job.meta.durationSec)}`, file);
  }

  const dest = path.join(lib, ...rel.split('/'));
  if (!inside(lib, dest)) return rejectFile(file, q, 'unsafe file name', dest);
  await fsp.mkdir(path.dirname(dest), { recursive: true });
  if (!inside(lib, await fsp.realpath(path.dirname(dest)))) return rejectFile(file, q, 'unsafe folder name', dest);

  const exists = await fsp.lstat(dest).then(() => true, () => false);
  if (exists) {
    console.log(`[${job.key}] ${dest} already exists; keeping it`);
    await fsp.rm(file, { force: true });
  } else {
    try {
      // Hard link where possible; across mounts (EXDEV) copy. Neither overwrites an existing file.
      await fsp.link(file, dest).catch((e) => {
        if (e.code !== 'EXDEV' && e.code !== 'EPERM') throw e;
        return fsp.copyFile(file, dest, fs.constants.COPYFILE_EXCL);
      });
    } catch (e) {
      throw new UserError('Could not move the file into the library', `${dest}: ${e.message}`);
    }
    await fsp.rm(file, { force: true });
    console.log(`[${job.key}] verified (${info.format?.format_name}, ${audio[0].codec_name}, ${Math.round(duration)} s) -> ${dest}`);
  }
  await pruneEmpty(path.dirname(file), q);
  job.libraryPath = dest;
}

// ----------------------------------------------------------------- jobs

const jobs = new Map();
const TERMINAL = new Set(['done', 'failed']);
const recentStarts = [];
let saveTimer = null;

function save() {
  clearTimeout(saveTimer);
  saveTimer = setTimeout(async () => {
    try {
      const file = path.join(cfg.dataDir, 'jobs.json');
      await fsp.writeFile(`${file}.tmp`, JSON.stringify([...jobs.values()]));
      await fsp.rename(`${file}.tmp`, file);
    } catch (e) {
      console.error('[jobs] save failed:', e.message);
    }
  }, 500);
  saveTimer.unref?.();
}

function setState(job, state) {
  job.state = state;
  job.updated = Date.now();
  if (TERMINAL.has(state)) job.finished = job.updated;
  console.log(`[${job.key}] -> ${state}${job.error ? `: ${job.error}` : ''}`);
  save();
}

async function run(job) {
  try {
    setState(job, 'resolving');
    job.meta = await resolveMeta(job.link);
    setState(job, 'checking');
    let song = await findInLibrary(job.meta);
    if (!song) {
      setState(job, 'downloading');
      await download(job);
      if (cfg.quarantineDir) {
        if (job.downloadPath) {
          setState(job, 'verifying');
          await verifyAndMove(job);
        } else {
          console.warn(`[${job.key}] Sockseek reported no file; nothing to verify`);
        }
      }
      setState(job, 'scanning');
      song = await waitForLibrary(job);
    }
    setState(job, 'sharing');
    const share = await createShare(song);
    job.songId = song.id;
    job.shareId = share.id;
    job.shareUrl = share.url;
    job.error = null;
    setState(job, 'done');
  } catch (e) {
    job.error = e instanceof UserError ? e.message : 'Unexpected error';
    console.error(`[${job.key}] ${e.stack && !(e instanceof UserError) ? e.stack : e.message}${e.detail ? ` (${e.detail})` : ''}`);
    setState(job, 'failed');
  }
}

/** Returns the existing job, or starts one. May return an unsaved failed job when rate limited. */
function ensureJob(link, { retry = false } = {}) {
  const existing = jobs.get(link.key);
  const stale = existing && existing.state === 'failed' && (retry || Date.now() - existing.updated > cfg.retryAfterMs);
  if (existing && !stale) return existing;

  const hourAgo = Date.now() - 3600 * 1000;
  while (recentStarts.length && recentStarts[0] < hourAgo) recentStarts.shift();
  if (recentStarts.length >= cfg.maxNewJobsPerHour) {
    return existing || { key: link.key, link, state: 'failed', error: 'Rate limit reached, try again later', meta: null, updated: Date.now() };
  }
  recentStarts.push(Date.now());

  const job = { key: link.key, link, origin: link.origin, state: 'resolving', meta: null, error: null, created: Date.now(), updated: Date.now() };
  jobs.set(link.key, job);
  if (jobs.size > 500) {
    for (const [k, j] of jobs) {
      if (TERMINAL.has(j.state)) {
        jobs.delete(k);
        if (jobs.size <= 400) break;
      }
    }
  }
  run(job);
  return job;
}

async function waitFor(job, pred, ms) {
  const end = Date.now() + ms;
  while (!pred(job) && Date.now() < end) await sleep(100);
  return pred(job);
}

async function loadJobs() {
  try {
    const list = JSON.parse(await fsp.readFile(path.join(cfg.dataDir, 'jobs.json'), 'utf8'));
    for (const j of list) {
      if (!TERMINAL.has(j.state)) {
        j.state = 'failed';
        j.error = 'Interrupted by a restart';
      }
      jobs.set(j.key, j);
    }
    console.log(`[jobs] loaded ${jobs.size}`);
  } catch (e) {
    if (e.code !== 'ENOENT') console.error('[jobs] load failed:', e.message);
  }
}

// ------------------------------------------------------------ presentation

const STAGE_TEXT = {
  resolving: 'Reading the link',
  checking: 'Checking your library',
  downloading: 'Downloading from Soulseek',
  verifying: 'Checking the downloaded file',
  scanning: 'Waiting for Navidrome to scan',
  sharing: 'Creating a share',
  done: 'In your library',
  failed: 'Failed',
};

const trackName = (job) => (job.meta ? `${job.meta.artist} \u2014 ${job.meta.title}` : '');

function stageLine(job) {
  if (job.state === 'failed') return `Failed: ${job.error}`;
  const detail = job.state === 'downloading' && job.detail ? ` (${job.detail})` : '';
  return `${STAGE_TEXT[job.state]}${detail}`;
}

function embedHtml(req, job) {
  const ok = job.state !== 'failed';
  const m = job.meta;
  const title = m ? `${ok ? '\u2705' : '\u274C'} ${trackName(job)}` : `\u274C ${job.error || 'Could not read this link'}`;
  const lines = [];
  if (m) {
    const info = [m.album, m.year, fmtDuration(m.durationSec)].filter(Boolean).join(' \u2022 ');
    if (info) lines.push(info);
    lines.push(
      job.state === 'done'
        ? 'In your Navidrome library. Open the link to listen.'
        : job.state === 'downloading'
          ? 'Download started. Open the link in a minute to listen.'
          : job.state === 'failed'
            ? `Failed: ${job.error}`
            : stageLine(job),
    );
  } else {
    lines.push(job.origin || '');
  }

  const tags = [
    ['property', 'og:site_name', cfg.siteName],
    ['property', 'og:type', 'music.song'],
    ['property', 'og:url', job.shareUrl || job.origin || selfBase(req, cfg.selfUrl)],
    ['property', 'og:title', title],
    ['property', 'og:description', lines.join('\n')],
    ['name', 'theme-color', ok ? '#3ba55d' : '#ed4245'],
    ['name', 'twitter:card', 'summary'],
    ['name', 'twitter:title', title],
  ];
  if (m?.cover) tags.push(['property', 'og:image', m.cover], ['name', 'twitter:image', m.cover]);

  const target = job.shareUrl || job.origin || '';
  return `<!doctype html>
<html lang="en"><head>
<meta charset="utf-8">
<title>${esc(title)}</title>
${tags.map(([k, n, c]) => `<meta ${k}="${n}" content="${esc(c)}">`).join('\n')}
</head><body><a href="${esc(target)}">${esc(title)}</a></body></html>
`;
}

function statusPage(job) {
  const failed = job.state === 'failed';
  const refresh = failed ? '' : '<meta http-equiv="refresh" content="3">';
  const name = trackName(job) || 'Your song';
  return `<!doctype html>
<html lang="en"><head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
${refresh}
<title>${esc(name)}</title>
<style>
:root { color-scheme: light dark; --bg:#fff; --fg:#1f2328; --ok:#1a7f37; --bad:#cf222e; }
@media (prefers-color-scheme: dark) { :root { --bg:#0d1117; --fg:#e6edf3; --ok:#3fb950; --bad:#f85149; } }
body { font: 16px/1.5 system-ui, sans-serif; background: var(--bg); color: var(--fg); max-width: 32rem; margin: 4rem auto; padding: 0 1rem; }
.state { color: ${failed ? 'var(--bad)' : 'var(--ok)'}; font-weight: 600; }
a { color: inherit; }
</style></head><body>
<h1>${esc(name)}</h1>
<p class="state">${esc(stageLine(job))}</p>
${failed ? '' : '<p>This page refreshes automatically and redirects to Navidrome when the song is ready.</p>'}
<p><a href="${esc(job.origin || '#')}">Open original link</a></p>
</body></html>
`;
}

function jobView(job) {
  const name = trackName(job) || job.key;
  const message =
    job.state === 'done'
      ? `\u2705 ${name} is in your library: ${job.shareUrl}`
      : job.state === 'failed'
        ? `\u274C ${name}: ${job.error}`
        : `\u23F3 ${name}: ${stageLine(job)}`;
  return {
    id: job.key,
    state: job.state,
    message,
    track: job.meta ? { artist: job.meta.artist, title: job.meta.title, album: job.meta.album, durationSec: job.meta.durationSec } : null,
    shareUrl: job.shareUrl || null,
    fxdromeUrl: job.shareId && cfg.fxdromeUrl ? `${cfg.fxdromeUrl}/share/${job.shareId}` : null,
    error: job.error || null,
    updatedAt: new Date(job.updated).toISOString(),
  };
}

// ---------------------------------------------------------------- routes

async function handleLink(req, res, link) {
  const bot = isBot(req);
  const canStart = bot || cfg.startOnHumanVisit;
  let job = jobs.get(link.key);
  const retryable = job && job.state === 'failed' && Date.now() - job.updated > cfg.retryAfterMs;

  if (req.method === 'HEAD' && !job) {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
    return res.end();
  }
  if ((!job || retryable) && canStart) job = ensureJob(link);
  if (!job) {
    res.writeHead(302, { Location: link.origin, 'Cache-Control': 'no-store' });
    return res.end();
  }

  if (!bot) {
    if (job.state === 'done' && job.shareUrl) {
      res.writeHead(302, { Location: job.shareUrl, 'Cache-Control': 'no-store' });
      return res.end();
    }
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' });
    return res.end(statusPage(job));
  }

  // Give metadata extraction and the library check a moment, then report whatever stage we reached.
  await waitFor(job, (j) => !['resolving', 'checking'].includes(j.state), cfg.warmWaitMs);

  if (job.state === 'done' && job.shareId && cfg.fxdromeUrl) {
    res.writeHead(302, { Location: `${cfg.fxdromeUrl}/share/${job.shareId}`, 'Cache-Control': 'no-store' });
    return res.end();
  }
  console.log(`[${job.key}] embed served (state=${job.state}, ua="${(req.headers['user-agent'] || '').slice(0, 40)}")`);
  res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' });
  res.end(req.method === 'HEAD' ? undefined : embedHtml(req, job));
}

function authorized(req) {
  const h = req.headers.authorization || '';
  const key = h.startsWith('Bearer ') ? h.slice(7).trim() : String(req.headers['x-api-key'] || '');
  const a = Buffer.from(key);
  const b = Buffer.from(cfg.apiKey);
  return a.length === b.length && crypto.timingSafeEqual(a, b);
}

/**
 * Over the limit, the rest of the body is read and discarded rather than the socket being
 * destroyed, so the 413 response reaches the client. Only callers holding the API key get here.
 */
function readBody(req, limit = 8192) {
  return new Promise((resolve, reject) => {
    let n = 0;
    let tooLarge = false;
    const chunks = [];
    req.on('data', (c) => {
      if (tooLarge) return;
      n += c.length;
      if (n > limit) {
        tooLarge = true;
        chunks.length = 0;
        reject(Object.assign(new Error('Body too large'), { status: 413 }));
      } else chunks.push(c);
    });
    req.on('end', () => tooLarge || resolve(Buffer.concat(chunks).toString('utf8')));
    req.on('error', reject);
  });
}

async function handleApi(req, res, url) {
  if (!cfg.apiKey) return sendJson(res, 404, { ok: false, message: 'API disabled: set API_KEY' });
  if (!authorized(req)) return sendJson(res, 401, { ok: false, message: 'Unauthorized' });

  if (req.method === 'GET' && url.pathname === '/api/jobs') {
    const list = [...jobs.values()].sort((a, b) => b.updated - a.updated).slice(0, 25).map(jobView);
    return sendJson(res, 200, { ok: true, jobs: list });
  }
  const one = url.pathname.match(/^\/api\/jobs\/([a-z]+-[A-Za-z0-9]+)$/);
  if (req.method === 'GET' && one) {
    const job = jobs.get(one[1]);
    return job ? sendJson(res, 200, { ok: true, ...jobView(job) }) : sendJson(res, 404, { ok: false, message: 'Unknown job' });
  }

  if (req.method === 'POST' && url.pathname === '/api/grab') {
    let raw;
    try {
      raw = await readBody(req);
    } catch (e) {
      return sendJson(res, e.status || 400, { ok: false, message: e.message });
    }
    const type = req.headers['content-type'] || '';
    let input = {};
    if (/json/i.test(type) || raw.trim().startsWith('{')) {
      try {
        input = JSON.parse(raw);
      } catch {
        return sendJson(res, 400, { ok: false, message: 'Invalid JSON' });
      }
    } else if (/x-www-form-urlencoded/i.test(type)) {
      input = Object.fromEntries(new URLSearchParams(raw));
    } else {
      input = { url: raw.trim() };
    }
    const urlStr = String(url.searchParams.get('url') || input.url || '');
    const wait = Math.min(Math.max(int(url.searchParams.get('wait') ?? input.wait, 0), 0), 120);
    const retry = bool(url.searchParams.get('retry') ?? String(input.retry ?? ''), false);

    const link = parseLink(urlStr);
    if (!link) return sendJson(res, 400, { ok: false, message: '\u274C Unsupported link. Send an Apple Music song link or a Spotify track link.' });

    const job = ensureJob(link, { retry });
    if (wait) await waitFor(job, (j) => TERMINAL.has(j.state), wait * 1000);
    return sendJson(res, 200, { ok: true, ...jobView(job) });
  }
  sendJson(res, 404, { ok: false, message: 'Not found' });
}

const server = http.createServer(async (req, res) => {
  try {
    const url = new URL(req.url, 'http://localhost');
    if (url.pathname === '/healthz') return sendText(res, 200, 'ok');
    if (url.pathname.startsWith('/api/')) return await handleApi(req, res, url);
    if (req.method !== 'GET' && req.method !== 'HEAD') return sendText(res, 405, 'Method not allowed');
    if (url.pathname === '/') {
      return sendText(res, 200, `grabsong\nReplace the host of an Apple Music song link with this host.\nExample: ${selfBase(req, cfg.selfUrl)}/us/song/artist-title/123456789`);
    }
    const link = parseLink(`https://localhost${req.url}`);
    if (!link) return sendText(res, 404, 'Not a supported link');
    await handleLink(req, res, link);
  } catch (e) {
    console.error(e);
    if (!res.headersSent) sendText(res, 500, 'Internal error');
    else res.destroy();
  }
});

async function checkWritable(dir, name) {
  try {
    await fsp.access(dir, fs.constants.W_OK);
  } catch (e) {
    throw new Error(`grabsong: ${name} ${dir} is not writable by uid ${process.getuid?.()} (${e.code})`);
  }
}

async function start() {
  await fsp.mkdir(cfg.dataDir, { recursive: true });
  await checkWritable(cfg.dataDir, 'GRABSONG_DATA_DIR');
  if (cfg.quarantineDir) {
    await fsp.mkdir(cfg.quarantineDir, { recursive: true });
    await checkWritable(cfg.quarantineDir, 'GRABSONG_QUARANTINE_DIR');
    await checkWritable(cfg.libraryDir, 'GRABSONG_LIBRARY_DIR');
    await new Promise((resolve, reject) =>
      spawn('ffprobe', ['-version'], { stdio: 'ignore' })
        .on('error', () => reject(new Error('grabsong: ffprobe not found (needed for GRABSONG_QUARANTINE_DIR)')))
        .on('close', resolve),
    );
  } else {
    console.warn('grabsong: GRABSONG_QUARANTINE_DIR is not set; downloads go into the library unchecked');
  }
  await loadJobs();
  await new Promise((r) => server.listen(cfg.port, r));
  console.log(`grabsong on :${cfg.port} (navidrome=${cfg.navidromeUrl}, sockseek=${cfg.sockseekUrl}, api=${cfg.apiKey ? 'on' : 'off'})`);
}

module.exports = { name: 'grabsong', configure, start, port: () => cfg.port };
