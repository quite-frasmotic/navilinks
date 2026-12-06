'use strict';
// Shared test helpers: run a module's server.js as a child process against in-process mocks.

const { spawn, spawnSync } = require('node:child_process');
const net = require('node:net');
const os = require('node:os');
const fs = require('node:fs');
const path = require('node:path');

const ROOT = path.resolve(__dirname, '..');
const BOT_UA = 'Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)';
const HUMAN_UA = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/605.1.15 Safari/605.1.15';
const HAS_FFMPEG = spawnSync('ffmpeg', ['-version'], { stdio: 'ignore' }).status === 0;
const HAS_FFPROBE = spawnSync('ffprobe', ['-version'], { stdio: 'ignore' }).status === 0;

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

function freePort() {
  return new Promise((resolve, reject) => {
    const s = net.createServer();
    s.on('error', reject);
    s.listen(0, '127.0.0.1', () => {
      const { port } = s.address();
      s.close(() => resolve(port));
    });
  });
}

function tmpDir(prefix) {
  return fs.mkdtempSync(path.join(os.tmpdir(), `${prefix}-`));
}

/**
 * Start server.js with only `module` enabled and only the given env (plus PATH).
 * Resolves once /healthz answers; rejects if the process exits first.
 */
async function startService(module, env, { wait = true } = {}) {
  const port = await freePort();
  const child = spawn(process.execPath, [path.join(ROOT, 'server.js')], {
    env: { PATH: process.env.PATH, MODULES: module, [`${module.toUpperCase()}_PORT`]: String(port), ...env },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let out = '';
  child.stdout.on('data', (d) => (out += d));
  child.stderr.on('data', (d) => (out += d));
  const exited = new Promise((r) => child.on('exit', (code) => r(code)));

  const svc = {
    url: `http://127.0.0.1:${port}`,
    port,
    child,
    exited,
    logs: () => out,
    async stop() {
      if (child.exitCode === null && child.signalCode === null) {
        child.kill('SIGTERM');
        await exited;
      }
    },
  };
  if (!wait) return svc;

  const deadline = Date.now() + 10000;
  let done = false;
  exited.then(() => (done = true));
  while (Date.now() < deadline) {
    if (done) throw new Error(`${module} exited early:\n${out}`);
    try {
      const r = await fetch(`${svc.url}/healthz`);
      if (r.ok) return svc;
    } catch {
      /* not up yet */
    }
    await sleep(50);
  }
  await svc.stop();
  throw new Error(`${module} did not become healthy:\n${out}`);
}

/** fetch without following redirects; `ua` sets the User-Agent. */
async function req(url, { ua = HUMAN_UA, headers = {}, ...opts } = {}) {
  const r = await fetch(url, { redirect: 'manual', ...opts, headers: { 'user-agent': ua, ...headers } });
  const buf = Buffer.from(await r.arrayBuffer());
  return { status: r.status, headers: r.headers, buf, text: buf.toString('utf8') };
}

/** Parse <meta property|name="x" content="y"> into { x: [y, ...] }, unescaping entities. */
function metaTags(html) {
  const unesc = (s) => s.replace(/&(amp|lt|gt|quot|#39);/g, (_, e) => ({ amp: '&', lt: '<', gt: '>', quot: '"', '#39': "'" })[e]);
  const tags = {};
  for (const m of html.matchAll(/<meta (?:property|name)="([^"]+)" content="([^"]*)">/g)) {
    (tags[m[1]] ||= []).push(unesc(m[2]));
  }
  return tags;
}

async function until(fn, { timeout = 5000, interval = 25, what = 'condition' } = {}) {
  const end = Date.now() + timeout;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`);
    await sleep(interval);
  }
}

module.exports = { ROOT, BOT_UA, HUMAN_UA, HAS_FFMPEG, HAS_FFPROBE, sleep, freePort, tmpDir, startService, req, metaTags, until };
