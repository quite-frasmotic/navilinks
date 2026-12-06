'use strict';
// grabsong black-box tests: server.js runs as a child process against mock
// Navidrome, Sockseek, iTunes Lookup and spotapi. Each test gets fresh mocks and a fresh server.

const { describe, it, afterEach } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { listen, createNavidrome, createSockseek, createItunes, createSpotapi, makeWav } = require('../dev/mocks');
const { BOT_UA, HAS_FFPROBE, tmpDir, startService, req, metaTags, until, sleep } = require('./helpers');

const PUBLIC = 'https://navidrome.example.test';
const SELF = 'https://grabsong.example.test';
const KEY = 'test-key';
const SPOTIFY_ID = '4uLU6hMCjMI75M1A2tKUQC';

const ITUNES = {
  100: { artist: 'The Mockingbirds', title: 'Test Pattern', album: 'Fixtures', durationSec: 187, year: '2024' },
  200: { artist: 'Stub Collective', title: 'Fresh Download', album: 'New Stuff', durationSec: 201, year: '2025' },
  300: { artist: 'Nobody', title: 'Unfindable', album: 'Void', durationSec: 150, year: '2025' },
  400: { artist: 'UK Only', title: 'Regional', album: 'R', durationSec: 100, storefronts: ['gb'] },
  500: { artist: 'Bad <Actor>', title: '"Quoted" & <b>bold</b>', album: 'X', durationSec: 100 },
  600: { artist: 'The Mockingbirds feat. Guest', title: 'Test Pattern (feat. Guest) - 2011 Remaster', album: 'Fixtures', durationSec: 190 },
  700: { artist: 'The Mockingbirds', title: 'Test Pattern', album: 'Live', durationSec: 260 },
};

const cleanups = [];
afterEach(async () => {
  while (cleanups.length) await cleanups.pop()();
});

/**
 * Fresh mocks + grabsong. Downloads succeed by default and land in Navidrome's
 * pending list, which becomes visible after startScan (like a real scan).
 */
async function setup({ env = {}, plan, addOnDownload = true, dataDir = tmpDir('grabsong-data'), write } = {}) {
  const nd = createNavidrome({ user: 'dev', password: 'dev' });
  nd.addSong({ id: 'song-1', title: 'Test Pattern', artist: 'The Mockingbirds', album: 'Fixtures', duration: 187 });
  const sk = createSockseek({ plan: plan || (() => ({ outcome: 'Succeeded', polls: 3 })) });
  let n = 1;
  sk.setOnDone(async (body, downloadPath) => {
    if (write) await write(body, downloadPath);
    if (!addOnDownload) return;
    const q = body.songQuery;
    nd.addPending({ id: `dl-${n++}`, title: q.title, artist: q.artist, album: q.album || '', duration: q.length || 0 });
  });
  const itunes = createItunes(structuredClone(ITUNES));
  const spot = createSpotapi({ [SPOTIFY_ID]: { artist: 'Stub Collective', title: 'Fresh Download', album: 'New Stuff', durationSec: 201, year: '2025', cover: 'https://i.scdn.co/image/x' } });

  const servers = await Promise.all([listen(nd.handler), listen(sk.handler), listen(itunes.handler), listen(spot.handler)]);
  const [ndS, skS, itS, spS] = servers;
  const fullEnv = {
    NAVIDROME_URL: ndS.url,
    NAVIDROME_PUBLIC_URL: PUBLIC,
    NAVIDROME_USER: 'dev',
    NAVIDROME_PASSWORD: 'dev',
    SOCKSEEK_URL: skS.url,
    SPOTAPI_URL: spS.url,
    APPLE_LOOKUP_URL: `${itS.url}/lookup`,
    GRABSONG_PUBLIC_URL: SELF,
    GRABSONG_API_KEY: KEY,
    GRABSONG_DATA_DIR: dataDir,
    GRABSONG_WARM_WAIT_MS: '2000',
    SOCKSEEK_POLL_MS: '20',
    SCAN_POLL_MS: '20',
    ...env,
  };
  for (const [k, v] of Object.entries(fullEnv)) if (v === null) delete fullEnv[k];
  const svc = await startService('grabsong', fullEnv);
  cleanups.push(async () => {
    await svc.stop();
    await Promise.all(servers.map((s) => s.close()));
  });

  const api = (p, { method = 'GET', body, headers = {}, key = KEY } = {}) =>
    req(`${svc.url}${p}`, { method, body, headers: { ...(key ? { authorization: `Bearer ${key}` } : {}), ...headers } });
  const grab = async (input, headers = { 'content-type': 'application/json' }) => {
    const r = await api('/api/grab', { method: 'POST', body: typeof input === 'string' ? input : JSON.stringify(input), headers });
    return { ...r, json: JSON.parse(r.text) };
  };
  const job = async (id) => JSON.parse((await api(`/api/jobs/${id}`)).text);
  const waitState = (id, states, timeout = 5000) =>
    until(async () => {
      const j = await job(id);
      return [].concat(states).includes(j.state) && j;
    }, { timeout, what: `${id} -> ${states}` });

  return { nd, sk, itunes, spot, svc, env: fullEnv, dataDir, api, grab, job, waitState };
}

