"""Tests for spotapi/resolver.py. Stdlib only; the spotapi package is stubbed.

    python3 -m unittest discover -s test -p 'test_*.py'
"""

import asyncio
import importlib.util
import json
import pathlib
import sys
import threading
import types
import unittest
import urllib.error
import urllib.request
from http.server import ThreadingHTTPServer
from types import SimpleNamespace as NS

ROOT = pathlib.Path(__file__).resolve().parent.parent


class FakeCatalogue:
    tracks = {}
    fail_next = 0
    instances = 0

    def __init__(self):
        FakeCatalogue.instances += 1

    async def __aenter__(self):
        return self

    async def close(self):
        pass

    async def get_track(self, track_id):
        if FakeCatalogue.fail_next:
            FakeCatalogue.fail_next -= 1
            raise RuntimeError("session expired")
        if track_id not in self.tracks:
            raise KeyError(track_id)
        return self.tracks[track_id]


sys.dont_write_bytecode = True  # keep __pycache__ out of spotapi/
sys.modules["spotapi"] = types.SimpleNamespace(Catalogue=FakeCatalogue)
_spec = importlib.util.spec_from_file_location("resolver", ROOT / "spotapi" / "resolver.py")
resolver = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(resolver)

TRACK_ID = "4uLU6hMCjMI75M1A2tKUQC"


def artist(name):
    return NS(profile=NS(name=name))


def full_track():
    return NS(
        name="Fresh Download",
        first_artist=NS(items=[artist("Stub Collective")]),
        other_artists=NS(items=[artist("Guest"), NS(profile=None)]),
        album_of_track=NS(
            name="New Stuff",
            date=NS(year=2025),
            cover_art=NS(sources=[NS(url="small", width=64), NS(url="big", width=640), NS(url="none", width=None)]),
        ),
        duration=NS(total_milliseconds=201400),
    )


class ToMetaTests(unittest.TestCase):
    def test_full_track(self):
        self.assertEqual(
            resolver.to_meta(full_track()),
            {
                "artist": "Stub Collective",
                "artists": ["Stub Collective", "Guest"],
                "title": "Fresh Download",
                "album": "New Stuff",
                "durationSec": 201,
                "year": "2025",
                "cover": "big",
            },
        )

    def test_missing_parts(self):
        self.assertEqual(
            resolver.to_meta(NS(name="Bare")),
            {"artist": "", "artists": [], "title": "Bare", "album": "", "durationSec": 0, "year": "", "cover": ""},
        )


class HttpTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), resolver.Handler)
        cls.url = f"http://127.0.0.1:{cls.server.server_address[1]}"
        threading.Thread(target=cls.server.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()

    def setUp(self):
        FakeCatalogue.tracks = {TRACK_ID: full_track()}
        FakeCatalogue.fail_next = 0
        asyncio.run_coroutine_threadsafe(resolver.reset_catalogue(), resolver.loop).result(2)

    def get(self, path):
        try:
            with urllib.request.urlopen(self.url + path, timeout=5) as r:
                return r.status, json.load(r)
        except urllib.error.HTTPError as e:
            with e:
                return e.code, json.load(e)

    def test_healthz(self):
        self.assertEqual(self.get("/healthz"), (200, {"ok": True}))

    def test_track(self):
        status, body = self.get(f"/track/{TRACK_ID}")
        self.assertEqual(status, 200)
        self.assertEqual(body["title"], "Fresh Download")

    def test_rejects_bad_ids(self):
        for path in ["/track/short", "/track/" + "a" * 23, "/track/4uLU6hMCjMI75M1A2tKU-C", "/album/" + TRACK_ID, "/"]:
            self.assertEqual(self.get(path)[0], 404, path)

    def test_retries_once_with_a_fresh_session(self):
        FakeCatalogue.fail_next = 1
        before = FakeCatalogue.instances
        status, _ = self.get(f"/track/{TRACK_ID}")
        self.assertEqual(status, 200)
        self.assertEqual(FakeCatalogue.instances - before, 2)

    def test_upstream_failure_is_502(self):
        FakeCatalogue.fail_next = 2
        status, body = self.get(f"/track/{TRACK_ID}")
        self.assertEqual(status, 502)
        self.assertIn("RuntimeError", body["error"])


if __name__ == "__main__":
    unittest.main()
