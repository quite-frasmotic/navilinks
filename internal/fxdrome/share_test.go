package fxdrome

import (
	"encoding/json"
	"strings"
	"testing"
)

// page renders share info the way Navidrome does: a JS string literal holding JSON.
// encoding/json escapes <, > and & as \u003c etc., like Go's html/template; with hex,
// they are written as \x3c etc. instead.
func page(info any, hex bool) string {
	var inner strings.Builder
	enc := json.NewEncoder(&inner)
	enc.SetEscapeHTML(false) // escape only once, in the outer literal
	enc.Encode(info)
	lit, _ := json.Marshal(strings.TrimSpace(inner.String()))
	s := string(lit)
	if hex {
		s = strings.NewReplacer(`\u003c`, `\x3c`, `\u003e`, `\x3e`, `\u0026`, `\x26`).Replace(s)
	}
	return "<script>\n  window.__SHARE_INFO__ = " + s + ";\n</script>"
}

func TestParseShare(t *testing.T) {
	info := map[string]any{"description": "d", "tracks": []map[string]any{{"id": "tok.1", "title": "A <b> & C", "artist": "X", "duration": 187}}}
	for _, hex := range []bool{false, true} {
		share, err := parseShare(page(info, hex))
		if err != nil {
			t.Fatalf("hex=%v: %v", hex, err)
		}
		if share.Tracks[0].Title != "A <b> & C" || share.Tracks[0].Duration != 187 || share.Description != "d" {
			t.Errorf("hex=%v: %+v", hex, share)
		}
	}
}

func TestParseShareErrors(t *testing.T) {
	cases := map[string]struct {
		page   string
		status int
	}{
		"no marker":  {"<html>nothing</html>", 502},
		"not string": {"window.__SHARE_INFO__ = {}", 502},
		"empty":      {`window.__SHARE_INFO__ = ""`, 404},
		"no tracks":  {page(map[string]any{"tracks": []any{}}, false), 404},
		"bad token":  {page(map[string]any{"tracks": []map[string]any{{"id": "tok/../x"}}}, false), 502},
	}
	for name, c := range cases {
		_, err := parseShare(c.page)
		if statusOf(err, 0) != c.status {
			t.Errorf("%s: got %v, want status %d", name, err, c.status)
		}
	}
}

func TestTTLCacheDropsOldest(t *testing.T) {
	c := newTTLCache[int](2, 0)
	c.set("a", 1)
	c.set("b", 2)
	c.set("c", 3)
	if _, ok := c.get("a"); ok {
		t.Error("oldest entry kept")
	}
	if v, ok := c.get("c"); !ok || v != 3 {
		t.Error("newest entry lost")
	}
}

// The Node version's key for this input, from:
// node -e "crypto.createHash('sha1').update(['single',0,'2026-01-01T00:00:00Z',true,640,'128k',600].join('|'))"
func TestCacheKeyMatchesNode(t *testing.T) {
	cfg := Config{Size: 640, AudioBitrate: "128k", MaxDuration: 600}
	got := cacheKey(cfg, "single", 0, Track{UpdatedAt: "2026-01-01T00:00:00Z"}, true)
	if got != "2dc0b7fbf6eb3fa0da051777ed59366d9ea7b220" {
		t.Errorf("cacheKey = %s", got)
	}
}
