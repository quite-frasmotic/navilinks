'use strict';
/**
 * navilinks: runs fxdrome and grabsong in one process, each on its own port.
 *
 *   MODULES=fxdrome,grabsong   which modules to run (default: both)
 *   FXDROME_PORT=3000          GRABSONG_PORT=3001
 *
 *   node server.js                 start
 *   node server.js --healthcheck   exit 0 if every enabled module answers /healthz (Docker HEALTHCHECK)
 */

const MODULES = {
  fxdrome: require('./fxdrome'),
  grabsong: require('./grabsong'),
};

const names = (process.env.MODULES || Object.keys(MODULES).join(','))
  .split(',')
  .map((s) => s.trim().toLowerCase())
  .filter(Boolean);

const errors = [];
const unknown = names.filter((n) => !MODULES[n]);
if (unknown.length) errors.push(`MODULES: unknown module(s) ${unknown.join(', ')}; available: ${Object.keys(MODULES).join(', ')}`);
if (!names.length) errors.push('MODULES is empty');
const enabled = names.filter((n) => MODULES[n]).map((n) => MODULES[n]);
for (const m of enabled) for (const e of m.configure(process.env)) errors.push(`${m.name}: ${e}`);

const ports = enabled.map((m) => m.port());
if (new Set(ports).size !== ports.length) errors.push(`modules must use different ports (got ${ports.join(', ')})`);

if (errors.length) {
  for (const e of errors) console.error(e);
  process.exit(1);
}

if (process.argv.includes('--healthcheck')) {
  Promise.all(
    enabled.map((m) =>
      fetch(`http://127.0.0.1:${m.port()}/healthz`, { signal: AbortSignal.timeout(2500) }).then((r) => {
        if (!r.ok) throw new Error(`${m.name}: HTTP ${r.status}`);
      }),
    ),
  ).then(
    () => process.exit(0),
    (e) => {
      console.error(e.message);
      process.exit(1);
    },
  );
} else {
  (async () => {
    for (const m of enabled) await m.start();
  })().catch((e) => {
    // Start-up checks throw "<module>: ..." messages; anything else gets its stack trace.
    console.error(/^(fxdrome|grabsong): /.test(e?.message) ? e.message : e);
    process.exit(1);
  });
}
