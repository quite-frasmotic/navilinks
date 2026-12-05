'use strict';
/**
 * Mock upstreams for local development and tests. Zero dependencies.
 *
 *   createNavidrome()  share pages, /share/img, /share/s, Subsonic /rest/*
 *   createSockseek()   daemon job API used by grabsong
 *   createItunes()     iTunes Lookup API (APPLE_LOOKUP_URL)
 *   createSpotapi()    grabsong's spotapi sidecar (SPOTAPI_URL)
 *
 * `node dev/mocks.js` starts all four with seed data (see SEED below).
 * The shapes follow what fxdrome/grabsong parse; they are not verified against
 * the real services.
 */

const http = require('node:http');
const crypto = require('node:crypto');
const zlib = require('node:zlib');
const fs = require('node:fs');
const path = require('node:path');

// ------------------------------------------------------------ helpers

function listen(handler, port = 0, host = '127.0.0.1') {
  return new Promise((resolve, reject) => {
    const server = http.createServer((req, res) => {
      Promise.resolve(handler(req, res)).catch((e) => {
        console.error('[mock]', e);
        if (!res.headersSent) res.writeHead(500);
        res.end();
      });
    });
    server.on('error', reject);
    server.listen(port, host, () => {
      const p = server.address().port;
      resolve({
        server,
        port: p,
        url: `http://${host === '0.0.0.0' ? '127.0.0.1' : host}:${p}`,
        close: () => new Promise((r) => { server.closeAllConnections?.(); server.close(() => r()); }),
      });
    });
  });
}

function json(res, status, obj) {
  res.writeHead(status, { 'Content-Type': 'application/json' });
  res.end(JSON.stringify(obj));
}

function readBody(req) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => resolve(Buffer.concat(chunks).toString('utf8')));
    req.on('error', reject);
  });
}

const CRC_TABLE = Array.from({ length: 256 }, (_, n) => {
  let c = n;
  for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
  return c >>> 0;
});
function crc32(buf) {
  let c = 0xffffffff;
  for (const b of buf) c = CRC_TABLE[(c ^ b) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

/** Solid-colour RGB PNG. */
function makePng(size = 64, rgb = [91, 95, 213]) {
  const chunk = (type, data) => {
    const len = Buffer.alloc(4);
    len.writeUInt32BE(data.length);
    const td = Buffer.concat([Buffer.from(type), data]);
    const crc = Buffer.alloc(4);
    crc.writeUInt32BE(crc32(td));
    return Buffer.concat([len, td, crc]);
  };
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(size, 0);
  ihdr.writeUInt32BE(size, 4);
  ihdr[8] = 8; // bit depth
  ihdr[9] = 2; // RGB
  const row = Buffer.concat([Buffer.from([0]), Buffer.alloc(size * 3).map((_, i) => rgb[i % 3])]);
  const raw = Buffer.concat(Array.from({ length: size }, () => row));
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk('IHDR', ihdr),
    chunk('IDAT', zlib.deflateSync(raw)),
    chunk('IEND', Buffer.alloc(0)),
  ]);
}

/** 16-bit mono PCM WAV with a sine tone. */
function makeWav(seconds = 2, hz = 440, rate = 8000) {
  const n = Math.round(seconds * rate);
  const buf = Buffer.alloc(44 + n * 2);
  buf.write('RIFF', 0);
  buf.writeUInt32LE(36 + n * 2, 4);
  buf.write('WAVEfmt ', 8);
  buf.writeUInt32LE(16, 16);
  buf.writeUInt16LE(1, 20); // PCM
  buf.writeUInt16LE(1, 22); // mono
  buf.writeUInt32LE(rate, 24);
  buf.writeUInt32LE(rate * 2, 28);
  buf.writeUInt16LE(2, 32);
  buf.writeUInt16LE(16, 34);
  buf.write('data', 36);
  buf.writeUInt32LE(n * 2, 40);
  for (let i = 0; i < n; i++) buf.writeInt16LE(Math.round(Math.sin((2 * Math.PI * hz * i) / rate) * 8000), 44 + i * 2);
  return buf;
}

