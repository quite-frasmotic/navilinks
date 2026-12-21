package mocks

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Track is a track in a mock share. ID is the share token.
type Track struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Artist    string  `json:"artist"`
	Album     string  `json:"album"`
	Duration  float64 `json:"duration"`
	UpdatedAt string  `json:"updatedAt"`
	NoCover   bool    `json:"-"` // /share/img answers 404
}

// Share describes a mock share page.
type Share struct {
	Description string
	Tracks      []Track
	Status      int    // answer with this HTTP status instead of the page
	HexEscapes  bool   // escape with \xNN instead of \u00NN
	RawHTML     string // serve this instead of a generated page
}

// Song is a song in the mock library.
type Song struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	Duration int    `json:"duration"`
}

// Album is an album in the mock library, for album searches only.
type Album struct {
	Name          string         `json:"name"`
	Artist        string         `json:"artist"`
	SongCount     int            `json:"songCount"`
	MusicBrainzID string         `json:"musicBrainzId,omitempty"`
	ReleaseDate   map[string]int `json:"releaseDate,omitempty"` // year, month, day
}

// Request is a request the mock received.
type Request struct {
	Method string
	Path   string
	Query  url.Values
}

// Navidrome fakes the parts of Navidrome navilinks uses.
type Navidrome struct {
	User, Password string

	png, wav []byte

	mu        sync.Mutex
	shares    map[string]Share
	order     []string // share IDs in creation order, for getShares
	covers    map[string]bool
	mimes     map[string]string
	songs     []Song
	albums    []Album
	pending   []Song // appear in the library on the next startScan
	scans     int
	nextShare int
	requests  []Request
}

// NewNavidrome returns a mock with an empty library. Its streams are audioSeconds long.
func NewNavidrome(user, password string, audioSeconds float64) *Navidrome {
	return &Navidrome{
		User: user, Password: password,
		png:    PNG(64, 91, 95, 213),
		wav:    WAV(audioSeconds, 440, 8000),
		shares: map[string]Share{}, covers: map[string]bool{}, mimes: map[string]string{},
		nextShare: 1,
	}
}

// AddShare adds or replaces a share. Tracks get artwork unless NoCover is set.
func (n *Navidrome) AddShare(id string, s Share) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.addShare(id, s)
}

func (n *Navidrome) addShare(id string, s Share) {
	for i := range s.Tracks {
		if s.Tracks[i].UpdatedAt == "" {
			s.Tracks[i].UpdatedAt = "2026-01-01T00:00:00Z"
		}
		if !s.Tracks[i].NoCover {
			n.covers[s.Tracks[i].ID] = true
		}
	}
	if _, exists := n.shares[id]; !exists {
		n.order = append(n.order, id)
	}
	n.shares[id] = s
}

// AddSong puts a song in the library.
func (n *Navidrome) AddSong(s Song) { n.mu.Lock(); n.songs = append(n.songs, s); n.mu.Unlock() }

// AddAlbum adds an album that searches find by its name.
func (n *Navidrome) AddAlbum(a Album) { n.mu.Lock(); n.albums = append(n.albums, a); n.mu.Unlock() }

// AddPending adds a song that appears in the library after the next startScan.
func (n *Navidrome) AddPending(s Song) { n.mu.Lock(); n.pending = append(n.pending, s); n.mu.Unlock() }

// SetMIME sets the Content-Type of a track's stream (default audio/wav).
func (n *Navidrome) SetMIME(token, mime string) { n.mu.Lock(); n.mimes[token] = mime; n.mu.Unlock() }

// Scans returns how many times startScan was called.
func (n *Navidrome) Scans() int { n.mu.Lock(); defer n.mu.Unlock(); return n.scans }

// Hits returns the requests whose path starts with prefix.
func (n *Navidrome) Hits(prefix string) []Request {
	n.mu.Lock()
	defer n.mu.Unlock()
	var hits []Request
	for _, r := range n.requests {
		if strings.HasPrefix(r.Path, prefix) {
			hits = append(hits, r)
		}
	}
	return hits
}

// SharePage renders share info the way Navidrome does: `window.__SHARE_INFO__ = "<json>"`,
// a JS string literal (from Go's html/template) whose content is JSON, with <, >, &, ' and +
// escaped as \u00NN, or \xNN when hex is set.
func SharePage(id string, s Share, hex bool) string {
	var inner strings.Builder
	enc := json.NewEncoder(&inner)
	enc.SetEscapeHTML(false)
	enc.Encode(map[string]any{"id": id, "description": s.Description, "tracks": s.Tracks})

	var outer strings.Builder
	enc = json.NewEncoder(&outer)
	enc.SetEscapeHTML(false)
	enc.Encode(strings.TrimSpace(inner.String()))
	literal := strings.TrimSpace(outer.String())

	var escaped strings.Builder
	for _, r := range literal {
		if strings.ContainsRune(`<>&'+`, r) {
			if hex {
				fmt.Fprintf(&escaped, `\x%02x`, r)
			} else {
				fmt.Fprintf(&escaped, `\u%04x`, r)
			}
			continue
		}
		escaped.WriteRune(r)
	}
	return "<!doctype html><html><head><title>Navidrome</title></head><body>\n<script>\n" +
		"  window.__APP_CONFIG__ = \"{}\";\n  window.__SHARE_INFO__ = " + escaped.String() + ";\n</script>\n" +
		"<div id=\"root\">Mock Navidrome share page</div>\n</body></html>"
}