const apple = (id, cc = 'us') => `https://music.apple.com/${cc}/song/some-slug/${id}`;

// ----------------------------------------------------------------------------

describe('grabsong: configuration and basics', () => {
  for (const missing of ['NAVIDROME_URL', 'NAVIDROME_PUBLIC_URL', 'NAVIDROME_USER', 'NAVIDROME_PASSWORD']) {
    it(`exits 1 without ${missing}`, async () => {
      const env = { NAVIDROME_URL: 'http://x', NAVIDROME_PUBLIC_URL: 'http://x', NAVIDROME_USER: 'u', NAVIDROME_PASSWORD: 'p', GRABSONG_DATA_DIR: tmpDir('gs') };
      delete env[missing];
      const svc = await startService('grabsong', env, { wait: false });
      assert.equal(await svc.exited, 1);
      assert.match(svc.logs(), new RegExp(`${missing} is required`));
    });
  }

  it('answers /healthz, / and rejects bad requests', async () => {
    const { svc } = await setup();
    assert.equal((await req(`${svc.url}/healthz`)).text, 'ok\n');
    assert.match((await req(`${svc.url}/`)).text, new RegExp(`${SELF}/us/song/`));
    assert.equal((await req(`${svc.url}/us/song/x/1`, { method: 'POST' })).status, 405);
    const nope = await req(`${svc.url}/not/a/song`, { ua: BOT_UA });
    assert.equal(nope.status, 404);
    assert.equal(nope.text, 'Not a supported link\n');
  });
});

describe('grabsong: link parsing', () => {
  const cases = [
    ['/us/song/some-slug/100', 'apple-100', 'https://music.apple.com/us/song/some-slug/100'],
    ['/GB/song/100', 'apple-100', 'https://music.apple.com/gb/song/song/100'],
    ['/us/album/fixtures/999?i=100', 'apple-100', 'https://music.apple.com/us/album/fixtures/999?i=100'],
    [`/track/${SPOTIFY_ID}`, `spotify-${SPOTIFY_ID}`, `https://open.spotify.com/track/${SPOTIFY_ID}`],
    [`/intl-de/track/${SPOTIFY_ID}?si=abc`, `spotify-${SPOTIFY_ID}`, `https://open.spotify.com/track/${SPOTIFY_ID}`],
  ];
  for (const [p, key, origin] of cases) {
    it(`${p} -> ${key}`, async () => {
      const { svc } = await setup();
      // A human with no job yet is sent to the original link, which shows how it was parsed.
      const r = await req(`${svc.url}${p}`);
      assert.equal(r.status, 302);
      assert.equal(r.headers.get('location'), origin);
    });
  }

  it('rejects unsupported paths', async () => {
    const { svc } = await setup();
    for (const p of ['/us/album/fixtures/999', '/us/song/slug/notanumber', '/track/tooshort', '/usa/song/x/1', `/album/${SPOTIFY_ID}`]) {
      assert.equal((await req(`${svc.url}${p}`, { ua: BOT_UA })).status, 404, p);
    }
  });

  it('accepts full Apple and Spotify URLs through the API', async () => {
    const { grab } = await setup();
    assert.equal((await grab({ url: 'https://music.apple.com/us/album/x/999?i=100' })).json.id, 'apple-100');
    assert.equal((await grab({ url: `https://open.spotify.com/intl-fr/track/${SPOTIFY_ID}` })).json.id, `spotify-${SPOTIFY_ID}`);
    assert.equal((await grab({ url: `${SELF}/us/song/x/200` })).json.id, 'apple-200');
    const bad = await grab({ url: 'not a url' });
    assert.equal(bad.status, 400);
    assert.match(bad.json.message, /Unsupported link/);
  });
});