/**
 * Navidrome renders `window.__SHARE_INFO__ = "<json>"` through Go's html/template,
 * which escapes <, >, &, quotes etc. inside the JS string literal.
 * style 'u' uses \u00NN escapes (what Go emits); 'x' uses \xNN (the fallback path in fxdrome).
 */
function sharePage(info, style = 'u') {
  const lit = JSON.stringify(JSON.stringify(info)).replace(/[<>&'+]/g, (c) => {
    const hex = c.charCodeAt(0).toString(16).padStart(2, '0');
    return style === 'x' ? `\\x${hex}` : `\\u00${hex}`;
  });
  return `<!doctype html><html><head><title>Navidrome</title></head><body>
<script>
  window.__APP_CONFIG__ = "{}";
  window.__SHARE_INFO__ = ${lit};
</script>
<div id="root">Mock Navidrome share page</div>
</body></html>`;
}

// ---------------------------------------------------------- Navidrome

function createNavidrome({ user = 'dev', password = 'dev', audioSeconds = 2 } = {}) {
  const png = makePng();
  const wav = makeWav(audioSeconds);
  const state = {
    shares: new Map(), // id -> { info, status, style, rawHtml }
    covers: new Set(), // track tokens that have artwork
    mimes: new Map(), // track token -> content-type override
    songs: [], // library: { id, title, artist, album, duration }
    pending: [], // songs that appear in the library after the next startScan
    scans: 0,
    nextShare: 1,
    requests: [], // { method, path, query }
  };

  const api = {
    state,
    /** tracks: [{ id (token), title, artist, album, duration, cover? }] */
    addShare(id, { description = '', tracks = [], status, style, rawHtml } = {}) {
      const info = {
        id,
        description,
        tracks: tracks.map((t) => ({ updatedAt: '2026-01-01T00:00:00Z', ...t, cover: undefined })),
      };
      for (const t of tracks) if (t.cover !== false) state.covers.add(t.id);
      state.shares.set(id, { info, status, style, rawHtml });
    },
    addSong(song) {
      state.songs.push(song);
    },
    addPending(song) {
      state.pending.push(song);
    },
    hits(prefix) {
      return state.requests.filter((r) => r.path.startsWith(prefix));
    },
    handler,
  };

  function subsonicAuthOk(q) {
    const t = crypto.createHash('md5').update(password + (q.get('s') || '')).digest('hex');
    return q.get('u') === user && q.get('t') === t;
  }

  function subsonic(res, payload) {
    json(res, 200, { 'subsonic-response': { status: 'ok', version: '1.16.1', type: 'navidrome', ...payload } });
  }
  function subsonicError(res, code, message) {
    json(res, 200, { 'subsonic-response': { status: 'failed', version: '1.16.1', error: { code, message } } });
  }

  async function handler(req, res) {
    const u = new URL(req.url, 'http://x');
    const p = u.pathname;
    state.requests.push({ method: req.method, path: p, query: Object.fromEntries(u.searchParams) });
    let m;

    if ((m = p.match(/^\/share\/img\/([^/]+)$/))) {
      if (!state.covers.has(m[1])) return json(res, 404, { error: 'no artwork' });
      res.writeHead(200, { 'Content-Type': 'image/png', 'Content-Length': png.length });
      return res.end(req.method === 'HEAD' ? undefined : png);
    }
    if ((m = p.match(/^\/share\/s\/([^/]+)$/))) {
      res.writeHead(200, { 'Content-Type': state.mimes.get(m[1]) || 'audio/wav', 'Content-Length': wav.length });
      return res.end(req.method === 'HEAD' ? undefined : wav);
    }
    if ((m = p.match(/^\/share\/([^/]+)$/))) {
      const s = state.shares.get(m[1]);
      if (!s) {
        res.writeHead(404, { 'Content-Type': 'text/plain' });
        return res.end('share not found');
      }
      if (s.status) {
        res.writeHead(s.status, { 'Content-Type': 'text/plain' });
        return res.end('mock status');
      }
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
      return res.end(s.rawHtml ?? sharePage(s.info, s.style));
    }

    if ((m = p.match(/^\/rest\/([A-Za-z0-9]+?)(?:\.view)?$/))) {
      const q = u.searchParams;
      if (!subsonicAuthOk(q)) return subsonicError(res, 40, 'Wrong username or password');
      switch (m[1]) {
        case 'ping':
          return subsonic(res, {});
        case 'startScan':
          state.scans++;
          state.songs.push(...state.pending.splice(0));
          return subsonic(res, { scanStatus: { scanning: true, count: state.songs.length } });
        case 'search3': {
          const words = (q.get('query') || '').toLowerCase().split(/\s+/).filter(Boolean);
          const song = state.songs.filter((s) => words.some((w) => s.title.toLowerCase().includes(w)));
          return subsonic(res, { searchResult3: song.length ? { song } : {} });
        }
        case 'createShare': {
          const song = state.songs.find((s) => s.id === q.get('id'));
          if (!song) return subsonicError(res, 70, 'Song not found');
          const id = `mockshare${state.nextShare++}`;
          api.addShare(id, { tracks: [{ id: `tok.${song.id}`, title: song.title, artist: song.artist, album: song.album, duration: song.duration }] });
          return subsonic(res, { shares: { share: [{ id, url: `http://internal-host/share/${id}` }] } });
        }
        case 'getShares':
          return subsonic(res, { shares: { share: [...state.shares.keys()].map((id) => ({ id })) } });
        default:
          return subsonicError(res, 0, `mock does not implement ${m[1]}`);
      }
    }
    json(res, 404, { error: 'not found' });
  }

  return api;
}