var (
	imgPath    = regexp.MustCompile(`^/share/img/([^/]+)$`)
	streamPath = regexp.MustCompile(`^/share/s/([^/]+)$`)
	sharePath  = regexp.MustCompile(`^/share/([^/]+)$`)
	restPath   = regexp.MustCompile(`^/rest/([A-Za-z0-9]+?)(?:\.view)?$`)
)

func (n *Navidrome) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	n.mu.Lock()
	n.requests = append(n.requests, Request{r.Method, p, r.URL.Query()})
	n.mu.Unlock()

	switch {
	case imgPath.MatchString(p):
		n.mu.Lock()
		ok := n.covers[imgPath.FindStringSubmatch(p)[1]]
		n.mu.Unlock()
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "no artwork"})
			return
		}
		serveBytes(w, r, "image/png", n.png)
	case streamPath.MatchString(p):
		n.mu.Lock()
		mime := n.mimes[streamPath.FindStringSubmatch(p)[1]]
		n.mu.Unlock()
		if mime == "" {
			mime = "audio/wav"
		}
		serveBytes(w, r, mime, n.wav)
	case sharePath.MatchString(p):
		id := sharePath.FindStringSubmatch(p)[1]
		n.mu.Lock()
		s, ok := n.shares[id]
		n.mu.Unlock()
		switch {
		case !ok:
			http.Error(w, "share not found", 404)
		case s.Status != 0:
			http.Error(w, "mock status", s.Status)
		case s.RawHTML != "":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, s.RawHTML)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, SharePage(id, s, s.HexEscapes))
		}
	case restPath.MatchString(p):
		n.subsonic(w, r.URL.Query(), restPath.FindStringSubmatch(p)[1])
	default:
		writeJSON(w, 404, map[string]string{"error": "not found"})
	}
}

func serveBytes(w http.ResponseWriter, r *http.Request, mime string, body []byte) {
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

func (n *Navidrome) subsonic(w http.ResponseWriter, q url.Values, method string) {
	ok := func(payload map[string]any) {
		resp := map[string]any{"status": "ok", "version": "1.16.1", "type": "navidrome"}
		for k, v := range payload {
			resp[k] = v
		}
		writeJSON(w, 200, map[string]any{"subsonic-response": resp})
	}
	fail := func(code int, msg string) {
		writeJSON(w, 200, map[string]any{"subsonic-response": map[string]any{
			"status": "failed", "version": "1.16.1", "error": map[string]any{"code": code, "message": msg},
		}})
	}

	sum := md5.Sum([]byte(n.Password + q.Get("s")))
	if q.Get("u") != n.User || q.Get("t") != hex.EncodeToString(sum[:]) {
		fail(40, "Wrong username or password")
		return
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	switch method {
	case "ping":
		ok(nil)
	case "startScan":
		n.scans++
		n.songs = append(n.songs, n.pending...)
		n.pending = nil
		ok(map[string]any{"scanStatus": map[string]any{"scanning": true, "count": len(n.songs)}})
	case "search3":
		words := strings.Fields(strings.ToLower(q.Get("query")))
		var found []Song
		for _, s := range n.songs {
			for _, word := range words {
				if strings.Contains(strings.ToLower(s.Title), word) {
					found = append(found, s)
					break
				}
			}
		}
		result := map[string]any{}
		if len(found) > 0 {
			result["song"] = found
		}
		var albums []Album
		for _, a := range n.albums {
			if q.Get("albumCount") != "0" && strings.Contains(strings.ToLower(a.Name), strings.ToLower(q.Get("query"))) {
				albums = append(albums, a)
			}
		}
		if len(albums) > 0 {
			result["album"] = albums
		}
		ok(map[string]any{"searchResult3": result})
	case "createShare":
		var tracks []Track
		for _, id := range q["id"] {
			i := slices.IndexFunc(n.songs, func(s Song) bool { return s.ID == id })
			if i < 0 {
				fail(70, "Song not found")
				return
			}
			s := n.songs[i]
			tracks = append(tracks, Track{ID: "tok." + s.ID, Title: s.Title, Artist: s.Artist, Album: s.Album, Duration: float64(s.Duration)})
		}
		if len(tracks) == 0 {
			fail(10, "Missing id")
			return
		}
		id := fmt.Sprintf("mockshare%d", n.nextShare)
		n.nextShare++
		n.addShare(id, Share{Tracks: tracks})
		ok(map[string]any{"shares": map[string]any{"share": []map[string]string{{"id": id, "url": "http://internal-host/share/" + id}}}})
	case "getShares":
		var list []map[string]string
		for _, id := range n.order {
			list = append(list, map[string]string{"id": id})
		}
		ok(map[string]any{"shares": map[string]any{"share": list}})
	default:
		fail(0, "mock does not implement "+method)
	}
}