describe('grabsong: link visits', () => {
  it('a human visit does not start a job by default', async () => {
    const { svc, itunes, job } = await setup();
    await req(`${svc.url}/us/song/x/100`);
    assert.equal(itunes.state.requests.length, 0);
    assert.equal((await job('apple-100')).ok, false);
  });

  it('HEAD without a job does nothing', async () => {
    const { svc, itunes } = await setup();
    const r = await req(`${svc.url}/us/song/x/100`, { ua: BOT_UA, method: 'HEAD' });
    assert.equal(r.status, 200);
    assert.equal(itunes.state.requests.length, 0);
  });

  it('a bot visit for a song already in the library shares it straight away', async () => {
    const { svc, sk, nd, waitState } = await setup();
    const r = await req(`${svc.url}/us/song/x/100`, { ua: BOT_UA });
    assert.equal(r.status, 200);
    const m = metaTags(r.text);
    assert.deepEqual(m['og:title'], ['✅ The Mockingbirds — Test Pattern']);
    assert.deepEqual(m['og:description'], ['Fixtures • 2024 • 3:07\nIn your Navidrome library. Open the link to listen.']);
    assert.deepEqual(m['og:url'], [`${PUBLIC}/share/mockshare1`]);
    assert.deepEqual(m['theme-color'], ['#3ba55d']);
    assert.deepEqual(m['og:image'], ['https://is1-ssl.mzstatic.com/image/thumb/mock/100/600x600bb.jpg']);
    assert.equal(sk.state.submitted.length, 0);

    const j = await waitState('apple-100', 'done');
    assert.equal(j.shareUrl, `${PUBLIC}/share/mockshare1`);
    assert.equal(nd.hits('/rest/createShare')[0].query.id, 'song-1');
    assert.equal(nd.hits('/rest/search3')[0].query.c, 'grabsong');

    // Humans now go straight to the share.
    const human = await req(`${svc.url}/us/song/x/100`);
    assert.equal(human.status, 302);
    assert.equal(human.headers.get('location'), `${PUBLIC}/share/mockshare1`);
  });

  it('a bot visit for a new song downloads, scans and shares it', async () => {
    const { svc, sk, nd, waitState, dataDir } = await setup({
      plan: () => ({ outcome: 'Succeeded', polls: 40 }),
      env: { SOCKSEEK_OUTPUT_DIR: '/music/grabbed', SOCKSEEK_PROFILE: 'lossless' },
    });
    const r = await req(`${svc.url}/us/song/x/200`, { ua: BOT_UA });
    const m = metaTags(r.text);
    assert.deepEqual(m['og:title'], ['✅ Stub Collective — Fresh Download']);
    assert.match(m['og:description'][0], /Download started/);

    // Human sees a self-refreshing status page meanwhile.
    const status = await req(`${svc.url}/us/song/x/200`);
    assert.equal(status.status, 200);
    assert.match(status.text, /<meta http-equiv="refresh" content="3">/);
    assert.match(status.text, /Downloading from Soulseek/);

    const j = await waitState('apple-200', 'done');
    assert.equal(j.shareUrl, `${PUBLIC}/share/mockshare1`);
    assert.deepEqual(sk.state.submitted[0], {
      songQuery: { artist: 'Stub Collective', title: 'Fresh Download', album: 'New Stuff', length: 201 },
      downloadBehavior: { default: 'Automatic' },
      options: { outputParentDir: '/music/grabbed', profileNames: ['lossless'] },
    });
    assert.ok(nd.state.scans >= 1, 'startScan was called');

    await until(() => fs.existsSync(path.join(dataDir, 'jobs.json')), { what: 'jobs.json' });
    await until(() => JSON.parse(fs.readFileSync(path.join(dataDir, 'jobs.json'), 'utf8'))[0].state === 'done', { what: 'saved done state' });
  });

  it('Spotify links resolve through spotapi', async () => {
    const { svc, spot, waitState } = await setup();
    const m = metaTags((await req(`${svc.url}/track/${SPOTIFY_ID}`, { ua: BOT_UA })).text);
    assert.deepEqual(m['og:image'], ['https://i.scdn.co/image/x']);
    assert.deepEqual(spot.state.requests, [`/track/${SPOTIFY_ID}`]);
    await waitState(`spotify-${SPOTIFY_ID}`, 'done');
  });

  it('START_ON_HUMAN_VISIT lets a browser start the job', async () => {
    const { svc, waitState } = await setup({ env: { START_ON_HUMAN_VISIT: 'true' } });
    const r = await req(`${svc.url}/us/song/x/200`);
    assert.equal(r.status, 200);
    assert.match(r.text, /refreshes automatically/);
    await waitState('apple-200', 'done');
  });

  it('with FXDROME_URL, bots are redirected to fxdrome once shared', async () => {
    const { svc, waitState } = await setup({ env: { GRABSONG_REDIRECT_TO_FXDROME: 'true', FXDROME_PUBLIC_URL: 'https://fx.example.test/' } });
    await req(`${svc.url}/us/song/x/100`, { ua: BOT_UA });
    const j = await waitState('apple-100', 'done');
    assert.equal(j.fxdromeUrl, 'https://fx.example.test/share/mockshare1');
    const r = await req(`${svc.url}/us/song/x/100`, { ua: BOT_UA });
    assert.equal(r.status, 302);
    assert.equal(r.headers.get('location'), 'https://fx.example.test/share/mockshare1');
  });

  it('escapes track metadata in the embed and the status page', async () => {
    const { svc, waitState } = await setup({ env: { START_ON_HUMAN_VISIT: 'true' }, plan: () => ({ hang: true }) });
    const r = await req(`${svc.url}/us/song/x/500`, { ua: BOT_UA });
    assert.doesNotMatch(r.text, /<b>|<Actor>/);
    assert.deepEqual(metaTags(r.text)['og:title'], ['✅ Bad <Actor> — "Quoted" & <b>bold</b>']);
    await waitState('apple-500', 'downloading');
    const page = await req(`${svc.url}/us/song/x/500`);
    assert.doesNotMatch(page.text, /<b>bold|<Actor>/);
    assert.match(page.text, /&lt;b&gt;bold&lt;\/b&gt;/);
  });
});

