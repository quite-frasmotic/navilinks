'use strict';
// Unit tests for lib.js, the code shared by both modules.

const { it } = require('node:test');
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const lib = require('../lib');

it('esc escapes the five HTML-significant characters', () => {
  assert.equal(lib.esc(`<a href="x">Tom & Jerry's</a>`), '&lt;a href=&quot;x&quot;&gt;Tom &amp; Jerry&#39;s&lt;/a&gt;');
  assert.equal(lib.esc(null), '');
  assert.equal(lib.esc(640), '640');
});

it('BOT_RE matches unfurlers and not browsers', () => {
  const bot = (ua) => lib.isBot({ headers: { 'user-agent': ua } });
  for (const ua of ['Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)', 'TelegramBot (like TwitterBot)', 'facebookexternalhit/1.1', 'Synapse (bot; +https://github.com/matrix-org/synapse)']) {
    assert.ok(bot(ua), ua);
  }
  for (const ua of ['Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/605.1.15 Safari/605.1.15', 'curl/8.0', '']) assert.ok(!bot(ua), ua);
  assert.ok(!lib.isBot({ headers: {} }));
});

it('fmtDuration', () => {
  assert.equal(lib.fmtDuration(187), '3:07');
  assert.equal(lib.fmtDuration(59.6), '1:00');
  assert.equal(lib.fmtDuration(0), '0:00');
  assert.equal(lib.fmtDuration(undefined), '0:00');
});

it('int, bool, trim', () => {
  assert.equal(lib.int('42', 1), 42);
  assert.equal(lib.int('x', 1), 1);
  assert.equal(lib.int(undefined, 7), 7);
  assert.equal(lib.bool('YES'), true);
  assert.equal(lib.bool('0', true), false);
  assert.equal(lib.bool('', true), true);
  assert.equal(lib.trim('https://a.test//'), 'https://a.test');
  assert.equal(lib.trim(undefined), '');
});

it('selfBase prefers the configured URL, then forwarded headers', () => {
  const req = (headers) => ({ headers });
  assert.equal(lib.selfBase(req({ host: 'a' }), 'https://cfg.test'), 'https://cfg.test');
  assert.equal(lib.selfBase(req({ host: 'a:3000', 'x-forwarded-proto': 'https, http', 'x-forwarded-host': 'b.test, c' })), 'https://b.test');
  assert.equal(lib.selfBase(req({ host: 'a:3000' })), 'http://a:3000');
});

it('subsonicQuery builds a salted MD5 token without the password', () => {
  const q = lib.subsonicQuery({ user: 'u', password: 'secret', client: 'test' }, { id: '5' });
  assert.equal(q.get('t'), crypto.createHash('md5').update('secret' + q.get('s')).digest('hex'));
  assert.match(q.get('s'), /^[0-9a-f]{16}$/);
  assert.deepEqual([q.get('u'), q.get('v'), q.get('c'), q.get('f'), q.get('id')], ['u', '1.16.1', 'test', 'json', '5']);
  assert.ok(!q.toString().includes('secret'));
  assert.notEqual(lib.subsonicQuery({ user: 'u', password: 'p', client: 'c' }).get('s'), lib.subsonicQuery({ user: 'u', password: 'p', client: 'c' }).get('s'));
});