// ----------------------------------------------------------- Sockseek

/**
 * plan(body) decides each job's fate:
 *   { outcome: 'Succeeded'|'PartialSuccess'|'Skipped'|'Failed', polls: n, failureReason, failureMessage, failureDetail }
 *   { submitStatus: 500 } makes the submit call fail.
 *   { hang: true } never finishes.
 *   { downloadPath: '/x/y.flac' } overrides the reported path.
 * onDone(body, downloadPath) runs once when a job succeeds (used to write the file and to put the
 * song into mock Navidrome). The default path is <outputParentDir or /music>/<artist>/<artist> - <title>.<ext>.
 */
function createSockseek({ plan = () => ({ outcome: 'Succeeded', polls: 1 }), onDone = () => {} } = {}) {
  const state = { jobs: new Map(), next: 1, submitted: [], cancelled: [] };
  const api = { state, handler, setPlan: (fn) => (plan = fn), setOnDone: (fn) => (onDone = fn) };

  async function handler(req, res) {
    const p = new URL(req.url, 'http://x').pathname;
    let m;
    if (req.method === 'POST' && p === '/api/jobs/downloads/song') {
      const body = JSON.parse((await readBody(req)) || '{}');
      state.submitted.push(body);
      const pl = plan(body) || {};
      if (pl.submitStatus) return json(res, pl.submitStatus, { message: 'mock submit failure' });
      const jobId = `job-${state.next++}`;
      state.jobs.set(jobId, { body, plan: pl, polls: 0, done: false });
      return json(res, 202, { jobId, lifecycleState: 'Queued' });
    }
    if (req.method === 'GET' && (m = p.match(/^\/api\/jobs\/([^/]+)$/))) {
      const j = state.jobs.get(m[1]);
      if (!j) return json(res, 404, { message: 'no such job' });
      j.polls++;
      if (j.cancelled) return json(res, 200, { summary: { lifecycleState: 'Terminal', terminalOutcome: 'Failed', failureReason: 'Cancelled' } });
      if (j.plan.hang || j.polls < (j.plan.polls ?? 1)) {
        return json(res, 200, { summary: { lifecycleState: 'Running', activityPhase: 'Downloading' } });
      }
      const outcome = j.plan.outcome || 'Succeeded';
      const ok = ['Succeeded', 'PartialSuccess', 'Skipped'].includes(outcome);
      const q = j.body.songQuery;
      const downloadPath =
        j.plan.downloadPath ??
        path.posix.join(j.body.options?.outputParentDir || '/music', q.artist, `${q.artist} - ${q.title}.${j.plan.ext || 'flac'}`);
      if (ok && !j.done) {
        j.done = true;
        await onDone(j.body, downloadPath);
      }
      return json(res, 200, {
        summary: {
          lifecycleState: 'Terminal',
          terminalOutcome: outcome,
          failureReason: j.plan.failureReason,
          failureMessage: j.plan.failureMessage,
          failureDetail: j.plan.failureDetail,
          skipReason: outcome === 'Skipped' ? 'AlreadyExists' : undefined,
        },
        payload: ok ? { downloadPath } : null,
      });
    }
    if (req.method === 'POST' && (m = p.match(/^\/api\/jobs\/([^/]+)\/cancel$/))) {
      const j = state.jobs.get(m[1]);
      if (j) j.cancelled = true;
      state.cancelled.push(m[1]);
      return json(res, 200, { ok: true });
    }
    json(res, 404, { message: 'not found' });
  }
  return api;
}

