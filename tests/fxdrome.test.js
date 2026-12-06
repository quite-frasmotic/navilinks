'use strict';
// fxdrome black-box tests: server.js runs as a child process against mock Navidrome.

const { describe, it, before, after } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const { listen, createNavidrome, sharePage } = require('../dev/mocks');
const { BOT_UA, HAS_FFMPEG, tmpDir, startService, req, metaTags, until, sleep } = require('./helpers');

const PUBLIC = 'https://navidrome.example.test';
const SELF = 'https://fxdrome.example.test';

const track = (n, extra = {}) => ({ id: `tok.t${n}`, title: `Song ${n}`, artist: 'Artist', album: 'Album', duration: 187, ...extra });

async function withNavidrome() {
  const nd = createNavidrome({ user: 'dev', password: 'dev' });
  nd.addShare('single', { description: 'hello', tracks: [track(1)] });
  nd.addShare('nocover', { tracks: [track(2, { cover: false })] });
  nd.addShare('album', { description: 'Whole album', tracks: Array.from({ length: 12 }, (_, i) => track(100 + i)) });
  nd.addShare('three', { tracks: [track(201), track(202), track(203)] });
  nd.addShare('evil', { tracks: [track(3, { title: '<script>alert("x")</script>', artist: `Tom & Jerry's` })] });
  nd.addShare('xescape', { style: 'x', tracks: [track(4, { title: 'A <b> & C' })] });
  nd.addShare('gone', { status: 410 });
  nd.addShare('broken', { status: 500 });
  nd.addShare('noinfo', { rawHtml: '<html><body>no share here</body></html>' });
  nd.addShare('badtoken', { tracks: [track(5, { id: 'tok/../etc' })] });
  nd.addShare('cached', { tracks: [track(6)] });
  nd.addShare('flac', { tracks: [track(7)] });
  nd.state.mimes.set('tok.t7', 'audio/flac; charset=binary');
  const srv = await listen(nd.handler);
  return { nd, srv };
}

function baseEnv(srv, extra = {}) {
  return {
    NAVIDROME_PUBLIC_URL: PUBLIC,
    NAVIDROME_URL: srv.url,
    FXDROME_PUBLIC_URL: SELF,
    FXDROME_CACHE_DIR: tmpDir('fxdrome-cache'),
    ...extra,
  };
}

describe('fxdrome: configuration', () => {
  it('exits 1 without NAVIDROME_PUBLIC_URL', async () => {
    const svc = await startService('fxdrome', {}, { wait: false });
    assert.equal(await svc.exited, 1);
    assert.match(svc.logs(), /NAVIDROME_PUBLIC_URL is required/);
  });

  it('exits 1 on an unknown EMBED_MODE', async () => {
    const svc = await startService('fxdrome', { NAVIDROME_PUBLIC_URL: PUBLIC, EMBED_MODE: 'gif' }, { wait: false });
    assert.equal(await svc.exited, 1);
    assert.match(svc.logs(), /EMBED_MODE must be one of/);
  });
});

