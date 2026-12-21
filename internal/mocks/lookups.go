package mocks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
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

// SpotifyTrack is a song the mock Spotify embed page knows. The real page has no album name.
type SpotifyTrack struct {
	Artist      string
	Title       string
	DurationSec int
	Year        string
	Cover       string
}

// Spotify fakes Spotify's embed page (GET /embed/track/<id>).
type Spotify struct {
	mu       sync.Mutex
	tracks   map[string]SpotifyTrack
	requests []string
}

// NewSpotify returns a mock that knows the given tracks, keyed by Spotify ID.
func NewSpotify(tracks map[string]SpotifyTrack) *Spotify {
	return &Spotify{tracks: tracks}
}

// Forget removes a track, so lookups for it fail.
func (sp *Spotify) Forget(id string) { sp.mu.Lock(); delete(sp.tracks, id); sp.mu.Unlock() }

// Requests returns the paths of all requests.
func (sp *Spotify) Requests() []string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return append([]string(nil), sp.requests...)
}

var spotifyEmbedPath = regexp.MustCompile(`^/embed/track/([A-Za-z0-9]{22})$`)

func (sp *Spotify) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	sp.mu.Lock()
	sp.requests = append(sp.requests, p)
	sp.mu.Unlock()
	m := spotifyEmbedPath.FindStringSubmatch(p)
	sp.mu.Lock()
	t, ok := sp.tracks[m1(m)]
	sp.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	images := []map[string]any{{"url": "https://i.scdn.co/image/small", "maxWidth": 64}}
	if t.Cover != "" {
		images = append(images, map[string]any{"url": t.Cover, "maxWidth": 640})
	}
	data, _ := json.Marshal(map[string]any{"props": map[string]any{"pageProps": map[string]any{"state": map[string]any{"data": map[string]any{"entity": map[string]any{
		"type": "track", "id": m[1], "name": t.Title, "title": t.Title,
		"artists":        []map[string]string{{"name": t.Artist}},
		"releaseDate":    map[string]string{"isoString": t.Year + "-01-01T00:00:00Z"},
		"duration":       t.DurationSec * 1000,
		"visualIdentity": map[string]any{"image": images},
	}}}}}})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!DOCTYPE html><html><body><script id="__NEXT_DATA__" type="application/json">%s</script></body></html>`, data)
}

func m1(m []string) string {
	if m == nil {
		return ""
	}
	return m[1]
}

// BandcampTrack is a song on a mock Bandcamp page. Artist is set on compilations only.
type BandcampTrack struct {
	Artist, Title string
	DurationSec   int
}

// BandcampPage is a track page (one track; Album may be empty) or an album page.
type BandcampPage struct {
	Artist, Album string
	Year          string
	Tracks        []BandcampTrack
}

// Bandcamp fakes *.bandcamp.com, with the artist's subdomain as the first path segment.
type Bandcamp struct {
	pages map[string]BandcampPage
}

// NewBandcamp returns a mock with the given pages, keyed "artist/album/slug" or "artist/track/slug".
func NewBandcamp(pages map[string]BandcampPage) *Bandcamp { return &Bandcamp{pages: pages} }

func (b *Bandcamp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/")
	page, ok := b.pages[key]
	if !ok {
		http.NotFound(w, r)
		return
	}
	var data map[string]any
	if strings.Contains(key, "/album/") {
		items := []map[string]any{}
		for i, t := range page.Tracks {
			items = append(items, map[string]any{"@type": "ListItem", "position": i + 1, "item": bandcampRecording(t)})
		}
		data = map[string]any{"@type": "MusicAlbum", "name": page.Album, "track": map[string]any{"itemListElement": items}}
	} else {
		data = bandcampRecording(page.Tracks[0])
		if page.Album != "" {
			data["inAlbum"] = map[string]any{"@type": "MusicAlbum", "name": page.Album}
		}
	}
	data["byArtist"] = map[string]string{"@type": "MusicGroup", "name": page.Artist}
	data["datePublished"] = "04 Mar " + page.Year + " 00:00:00 GMT"
	data["image"] = "https://f4.bcbits.com/img/a1_10.jpg"
	text, _ := json.Marshal(data)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!DOCTYPE html><html><head><script type="application/ld+json">%s</script></head></html>`, text)
}

func bandcampRecording(t BandcampTrack) map[string]any {
	s := t.DurationSec
	rec := map[string]any{"@type": "MusicRecording", "name": t.Title,
		"duration": fmt.Sprintf("P%02dH%02dM%02dS", s/3600, s/60%60, s%60)}
	if t.Artist != "" {
		rec["byArtist"] = map[string]string{"@type": "MusicGroup", "name": t.Artist}
	}
	return rec
}