describe('grabsong: library matching', () => {
  it('matches despite feat./remaster suffixes within the duration tolerance', async () => {
    const { grab, waitState, sk } = await setup();
    await grab({ url: apple(600) });
    const j = await waitState('apple-600', 'done');
    assert.equal(j.shareUrl, `${PUBLIC}/share/mockshare1`);
    assert.equal(sk.state.submitted.length, 0);
  });

  it('downloads when the duration differs by more than DURATION_TOLERANCE_S', async () => {
    const { grab, waitState, sk, nd } = await setup();
    await grab({ url: apple(700) });
    await waitState('apple-700', 'done');
    assert.equal(sk.state.submitted.length, 1);
    assert.equal(nd.hits('/rest/createShare')[0].query.id, 'dl-1');
  });
});

describe('grabsong: failures', () => {
  const failing = [
    ['Sockseek finds nothing', { plan: () => ({ outcome: 'Failed', failureReason: 'NoSearchResults' }) }, 300, 'No results on Soulseek'],
    ['unknown failure reason uses failureMessage', { plan: () => ({ outcome: 'Failed', failureReason: 'Weird', failureMessage: 'Something odd' }) }, 200, 'Something odd'],
    ['Sockseek rejects the submission', { plan: () => ({ submitStatus: 500 }) }, 200, 'Could not submit to the Sockseek daemon'],
    ['song missing from the storefront', {}, 400, 'Song not found in the US Apple Music storefront'],
    ['Navidrome credentials are wrong', { env: { NAVIDROME_PASSWORD: 'wrong' } }, 100, 'Navidrome rejected the request'],
    ['Navidrome is unreachable', { env: { NAVIDROME_URL: 'http://127.0.0.1:9' } }, 100, 'Could not reach Navidrome'],
    ['download times out', { plan: () => ({ hang: true }), env: { DOWNLOAD_TIMEOUT_S: '1' } }, 200, 'Download did not finish within 1 s'],
    ['song never appears after download', { addOnDownload: false, env: { SCAN_TIMEOUT_S: '1' } }, 200, 'Downloaded, but it did not appear in Navidrome within 1 s'],
  ];
  for (const [name, opts, id, message] of failing) {
    it(name, async () => {
      const { grab, waitState } = await setup(opts);
      await grab({ url: apple(id) });
      const j = await waitState(`apple-${id}`, 'failed', 8000);
      assert.equal(j.error, message);
      assert.match(j.message, /^❌/);
    });
  }

  it('cancels the Sockseek job on timeout', async () => {
    const { grab, waitState, sk } = await setup({ plan: () => ({ hang: true }), env: { DOWNLOAD_TIMEOUT_S: '1' } });
    await grab({ url: apple(200) });
    await waitState('apple-200', 'failed', 8000);
    await until(() => sk.state.cancelled.length === 1, { what: 'cancel' });
  });

  it('Skipped counts as a successful download', async () => {
    const { grab, waitState } = await setup({ plan: () => ({ outcome: 'Skipped' }) });
    await grab({ url: apple(200) });
    await waitState('apple-200', 'done');
  });

  it('Apple lookup HTTP errors and spotapi errors are reported', async () => {
    const { grab, waitState, itunes, spot } = await setup();
    itunes.state.failStatus = 503;
    await grab({ url: apple(100) });
    assert.equal((await waitState('apple-100', 'failed')).error, 'Apple Music lookup failed');
    delete spot.state.tracks[SPOTIFY_ID];
    await grab({ url: `https://open.spotify.com/track/${SPOTIFY_ID}` });
    assert.equal((await waitState(`spotify-${SPOTIFY_ID}`, 'failed')).error, 'Spotify lookup failed');
  });

  it('a failed embed is red and says why', async () => {
    const { svc } = await setup({ plan: () => ({ outcome: 'Failed', failureReason: 'NoSearchResults' }) });
    const r = await req(`${svc.url}/us/song/x/300`, { ua: BOT_UA });
    // The failure may land after the warm wait; ask again once it has.
    await sleep(300);
    const m = metaTags((await req(`${svc.url}/us/song/x/300`, { ua: BOT_UA })).text);
    assert.equal(r.status, 200);
    assert.deepEqual(m['og:title'], ['❌ Nobody — Unfindable']);
    assert.deepEqual(m['theme-color'], ['#ed4245']);
    assert.match(m['og:description'][0], /Failed: No results on Soulseek/);
  });

  it('failed jobs are not retried until RETRY_AFTER_S, unless retry is set', async () => {
    let attempts = 0;
    const { grab, waitState, sk } = await setup({ plan: () => (++attempts === 1 ? { outcome: 'Failed', failureReason: 'NoSearchResults' } : { outcome: 'Succeeded' }) });
    await grab({ url: apple(200) });
    await waitState('apple-200', 'failed');
    const again = await grab({ url: apple(200) });
    assert.equal(again.json.state, 'failed');
    assert.equal(sk.state.submitted.length, 1);

    await grab({ url: apple(200), retry: true });
    await waitState('apple-200', 'done');
    assert.equal(sk.state.submitted.length, 2);
  });

  it('bots retry failed jobs after RETRY_AFTER_S', async () => {
    let attempts = 0;
    const { svc, waitState } = await setup({
      env: { RETRY_AFTER_S: '0' },
      plan: () => (++attempts === 1 ? { outcome: 'Failed', failureReason: 'NoSearchResults' } : { outcome: 'Succeeded' }),
    });
    await req(`${svc.url}/us/song/x/200`, { ua: BOT_UA });
    await waitState('apple-200', 'failed');
    await sleep(5);
    await req(`${svc.url}/us/song/x/200`, { ua: BOT_UA });
    await waitState('apple-200', 'done');
  });

  it('enforces MAX_NEW_JOBS_PER_HOUR', async () => {
    const { grab, itunes } = await setup({ env: { MAX_NEW_JOBS_PER_HOUR: '1' } });
    assert.equal((await grab({ url: apple(100) })).json.ok, true);
    const limited = await grab({ url: apple(200) });
    assert.equal(limited.json.state, 'failed');
    assert.equal(limited.json.error, 'Rate limit reached, try again later');
    await sleep(100);
    assert.ok(!itunes.state.requests.some((q) => q.id === '200'));
  });
});