describe('fxdrome: image mode', () => {
  let nd, srv, svc;
  before(async () => {
    ({ nd, srv } = await withNavidrome());
    svc = await startService('fxdrome', baseEnv(srv, { EMBED_MODE: 'image' }));
  });
  after(async () => {
    await svc?.stop();
    await srv?.close();
  });

  it('answers /healthz and / ', async () => {
    assert.equal((await req(`${svc.url}/healthz`)).text, 'ok\n');
    const root = await req(`${svc.url}/`);
    assert.equal(root.status, 200);
    assert.match(root.text, new RegExp(`${SELF}/share/<id>`));
  });

  it('rejects other methods and unknown paths', async () => {
    assert.equal((await req(`${svc.url}/share/single`, { method: 'POST' })).status, 405);
    assert.equal((await req(`${svc.url}/nope`)).status, 404);
    assert.equal((await req(`${svc.url}/share/bad.id`, { ua: BOT_UA })).status, 404);
    assert.equal((await req(`${svc.url}/share/${'a'.repeat(65)}`, { ua: BOT_UA })).status, 404);
  });

  it('redirects humans to the real share without touching Navidrome', async () => {
    const before = nd.hits('/share/single').length;
    const r = await req(`${svc.url}/share/single`);
    assert.equal(r.status, 302);
    assert.equal(r.headers.get('location'), `${PUBLIC}/share/single`);
    assert.equal(nd.hits('/share/single').length, before);
  });

  it('redirects bots too when ?direct is set', async () => {
    const r = await req(`${svc.url}/share/single?direct`, { ua: BOT_UA });
    assert.equal(r.status, 302);
    assert.equal(r.headers.get('location'), `${PUBLIC}/share/single`);
  });

  it('recognises the other bot user agents', async () => {
    for (const ua of ['TelegramBot (like TwitterBot)', 'Slackbot-LinkExpanding 1.0', 'facebookexternalhit/1.1', 'Mastodon/4.2.0']) {
      assert.equal((await req(`${svc.url}/share/single`, { ua })).status, 200, ua);
    }
  });

  it('serves an embed for a single track', async () => {
    const r = await req(`${svc.url}/share/single`, { ua: BOT_UA });
    assert.equal(r.status, 200);
    assert.match(r.headers.get('content-type'), /text\/html/);
    const m = metaTags(r.text);
    assert.deepEqual(m['og:title'], ['Artist — Song 1']);
    assert.deepEqual(m['og:description'], ['hello\nAlbum • 3:07']);
    assert.deepEqual(m['og:url'], [`${PUBLIC}/share/single`]);
    assert.deepEqual(m['og:type'], ['music.song']);
    assert.deepEqual(m['twitter:card'], ['summary']);
    assert.deepEqual(m['og:image'], [`${PUBLIC}/share/img/tok.t1?size=640`]);
    assert.equal(m['og:video'], undefined);
    assert.equal(m['og:audio'], undefined);
    assert.match(r.text, new RegExp(`<meta http-equiv="refresh" content="0;url=${PUBLIC}/share/single">`));
  });

  it('answers HEAD with headers only', async () => {
    const r = await req(`${svc.url}/share/single`, { ua: BOT_UA, method: 'HEAD' });
    assert.equal(r.status, 200);
    assert.equal(r.buf.length, 0);
  });

  it('omits og:image when the track has no artwork', async () => {
    const m = metaTags((await req(`${svc.url}/share/nocover`, { ua: BOT_UA })).text);
    assert.equal(m['og:image'], undefined);
    assert.deepEqual(m['og:title'], ['Artist — Song 2']);
  });

  it('escapes HTML in share metadata', async () => {
    const r = await req(`${svc.url}/share/evil`, { ua: BOT_UA });
    assert.equal(r.status, 200);
    assert.doesNotMatch(r.text, /<script>/);
    assert.match(r.text, /&lt;script&gt;alert\(&quot;x&quot;\)&lt;\/script&gt;/);
    assert.deepEqual(metaTags(r.text)['og:title'], [`Tom & Jerry's — <script>alert("x")</script>`]);
  });

  it('parses share info with \\xNN escapes', async () => {
    const r = await req(`${svc.url}/share/xescape`, { ua: BOT_UA });
    assert.equal(r.status, 200);
    assert.deepEqual(metaTags(r.text)['og:title'], ['Artist — A <b> & C']);
  });

  it('lists at most 10 tracks for multi-track shares', async () => {
    const m = metaTags((await req(`${svc.url}/share/album`, { ua: BOT_UA })).text);
    assert.deepEqual(m['og:title'], ['Whole album']);
    const lines = m['og:description'][0].split('\n');
    assert.equal(lines[0], '1. Artist — Song 100 (3:07)');
    assert.equal(lines[9], '10. Artist — Song 109 (3:07)');
    assert.equal(lines[10], '+2 more');
    assert.equal(lines.length, 11);
  });

  it('selects the track with ?t and clamps it', async () => {
    const img = async (q) => metaTags((await req(`${svc.url}/share/three${q}`, { ua: BOT_UA })).text)['og:image'][0];
    assert.match(await img('?t=1'), /tok\.t202/);
    assert.match(await img('?t=99'), /tok\.t203/);
    assert.match(await img('?t=-4'), /tok\.t201/);
    assert.match(await img('?t=abc'), /tok\.t201/);
  });

  it('maps upstream errors', async () => {
    const missing = await req(`${svc.url}/share/doesnotexist`, { ua: BOT_UA });
    assert.equal(missing.status, 404);
    assert.equal(missing.text, 'Share not found\n');
    const gone = await req(`${svc.url}/share/gone`, { ua: BOT_UA });
    assert.equal(gone.status, 410);
    assert.equal(gone.text, 'Share expired\n');
    const broken = await req(`${svc.url}/share/broken`, { ua: BOT_UA });
    assert.equal(broken.status, 502);
    assert.equal(broken.text, 'Upstream error\n');
  });

  it('returns 502 when the page has no share info', async () => {
    assert.equal((await req(`${svc.url}/share/noinfo`, { ua: BOT_UA })).status, 502);
  });

  it('rejects track tokens that are not URL-safe', async () => {
    assert.equal((await req(`${svc.url}/share/badtoken`, { ua: BOT_UA })).status, 502);
  });

  it('caches share pages for repeated bot requests', async () => {
    await req(`${svc.url}/share/cached`, { ua: BOT_UA });
    await req(`${svc.url}/share/cached`, { ua: BOT_UA });
    assert.equal(nd.hits('/share/cached').length, 1);
  });

  it('reports video.mp4 as disabled', async () => {
    const r = await req(`${svc.url}/share/single/video.mp4`);
    assert.equal(r.status, 404);
    assert.equal(r.text, 'Video mode disabled\n');
  });
});

