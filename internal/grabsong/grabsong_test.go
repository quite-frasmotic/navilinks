package grabsong

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseLink(t *testing.T) {
	cases := map[string]string{
		"https://music.apple.com/us/song/some-slug/100":                      "apple-100 https://music.apple.com/us/song/some-slug/100",
		"https://music.apple.com/GB/song/100":                                "apple-100 https://music.apple.com/gb/song/song/100",
		"https://music.apple.com/us/album/x/999?i=100":                       "apple-100 https://music.apple.com/us/album/x/999?i=100",
		"https://music.apple.com/us/song/a%2Fb/123":                          "apple-123 https://music.apple.com/us/song/a%252Fb/123",
		"https://open.spotify.com/track/4uLU6hMCjMI75M1A2tKUQC":              "spotify-4uLU6hMCjMI75M1A2tKUQC https://open.spotify.com/track/4uLU6hMCjMI75M1A2tKUQC",
		"https://open.spotify.com/intl-de/track/4uLU6hMCjMI75M1A2tKUQC?si=x": "spotify-4uLU6hMCjMI75M1A2tKUQC https://open.spotify.com/track/4uLU6hMCjMI75M1A2tKUQC",
		"https://C418.bandcamp.com/track/sweden?from=x":                      "bandcamp-c418.track.sweden https://c418.bandcamp.com/track/sweden",
		"https://gs.example.com/a-b.bandcamp.com/album/c-d/":                 "bandcamp-a-b.album.c-d https://a-b.bandcamp.com/album/c-d",
		"https://gs.example.com/https://a-b.bandcamp.com/album/c-d":          "bandcamp-a-b.album.c-d https://a-b.bandcamp.com/album/c-d",
	}
	for in, want := range map[string]string{
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ&list=PL3817D41C7D841E23": "youtube-dQw4w9WgXcQ https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://music.youtube.com/watch?v=-aB_4w9WgXc&si=x":                  "youtube--aB_4w9WgXc https://www.youtube.com/watch?v=-aB_4w9WgXc",
		"https://youtu.be/dQw4w9WgXcQ?si=x":                                   "youtube-dQw4w9WgXcQ https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://www.youtube.com/shorts/dQw4w9WgXcQ":                          "youtube-dQw4w9WgXcQ https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://music.youtube.com/playlist?list=PL3817D41C7D841E23":          "youtube-playlist.PL3817D41C7D841E23 https://www.youtube.com/playlist?list=PL3817D41C7D841E23",
		"https://music.youtube.com/browse/MPREb_dcYZhAh5urI":                  "youtube-album.MPREb_dcYZhAh5urI https://music.youtube.com/browse/MPREb_dcYZhAh5urI",
		"https://gs.example.com/https://youtu.be/dQw4w9WgXcQ":                 "youtube-dQw4w9WgXcQ https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://gs.example.com/https://music.apple.com/us/song/x/100":        "apple-100 https://music.apple.com/us/song/x/100",
	} {
		cases[in] = want
	}
	for in, want := range cases {
		l := parseLink(in)
		if l == nil || l.Key+" "+l.Origin != want {
			t.Errorf("parseLink(%q) = %+v, want %s", in, l, want)
		}
	}
	for _, bad := range []string{"not a url", "/us/song/x/1", "https://music.apple.com/us/album/x/999", "https://x/usa/song/x/1", "https://x/track/tooshort",
		"https://a.bandcamp.com/", "https://a.bandcamp.com/album/", "https://a.bandcamp.com/album/x%2F..", "https://a.bandcamp.com/merch/x",
		"https://a.bandcamp.com.evil.test/album/x", "https://a.b.bandcamp.com/album/x", "https://bandcamp.com/album/x",
		"https://www.youtube.com/", "https://www.youtube.com/watch?v=short", "https://www.youtube.com/playlist?list=WL", "https://music.youtube.com/browse/UCuAXFkgsw1L7xaCfnd5JJOw", "https://www.youtube.com/@somebody"} {
		if l := parseLink(bad); l != nil {
			t.Errorf("parseLink(%q) = %+v, want nil", bad, l)
		}
	}
	if l := parsePath("/us/song/x/1", url.Values{}); l == nil || l.Key != "apple-1" {
		t.Errorf("parsePath: %+v", l)
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{
		"AC/DC - Back\\Black":    "AC_DC - Back_Black",
		"../../etc":              "_.._etc",
		"..":                     "Unknown",
		"What?\n":                "What__",
		"Déjà Vu.":               "Déjà Vu",
		strings.Repeat("é", 200): strings.Repeat("é", 75),
	} {
		if got := safeName(in); got != want {
			t.Errorf("safeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatching(t *testing.T) {
	for in, want := range map[string]string{
		"Déjà Vu & Ça":     "deja vu and ca",
		"Sơn Tùng M-TP":    "son tung m tp", // Vietnamese: beyond Latin-1/Extended-A
		"Ångström (Remix)": "angstrom remix",
		"Motörhead – Ace":  "motorhead ace",
	} {
		if got := norm(in); got != want {
			t.Errorf("norm(%q) = %q, want %q", in, got, want)
		}
	}
	if got := baseTitle("Test Pattern (feat. Guest) - 2011 Remaster"); got != "test pattern" {
		t.Errorf("baseTitle = %q", got)
	}
	if !artistMatches("Beyonce", "Beyoncé & Jay-Z") || artistMatches("Beyonce", "Jay-Z") || artistMatches("", "x") {
		t.Error("artistMatches")
	}
}

func TestPaths(t *testing.T) {
	for _, c := range []struct {
		dir, p, rel string
		ok          bool
	}{
		{"/q", "/q/a/b.flac", "a/b.flac", true},
		{"/q/", "/q/a.flac", "a.flac", true},
		{"/q", "/q/../x.flac", "", false},
		{"/q", "/qq/x.flac", "", false},
		{"/q", "/q", "", false},
	} {
		rel, ok := relativeTo(c.dir, c.p)
		if rel != c.rel || ok != c.ok {
			t.Errorf("relativeTo(%q, %q) = %q, %v", c.dir, c.p, rel, ok)
		}
	}
	for in, want := range map[string]string{"/a/b.FLAC": "flac", "/a/.bashrc": "", "/a/noext": "", "/a/x.tar.gz": "gz"} {
		if got := extension(in); got != want {
			t.Errorf("extension(%q) = %q", in, got)
		}
	}
	if !inside("/q", "/q/a") || inside("/q", "/q") || inside("/q", "/qq/a") {
		t.Error("inside")
	}
}

// The Node version wrote jobs.json with the same field names; it must load unchanged.
func TestLoadNodeJobs(t *testing.T) {
	data, err := os.ReadFile("testdata/jobs-node.json")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "jobs.json")
	os.WriteFile(file, data, 0o644)

	st := newStore(file)
	st.load()
	done, _ := st.get("apple-100")
	if done.State != stateDone || done.ShareURL == "" || done.Meta.DurationSec != 187 || done.Link.CC != "us" || done.Updated == 0 {
		t.Errorf("done job: %+v", done)
	}
	running, _ := st.get("apple-200")
	if running.State != stateFailed || running.Error != "Interrupted by a restart" {
		t.Errorf("unfinished job: %+v", running)
	}
	spotify, ok := st.get("spotify-4uLU6hMCjMI75M1A2tKUQC")
	if !ok || spotify.Meta != nil || spotify.Error != "Spotify lookup failed" {
		t.Errorf("spotify job: %+v", spotify)
	}
}

func TestPruneDropsOldestFinished(t *testing.T) {
	st := newStore("")
	for i := range 10 {
		state := stateDone
		if i == 0 {
			state = stateDownloading // oldest, but still running: kept
		}
		key := fmt.Sprintf("apple-%d", i)
		st.jobs[key] = &Job{Key: key, State: state, Updated: int64(i)}
	}
	st.prune(8, 6)
	for _, gone := range []string{"apple-1", "apple-2", "apple-3", "apple-4"} {
		if _, ok := st.jobs[gone]; ok {
			t.Errorf("%s kept", gone)
		}
	}
	for _, kept := range []string{"apple-0", "apple-5", "apple-9"} {
		if _, ok := st.jobs[kept]; !ok {
			t.Errorf("%s removed", kept)
		}
	}
}