// ------------------------------------------------------ iTunes lookup

/** tracks: { [trackId]: { artist, title, album, durationSec, year, storefronts? } } */
function createItunes(tracks = {}) {
  const state = { tracks, requests: [], failStatus: 0 };
  async function handler(req, res) {
    const u = new URL(req.url, 'http://x');
    state.requests.push(Object.fromEntries(u.searchParams));
    if (state.failStatus) return json(res, state.failStatus, {});
    const id = u.searchParams.get('id');
    const cc = u.searchParams.get('country');
    const t = state.tracks[id];
    const results = t && (!t.storefronts || t.storefronts.includes(cc))
      ? [{
          wrapperType: 'track',
          kind: 'song',
          trackId: Number(id),
          artistName: t.artist,
          trackName: t.title,
          collectionName: t.album,
          trackTimeMillis: t.durationSec * 1000,
          releaseDate: `${t.year || '2020'}-01-01T12:00:00Z`,
          artworkUrl100: `https://is1-ssl.mzstatic.com/image/thumb/mock/${id}/100x100bb.jpg`,
        }]
      : [];
    json(res, 200, { resultCount: results.length, results });
  }
  return { state, handler };
}

// ------------------------------------------------------------ spotapi

/** tracks: { [22-char id]: { artist, title, album, durationSec, year, cover } } */
function createSpotapi(tracks = {}) {
  const state = { tracks, requests: [] };
  async function handler(req, res) {
    const p = new URL(req.url, 'http://x').pathname;
    state.requests.push(p);
    if (p === '/healthz') return json(res, 200, { ok: true });
    const m = p.match(/^\/track\/([A-Za-z0-9]{22})$/);
    if (!m) return json(res, 404, { error: 'not found' });
    const t = state.tracks[m[1]];
    if (!t) return json(res, 502, { error: 'NotFound: mock has no such track' });
    json(res, 200, { artists: [t.artist], ...t });
  }
  return { state, handler };
}

// ---------------------------------------------------------- dev server

const SEED = {
  navidromeUser: 'dev',
  navidromePassword: 'dev',
  shares: {
    demo1: { description: 'Shared from the mock', tracks: [{ id: 'tok.demo1', title: 'Test Pattern', artist: 'The Mockingbirds', album: 'Fixtures', duration: 187 }] },
    nocover: { tracks: [{ id: 'tok.nocover', title: 'No Art', artist: 'Plain Band', album: 'Blank', duration: 95, cover: false }] },
    album: {
      description: 'A whole album',
      tracks: Array.from({ length: 12 }, (_, i) => ({ id: `tok.album${i + 1}`, title: `Track ${i + 1}`, artist: 'The Mockingbirds', album: 'Long Player', duration: 120 + i })),
    },
    expired: { status: 410 },
  },
  library: [{ id: 'song-1', title: 'Test Pattern', artist: 'The Mockingbirds', album: 'Fixtures', duration: 187 }],
  itunes: {
    // already in the library
    111111111: { artist: 'The Mockingbirds', title: 'Test Pattern', album: 'Fixtures', durationSec: 187, year: '2024' },
    // downloads, then appears after a scan
    222222222: { artist: 'Stub Collective', title: 'Fresh Download', album: 'New Stuff', durationSec: 201, year: '2025' },
    // Sockseek finds nothing
    333333333: { artist: 'Nobody', title: 'Unfindable', album: 'Void', durationSec: 150, year: '2025' },
  },
  spotify: {
    '4uLU6hMCjMI75M1A2tKUQC': { artist: 'Stub Collective', title: 'Fresh Download', album: 'New Stuff', durationSec: 201, year: '2025', cover: '' },
  },
};

