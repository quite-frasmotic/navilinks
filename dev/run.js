'use strict';
/**
 * Local development without Docker: starts the mock upstreams and server.js (both modules)
 * with node --watch, so edits to server.js, lib.js, fxdrome.js or grabsong.js restart it.
 *
 *   node dev/run.js            # or: npm run dev
 *
 *   fxdrome   http://localhost:3001   (EMBED_MODE from env, default audio; video needs ffmpeg on PATH)
 *   grabsong  http://localhost:3002   (API key: dev)
 *
 * Data goes to dev/.data/ (git-ignored).
 */

const { spawn } = require('node:child_process');
const path = require('node:path');
const fs = require('node:fs');

const root = path.resolve(__dirname, '..');
const data = path.join(__dirname, '.data');
const E = process.env;

const mocks = { navidrome: 4533, sockseek: 5030, spotapi: 8000, itunes: 8001 };

const services = {
  mocks: {
    script: path.join(__dirname, 'mocks.js'),
    env: {
      MOCK_NAVIDROME_PORT: mocks.navidrome,
      MOCK_SOCKSEEK_PORT: mocks.sockseek,
      MOCK_SPOTAPI_PORT: mocks.spotapi,
      MOCK_ITUNES_PORT: mocks.itunes,
      MOCK_SOCKSEEK_OUTPUT_DIR: '/quarantine',
      MOCK_SOCKSEEK_WRITE_DIR: path.join(data, 'quarantine'),
    },
  },
  navilinks: {
    script: path.join(root, 'server.js'),
    env: {
      FXDROME_PORT: 3001,
      GRABSONG_PORT: 3002,
      NAVIDROME_URL: `http://127.0.0.1:${mocks.navidrome}`,
      NAVIDROME_PUBLIC_URL: `http://localhost:${mocks.navidrome}`,
      NAVIDROME_USER: 'dev',
      NAVIDROME_PASSWORD: 'dev',
      // fxdrome
      FXDROME_PUBLIC_URL: 'http://localhost:3001',
      EMBED_MODE: E.EMBED_MODE || 'audio',
      FXDROME_PREWARM: 'true',
      FXDROME_CACHE_DIR: path.join(data, 'fxdrome'),
      // grabsong
      GRABSONG_PUBLIC_URL: 'http://localhost:3002',
      GRABSONG_API_KEY: 'dev',
      GRABSONG_DATA_DIR: path.join(data, 'grabsong'),
      GRABSONG_REDIRECT_TO_FXDROME: E.GRABSONG_REDIRECT_TO_FXDROME || '',
      SOCKSEEK_URL: `http://127.0.0.1:${mocks.sockseek}`,
      SOCKSEEK_OUTPUT_DIR: '/quarantine', // as the (mock) Sockseek sees it
      GRABSONG_QUARANTINE_DIR: path.join(data, 'quarantine'),
      GRABSONG_LIBRARY_DIR: path.join(data, 'library'),
      SPOTAPI_URL: `http://127.0.0.1:${mocks.spotapi}`,
      APPLE_LOOKUP_URL: `http://127.0.0.1:${mocks.itunes}/lookup`,
      SOCKSEEK_POLL_MS: 500,
      SCAN_POLL_MS: 1000,
      START_ON_HUMAN_VISIT: 'true',
    },
  },
};

fs.mkdirSync(path.join(data, 'library'), { recursive: true });
const children = [];
for (const [name, s] of Object.entries(services)) {
  const args = name === 'mocks' ? [s.script] : ['--watch', s.script];
  const child = spawn(process.execPath, args, { env: { ...E, ...s.env }, stdio: ['ignore', 'pipe', 'pipe'] });
  const prefix = `${name.padEnd(9)} | `;
  for (const stream of [child.stdout, child.stderr]) {
    let buf = '';
    stream.on('data', (d) => {
      buf += d;
      const lines = buf.split('\n');
      buf = lines.pop();
      for (const l of lines) process.stdout.write(prefix + l + '\n');
    });
  }
  child.on('exit', (code) => console.log(`${prefix}exited (${code})`));
  children.push(child);
}

console.log(`
fxdrome   http://localhost:3001    try: curl -A Discordbot http://localhost:3001/share/demo1
grabsong  http://localhost:3002    try: curl -A Discordbot http://localhost:3002/us/song/fresh-download/222222222
mock data: dev/mocks.js (SEED). Ctrl-C to stop.
`);

const stop = () => {
  for (const c of children) c.kill('SIGTERM');
  process.exit(0);
};
process.on('SIGINT', stop);
process.on('SIGTERM', stop);
