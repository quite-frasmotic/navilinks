'use strict';
/**
 * fxdrome
 *
 * Serves OpenGraph/Twitter-card metadata for Navidrome share links so that
 * Discord (and other link unfurlers) show a proper embed. Real users who open
 * the link are redirected to the actual Navidrome share page.
 *
 * Modes (EMBED_MODE):
 *   video  - cover art + audio are muxed into a cached MP4 (needs ffmpeg).
 *            Discord renders og:video as an inline player.
 *   audio  - experimental: og:audio pointing straight at Navidrome's stream. No encoding. Default.
 *   audio-video - experimental: og:audio plus og:video pointing at the same raw stream.
 *   image  - title/artist/album + cover art only, no player.
 *
 * In video mode, FXDROME_PREWARM=true (plus NAVIDROME_USER/NAVIDROME_PASSWORD) makes fxdrome
 * poll the Subsonic getShares API and encode new shares before anyone posts them.
 */

const http = require('node:http');
const fs = require('node:fs');
const fsp = require('node:fs/promises');
const path = require('node:path');
const crypto = require('node:crypto');
const { spawn } = require('node:child_process');
const { trim, int, bool, sleep, isBot, esc, fmtDuration, sendText, selfBase, subsonicQuery } = require('./lib');

const cfg = {};

/** Reads config from env. Returns a list of errors (empty when valid). */
function configure(E) {
  Object.assign(cfg, {
    port: int(E.FXDROME_PORT, 3000),
    publicUrl: trim(E.NAVIDROME_PUBLIC_URL), // used in redirects, cover and share URLs
    internalUrl: trim(E.NAVIDROME_URL || E.NAVIDROME_PUBLIC_URL), // used for server-side fetches and ffmpeg input
    selfUrl: trim(E.FXDROME_PUBLIC_URL), // this service's public URL; derived from headers if empty
    mode: (E.EMBED_MODE || 'audio').toLowerCase(),
    siteName: E.SITE_NAME || 'Navidrome',
    themeColor: E.THEME_COLOR || '#5b5fd5',
    size: int(E.VIDEO_SIZE, 640) - (int(E.VIDEO_SIZE, 640) % 2), // square, even number
    audioBitrate: E.AUDIO_BITRATE || '128k',
    maxDuration: int(E.MAX_DURATION_S, 600),
    maxBytes: int(E.MAX_VIDEO_MB, 10) * 1024 * 1024,
    warmWaitMs: int(E.FXDROME_WARM_WAIT_MS, 4000),
    cacheDir: E.FXDROME_CACHE_DIR || '/data/fxdrome',
    cacheTtlMs: int(E.CACHE_TTL_HOURS, 168) * 3600 * 1000,
    ffmpegJobs: int(E.FFMPEG_JOBS, 2),
    ffmpegTimeoutMs: int(E.FFMPEG_TIMEOUT_S, 120) * 1000,
    shareCacheMs: 60 * 1000,
    // Pre-encoding of new shares (video mode only) needs Subsonic credentials.
    prewarm: bool(E.FXDROME_PREWARM, false),
    user: E.NAVIDROME_USER || '',
    password: E.NAVIDROME_PASSWORD || '',
    prewarmIntervalMs: int(E.PREWARM_INTERVAL_S, 15) * 1000,
  });
  const errors = [];
  if (!cfg.publicUrl) errors.push('NAVIDROME_PUBLIC_URL is required (e.g. https://navidrome.example.com)');
  if (!['video', 'audio', 'audio-video', 'image'].includes(cfg.mode)) {
    errors.push(`EMBED_MODE must be one of video, audio, audio-video, image; got "${cfg.mode}"`);
  }
  if (cfg.prewarm && (!cfg.user || !cfg.password)) errors.push('FXDROME_PREWARM needs NAVIDROME_USER and NAVIDROME_PASSWORD');
  return errors;
}