describe('grabsong: API', () => {
  it('is disabled without API_KEY', async () => {
    const { api } = await setup({ env: { GRABSONG_API_KEY: null } });
    const r = await api('/api/jobs');
    assert.equal(r.status, 404);
    assert.match(r.text, /API disabled/);
  });

  it('requires the key, as Bearer or X-API-Key', async () => {
    const { api } = await setup();
    assert.equal((await api('/api/jobs', { key: null })).status, 401);
    assert.equal((await api('/api/jobs', { key: 'wrong-key' })).status, 401);
    assert.equal((await api('/api/jobs', { key: 'x' })).status, 401);
    assert.equal((await api('/api/jobs')).status, 200);
    assert.equal((await api('/api/jobs', { key: null, headers: { 'x-api-key': KEY } })).status, 200);
  });

  it('accepts JSON, form, plain-text and query-string input', async () => {
    const { grab, api } = await setup();
    assert.equal((await grab({ url: apple(100) })).json.id, 'apple-100');
    assert.equal((await grab(`url=${encodeURIComponent(apple(200))}`, { 'content-type': 'application/x-www-form-urlencoded' })).json.id, 'apple-200');
    assert.equal((await grab(apple(300), { 'content-type': 'text/plain' })).json.id, 'apple-300');
    const q = await api(`/api/grab?url=${encodeURIComponent(apple(400, 'gb'))}`, { method: 'POST' });
    assert.equal(JSON.parse(q.text).id, 'apple-400');
  });

  it('rejects invalid JSON', async () => {
    const { grab } = await setup();
    const bad = await grab('{nope', { 'content-type': 'application/json' });
    assert.equal(bad.status, 400);
    assert.equal(bad.json.message, 'Invalid JSON');
  });

  it('answers 413 for bodies over 8 KiB', async () => {
    const { api } = await setup();
    let status;
    try {
      status = (await api('/api/grab', { method: 'POST', body: 'x'.repeat(20000), headers: { 'content-type': 'text/plain' } })).status;
    } catch (e) {
      status = `connection error: ${e.cause?.code || e.message}`;
    }
    assert.equal(status, 413);
  });

  it('wait=N blocks until the job finishes', async () => {
    const { grab } = await setup();
    const r = await grab({ url: apple(200), wait: 10 });
    assert.equal(r.json.state, 'done');
    assert.match(r.json.message, /^✅ Stub Collective — Fresh Download is in your library: /);
    assert.deepEqual(r.json.track, { artist: 'Stub Collective', title: 'Fresh Download', album: 'New Stuff', durationSec: 201 });
  });

  it('lists jobs newest first and looks them up by id', async () => {
    const { grab, api, waitState } = await setup();
    await grab({ url: apple(100) });
    await waitState('apple-100', 'done');
    await grab({ url: apple(400, 'gb'), wait: 5 });
    const list = JSON.parse((await api('/api/jobs')).text);
    assert.deepEqual(list.jobs.map((j) => j.id), ['apple-400', 'apple-100']);
    assert.equal((await api('/api/jobs/apple-999')).status, 404);
    assert.equal((await api('/api/nothing')).status, 404);
  });
});

