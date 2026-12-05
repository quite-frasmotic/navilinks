"""Tiny HTTP wrapper around SpotAPI so grabsong can look up Spotify tracks without an API key.

    GET /track/<22-char id>  ->  {"artist","artists","title","album","durationSec","year","cover"}
    GET /healthz

SpotAPI uses Spotify's unofficial web-player endpoints; they can change without notice.
Upgrade the package (rebuild the image) if lookups start failing.
"""

import asyncio
import json
import logging
import os
import re
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from spotapi import Catalogue

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(message)s")
log = logging.getLogger("spotapi-resolver")

ID_RE = re.compile(r"^[A-Za-z0-9]{22}$")
TIMEOUT_S = float(os.environ.get("LOOKUP_TIMEOUT_S", "25"))

loop = asyncio.new_event_loop()
threading.Thread(target=loop.run_forever, daemon=True).start()

_catalogue = None
_lock = None  # created inside the loop


async def get_catalogue():
    global _catalogue, _lock
    if _lock is None:
        _lock = asyncio.Lock()
    async with _lock:
        if _catalogue is None:
            cat = Catalogue()
            await cat.__aenter__()
            _catalogue = cat
        return _catalogue


async def reset_catalogue():
    global _catalogue
    cat, _catalogue = _catalogue, None
    if cat is not None:
        try:
            await cat.close()
        except Exception:  # noqa: BLE001
            pass


def to_meta(t):
    """Map SpotAPI's TrackDetails to the fields grabsong needs. Defensive about missing parts."""
    artists = []
    for group in (getattr(t, "first_artist", None), getattr(t, "other_artists", None)):
        for item in getattr(group, "items", None) or []:
            profile = getattr(item, "profile", None)
            if profile is not None and getattr(profile, "name", None):
                artists.append(profile.name)

    album = getattr(t, "album_of_track", None)
    sources = list(getattr(getattr(album, "cover_art", None), "sources", None) or [])
    sources.sort(key=lambda s: s.width or 0, reverse=True)
    date = getattr(album, "date", None)
    duration_ms = getattr(getattr(t, "duration", None), "total_milliseconds", 0) or 0

    return {
        "artist": artists[0] if artists else "",
        "artists": artists,
        "title": t.name,
        "album": getattr(album, "name", "") or "",
        "durationSec": round(duration_ms / 1000),
        "year": str(getattr(date, "year", "") or ""),
        "cover": sources[0].url if sources else "",
    }


async def lookup(track_id):
    for attempt in (1, 2):
        try:
            cat = await get_catalogue()
            return to_meta(await cat.get_track(track_id))
        except Exception as e:  # noqa: BLE001
            log.warning("lookup %s failed (attempt %d): %s: %s", track_id, attempt, type(e).__name__, e)
            await reset_catalogue()
            if attempt == 2:
                raise


async def warm_up():
    """First use discovers Spotify's current web-player queries, which is slow. Do it at start-up."""
    try:
        cat = await get_catalogue()
        await cat.search("a", types="track", limit=1)
        log.info("warm-up done")
    except Exception as e:  # noqa: BLE001
        log.warning("warm-up failed: %s: %s", type(e).__name__, e)
        await reset_catalogue()


class Handler(BaseHTTPRequestHandler):
    def _send(self, status, obj):
        body = json.dumps(obj).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):  # noqa: N802
        if self.path == "/healthz":
            return self._send(200, {"ok": True})
        m = re.match(r"^/track/([^/?]+)$", self.path)
        if not m or not ID_RE.match(m.group(1)):
            return self._send(404, {"error": "not found"})
        try:
            meta = asyncio.run_coroutine_threadsafe(lookup(m.group(1)), loop).result(TIMEOUT_S)
            self._send(200, meta)
        except Exception as e:  # noqa: BLE001
            self._send(502, {"error": f"{type(e).__name__}: {e}"[:300]})

    def log_message(self, fmt, *args):
        log.info("%s %s", self.address_string(), fmt % args)


if __name__ == "__main__":
    asyncio.run_coroutine_threadsafe(warm_up(), loop)
    port = int(os.environ.get("PORT", "8000"))
    log.info("listening on :%d", port)
    ThreadingHTTPServer(("0.0.0.0", port), Handler).serve_forever()