const httpError = (status, message) => Object.assign(new Error(message), { status });

// ---------------------------------------------------- Navidrome share data

/**
 * Navidrome renders `window.__SHARE_INFO__ = {{ .ShareInfo }}` through Go's
 * html/template, where ShareInfo is a JSON *string*, so the page contains a
 * quoted JS string literal whose content is JSON. Parse twice.
 */
function parseShare(html) {
  const marker = 'window.__SHARE_INFO__';
  const i = html.indexOf(marker);
  if (i < 0) throw httpError(502, 'share info not found in upstream page');
  const rest = html.slice(i + marker.length).replace(/^\s*=\s*/, '');
  const lit = /^"(?:[^"\\]|\\.)*"/.exec(rest);
  if (!lit) throw httpError(502, 'unexpected share info format');

  let jsonText;
  try {
    jsonText = JSON.parse(lit[0]);
  } catch {
    // Fallback for \xNN escapes, which are valid JS but not JSON.
    jsonText = JSON.parse(lit[0].replace(/\\x([0-9a-fA-F]{2})/g, '\\u00$1'));
  }
  if (!jsonText) throw httpError(404, 'not a share page');

  const data = JSON.parse(jsonText);
  if (!data || !Array.isArray(data.tracks) || data.tracks.length === 0) throw httpError(404, 'share has no tracks');
  for (const t of data.tracks) {
    if (!/^[\w.-]+$/.test(t.id || '')) throw httpError(502, 'unexpected track token format');
  }
  return data;
}

const shareCache = new Map();
async function loadShare(id) {
  const hit = shareCache.get(id);
  if (hit && Date.now() - hit.at < cfg.shareCacheMs) return hit.data;

  const res = await fetch(`${cfg.internalUrl}/share/${id}`, {
    headers: { 'user-agent': 'fxdrome' },
    redirect: 'manual',
    signal: AbortSignal.timeout(8000),
  });
  if (!res.ok) throw httpError([404, 410].includes(res.status) ? res.status : 502, `upstream returned ${res.status}`);

  const data = parseShare(await res.text());
  shareCache.set(id, { at: Date.now(), data });
  if (shareCache.size > 500) shareCache.delete(shareCache.keys().next().value);
  return data;
}

// Navidrome returns 404 for /share/img/<token> when a track has no artwork.
const coverChecks = new Map();
function hasCover(track) {
  const hit = coverChecks.get(track.id);
  if (hit && Date.now() - hit.at < 10 * 60 * 1000) return hit.p;
  const p = fetch(`${cfg.internalUrl}/share/img/${track.id}?size=${cfg.size}`, {
    headers: { 'user-agent': 'fxdrome' },
    redirect: 'manual',
    signal: AbortSignal.timeout(8000),
  })
    .then(async (r) => {
      await r.body?.cancel();
      return r.ok && /^image\//.test(r.headers.get('content-type') || '');
    })
    .catch(() => {
      coverChecks.delete(track.id); // don't remember transient failures
      return false;
    });
  coverChecks.set(track.id, { at: Date.now(), p });
  if (coverChecks.size > 1000) coverChecks.delete(coverChecks.keys().next().value);
  return p;
}

// Content-Type of the raw share stream, for og:audio:type. Memoized per track token.
const mimeChecks = new Map();
function streamMime(track) {
  const hit = mimeChecks.get(track.id);
  if (hit) return hit;
  const p = fetch(`${cfg.internalUrl}/share/s/${track.id}`, {
    headers: { 'user-agent': 'fxdrome' },
    redirect: 'manual',
    signal: AbortSignal.timeout(8000),
  })
    .then(async (r) => {
      await r.body?.cancel();
      const ct = (r.headers.get('content-type') || '').split(';')[0].trim();
      return r.ok && /^(audio|application)\//.test(ct) ? ct : 'audio/mpeg';
    })
    .catch(() => {
      mimeChecks.delete(track.id);
      return 'audio/mpeg';
    });
  mimeChecks.set(track.id, p);
  if (mimeChecks.size > 1000) mimeChecks.delete(mimeChecks.keys().next().value);
  return p;
}

