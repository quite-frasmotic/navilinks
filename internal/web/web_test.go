package web

import (
	"net/http/httptest"
	"testing"
)

func TestEsc(t *testing.T) {
	got := Esc(`<a href="x">Tom & Jerry's</a>`)
	want := "&lt;a href=&quot;x&quot;&gt;Tom &amp; Jerry&#39;s&lt;/a&gt;"
	if got != want {
		t.Errorf("Esc = %q", got)
	}
}

func TestIsBot(t *testing.T) {
	for ua, want := range map[string]bool{
		"Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)": true,
		"TelegramBot (like TwitterBot)":                                     true,
		"facebookexternalhit/1.1":                                           true,
		"Mozilla/5.0 (Macintosh) Safari/605.1.15":                           false,
		"curl/8.0": false,
		"":         false,
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("User-Agent", ua)
		if IsBot(r) != want {
			t.Errorf("IsBot(%q) != %v", ua, want)
		}
	}
}

func TestFmtDuration(t *testing.T) {
	for in, want := range map[float64]string{187: "3:07", 59.6: "1:00", 0: "0:00"} {
		if got := FmtDuration(in); got != want {
			t.Errorf("FmtDuration(%v) = %q", in, got)
		}
	}
}

func TestSelfBase(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Host = "a:3000"
	if got := SelfBase(r, "https://cfg.test"); got != "https://cfg.test" {
		t.Error(got)
	}
	if got := SelfBase(r, ""); got != "http://a:3000" {
		t.Error(got)
	}
	r.Header.Set("X-Forwarded-Proto", "https, http")
	r.Header.Set("X-Forwarded-Host", "b.test, c")
	if got := SelfBase(r, ""); got != "https://b.test" {
		t.Error(got)
	}
}