describe('grabsong: persistence', () => {
  it('reloads jobs after a restart and marks unfinished ones as interrupted', async () => {
    const dataDir = tmpDir('grabsong-persist');
    const first = await setup({ dataDir, plan: (b) => (b.songQuery.title === 'Fresh Download' ? { hang: true } : { outcome: 'Succeeded' }) });
    await first.grab({ url: apple(100) });
    await first.waitState('apple-100', 'done');
    await first.grab({ url: apple(200) });
    await first.waitState('apple-200', 'downloading');
    await until(() => {
      try {
        const saved = JSON.parse(fs.readFileSync(path.join(dataDir, 'jobs.json'), 'utf8'));
        return saved.find((j) => j.key === 'apple-200')?.state === 'downloading';
      } catch {
        return false;
      }
    }, { what: 'jobs.json with the downloading job' });
    await first.svc.stop();

    const second = await setup({ dataDir });
    assert.equal((await second.job('apple-100')).shareUrl, `${PUBLIC}/share/mockshare1`);
    const interrupted = await second.job('apple-200');
    assert.equal(interrupted.state, 'failed');
    assert.equal(interrupted.error, 'Interrupted by a restart');
    assert.match(second.svc.logs(), /\[jobs\] loaded 2/);
  });
});

// ----------------------------------------------------------------------------

