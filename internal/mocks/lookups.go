package mocks

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sync"
)

// AppleTrack is a song the mock iTunes Lookup API knows.
type AppleTrack struct {
	Artist, Title, Album string
	DurationSec          int
	Year                 string
	Storefronts          []string // only these country codes; empty = all
}

// ITunes fakes https://itunes.apple.com/lookup.
type ITunes struct {
	mu         sync.Mutex
	tracks     map[string]AppleTrack
	failStatus int
	requests   []url.Values
}

// NewITunes returns a mock that knows the given tracks, keyed by track ID.
func NewITunes(tracks map[string]AppleTrack) *ITunes {
	return &ITunes{tracks: tracks}
}

// Fail makes every lookup answer with status (0 = normal).
func (it *ITunes) Fail(status int) { it.mu.Lock(); it.failStatus = status; it.mu.Unlock() }

// Requests returns the query of every lookup.
func (it *ITunes) Requests() []url.Values {
	it.mu.Lock()
	defer it.mu.Unlock()
	return append([]url.Values(nil), it.requests...)
}

func (it *ITunes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	it.mu.Lock()
	it.requests = append(it.requests, q)
	t, found := it.tracks[q.Get("id")]
	fail := it.failStatus
	it.mu.Unlock()

	if fail != 0 {
		writeJSON(w, fail, map[string]any{})
		return
	}
	results := []map[string]any{}
	if found && (len(t.Storefronts) == 0 || slices.Contains(t.Storefronts, q.Get("country"))) {
		year := t.Year
		if year == "" {
			year = "2020"
		}
		var id int64
		fmt.Sscan(q.Get("id"), &id)
		results = append(results, map[string]any{
			"wrapperType": "track", "kind": "song", "trackId": id,
			"artistName": t.Artist, "trackName": t.Title, "collectionName": t.Album,
			"trackTimeMillis": t.DurationSec * 1000,
			"releaseDate":     year + "-01-01T12:00:00Z",
			"artworkUrl100":   fmt.Sprintf("https://is1-ssl.mzstatic.com/image/thumb/mock/%s/100x100bb.jpg", q.Get("id")),
		})
	}
	writeJSON(w, 200, map[string]any{"resultCount": len(results), "results": results})
}

// SpotifyTrack is a song the mock spotapi sidecar knows.
type SpotifyTrack struct {
	Artist      string `json:"artist"`
	Title       string `json:"title"`
	Album       string `json:"album"`
	DurationSec int    `json:"durationSec"`
	Year        string `json:"year"`
	Cover       string `json:"cover"`
}

// Spotapi fakes the spotapi sidecar (GET /track/<id>).
type Spotapi struct {
	mu       sync.Mutex
	tracks   map[string]SpotifyTrack
	requests []string
}

// NewSpotapi returns a mock that knows the given tracks, keyed by Spotify ID.
func NewSpotapi(tracks map[string]SpotifyTrack) *Spotapi {
	return &Spotapi{tracks: tracks}
}

// Forget removes a track, so lookups for it fail.
func (sp *Spotapi) Forget(id string) { sp.mu.Lock(); delete(sp.tracks, id); sp.mu.Unlock() }

// Requests returns the paths of all requests.
func (sp *Spotapi) Requests() []string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return append([]string(nil), sp.requests...)
}

var spotifyTrackPath = regexp.MustCompile(`^/track/([A-Za-z0-9]{22})$`)

func (sp *Spotapi) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	sp.mu.Lock()
	sp.requests = append(sp.requests, p)
	sp.mu.Unlock()
	if p == "/healthz" {
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	m := spotifyTrackPath.FindStringSubmatch(p)
	if m == nil {
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	sp.mu.Lock()
	t, ok := sp.tracks[m[1]]
	sp.mu.Unlock()
	if !ok {
		writeJSON(w, 502, map[string]string{"error": "NotFound: mock has no such track"})
		return
	}
	writeJSON(w, 200, map[string]any{
		"artists": []string{t.Artist}, "artist": t.Artist, "title": t.Title, "album": t.Album,
		"durationSec": t.DurationSec, "year": t.Year, "cover": t.Cover,
	})
}