describe('fxdrome: audio modes', () => {
  let srv, audio, audioVideo;
  before(async () => {
    ({ srv } = await withNavidrome());
    audio = await startService('fxdrome', baseEnv(srv, { EMBED_MODE: 'audio' }));
    audioVideo = await startService('fxdrome', baseEnv(srv, { EMBED_MODE: 'audio-video' }));
  });
  after(async () => {
    await audio?.stop();
    await audioVideo?.stop();
    await srv?.close();
  });

  it('audio: og:audio points at the public stream with the upstream MIME type', async () => {
    const m = metaTags((await req(`${audio.url}/share/flac`, { ua: BOT_UA })).text);
    assert.deepEqual(m['og:audio'], [`${PUBLIC}/share/s/tok.t7`]);
    assert.deepEqual(m['og:audio:type'], ['audio/flac']);
    assert.equal(m['og:video'], undefined);
    assert.deepEqual(m['twitter:card'], ['summary']);
  });

  it('audio is the default mode', async () => {
    const env = baseEnv(srv);
    delete env.EMBED_MODE;
    const svc = await startService('fxdrome', env);
    try {
      const m = metaTags((await req(`${svc.url}/share/single`, { ua: BOT_UA })).text);
      assert.deepEqual(m['og:audio'], [`${PUBLIC}/share/s/tok.t1`]);
      assert.equal(m['og:video'], undefined);
      assert.match(svc.logs(), /mode=audio/);
    } finally {
      await svc.stop();
    }
  });

  it('audio: defaults to the stream content type', async () => {
    const m = metaTags((await req(`${audio.url}/share/single`, { ua: BOT_UA })).text);
    assert.deepEqual(m['og:audio:type'], ['audio/wav']);
  });

  it('audio-video: the stream is also advertised as og:video', async () => {
    const m = metaTags((await req(`${audioVideo.url}/share/flac`, { ua: BOT_UA })).text);
    assert.deepEqual(m['og:video'], [`${PUBLIC}/share/s/tok.t7`]);
    assert.deepEqual(m['og:video:type'], ['audio/flac']);
    assert.deepEqual(m['og:type'], ['video.other']);
    assert.deepEqual(m['twitter:card'], ['player']);
  });
});