// -------------------------------------------------------- video generation

let running = 0;
const waiting = [];
function limit(fn) {
  return new Promise((resolve, reject) => {
    const run = async () => {
      running++;
      try {
        resolve(await fn());
      } catch (e) {
        reject(e);
      } finally {
        running--;
        const next = waiting.shift();
        if (next) next();
      }
    };
    running < cfg.ffmpegJobs ? run() : waiting.push(run);
  });
}

function runFfmpeg(args) {
  return new Promise((resolve, reject) => {
    const p = spawn('ffmpeg', args, { stdio: ['ignore', 'ignore', 'pipe'] });
    let err = '';
    p.stderr.on('data', (d) => (err = (err + d).slice(-2000)));
    const timer = setTimeout(() => p.kill('SIGKILL'), cfg.ffmpegTimeoutMs);
    p.on('error', (e) => {
      clearTimeout(timer);
      reject(e);
    });
    p.on('close', (code) => {
      clearTimeout(timer);
      code === 0 ? resolve() : reject(new Error(`ffmpeg exited with ${code}: ${err.trim()}`));
    });
  });
}

async function buildVideo(id, t) {
  const t0 = Date.now();
  const share = await loadShare(id);
  const track = share.tracks[t];
  if (!track) throw httpError(404, 'no such track');

  const cover = await hasCover(track);
  const key = crypto
    .createHash('sha1')
    .update([id, t, track.updatedAt, cover, cfg.size, cfg.audioBitrate, cfg.maxDuration].join('|'))
    .digest('hex');
  const file = path.join(cfg.cacheDir, `${key}.mp4`);
  const exists = () => fsp.access(file).then(() => true, () => false);
  if (await exists()) return file;

  return limit(async () => {
    if (await exists()) return file;
    const S = cfg.size;
    const tmp = `${file}.${process.pid}.tmp.mp4`;
    const args = [
      '-nostdin', '-hide_banner', '-loglevel', 'error', '-y',
      // Video source: cover art, or a plain dark background when the track has none.
      ...(cover
        ? ['-loop', '1', '-framerate', '5', '-i', `${cfg.internalUrl}/share/img/${track.id}?size=${S}`]
        : ['-f', 'lavfi', '-i', `color=c=0x1f2937:s=${S}x${S}:r=5`]),
      '-i', `${cfg.internalUrl}/share/s/${track.id}`,
      '-map', '0:v:0', '-map', '1:a:0',
      '-vf', cover
        ? `scale=${S}:${S}:force_original_aspect_ratio=decrease,pad=${S}:${S}:(ow-iw)/2:(oh-ih)/2:color=black,format=yuv420p`
        : 'format=yuv420p',
      '-c:v', 'libx264', '-tune', 'stillimage', '-preset', 'veryfast', '-r', '5',
      '-c:a', 'aac', '-b:a', cfg.audioBitrate,
      '-shortest', '-t', String(cfg.maxDuration),
      '-movflags', '+faststart', '-f', 'mp4', tmp,
    ];
    try {
      const tEnc = Date.now();
      await runFfmpeg(args);
      const { size } = await fsp.stat(tmp);
      console.log(`[video] ${id}:${t} encoded: ffmpeg ${Date.now() - tEnc} ms, total ${Date.now() - t0} ms, ${(size / 1024).toFixed(0)} KiB, cover=${cover}`);
      if (size > cfg.maxBytes) throw httpError(413, `video is ${(size / 1048576).toFixed(1)} MiB, over MAX_VIDEO_MB`);
      await fsp.rename(tmp, file);
      return file;
    } catch (e) {
      await fsp.rm(tmp, { force: true });
      throw e;
    }
  });
}