describe('grabsong: quarantine', { skip: !HAS_FFPROBE && 'ffprobe not installed' }, () => {
  const SK_OUT = '/sockseek/quarantine'; // the folder as Sockseek sees it

  /** Quarantine + library dirs, and a writer that puts `content(body)` where Sockseek reports the file. */
  function dirs() {
    const base = tmpDir('grabsong-q');
    const q = path.join(base, 'quarantine');
    const lib = path.join(base, 'library');
    fs.mkdirSync(q);
    fs.mkdirSync(lib);
    const local = (p) => path.join(q, path.posix.relative(SK_OUT, p));
    const env = { SOCKSEEK_OUTPUT_DIR: SK_OUT, GRABSONG_QUARANTINE_DIR: q, GRABSONG_LIBRARY_DIR: lib };
    return { base, q, lib, local, env };
  }
  const writer = (d, content) => (body, p) => {
    const f = d.local(p);
    fs.mkdirSync(path.dirname(f), { recursive: true });
    if (typeof content === 'function') return content(f, body);
    fs.writeFileSync(f, content ?? makeWav(body.songQuery.length, 440, 4000));
  };
  const listAll = (dir) => fs.readdirSync(dir, { recursive: true });

  async function grabWith(d, { ext = 'wav', content, downloadPath, env = {}, outcome = 'Succeeded' } = {}) {
    const ctx = await setup({
      env: { ...d.env, ...env },
      plan: () => ({ outcome, ext, downloadPath }),
      write: writer(d, content),
    });
    await ctx.grab({ url: apple(200) });
    return { ...ctx, job: await ctx.waitState('apple-200', ['done', 'failed'], 8000) };
  }

  it('moves a verified file into the library and empties the quarantine', async () => {
    const d = dirs();
    const { job, svc } = await grabWith(d);
    assert.equal(job.state, 'done', job.error);
    assert.deepEqual(listAll(d.q), []);
    const moved = path.join(d.lib, 'Stub Collective', 'Stub Collective - Fresh Download.wav');
    assert.ok(fs.existsSync(moved));
    assert.match(svc.logs(), /verified \(wav, pcm_s16le, 201 s\)/);
  });

  const rejected = [
    ['text renamed to .mp3', { ext: 'mp3', content: 'this is not audio\n'.repeat(100) }, /^Download rejected: not a valid \.mp3 file$/],
    ['an ffconcat playlist named .mp3', { ext: 'mp3', content: "ffconcat version 1.0\nfile 'other.mp3'\n" }, /^Download rejected: not a valid \.mp3 file$/],
    ['an executable', { ext: 'exe', content: Buffer.from('MZ\x90\x00 not really') }, /^Download rejected: \.exe is not an allowed file type$/],
    ['a file of the wrong length', { content: makeWav(30, 440, 4000) }, /^Download rejected: length 0:30 does not match 3:21$/],
    ['an extension removed from ALLOWED_EXTENSIONS', { env: { ALLOWED_EXTENSIONS: 'flac,mp3' } }, /^Download rejected: \.wav is not an allowed file type$/],
    ['a file over MAX_FILE_MB', { env: { MAX_FILE_MB: '1' } }, /^Download rejected: file is larger than 1 MB$/],
  ];
  for (const [name, opts, error] of rejected) {
    it(`rejects ${name} and deletes it`, async () => {
      const d = dirs();
      const { job } = await grabWith(d, opts);
      assert.equal(job.state, 'failed');
      assert.match(job.error, error);
      assert.deepEqual(listAll(d.q), []);
      assert.deepEqual(listAll(d.lib), []);
    });
  }

  it('rejects an HLS playlist named .mp3 without fetching anything', async () => {
    let hits = 0;
    const bait = await listen((rq, rs) => {
      hits++;
      rs.end();
    });
    cleanups.push(() => bait.close());
    const d = dirs();
    const m3u8 = `#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:300\n#EXTINF:201,\n${bait.url}/seg.mp3\n#EXT-X-ENDLIST\n`;
    const { job } = await grabWith(d, { ext: 'mp3', content: m3u8 });
    assert.equal(job.state, 'failed');
    assert.match(job.error, /not a valid \.mp3 file/);
    assert.equal(hits, 0);
  });

  it('rejects a path that leaves the quarantine and leaves other files alone', async () => {
    const d = dirs();
    const canary = path.join(d.base, 'canary.wav');
    fs.writeFileSync(canary, makeWav(201, 440, 4000));
    const { job } = await grabWith(d, { downloadPath: `${SK_OUT}/../canary.wav`, content: () => {} });
    assert.equal(job.state, 'failed');
    assert.equal(job.error, 'Download rejected: file is outside the quarantine folder');
    assert.ok(fs.existsSync(canary));
  });

  it('rejects a symlink without touching its target', async () => {
    const d = dirs();
    const target = path.join(d.base, 'outside.wav');
    fs.writeFileSync(target, makeWav(201, 440, 4000));
    const { job } = await grabWith(d, { content: (f) => fs.symlinkSync(target, f) });
    assert.equal(job.state, 'failed');
    assert.equal(job.error, 'Download rejected: not a regular file');
    assert.ok(fs.existsSync(target));
    assert.deepEqual(listAll(d.lib), []);
  });

  it('does not overwrite a file already in the library', async () => {
    const d = dirs();
    const existing = path.join(d.lib, 'Stub Collective', 'Stub Collective - Fresh Download.wav');
    fs.mkdirSync(path.dirname(existing), { recursive: true });
    fs.writeFileSync(existing, 'ORIGINAL');
    const { job } = await grabWith(d);
    assert.equal(job.state, 'done', job.error);
    assert.equal(fs.readFileSync(existing, 'utf8'), 'ORIGINAL');
    assert.deepEqual(listAll(d.q), []);
  });

  it('carries on when Sockseek skipped the download and left no file', async () => {
    const d = dirs();
    const { job } = await grabWith(d, { outcome: 'Skipped', content: () => {} });
    assert.equal(job.state, 'done', job.error);
  });

  it('refuses to start when half-configured or the library is not writable', async () => {
    const d = dirs();
    const base = { NAVIDROME_URL: 'http://127.0.0.1:9', NAVIDROME_PUBLIC_URL: 'http://x', NAVIDROME_USER: 'u', NAVIDROME_PASSWORD: 'p', GRABSONG_DATA_DIR: tmpDir('gs') };
    const half = await startService('grabsong', { ...base, GRABSONG_QUARANTINE_DIR: d.q }, { wait: false });
    assert.equal(await half.exited, 1);
    assert.match(half.logs(), /GRABSONG_QUARANTINE_DIR and GRABSONG_LIBRARY_DIR must be set together/);
    assert.match(half.logs(), /needs SOCKSEEK_OUTPUT_DIR/);

    const bad = await startService('grabsong', { ...base, ...d.env, ALLOWED_EXTENSIONS: 'mp3,exe' }, { wait: false });
    assert.equal(await bad.exited, 1);
    assert.match(bad.logs(), /no check available for exe/);

    if (process.getuid?.() !== 0) {
      fs.chmodSync(d.lib, 0o555);
      const ro = await startService('grabsong', { ...base, ...d.env }, { wait: false });
      assert.equal(await ro.exited, 1);
      assert.match(ro.logs(), /GRABSONG_LIBRARY_DIR .* is not writable/);
      fs.chmodSync(d.lib, 0o755);
    }
  });
});
