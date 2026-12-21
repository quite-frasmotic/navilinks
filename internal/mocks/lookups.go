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

// YouTubeVideo is a video the mock YouTube knows. LabelInfo is the album name in the description
// that YouTube generates for uploads on "Artist - Topic" channels.
type YouTubeVideo struct {
	Title, Channel string
	DurationSec    int
	LabelInfo      string
}

// YouTubePlaylist is a playlist page. Artist is set on albums, whose tracks are the videos' songs.
type YouTubePlaylist struct {
	Title, Artist string
	VideoIDs      []string
}

// YouTube fakes YouTube's watch pages and YouTube Music's playlist and album pages.
type YouTube struct {
	Videos    map[string]YouTubeVideo
	Playlists map[string]YouTubePlaylist
}

func (yt *YouTube) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	video, isVideo := yt.Videos[r.URL.Query().Get("v")]
	listID := r.URL.Query().Get("list")
	browseID, isBrowse := strings.CutPrefix(r.URL.Path, "/browse/")
	if isBrowse {
		listID = browseID
	}
	playlist, isPlaylist := yt.Playlists[listID]
	switch {
	case r.URL.Path == "/watch" && isVideo:
		description := ""
		if video.LabelInfo != "" {
			artist := strings.TrimSuffix(video.Channel, " - Topic")
			description = fmt.Sprintf("Provided to YouTube by Mock Label\n\n%s · %s\n\n%s\n\nReleased on: 2024-01-01", video.Title, artist, video.LabelInfo)
		}
		youtubePage(w, "ytInitialPlayerResponse", map[string]any{"videoDetails": map[string]any{
			"title": video.Title, "author": video.Channel, "lengthSeconds": fmt.Sprint(video.DurationSec), "shortDescription": description,
		}})
	case r.URL.Path == "/search":
		yt.searchPage(w, r.URL.Query().Get("q"))
	case r.URL.Path == "/watch": // unavailable videos still answer 200
		youtubePage(w, "ytInitialPlayerResponse", map[string]any{"playabilityStatus": map[string]any{"status": "ERROR"}})
	case (r.URL.Path == "/playlist" || isBrowse) && isPlaylist:
		yt.musicPage(w, playlist)
	default:
		http.Error(w, "Bad Request", http.StatusBadRequest)
	}
}

// musicPage answers like YouTube Music, with the JSON inside a JavaScript string.
func (yt *YouTube) musicPage(w http.ResponseWriter, p YouTubePlaylist) {
	rows := []any{}
	for _, id := range p.VideoIDs {
		rows = append(rows, musicRow(id, yt.Videos[id], p.Artist != ""))
	}
	header := map[string]any{"title": textRuns(p.Title), "subtitle": textRuns("Playlist • 2024")}
	shelf := "musicPlaylistShelfRenderer"
	if p.Artist != "" {
		header["subtitle"], header["straplineTextOne"] = textRuns("Album • 2024"), textRuns(p.Artist)
		shelf = "musicShelfRenderer"
	}
	musicData(w, "browse", []any{
		map[string]any{"musicResponsiveHeaderRenderer": header},
		map[string]any{shelf: map[string]any{"contents": rows}},
	})
}

// searchPage finds the videos whose title is part of the query.
func (yt *YouTube) searchPage(w http.ResponseWriter, query string) {
	rows := []any{}
	for id, v := range yt.Videos {
		if strings.Contains(query, v.Title) {
			rows = append(rows, musicRow(id, v, false))
		}
	}
	musicData(w, "search", rows)
}

func musicData(w http.ResponseWriter, kind string, content any) {
	data, _ := json.Marshal(content)
	literal := strings.NewReplacer(`\`, `\\`, `"`, `\x22`, `'`, `\x27`).Replace(string(data))
	fmt.Fprintf(w, `<script>initialData.push({path: '\/%s', params: JSON.parse('\x7b\x7d'), data: '%s'});</script>`, kind, literal)
}

func textRuns(s string) map[string]any {
	return map[string]any{"runs": []any{map[string]any{"text": s}}}
}

func musicRow(id string, v YouTubeVideo, inAlbum bool) map[string]any {
	artist, isLabelAudio := strings.CutSuffix(v.Channel, " - Topic")
	kind := "MUSIC_VIDEO_TYPE_UGC"
	if isLabelAudio {
		kind = "MUSIC_VIDEO_TYPE_ATV"
	}
	artists, last := textRuns(artist), textRuns(v.LabelInfo)
	if inAlbum { // the album's artist is not repeated
		artists, last = map[string]any{}, textRuns("5M plays")
	}
	column := func(kind string, text any) any {
		return map[string]any{"musicResponsiveListItem" + kind + "ColumnRenderer": map[string]any{"text": text}}
	}
	return map[string]any{"musicResponsiveListItemRenderer": map[string]any{
		"overlay":          map[string]any{"musicVideoType": kind},
		"playlistItemData": map[string]any{"videoId": id},
		"flexColumns":      []any{column("Flex", textRuns(v.Title)), column("Flex", artists), column("Flex", last)},
		"fixedColumns":     []any{column("Fixed", textRuns(fmt.Sprintf("%d:%02d", v.DurationSec/60, v.DurationSec%60)))},
	}}
}

func youtubePage(w http.ResponseWriter, name string, data any) {
	encoded, _ := json.Marshal(data)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, "<!DOCTYPE html><html><script>var %s = %s;</script></html>", name, encoded)
}