const jobs = new Map();
function ensureVideo(id, t) {
  const k = `${id}:${t}`;
  if (jobs.has(k)) return jobs.get(k);
  const p = buildVideo(id, t);
  jobs.set(k, p);
  p.then(
    () => jobs.delete(k),
    (e) => {
      console.error(`[video] ${k}: ${e.message}`);
      setTimeout(() => jobs.delete(k), 30000).unref(); // don't retry failures immediately
    },
  );
  return p;
}

async function serveFile(req, res, file, type) {
  const st = await fsp.stat(file);
  const headers = { 'Content-Type': type, 'Accept-Ranges': 'bytes', 'Cache-Control': 'public, max-age=86400' };
  let start = 0;
  let end = st.size - 1;
  let status = 200;

  const m = /^bytes=(\d*)-(\d*)$/.exec(req.headers.range || '');
  if (m && (m[1] || m[2])) {
    if (m[1] === '') {
      start = Math.max(0, st.size - parseInt(m[2], 10));
    } else {
      start = parseInt(m[1], 10);
      if (m[2]) end = Math.min(end, parseInt(m[2], 10));
    }
    if (start > end || start >= st.size) {
      res.writeHead(416, { 'Content-Range': `bytes */${st.size}` });
      return res.end();
    }
    status = 206;
    headers['Content-Range'] = `bytes ${start}-${end}/${st.size}`;
  }
  headers['Content-Length'] = end - start + 1;
  res.writeHead(status, headers);
  if (req.method === 'HEAD') return res.end();
  fs.createReadStream(file, { start, end })
    .on('error', () => res.destroy())
    .pipe(res);
}

// ------------------------------------------------------------- embed HTML

function embedHtml({ req, id, share, t, video, audio, cover: hasArt }) {
  const track = share.tracks[t];
  const single = share.tracks.length === 1;
  const playable = video || !!audio?.asVideo;
  const realUrl = `${cfg.publicUrl}/share/${id}`;
  const cover = hasArt ? `${cfg.publicUrl}/share/img/${track.id}?size=${cfg.size}` : null;

  const title = single
    ? [track.artist, track.title].filter(Boolean).join(' — ') || 'Untitled'
    : share.description || track.album || `${share.tracks.length} tracks`;

  const lines = [];
  if (single) {
    if (share.description) lines.push(share.description);
    lines.push([track.album, fmtDuration(track.duration)].filter(Boolean).join(' • '));
  } else {
    if (share.description && share.description !== title) lines.push(share.description);
    share.tracks.slice(0, 10).forEach((x, i) => {
      lines.push(`${i + 1}. ${x.artist ? x.artist + ' — ' : ''}${x.title} (${fmtDuration(x.duration)})`);
    });
    if (share.tracks.length > 10) lines.push(`+${share.tracks.length - 10} more`);
  }

  const m = [
    ['property', 'og:site_name', cfg.siteName],
    ['property', 'og:type', playable ? 'video.other' : 'music.song'],
    ['property', 'og:url', realUrl],
    ['property', 'og:title', title],
    ['property', 'og:description', lines.join('\n')],
    ['name', 'theme-color', cfg.themeColor],
    ['name', 'twitter:card', playable ? 'player' : 'summary'],
    ['name', 'twitter:title', title],
  ];
  if (cover) {
    m.push(
      ['property', 'og:image', cover],
      ['property', 'og:image:width', cfg.size],
      ['property', 'og:image:height', cfg.size],
      ['name', 'twitter:image', cover],
    );
  }
  if (video) {
    const v = `${selfBase(req, cfg.selfUrl)}/share/${id}/video.mp4?t=${t}`;
    m.push(
      ['property', 'og:video', v],
      ['property', 'og:video:url', v],
      ['property', 'og:video:secure_url', v],
      ['property', 'og:video:type', 'video/mp4'],
      ['property', 'og:video:width', cfg.size],
      ['property', 'og:video:height', cfg.size],
      ['name', 'twitter:player:stream', v],
      ['name', 'twitter:player:stream:content_type', 'video/mp4'],
    );
  }

  if (audio) {
    m.push(
      ['property', 'og:audio', audio.url],
      ['property', 'og:audio:secure_url', audio.url],
      ['property', 'og:audio:type', audio.mime],
    );
    if (audio.asVideo) {
      m.push(
        ['property', 'og:video', audio.url],
        ['property', 'og:video:url', audio.url],
        ['property', 'og:video:secure_url', audio.url],
        ['property', 'og:video:type', audio.mime],
        ['name', 'twitter:player:stream', audio.url],
        ['name', 'twitter:player:stream:content_type', audio.mime],
      );
    }
  }

  return `<!doctype html>
<html lang="en"><head>
<meta charset="utf-8">
<title>${esc(title)}</title>
${m.map(([k, n, c]) => `<meta ${k}="${n}" content="${esc(c)}">`).join('\n')}
<meta http-equiv="refresh" content="0;url=${esc(realUrl)}">
<link rel="canonical" href="${esc(realUrl)}">
</head><body><a href="${esc(realUrl)}">${esc(title)}</a></body></html>
`;
}

