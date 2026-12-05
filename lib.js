'use strict';
// Code shared by fxdrome and grabsong. Zero dependencies.

const crypto = require('node:crypto');

const trim = (s) => (s || '').replace(/\/+$/, '');
const int = (v, d) => (Number.isFinite(parseInt(v, 10)) ? parseInt(v, 10) : d);
const bool = (v, d = false) => (v === undefined || v === '' ? d : /^(1|true|yes|on)$/i.test(v));
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const BOT_RE =
  /discordbot|twitterbot|slackbot|slack-imgproxy|telegrambot|whatsapp|facebookexternalhit|facebot|mastodon|misskey|pleroma|akkoma|bluesky|cardyb|linkedinbot|embedly|iframely|revolt|guilded|skypeuripreview|redditbot|vkshare|synapse|matrix/i;
const isBot = (req) => BOT_RE.test(req.headers['user-agent'] || '');

const esc = (s) =>
  String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);

/** 187 -> "3:07", 0 -> "0:00" */
const fmtDuration = (sec) => {
  const s = Math.round(sec || 0);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
};

function sendText(res, status, body) {
  res.writeHead(status, { 'Content-Type': 'text/plain; charset=utf-8', 'Cache-Control': 'no-store' });
  res.end(body + '\n');
}

function sendJson(res, status, obj) {
  res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store' });
  res.end(JSON.stringify(obj));
}

/** The service's public base URL: configured, or derived from (forwarded) request headers. */
function selfBase(req, configured) {
  if (configured) return configured;
  const proto = (req.headers['x-forwarded-proto'] || 'http').split(',')[0].trim();
  const host = (req.headers['x-forwarded-host'] || req.headers.host || 'localhost').split(',')[0].trim();
  return `${proto}://${host}`;
}

/** Subsonic auth query (salted MD5 token, API 1.16.1, JSON). */
function subsonicQuery({ user, password, client }, params = {}) {
  const salt = crypto.randomBytes(8).toString('hex');
  const token = crypto.createHash('md5').update(password + salt).digest('hex');
  return new URLSearchParams({ u: user, t: token, s: salt, v: '1.16.1', c: client, f: 'json', ...params });
}

module.exports = { trim, int, bool, sleep, BOT_RE, isBot, esc, fmtDuration, sendText, sendJson, selfBase, subsonicQuery };