function seedNavidrome(nd, seed = SEED) {
  for (const [id, s] of Object.entries(seed.shares)) nd.addShare(id, s);
  for (const song of seed.library) nd.addSong(song);
}

/**
 * Sockseek downloads land in Navidrome's pending list; they show up after startScan.
 * With `write` ({ from: sockseek-side output dir, to: real folder }), a WAV of the right length is
 * written where Sockseek reports it, so grabsong's quarantine check has a real file.
 */
function linkSockseek(sk, nd, write) {
  let n = 1;
  sk.setPlan((body) =>
    /unfindable/i.test(body.songQuery.title)
      ? { outcome: 'Failed', failureReason: 'NoSearchResults', polls: 2 }
      : { outcome: 'Succeeded', polls: 3, ext: write ? 'wav' : 'flac' },
  );
  sk.setOnDone((body, downloadPath) => {
    const q = body.songQuery;
    if (write) {
      const file = path.join(write.to, path.posix.relative(write.from, downloadPath));
      fs.mkdirSync(path.dirname(file), { recursive: true });
      fs.writeFileSync(file, makeWav(q.length || 30, 440, 4000));
    }
    nd.addPending({ id: `dl-${n++}`, title: q.title, artist: q.artist, album: q.album || '', duration: q.length || 0 });
  });
}

module.exports = { listen, makePng, makeWav, sharePage, createNavidrome, createSockseek, createItunes, createSpotapi, SEED, seedNavidrome, linkSockseek };

if (require.main === module) {
  const E = process.env;
  const host = E.MOCK_HOST || '127.0.0.1';
  const ports = {
    navidrome: Number(E.MOCK_NAVIDROME_PORT || 4533),
    sockseek: Number(E.MOCK_SOCKSEEK_PORT || 5030),
    spotapi: Number(E.MOCK_SPOTAPI_PORT || 8000),
    itunes: Number(E.MOCK_ITUNES_PORT || 8001),
  };
  (async () => {
    const nd = createNavidrome({ user: SEED.navidromeUser, password: SEED.navidromePassword });
    seedNavidrome(nd);
    const sk = createSockseek();
    // MOCK_SOCKSEEK_WRITE_DIR: where to really write downloads (shared with grabsong's quarantine).
    let write = null;
    if (E.MOCK_SOCKSEEK_WRITE_DIR) {
      process.umask(0); // dev only: let grabsong (another uid in Docker) delete what we write
      fs.mkdirSync(E.MOCK_SOCKSEEK_WRITE_DIR, { recursive: true });
      fs.chmodSync(E.MOCK_SOCKSEEK_WRITE_DIR, 0o777);
      write = { from: E.MOCK_SOCKSEEK_OUTPUT_DIR || '/quarantine', to: E.MOCK_SOCKSEEK_WRITE_DIR };
    }
    linkSockseek(sk, nd, write);
    const logged = (name, h) => (req, res) => {
      console.log(`[mock ${name}] ${req.method} ${req.url}`);
      return h(req, res);
    };
    await listen(logged('navidrome', nd.handler), ports.navidrome, host);
    await listen(logged('sockseek', sk.handler), ports.sockseek, host);
    await listen(logged('spotapi', createSpotapi(SEED.spotify).handler), ports.spotapi, host);
    await listen(logged('itunes', createItunes(SEED.itunes).handler), ports.itunes, host);
    console.log(`[mock] navidrome :${ports.navidrome}  sockseek :${ports.sockseek}  spotapi :${ports.spotapi}  itunes :${ports.itunes}  (on ${host})`);
  })().catch((e) => {
    console.error(e);
    process.exit(1);
  });
}
