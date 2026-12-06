'use strict';
// server.js: module selection, shared config, healthcheck mode.

const { it } = require('node:test');
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const path = require('node:path');
const { ROOT, freePort, tmpDir, until } = require('./helpers');

function run(env, args = []) {
  const child = spawn(process.execPath, [path.join(ROOT, 'server.js'), ...args], { env: { PATH: process.env.PATH, ...env }, stdio: ['ignore', 'pipe', 'pipe'] });
  let out = '';
  child.stdout.on('data', (d) => (out += d));
  child.stderr.on('data', (d) => (out += d));
  const exited = new Promise((r) => child.on('exit', r));
  return { child, exited, logs: () => out };
}

const BASE = {
  NAVIDROME_URL: 'http://127.0.0.1:9',
  NAVIDROME_PUBLIC_URL: 'https://nd.test',
  NAVIDROME_USER: 'u',
  NAVIDROME_PASSWORD: 'p',
  EMBED_MODE: 'image',
};

it('runs both modules in one process by default, and --healthcheck sees both', async () => {
  const [fx, gs] = [await freePort(), await freePort()];
  const env = { ...BASE, FXDROME_PORT: String(fx), GRABSONG_PORT: String(gs), GRABSONG_DATA_DIR: tmpDir('srv') };
  const p = run(env);
  try {
    await until(async () => {
      try {
        return (await fetch(`http://127.0.0.1:${fx}/`)).ok && (await fetch(`http://127.0.0.1:${gs}/`)).ok;
      } catch {
        return false;
      }
    }, { what: 'both ports' });
    assert.match(await (await fetch(`http://127.0.0.1:${fx}/`)).text(), /^fxdrome/);
    assert.match(await (await fetch(`http://127.0.0.1:${gs}/`)).text(), /^grabsong/);
    const hc = run(env, ['--healthcheck']);
    assert.equal(await hc.exited, 0);

    const down = run({ ...env, GRABSONG_PORT: String(await freePort()) }, ['--healthcheck']);
    assert.equal(await down.exited, 1);
  } finally {
    p.child.kill();
    await p.exited;
  }
});

it('reports every config error of every enabled module, then exits 1', async () => {
  const p = run({ EMBED_MODE: 'gif' });
  assert.equal(await p.exited, 1);
  assert.match(p.logs(), /fxdrome: NAVIDROME_PUBLIC_URL is required/);
  assert.match(p.logs(), /fxdrome: EMBED_MODE must be one of/);
  assert.match(p.logs(), /grabsong: NAVIDROME_USER is required/);
});

it('only validates enabled modules', async () => {
  const port = await freePort();
  const p = run({ MODULES: 'fxdrome', NAVIDROME_PUBLIC_URL: 'https://nd.test', EMBED_MODE: 'image', FXDROME_PORT: String(port) });
  try {
    await until(async () => (await fetch(`http://127.0.0.1:${port}/healthz`).catch(() => null))?.ok, { what: 'fxdrome' });
    assert.doesNotMatch(p.logs(), /grabsong/);
  } finally {
    p.child.kill();
    await p.exited;
  }
});

it('rejects unknown modules, port clashes and half-configured options', async () => {
  const unknown = run({ ...BASE, MODULES: 'fxdrome,nope' });
  assert.equal(await unknown.exited, 1);
  assert.match(unknown.logs(), /unknown module\(s\) nope/);

  const clash = run({ ...BASE, FXDROME_PORT: '4000', GRABSONG_PORT: '4000' });
  assert.equal(await clash.exited, 1);
  assert.match(clash.logs(), /different ports/);

  const prewarm = run({ MODULES: 'fxdrome', NAVIDROME_PUBLIC_URL: 'https://nd.test', FXDROME_PREWARM: 'true' });
  assert.equal(await prewarm.exited, 1);
  assert.match(prewarm.logs(), /FXDROME_PREWARM needs NAVIDROME_USER and NAVIDROME_PASSWORD/);

  const redirect = run({ ...BASE, MODULES: 'grabsong', GRABSONG_REDIRECT_TO_FXDROME: 'true' });
  assert.equal(await redirect.exited, 1);
  assert.match(redirect.logs(), /GRABSONG_REDIRECT_TO_FXDROME needs FXDROME_PUBLIC_URL/);
});