// ---------------------------------------------------------------- routes

async function handleShare(req, res, id, url) {
  const realUrl = `${cfg.publicUrl}/share/${id}`;
  if (!isBot(req) || url.searchParams.has('direct')) {
    res.writeHead(302, { Location: realUrl, 'Cache-Control': 'no-store' });
    return res.end();
  }

  let share;
  try {
    share = await loadShare(id);
  } catch (e) {
    console.error(`[share] ${id}: ${e.message}`);
    return sendText(res, e.status || 502, e.status === 410 ? 'Share expired' : e.status === 404 ? 'Share not found' : 'Upstream error');
  }

  const t = Math.min(Math.max(int(url.searchParams.get('t'), 0), 0), share.tracks.length - 1);

  const started = Date.now();
  let video = false;
  let audio = null;
  let outcome = '-';
  if (cfg.mode === 'audio' || cfg.mode === 'audio-video') {
    const tr = share.tracks[t];
    audio = { url: `${cfg.publicUrl}/share/s/${tr.id}`, mime: await streamMime(tr), asVideo: cfg.mode === 'audio-video' };
  }
  if (cfg.mode === 'video') {
    // Start (or reuse) the encode and wait briefly. If it fails, fall back to an
    // image-only embed; if it is still running, advertise the video anyway and
    // let the /video.mp4 request wait for it.
    const result = await Promise.race([
      ensureVideo(id, t).then(() => 'ok', () => 'fail'),
      sleep(cfg.warmWaitMs).then(() => 'pending'),
    ]);
    video = result !== 'fail';
    outcome = result;
  }

  const cover = await hasCover(share.tracks[t]);
  console.log(`[embed] ${id}:${t} mode=${cfg.mode} video=${outcome} cover=${cover} in ${Date.now() - started} ms ua="${(req.headers['user-agent'] || '').slice(0, 40)}"`);
  res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'public, max-age=60' });
  res.end(req.method === 'HEAD' ? undefined : embedHtml({ req, id, share, t, video, audio, cover }));
}

async function handleVideo(req, res, id, url) {
  if (cfg.mode !== 'video') return sendText(res, 404, 'Video mode disabled');
  let share;
  try {
    share = await loadShare(id);
  } catch (e) {
    return sendText(res, e.status || 502, 'Share unavailable');
  }
  const t = Math.min(Math.max(int(url.searchParams.get('t'), 0), 0), share.tracks.length - 1);
  try {
    const waitStart = Date.now();
    const file = await ensureVideo(id, t);
    console.log(`[video] ${id}:${t} requested (${req.headers.range ? 'range ' + req.headers.range : 'full'}), waited ${Date.now() - waitStart} ms`);
    await serveFile(req, res, file, 'video/mp4');
  } catch (e) {
    sendText(res, e.status || 503, 'Video unavailable');
  }
}