describe('fxdrome: video mode', { skip: !HAS_FFMPEG && 'ffmpeg not installed' }, () => {
  let nd, srv, svc, cacheDir;
  before(async () => {
    ({ nd, srv } = await withNavidrome());
    cacheDir = tmpDir('fxdrome-video');
    // No FXDROME_PUBLIC_URL: the video URL is derived from forwarded headers.
    const env = baseEnv(srv, { EMBED_MODE: 'video', FXDROME_CACHE_DIR: cacheDir, VIDEO_SIZE: '64' });
    delete env.FXDROME_PUBLIC_URL;
    svc = await startService('fxdrome', env);
  });
  after(async () => {
    await svc?.stop();
    await srv?.close();
  });

  it('advertises an MP4 player built from forwarded headers', async () => {
    const r = await req(`${svc.url}/share/single`, {
      ua: BOT_UA,
      headers: { 'x-forwarded-proto': 'https', 'x-forwarded-host': 'fx.example.test' },
    });
    const m = metaTags(r.text);
    assert.deepEqual(m['og:video'], ['https://fx.example.test/share/single/video.mp4?t=0']);
    assert.deepEqual(m['og:video:type'], ['video/mp4']);
    assert.deepEqual(m['og:video:width'], ['64']);
    assert.deepEqual(m['og:type'], ['video.other']);
    assert.deepEqual(m['twitter:card'], ['player']);
  });

  it('serves the encoded MP4, with range support', async () => {
    const full = await req(`${svc.url}/share/single/video.mp4`);
    assert.equal(full.status, 200);
    assert.equal(full.headers.get('content-type'), 'video/mp4');
    assert.equal(full.headers.get('accept-ranges'), 'bytes');
    assert.equal(full.buf.subarray(4, 8).toString(), 'ftyp');
    const size = full.buf.length;
    assert.equal(Number(full.headers.get('content-length')), size);

    const part = await req(`${svc.url}/share/single/video.mp4`, { headers: { range: 'bytes=0-99' } });
    assert.equal(part.status, 206);
    assert.equal(part.headers.get('content-range'), `bytes 0-99/${size}`);
    assert.deepEqual(part.buf, full.buf.subarray(0, 100));

    const tail = await req(`${svc.url}/share/single/video.mp4`, { headers: { range: 'bytes=-10' } });
    assert.equal(tail.status, 206);
    assert.deepEqual(tail.buf, full.buf.subarray(size - 10));

    const open = await req(`${svc.url}/share/single/video.mp4`, { headers: { range: `bytes=${size - 5}-` } });
    assert.equal(open.status, 206);
    assert.equal(open.buf.length, 5);

    const bad = await req(`${svc.url}/share/single/video.mp4`, { headers: { range: `bytes=${size}-` } });
    assert.equal(bad.status, 416);
    assert.equal(bad.headers.get('content-range'), `bytes */${size}`);

    const head = await req(`${svc.url}/share/single/video.mp4`, { method: 'HEAD' });
    assert.equal(head.status, 200);
    assert.equal(head.buf.length, 0);
  });

  it('encodes each track once and caches the file', async () => {
    await req(`${svc.url}/share/single/video.mp4`);
    await req(`${svc.url}/share/single/video.mp4`);
    assert.equal(svc.logs().match(/\[video\] single:0 encoded/g).length, 1);
    assert.ok(fs.readdirSync(cacheDir).some((f) => /^[0-9a-f]{40}\.mp4$/.test(f)));
    assert.ok(!fs.readdirSync(cacheDir).some((f) => f.endsWith('.tmp.mp4')));
  });

  it('encodes tracks without artwork on a plain background', async () => {
    const r = await req(`${svc.url}/share/nocover/video.mp4`);
    assert.equal(r.status, 200);
    assert.match(svc.logs(), /nocover:0 encoded: .*cover=false/);
  });

  it('encodes the track chosen with ?t', async () => {
    const r = await req(`${svc.url}/share/three/video.mp4?t=2`);
    assert.equal(r.status, 200);
    assert.match(svc.logs(), /three:2 encoded/);
  });

  it('returns an error for a missing share', async () => {
    assert.equal((await req(`${svc.url}/share/doesnotexist/video.mp4`)).status, 404);
  });

  it('falls back to an image embed when the video is too large', async () => {
    const small = await startService('fxdrome', baseEnv(srv, { EMBED_MODE: 'video', MAX_VIDEO_MB: '0', VIDEO_SIZE: '64' }));
    try {
      const m = metaTags((await req(`${small.url}/share/single`, { ua: BOT_UA })).text);
      assert.equal(m['og:video'], undefined);
      assert.deepEqual(m['twitter:card'], ['summary']);
      assert.equal((await req(`${small.url}/share/single/video.mp4`)).status, 413);
    } finally {
      await small.stop();
    }
  });

  it('pre-encodes shares created after startup, and only those', async () => {
    const pre = await startService(
      'fxdrome',
      baseEnv(srv, { EMBED_MODE: 'video', VIDEO_SIZE: '64', FXDROME_PREWARM: 'true', NAVIDROME_USER: 'dev', NAVIDROME_PASSWORD: 'dev', PREWARM_INTERVAL_S: '1' }),
    );
    try {
      await until(() => nd.hits('/rest/getShares').length >= 1, { what: 'first getShares poll' });
      nd.addShare('fresh', { tracks: [track(300)] });
      await until(() => /\[video\] fresh:0 encoded/.test(pre.logs()), { timeout: 8000, what: 'prewarm encode' });
      assert.match(pre.logs(), /\[prewarm\] new share fresh/);
      assert.doesNotMatch(pre.logs(), /new share single/);
      const q = nd.hits('/rest/getShares')[0].query;
      assert.equal(q.u, 'dev');
      assert.equal(q.v, '1.16.1');
      assert.equal(q.c, 'fxdrome');
      assert.ok(!('p' in q), 'password must not be sent in plain text');
    } finally {
      await pre.stop();
    }
  });

  it('logs prewarm authentication failures once', async () => {
    const pre = await startService(
      'fxdrome',
      baseEnv(srv, { EMBED_MODE: 'video', FXDROME_PREWARM: 'true', NAVIDROME_USER: 'dev', NAVIDROME_PASSWORD: 'wrong', PREWARM_INTERVAL_S: '1' }),
    );
    try {
      const n = nd.hits('/rest/getShares').length;
      await until(() => nd.hits('/rest/getShares').length >= n + 2, { timeout: 5000, what: 'two polls' });
      await sleep(50);
      assert.equal(pre.logs().match(/getShares failed: Wrong username or password/g).length, 1);
    } finally {
      await pre.stop();
    }
  });
});

describe('dev mocks', () => {
  it('sharePage escapes like Go html/template', () => {
    const html = sharePage({ tracks: [{ title: '</script>' }] });
    const literal = html.split('__SHARE_INFO__ = ')[1].split(';\n')[0];
    assert.doesNotMatch(literal, /</);
  });
});