const ID = '([A-Za-z0-9_-]{1,64})';
const server = http.createServer(async (req, res) => {
  try {
    if (req.method !== 'GET' && req.method !== 'HEAD') return sendText(res, 405, 'Method not allowed');
    const url = new URL(req.url, 'http://localhost');
    const p = url.pathname;
    let m;
    if (p === '/healthz') return sendText(res, 200, 'ok');
    if (p === '/') {
      return sendText(res, 200, `fxdrome\nReplace the host of a Navidrome share link with this host.\nExample: ${selfBase(req, cfg.selfUrl)}/share/<id>`);
    }
    if ((m = p.match(new RegExp(`^/share/${ID}/?$`)))) return await handleShare(req, res, m[1], url);
    if ((m = p.match(new RegExp(`^/share/${ID}/video\\.mp4$`)))) return await handleVideo(req, res, m[1], url);
    sendText(res, 404, 'Not found');
  } catch (e) {
    console.error(e);
    if (!res.headersSent) sendText(res, 500, 'Internal error');
    else res.destroy();
  }
});

async function cleanCache() {
  try {
    for (const f of await fsp.readdir(cfg.cacheDir)) {
      const fp = path.join(cfg.cacheDir, f);
      const st = await fsp.stat(fp);
      if (Date.now() - st.mtimeMs > cfg.cacheTtlMs) await fsp.rm(fp, { force: true });
    }
  } catch (e) {
    console.error('[cache] cleanup failed:', e.message);
  }
}

// ---------------------------------------------------------------- pre-warming

const prewarmSeen = new Set();
let prewarmFirst = true;
let prewarmLastError = '';

async function pollShares() {
  const qs = subsonicQuery({ user: cfg.user, password: cfg.password, client: 'fxdrome' });
  const res = await fetch(`${cfg.internalUrl}/rest/getShares?${qs}`, { signal: AbortSignal.timeout(10000) });
  if (!res.ok) throw new Error(`getShares HTTP ${res.status}`);
  const body = (await res.json())['subsonic-response'];
  if (!body || body.status !== 'ok') throw new Error(`getShares failed: ${body?.error?.message || 'unknown error'}`);

  const ids = (body.shares?.share || []).map((x) => x.id).filter((x) => /^[A-Za-z0-9_-]{1,64}$/.test(x || ''));
  for (const id of ids) {
    if (prewarmSeen.has(id)) continue;
    prewarmSeen.add(id);
    if (prewarmFirst) continue; // existing shares at startup are not encoded
    console.log(`[prewarm] new share ${id}`);
    ensureVideo(id, 0).catch(() => {}); // errors are logged by ensureVideo
  }
  prewarmFirst = false;
}

function startPrewarm() {
  const tick = async () => {
    try {
      await pollShares();
      prewarmLastError = '';
    } catch (e) {
      if (e.message !== prewarmLastError) console.error(`[prewarm] ${e.message}`);
      prewarmLastError = e.message;
    }
  };
  tick();
  setInterval(tick, cfg.prewarmIntervalMs).unref();
  console.log(`[prewarm] polling getShares every ${cfg.prewarmIntervalMs / 1000}s as "${cfg.user}"`);
}

async function start() {
  if (cfg.mode === 'video' && cfg.prewarm) startPrewarm();
  if (cfg.mode === 'video') {
    await fsp.mkdir(cfg.cacheDir, { recursive: true });
    await cleanCache();
    setInterval(cleanCache, 3600 * 1000).unref();
  }
  await new Promise((r) => server.listen(cfg.port, r));
  console.log(`fxdrome on :${cfg.port} (mode=${cfg.mode}, upstream=${cfg.internalUrl})`);
}

module.exports = { name: 'fxdrome', configure, start, port: () => cfg.port };
