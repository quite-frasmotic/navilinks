package tests

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quite-frasmotic/navilinks/internal/mocks"
)

const (
	gsPublic  = "https://grabsong.example.test"
	apiKey    = "test-key"
	spotifyID = "4uLU6hMCjMI75M1A2tKUQC"
)

var appleTracks = map[string]mocks.AppleTrack{
	"100": {Artist: "The Mockingbirds", Title: "Test Pattern", Album: "Fixtures", DurationSec: 187, Year: "2024"},
	"200": {Artist: "Stub Collective", Title: "Fresh Download", Album: "New Stuff", DurationSec: 201, Year: "2025"},
	"300": {Artist: "Nobody", Title: "Unfindable", Album: "Void", DurationSec: 150, Year: "2025"},
	"400": {Artist: "UK Only", Title: "Regional", Album: "R", DurationSec: 100, Storefronts: []string{"gb"}},
	"500": {Artist: "Bad <Actor>", Title: `"Quoted" & <b>bold</b>`, Album: "X", DurationSec: 100},
	"600": {Artist: "The Mockingbirds feat. Guest", Title: "Test Pattern (feat. Guest) - 2011 Remaster", Album: "Fixtures", DurationSec: 190},
	"700": {Artist: "The Mockingbirds", Title: "Test Pattern", Album: "Live", DurationSec: 260},
	"800": {Artist: "Beyonce", Title: "Deja Vu", Album: "B Day", DurationSec: 240},
}

var bandcampPages = map[string]mocks.BandcampPage{
	"stub/track/fresh": {Artist: "Stub Collective", Album: "New Stuff", Year: "2025", Tracks: []mocks.BandcampTrack{{Title: "Fresh Download", DurationSec: 201}}},
	// The first track is in the library already.
	"mocks/album/fixtures": {Artist: "The Mockingbirds", Album: "Fixtures: A/B", Year: "2024", Tracks: []mocks.BandcampTrack{
		{Title: "Test Pattern", DurationSec: 187}, {Title: "Colour Bars", DurationSec: 95}, {Artist: "Guest", Title: "Sign/Off", DurationSec: 42},
	}},
	"mocks/album/empty": {Artist: "The Mockingbirds", Album: "Empty", Year: "2024"},
	"mocks/album/huge":  {Artist: "The Mockingbirds", Album: "Huge", Year: "2024", Tracks: make([]mocks.BandcampTrack, 101)},
}

const (
	youtubeAlbum = "OLAK5uy_mockalbum"
	albumQuery   = `{"artist":"The Mockingbirds","title":"Fresh Download","album":"Fixtures","length":200}`
)

var youtubeMock = &mocks.YouTube{
	Videos: map[string]mocks.YouTubeVideo{
		"musicvideo1": {Title: "Stub Collective - Fresh Download (Official Video) [4K]", Channel: "Stub Collective", DurationSec: 300},
		"albumtrack1": {Title: "Fresh Download (feat. Stub)", Channel: "The Mockingbirds - Topic", DurationSec: 200, LabelInfo: "Fixtures"},
		"albumvideo1": {Title: "Signal (Official Video)", Channel: "The Mockingbirds", DurationSec: 260},
		"signalaudio": {Title: "Signal", Channel: "The Mockingbirds - Topic", DurationSec: 100, LabelInfo: "Fixtures"},
		"brokenvideo": {Title: "The Mockingbirds - Broken", Channel: "The Mockingbirds", DurationSec: 100},
		"labelupload": {Title: "Test Pattern", Channel: "The Mockingbirds - Topic", DurationSec: 187, LabelInfo: "Fixtures"},
	},
	Playlists: map[string]mocks.YouTubePlaylist{
		youtubeAlbum:        {Title: "Fixtures", Artist: "The Mockingbirds", VideoIDs: []string{"labelupload", "albumtrack1"}},
		"MPREb_mockalbum11": {Title: "Fixtures", Artist: "The Mockingbirds", VideoIDs: []string{"labelupload", "albumtrack1"}},
		"OLAK5uy_fallback1": {Title: "Fixtures", Artist: "The Mockingbirds", VideoIDs: []string{"signalaudio", "albumtrack1"}},
		"PLmixedplaylist":   {Title: "My Mix", VideoIDs: []string{"musicvideo1", "labelupload"}},
		"PLmuchtoolong123":  {Title: "Long", VideoIDs: slices.Repeat([]string{"labelupload"}, 101)},
	},
}

const (
	albumURL = "https://mocks.bandcamp.com/album/fixtures"
	albumJob = "bandcamp-mocks.album.fixtures"
)

func apple(id string) string { return "https://music.apple.com/us/song/some-slug/" + id }

// gs is a grabsong under test with its own fresh mocks.
type gs struct {
	t       *testing.T
	nd      *mocks.Navidrome
	sk      *mocks.Sockseek
	itunes  *mocks.ITunes
	spotify *mocks.Spotify
	svc     *service
	env     map[string]string
	dataDir string
}

type gsOptions struct {
	env          map[string]string // nil value: unset
	plan         func(mocks.DownloadRequest) mocks.Plan
	noLibraryAdd bool // downloads never show up in Navidrome
	dataDir      string
	write        func(req mocks.DownloadRequest, downloadPath string)
}

// newGrabsong starts grabsong against fresh mocks. Downloads succeed by default and land in
// Navidrome's pending list, which becomes visible after startScan (like a real scan).
func newGrabsong(t *testing.T, o gsOptions) *gs {
	t.Helper()
	g := &gs{t: t, dataDir: o.dataDir}
	if g.dataDir == "" {
		g.dataDir = t.TempDir()
	}
	g.nd = mocks.NewNavidrome("dev", "dev", 2)
	g.nd.AddSong(mocks.Song{ID: "song-1", Title: "Test Pattern", Artist: "The Mockingbirds", Album: "Fixtures", Duration: 187})
	g.nd.AddSong(mocks.Song{ID: "song-2", Title: "Déjà Vu", Artist: "Beyoncé & Jay-Z", Album: "B’Day", Duration: 240})

	g.sk = mocks.NewSockseek()
	g.sk.APIKey = "sockseek-key"
	g.sk.Plan = o.plan
	if g.sk.Plan == nil {
		g.sk.Plan = func(mocks.DownloadRequest) mocks.Plan { return mocks.Plan{Outcome: "Succeeded", Polls: 3} }
	}
	var n atomic.Int32
	g.sk.OnDone = func(req mocks.DownloadRequest, p string) {
		if o.write != nil {
			o.write(req, p)
		}
		if o.noLibraryAdd {
			return
		}
		q := req.SongQuery
		album, length := "", 0
		if q.Album != nil {
			album = *q.Album
		}
		if q.Length != nil {
			length = *q.Length
		}
		g.nd.AddPending(mocks.Song{ID: fmt.Sprintf("dl-%d", n.Add(1)), Title: q.Title, Artist: q.Artist, Album: album, Duration: length})
	}

	tracks := map[string]mocks.AppleTrack{}
	for k, v := range appleTracks {
		tracks[k] = v
	}
	g.itunes = mocks.NewITunes(tracks)
	g.spotify = mocks.NewSpotify(map[string]mocks.SpotifyTrack{
		spotifyID: {Artist: "Stub Collective", Title: "Fresh Download", DurationSec: 201, Year: "2025", Cover: "https://i.scdn.co/image/x"},
	})

	g.env = map[string]string{
		"NAVIDROME_URL":         serve(t, g.nd),
		"NAVIDROME_PUBLIC_URL":  ndPublic,
		"NAVIDROME_USER":        "dev",
		"NAVIDROME_PASSWORD":    "dev",
		"SOCKSEEK_URL":          serve(t, g.sk),
		"SOCKSEEK_API_KEY":      "sockseek-key",
		"SPOTIFY_URL":           serve(t, g.spotify),
		"APPLE_LOOKUP_URL":      serve(t, g.itunes) + "/lookup",
		"BANDCAMP_URL":          serve(t, mocks.NewBandcamp(bandcampPages)) + "/{artist}",
		"YOUTUBE_URL":           serve(t, youtubeMock),
		"YOUTUBE_MUSIC_URL":     serve(t, youtubeMock),
		"GRABSONG_PUBLIC_URL":   gsPublic,
		"GRABSONG_API_KEY":      apiKey,
		"GRABSONG_DATA_DIR":     g.dataDir,
		"GRABSONG_WARM_WAIT_MS": "2000",
		"SOCKSEEK_POLL_MS":      "20",
		"SCAN_POLL_MS":          "20",
	}
	for k, v := range o.env {
		if v == "" {
			delete(g.env, k)
		} else {
			g.env[k] = v
		}
	}
	g.svc = start(t, "grabsong", g.env)
	return g
}

// api sends an API request with the key (key "" sends none).
func (g *gs) api(method, p, key string, headers map[string]string, body string) response {
	h := map[string]string{}
	if key != "" {
		h["Authorization"] = "Bearer " + key
	}
	for k, v := range headers {
		h[k] = v
	}
	return request(g.t, method, g.svc.URL+p, "", h, body)
}

// grab posts a JSON body to /api/grab and decodes the answer.
func (g *gs) grab(input map[string]any) map[string]any {
	b, _ := json.Marshal(input)
	return decode(g.t, g.api("POST", "/api/grab", apiKey, map[string]string{"Content-Type": "application/json"}, string(b)))
}

func (g *gs) job(id string) map[string]any {
	return decode(g.t, g.api("GET", "/api/jobs/"+id, apiKey, nil, ""))
}

// waitState polls the job until it reaches one of the states.
func (g *gs) waitState(id string, states ...string) map[string]any {
	g.t.Helper()
	var job map[string]any
	until(g.t, id+" -> "+strings.Join(states, "|"), func() bool {
		job = g.job(id)
		for _, s := range states {
			if job["state"] == s {
				return true
			}
		}
		return false
	})
	return job
}

func decode(t *testing.T, r response) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(r.Body), &v); err != nil {
		t.Fatalf("not JSON (%d): %s", r.Status, r.Body)
	}
	return v
}

// ----------------------------------------------------------------------------

func TestGrabsongConfiguration(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"NAVIDROME_URL", "NAVIDROME_PUBLIC_URL", "NAVIDROME_USER", "NAVIDROME_PASSWORD"} {
		t.Run("exits 1 without "+missing, func(t *testing.T) {
			env := map[string]string{"MODULES": "grabsong", "NAVIDROME_URL": "http://x", "NAVIDROME_PUBLIC_URL": "http://x", "NAVIDROME_USER": "u", "NAVIDROME_PASSWORD": "p", "GRABSONG_DATA_DIR": t.TempDir()}
			delete(env, missing)
			p := run(t, env)
			equal(t, p.ExitCode(t), 1)
			contains(t, p.Logs(), missing+" is required")
		})
	}
	t.Run("exits 1 when YOUTUBE_COOKIES cannot be read", func(t *testing.T) {
		env := map[string]string{"MODULES": "grabsong", "NAVIDROME_URL": "http://x", "NAVIDROME_PUBLIC_URL": "http://x", "NAVIDROME_USER": "u",
			"NAVIDROME_PASSWORD": "p", "GRABSONG_DATA_DIR": t.TempDir(), "YOUTUBE_COOKIES": "/no/such/cookies.txt"}
		p := run(t, env)
		equal(t, p.ExitCode(t), 1)
		contains(t, p.Logs(), "YOUTUBE_COOKIES cannot be read: open /no/such/cookies.txt")
	})
	t.Run("answers /healthz, / and rejects bad requests", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		equal(t, get(t, g.svc.URL+"/healthz").Body, "ok\n")
		contains(t, get(t, g.svc.URL+"/").Body, gsPublic+"/us/song/")
		equal(t, request(t, "POST", g.svc.URL+"/us/song/x/1", "", nil, "").Status, 405)
		nope := botGet(t, g.svc.URL+"/not/a/song")
		equal(t, nope.Status, 404)
		equal(t, nope.Body, "Not a supported link\n")
	})
}

func TestGrabsongLinkParsing(t *testing.T) {
	t.Parallel()
	g := newGrabsong(t, gsOptions{})
	// A person with no job yet is sent to the original link, which shows how it was parsed.
	for p, origin := range map[string]string{
		"/us/song/some-slug/100":                  "https://music.apple.com/us/song/some-slug/100",
		"/GB/song/100":                            "https://music.apple.com/gb/song/song/100",
		"/us/album/fixtures/999?i=100":            "https://music.apple.com/us/album/fixtures/999?i=100",
		"/track/" + spotifyID:                     "https://open.spotify.com/track/" + spotifyID,
		"/intl-de/track/" + spotifyID + "?si=abc": "https://open.spotify.com/track/" + spotifyID,
	} {
		t.Run(p, func(t *testing.T) {
			r := get(t, g.svc.URL+p)
			equal(t, r.Status, 302)
			equal(t, r.Header.Get("Location"), origin)
		})
	}
	t.Run("rejects unsupported paths", func(t *testing.T) {
		for _, p := range []string{"/us/album/fixtures/999", "/us/song/slug/notanumber", "/track/tooshort", "/usa/song/x/1", "/album/" + spotifyID} {
			equal(t, botGet(t, g.svc.URL+p).Status, 404, p)
		}
	})
	t.Run("accepts full Apple and Spotify URLs through the API", func(t *testing.T) {
		equal(t, g.grab(map[string]any{"url": "https://music.apple.com/us/album/x/999?i=100"})["id"], any("apple-100"))
		equal(t, g.grab(map[string]any{"url": "https://open.spotify.com/intl-fr/track/" + spotifyID})["id"], any("spotify-"+spotifyID))
		equal(t, g.grab(map[string]any{"url": gsPublic + "/us/song/x/200"})["id"], any("apple-200"))
		bad := g.api("POST", "/api/grab", apiKey, map[string]string{"Content-Type": "application/json"}, `{"url":"not a url"}`)
		equal(t, bad.Status, 400)
		contains(t, bad.Body, "Unsupported link")
	})
}

func TestGrabsongLinkVisits(t *testing.T) {
	t.Parallel()
	t.Run("a human visit does not start a job by default", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		get(t, g.svc.URL+"/us/song/x/100")
		equal(t, len(g.itunes.Requests()), 0)
		equal(t, g.job("apple-100")["ok"], any(false))
	})
	t.Run("HEAD without a job does nothing", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		equal(t, request(t, "HEAD", g.svc.URL+"/us/song/x/100", botUA, nil, "").Status, 200)
		equal(t, len(g.itunes.Requests()), 0)
	})
	t.Run("a bot visit for a song already in the library shares it straight away", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		r := botGet(t, g.svc.URL+"/us/song/x/100")
		equal(t, r.Status, 200)
		m := metaTags(r.Body)
		equal(t, tag(m, "og:title"), "✅ The Mockingbirds — Test Pattern")
		equal(t, tag(m, "og:description"), "Fixtures • 2024 • 3:07\nIn your Navidrome library. Open the link to listen.")
		equal(t, tag(m, "og:url"), ndPublic+"/share/mockshare1")
		equal(t, tag(m, "theme-color"), "#3ba55d")
		equal(t, tag(m, "og:image"), "https://is1-ssl.mzstatic.com/image/thumb/mock/100/600x600bb.jpg")
		equal(t, len(g.sk.Submitted()), 0)

		j := g.waitState("apple-100", "done")
		equal(t, j["shareUrl"], any(ndPublic+"/share/mockshare1"))
		equal(t, g.nd.Hits("/rest/createShare")[0].Query.Get("id"), "song-1")
		equal(t, g.nd.Hits("/rest/search3")[0].Query.Get("c"), "grabsong")

		human := get(t, g.svc.URL+"/us/song/x/100") // people now go straight to the share
		equal(t, human.Status, 302)
		equal(t, human.Header.Get("Location"), ndPublic+"/share/mockshare1")
	})
	t.Run("a bot visit for a new song downloads, scans and shares it", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{
			plan: func(mocks.DownloadRequest) mocks.Plan { return mocks.Plan{Outcome: "Succeeded", Polls: 40} },
			env:  map[string]string{"SOCKSEEK_OUTPUT_DIR": "/music/grabbed", "SOCKSEEK_PROFILE": "lossless"},
		})
		m := metaTags(botGet(t, g.svc.URL+"/us/song/x/200").Body)
		equal(t, tag(m, "og:title"), "✅ Stub Collective — Fresh Download")
		contains(t, tag(m, "og:description"), "Download started")

		status := get(t, g.svc.URL+"/us/song/x/200") // a self-refreshing status page meanwhile
		equal(t, status.Status, 200)
		contains(t, status.Body, `<meta http-equiv="refresh" content="3">`)
		contains(t, status.Body, "Downloading from Soulseek")

		j := g.waitState("apple-200", "done")
		equal(t, j["shareUrl"], any(ndPublic+"/share/mockshare1"))
		var sent any
		json.Unmarshal(g.sk.Submitted()[0], &sent)
		var want any
		json.Unmarshal([]byte(`{"job":{"kind":"Song","songQuery":{"artist":"Stub Collective","title":"Fresh Download","album":"New Stuff","length":201}},
			"options":{"outputParentDir":"/music/grabbed","profileNames":["lossless"]}}`), &want)
		equal(t, fmt.Sprint(sent), fmt.Sprint(want), "Sockseek request")
		equal(t, g.nd.Scans() >= 1, true, "startScan called")

		file := filepath.Join(g.dataDir, "jobs.json")
		until(t, "saved done state", func() bool {
			var saved []map[string]any
			b, _ := os.ReadFile(file)
			return json.Unmarshal(b, &saved) == nil && len(saved) > 0 && saved[0]["state"] == "done"
		})
	})
	t.Run("Spotify links resolve through the embed page", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		m := metaTags(botGet(t, g.svc.URL+"/track/"+spotifyID).Body)
		equal(t, tag(m, "og:image"), "https://i.scdn.co/image/x")
		equal(t, strings.Join(g.spotify.Requests(), ","), "/embed/track/"+spotifyID)
		g.waitState("spotify-"+spotifyID, "done")
	})
	t.Run("START_ON_HUMAN_VISIT lets a browser start the job", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{env: map[string]string{"START_ON_HUMAN_VISIT": "true"}})
		r := get(t, g.svc.URL+"/us/song/x/200")
		equal(t, r.Status, 200)
		contains(t, r.Body, "refreshes automatically")
		g.waitState("apple-200", "done")
	})
	t.Run("with GRABSONG_REDIRECT_TO_FXDROME, bots are redirected to fxdrome once shared", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{env: map[string]string{"GRABSONG_REDIRECT_TO_FXDROME": "true", "FXDROME_PUBLIC_URL": "https://fx.example.test/"}})
		botGet(t, g.svc.URL+"/us/song/x/100")
		j := g.waitState("apple-100", "done")
		equal(t, j["fxdromeUrl"], any("https://fx.example.test/share/mockshare1"))
		r := botGet(t, g.svc.URL+"/us/song/x/100")
		equal(t, r.Status, 302)
		equal(t, r.Header.Get("Location"), "https://fx.example.test/share/mockshare1")
	})
	t.Run("escapes track metadata in the embed and the status page", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{
			env:  map[string]string{"START_ON_HUMAN_VISIT": "true"},
			plan: func(mocks.DownloadRequest) mocks.Plan { return mocks.Plan{Hang: true} },
		})
		r := botGet(t, g.svc.URL+"/us/song/x/500")
		notContains(t, r.Body, "<b>")
		notContains(t, r.Body, "<Actor>")
		equal(t, tag(metaTags(r.Body), "og:title"), "✅ Bad <Actor> — \"Quoted\" & <b>bold</b>")
		g.waitState("apple-500", "downloading")
		page := get(t, g.svc.URL+"/us/song/x/500").Body
		notContains(t, page, "<b>bold")
		notContains(t, page, "<Actor>")
		contains(t, page, "&lt;b&gt;bold&lt;/b&gt;")
	})
}

func TestGrabsongLibraryMatching(t *testing.T) {
	t.Parallel()
	t.Run("matches despite feat./remaster suffixes within the duration tolerance", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		g.grab(map[string]any{"url": apple("600")})
		equal(t, g.waitState("apple-600", "done")["shareUrl"], any(ndPublic+"/share/mockshare1"))
		equal(t, len(g.sk.Submitted()), 0)
	})
	t.Run(`ignores accents and & vs "and"`, func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		g.grab(map[string]any{"url": apple("800")})
		g.waitState("apple-800", "done")
		equal(t, len(g.sk.Submitted()), 0)
		equal(t, g.nd.Hits("/rest/createShare")[0].Query.Get("id"), "song-2")
	})
	t.Run("downloads when the duration differs by more than DURATION_TOLERANCE_S", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		g.grab(map[string]any{"url": apple("700")})
		g.waitState("apple-700", "done")
		equal(t, len(g.sk.Submitted()), 1)
		equal(t, g.nd.Hits("/rest/createShare")[0].Query.Get("id"), "dl-1")
	})
}

func TestGrabsongFailures(t *testing.T) {
	t.Parallel()
	plan := func(p mocks.Plan) func(mocks.DownloadRequest) mocks.Plan {
		return func(mocks.DownloadRequest) mocks.Plan { return p }
	}
	for _, c := range []struct {
		name string
		opts gsOptions
		id   string
		want string
	}{
		{"Sockseek finds nothing", gsOptions{plan: plan(mocks.Plan{Outcome: "Failed", FailureReason: "NoSearchResults"})}, "300", "No results on Soulseek"},
		{"unknown failure reason uses failureMessage", gsOptions{plan: plan(mocks.Plan{Outcome: "Failed", FailureReason: "Weird", FailureMessage: "Something odd"})}, "200", "Something odd"},
		{"Sockseek rejects the submission", gsOptions{plan: plan(mocks.Plan{SubmitStatus: 500})}, "200", "Could not submit to the Sockseek daemon"},
		{"Sockseek was stopped", gsOptions{plan: plan(mocks.Plan{Outcome: "Failed", FailureReason: "Interrupted"})}, "200", "Sockseek stopped during the download"},
		{"Sockseek skips a song it did not find before", gsOptions{plan: plan(mocks.Plan{Outcome: "Skipped", SkipReason: "NotFoundLastTime"})}, "200", "Sockseek skipped the download"},
		{"song missing from the storefront", gsOptions{}, "400", "Song not found in the US Apple Music storefront"},
		{"Navidrome credentials are wrong", gsOptions{env: map[string]string{"NAVIDROME_PASSWORD": "wrong"}}, "100", "Navidrome rejected the request"},
		{"Navidrome is unreachable", gsOptions{env: map[string]string{"NAVIDROME_URL": "http://127.0.0.1:9"}}, "100", "Could not reach Navidrome"},
		{"download times out", gsOptions{plan: plan(mocks.Plan{Hang: true}), env: map[string]string{"DOWNLOAD_TIMEOUT_S": "1"}}, "200", "Download did not finish within 1 s"},
		{"song never appears after download", gsOptions{noLibraryAdd: true, env: map[string]string{"SCAN_TIMEOUT_S": "1"}}, "200", "Downloaded, but it did not appear in Navidrome within 1 s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g := newGrabsong(t, c.opts)
			g.grab(map[string]any{"url": apple(c.id)})
			j := g.waitState("apple-"+c.id, "failed")
			equal(t, j["error"], any(c.want))
			matches(t, j["message"].(string), "^❌")
		})
	}
	t.Run("a wrong Sockseek API key is named in the log", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{env: map[string]string{"SOCKSEEK_API_KEY": "wrong"}})
		g.grab(map[string]any{"url": apple("200")})
		equal(t, g.waitState("apple-200", "failed")["error"], any("Could not submit to the Sockseek daemon"))
		g.svc.WaitLog(t, `HTTP 401 Authentication is required\. Check SOCKSEEK_API_KEY`)
	})
	t.Run("cancels the Sockseek job on timeout", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{plan: plan(mocks.Plan{Hang: true}), env: map[string]string{"DOWNLOAD_TIMEOUT_S": "1"}})
		g.grab(map[string]any{"url": apple("200")})
		g.waitState("apple-200", "failed")
		until(t, "cancel", func() bool { return len(g.sk.Cancelled()) == 1 })
	})
	t.Run("Skipped counts as a successful download", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{plan: plan(mocks.Plan{Outcome: "Skipped"})})
		g.grab(map[string]any{"url": apple("200")})
		g.waitState("apple-200", "done")
	})
	t.Run("Apple lookup HTTP errors and Spotify errors are reported", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{})
		g.itunes.Fail(503)
		g.grab(map[string]any{"url": apple("100")})
		equal(t, g.waitState("apple-100", "failed")["error"], any("Apple Music lookup failed"))
		g.spotify.Forget(spotifyID)
		g.grab(map[string]any{"url": "https://open.spotify.com/track/" + spotifyID})
		equal(t, g.waitState("spotify-"+spotifyID, "failed")["error"], any("Spotify lookup failed"))
	})
	t.Run("a failed embed is red and says why", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{plan: plan(mocks.Plan{Outcome: "Failed", FailureReason: "NoSearchResults"})})
		equal(t, botGet(t, g.svc.URL+"/us/song/x/300").Status, 200)
		g.waitState("apple-300", "failed") // the failure may land after the warm wait; ask again
		m := metaTags(botGet(t, g.svc.URL+"/us/song/x/300").Body)
		equal(t, tag(m, "og:title"), "❌ Nobody — Unfindable")
		equal(t, tag(m, "theme-color"), "#ed4245")
		contains(t, tag(m, "og:description"), "Failed: No results on Soulseek")
	})
	failOnce := func() func(mocks.DownloadRequest) mocks.Plan {
		var attempts atomic.Int32
		return func(mocks.DownloadRequest) mocks.Plan {
			if attempts.Add(1) == 1 {
				return mocks.Plan{Outcome: "Failed", FailureReason: "NoSearchResults"}
			}
			return mocks.Plan{Outcome: "Succeeded"}
		}
	}
	t.Run("failed jobs are not retried until RETRY_AFTER_S, unless retry is set", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{plan: failOnce()})
		g.grab(map[string]any{"url": apple("200")})
		g.waitState("apple-200", "failed")
		equal(t, g.grab(map[string]any{"url": apple("200")})["state"], any("failed"))
		equal(t, len(g.sk.Submitted()), 1)
		g.grab(map[string]any{"url": apple("200"), "retry": true})
		g.waitState("apple-200", "done")
		equal(t, len(g.sk.Submitted()), 2)
	})
	t.Run("bots retry failed jobs after RETRY_AFTER_S", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{plan: failOnce(), env: map[string]string{"RETRY_AFTER_S": "0"}})
		botGet(t, g.svc.URL+"/us/song/x/200")
		g.waitState("apple-200", "failed")
		time.Sleep(5 * time.Millisecond)
		botGet(t, g.svc.URL+"/us/song/x/200")
		g.waitState("apple-200", "done")
	})
	t.Run("enforces MAX_NEW_JOBS_PER_HOUR", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{env: map[string]string{"MAX_NEW_JOBS_PER_HOUR": "1"}})
		equal(t, g.grab(map[string]any{"url": apple("100")})["ok"], any(true))
		limited := g.grab(map[string]any{"url": apple("200")})
		equal(t, limited["state"], any("failed"))
		equal(t, limited["error"], any("Rate limit reached, try again later"))
		time.Sleep(100 * time.Millisecond)
		for _, q := range g.itunes.Requests() {
			equal(t, q.Get("id") != "200", true, "looked up a rate-limited song")
		}
	})
}

func TestGrabsongAPI(t *testing.T) {
	t.Parallel()
	t.Run("is disabled without GRABSONG_API_KEY", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{env: map[string]string{"GRABSONG_API_KEY": ""}})
		r := g.api("GET", "/api/jobs", apiKey, nil, "")
		equal(t, r.Status, 404)
		contains(t, r.Body, "API disabled")
	})
	g := newGrabsong(t, gsOptions{})
	t.Run("requires the key, as Bearer or X-API-Key", func(t *testing.T) {
		equal(t, g.api("GET", "/api/jobs", "", nil, "").Status, 401)
		equal(t, g.api("GET", "/api/jobs", "wrong-key", nil, "").Status, 401)
		equal(t, g.api("GET", "/api/jobs", "x", nil, "").Status, 401)
		equal(t, g.api("GET", "/api/jobs", apiKey, nil, "").Status, 200)
		equal(t, g.api("GET", "/api/jobs", "", map[string]string{"X-API-Key": apiKey}, "").Status, 200)
	})
	t.Run("accepts JSON, form, plain-text and query-string input", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		post := func(ct, body, query string) any {
			return decode(t, g.api("POST", "/api/grab"+query, apiKey, map[string]string{"Content-Type": ct}, body))["id"]
		}
		equal(t, post("application/json", `{"url":"`+apple("100")+`"}`, ""), any("apple-100"))
		equal(t, post("application/x-www-form-urlencoded", "url="+url.QueryEscape(apple("200")), ""), any("apple-200"))
		equal(t, post("text/plain", apple("300"), ""), any("apple-300"))
		equal(t, post("", "", "?url="+url.QueryEscape("https://music.apple.com/gb/song/some-slug/400")), any("apple-400"))
	})
	t.Run("rejects invalid JSON", func(t *testing.T) {
		r := g.api("POST", "/api/grab", apiKey, map[string]string{"Content-Type": "application/json"}, "{nope")
		equal(t, r.Status, 400)
		equal(t, decode(t, r)["message"], any("Invalid JSON"))
	})
	t.Run("answers 413 for bodies over 8 KiB", func(t *testing.T) {
		r := g.api("POST", "/api/grab", apiKey, map[string]string{"Content-Type": "text/plain"}, strings.Repeat("x", 20000))
		equal(t, r.Status, 413)
	})
	t.Run("wait=N blocks until the job finishes", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		r := g.grab(map[string]any{"url": apple("200"), "wait": 10})
		equal(t, r["state"], any("done"))
		matches(t, r["message"].(string), "^✅ Stub Collective — Fresh Download is in your library: ")
		equal(t, fmt.Sprint(r["track"]), fmt.Sprint(map[string]any{"artist": "Stub Collective", "title": "Fresh Download", "album": "New Stuff", "durationSec": 201.0}))
	})
	t.Run("lists no jobs as an empty array", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		equal(t, strings.TrimSpace(g.api("GET", "/api/jobs", apiKey, nil, "").Body), `{"jobs":[],"ok":true}`)
	})
	t.Run("lists jobs newest first and looks them up by id", func(t *testing.T) {
		g := newGrabsong(t, gsOptions{})
		g.grab(map[string]any{"url": apple("100")})
		g.waitState("apple-100", "done")
		g.grab(map[string]any{"url": "https://music.apple.com/gb/song/some-slug/400", "wait": 5})
		var list struct{ Jobs []struct{ ID string } }
		json.Unmarshal([]byte(g.api("GET", "/api/jobs", apiKey, nil, "").Body), &list)
		equal(t, len(list.Jobs), 2)
		equal(t, list.Jobs[0].ID+","+list.Jobs[1].ID, "apple-400,apple-100")
		equal(t, g.api("GET", "/api/jobs/apple-999", apiKey, nil, "").Status, 404)
		equal(t, g.api("GET", "/api/nothing", apiKey, nil, "").Status, 404)
	})
}

func readJobs(t *testing.T, dir string) []map[string]any {
	var saved []map[string]any
	b, _ := os.ReadFile(filepath.Join(dir, "jobs.json"))
	json.Unmarshal(b, &saved)
	return saved
}

func findJob(jobs []map[string]any, key string) map[string]any {
	for _, j := range jobs {
		if j["key"] == key {
			return j
		}
	}
	return nil
}

func TestGrabsongPersistence(t *testing.T) {
	t.Parallel()
	t.Run("saves the latest state when stopped right after a change", func(t *testing.T) {
		dir := t.TempDir()
		g := newGrabsong(t, gsOptions{dataDir: dir})
		equal(t, g.grab(map[string]any{"url": apple("100"), "wait": 5})["state"], any("done"))
		g.svc.Stop() // SIGTERM, well within the 500 ms save delay
		equal(t, findJob(readJobs(t, dir), "apple-100")["state"], any("done"))
	})
	t.Run("reloads jobs after a restart and marks unfinished ones as interrupted", func(t *testing.T) {
		dir := t.TempDir()
		first := newGrabsong(t, gsOptions{dataDir: dir, plan: func(r mocks.DownloadRequest) mocks.Plan {
			if r.SongQuery.Title == "Fresh Download" {
				return mocks.Plan{Hang: true}
			}
			return mocks.Plan{Outcome: "Succeeded"}
		}})
		first.grab(map[string]any{"url": apple("100")})
		first.waitState("apple-100", "done")
		first.grab(map[string]any{"url": apple("200")})
		first.waitState("apple-200", "downloading")
		until(t, "jobs.json with the downloading job", func() bool {
			j := findJob(readJobs(t, dir), "apple-200")
			return j != nil && j["state"] == "downloading"
		})
		first.svc.Stop()

		second := newGrabsong(t, gsOptions{dataDir: dir})
		equal(t, second.job("apple-100")["shareUrl"], any(ndPublic+"/share/mockshare1"))
		j := second.job("apple-200")
		equal(t, j["state"], any("failed"))
		equal(t, j["error"], any("Interrupted by a restart"))
		second.svc.WaitLog(t, `\[jobs\] loaded 2`)
	})
}

// failing plans downloads that fail for the given titles and succeed otherwise.
func failing(titles ...string) func(mocks.DownloadRequest) mocks.Plan {
	return func(r mocks.DownloadRequest) mocks.Plan {
		if slices.Contains(titles, r.SongQuery.Title) {
			return mocks.Plan{Outcome: "Failed", FailureReason: "NoSearchResults"}
		}
		return mocks.Plan{Outcome: "Succeeded", Ext: "wav"}
	}
}

func TestGrabsongBandcamp(t *testing.T) {
	t.Parallel()
	t.Run("a track link works like any other song", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{})
		m := metaTags(botGet(t, g.svc.URL+"/stub.bandcamp.com/track/fresh").Body)
		equal(t, tag(m, "og:title"), "✅ Stub Collective — Fresh Download")
		contains(t, tag(m, "og:description"), "New Stuff • 2025 • 3:21")
		g.waitState("bandcamp-stub.track.fresh", "done")
		equal(t, get(t, g.svc.URL+"/https://stub.bandcamp.com/track/fresh").Header.Get("Location"), ndPublic+"/share/mockshare1")
	})
	t.Run("an album downloads its missing tracks and shares all of them in order", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{env: map[string]string{"SOCKSEEK_OUTPUT_DIR": "/music/grabbed"}})
		j := g.grab(map[string]any{"url": albumURL, "wait": 10})
		equal(t, j["state"], any("done"), j["error"])
		equal(t, j["message"], any("✅ The Mockingbirds — Fixtures: A/B is in your library: "+ndPublic+"/share/mockshare1"))
		equal(t, len(j["tracks"].([]any)), 3)
		equal(t, len(g.sk.Submitted()), 2, "downloads")
		for _, body := range g.sk.Submitted() {
			contains(t, string(body), `"outputParentDir":"/music/grabbed/The Mockingbirds - Fixtures_ A_B"`)
		}
		ids := g.nd.Hits("/rest/createShare")[0].Query["id"]
		equal(t, len(ids), 3, "shared songs")
		equal(t, ids[0], "song-1")

		m := metaTags(botGet(t, g.svc.URL+"/mocks.bandcamp.com/album/fixtures").Body)
		equal(t, tag(m, "og:type"), "music.album")
		equal(t, tag(m, "og:description"), "2024 • 3 tracks • 5:24\nIn your Navidrome library. Open the link to listen.")
	})
	t.Run("an album with a failed track is shared without it, and retry fetches the rest", func(t *testing.T) {
		t.Parallel()
		var fixed atomic.Bool
		g := newGrabsong(t, gsOptions{plan: func(r mocks.DownloadRequest) mocks.Plan {
			if fixed.Load() {
				return failing()(r)
			}
			return failing("Colour Bars")(r)
		}})
		j := g.grab(map[string]any{"url": albumURL, "wait": 10})
		equal(t, j["state"], any("done"), j["error"])
		contains(t, j["message"].(string), "(2 of 3 tracks)")
		missing := j["tracks"].([]any)[1].(map[string]any)
		equal(t, missing["inLibrary"], any(false))
		equal(t, missing["error"], any("No results on Soulseek"))
		contains(t, tag(metaTags(botGet(t, g.svc.URL+"/mocks.bandcamp.com/album/fixtures").Body), "og:description"), "2 of 3 tracks are in your Navidrome library.")

		fixed.Store(true)
		g.grab(map[string]any{"url": albumURL})
		equal(t, len(g.sk.Submitted()), 2, "downloads without retry")
		j = g.grab(map[string]any{"url": albumURL, "retry": true, "wait": 10})
		notContains(t, j["message"].(string), "of 3 tracks")
		equal(t, len(g.sk.Submitted()), 3, "downloads after retry")
	})
	t.Run("an album fails when none of its tracks can be added", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{plan: failing("Test Pattern", "Colour Bars", "Sign/Off"), env: map[string]string{"DURATION_TOLERANCE_S": "-1"}})
		equal(t, g.grab(map[string]any{"url": albumURL, "wait": 10})["error"], any("No track could be added: No results on Soulseek"))
	})
	t.Run("reports pages that cannot be used", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{})
		for slug, want := range map[string]string{
			"nope": "Bandcamp lookup failed", "empty": "This album has no tracks", "huge": "This album has more than 100 tracks",
		} {
			equal(t, g.grab(map[string]any{"url": "https://mocks.bandcamp.com/album/" + slug, "wait": 5})["error"], any(want))
		}
	})
	t.Run("verified album tracks go into one subfolder, numbered", func(t *testing.T) {
		if !hasFFprobe {
			t.Skip("ffprobe not installed")
		}
		t.Parallel()
		d := newQuarantine(t)
		g := newGrabsong(t, gsOptions{env: d.env(), plan: failing(), write: func(req mocks.DownloadRequest, p string) {
			os.MkdirAll(filepath.Dir(d.local(p)), 0o755)
			os.WriteFile(d.local(p), mocks.WAV(float64(*req.SongQuery.Length), 440, 4000), 0o644)
		}})
		j := g.grab(map[string]any{"url": albumURL, "wait": 20})
		equal(t, j["state"], any("done"), j["error"])
		folder := filepath.Join(d.lib, "The Mockingbirds - Fixtures_ A_B")
		equal(t, strings.Join(files(d.lib), "\n"), strings.Join([]string{folder,
			filepath.Join(folder, "01 - Test Pattern.flac"), // in the library, but on another album
			filepath.Join(folder, "02 - Colour Bars.flac"), filepath.Join(folder, "03 - Sign_Off.flac")}, "\n"))
		equal(t, len(files(d.q)), 0, "files left in quarantine")
	})
}

func TestGrabsongYouTube(t *testing.T) {
	t.Parallel()
	library := map[string]string{"SOCKSEEK_OUTPUT_DIR": "/music"}
	t.Run("a music video becomes a song search without the video's length", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{})
		m := metaTags(botGet(t, g.svc.URL+"/watch?v=musicvideo1&t=5").Body)
		equal(t, tag(m, "og:title"), "✅ Stub Collective — Fresh Download")
		equal(t, tag(m, "og:image"), "https://i.ytimg.com/vi/musicvideo1/hqdefault.jpg")
		g.waitState("youtube-musicvideo1", "done")
		equal(t, string(g.sk.Submitted()[0]), `{"job":{"kind":"Song","songQuery":{"artist":"Stub Collective","title":"Fresh Download"}}}`)
	})
	t.Run("a label's upload is matched in the library with album and length", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{})
		j := g.grab(map[string]any{"url": "https://youtu.be/labelupload?si=x", "wait": 5})
		equal(t, j["state"], any("done"), j["error"])
		equal(t, fmt.Sprint(j["track"]), fmt.Sprint(map[string]any{"artist": "The Mockingbirds", "title": "Test Pattern", "album": "Fixtures", "durationSec": 187.0}))
		equal(t, len(g.sk.Submitted()), 0)
	})
	for name, c := range map[string]struct{ path, id, folder, query string }{
		"an album":               {"playlist?list=" + youtubeAlbum, "youtube-playlist." + youtubeAlbum, "The Mockingbirds - Fixtures", albumQuery},
		"an album's browse link": {"browse/MPREb_mockalbum11", "youtube-album.MPREb_mockalbum11", "The Mockingbirds - Fixtures", albumQuery},
		"a playlist": {"playlist?list=PLmixedplaylist", "youtube-playlist.PLmixedplaylist", "Various Artists - My Mix",
			`{"artist":"Stub Collective","title":"Fresh Download"}`},
	} {
		t.Run(name+" goes into one subfolder", func(t *testing.T) {
			t.Parallel()
			g := newGrabsong(t, gsOptions{env: library})
			j := g.grab(map[string]any{"url": "https://music.youtube.com/" + c.path, "wait": 10})
			equal(t, j["state"], any("done"), j["error"])
			equal(t, j["id"], any(c.id))
			equal(t, len(g.sk.Submitted()), 1)
			contains(t, string(g.sk.Submitted()[0]), `"outputParentDir":"/music/`+c.folder+`"`)
			contains(t, string(g.sk.Submitted()[0]), `"songQuery":`+c.query)
			equal(t, len(g.nd.Hits("/rest/createShare")[0].Query["id"]), 2, "shared songs")
		})
	}
	t.Run("reports links that cannot be used", func(t *testing.T) {
		t.Parallel()
		g := newGrabsong(t, gsOptions{})
		for link, want := range map[string]string{
			"https://youtu.be/unavailable":                           "YouTube lookup failed",
			"https://www.youtube.com/playlist?list=PLdoesnotexist":   "YouTube lookup failed",
			"https://www.youtube.com/playlist?list=PLmuchtoolong123": "This playlist has more than 100 tracks",
		} {
			equal(t, g.grab(map[string]any{"url": link, "wait": 5})["error"], any(want))
		}
	})
}

// fakeYTDLP returns a PATH with a yt-dlp that saves audio of the given length, and the file it
// logs its arguments to. It fails for the video "brokenvideo".
func fakeYTDLP(t *testing.T, seconds int) (searchPath, logFile string) {
	t.Helper()
	dir := t.TempDir()
	audio := filepath.Join(dir, "fixture.opus")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("sine=d=%d:r=8000", seconds),
		"-c:a", "libopus", "-b:a", "8k", "-metadata", "title=Uploader's title", "-metadata", "MUSICBRAINZ_ALBUMID=x", audio).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	logFile = filepath.Join(dir, "calls")
	script := `#!/bin/sh
echo "$*" >> '` + logFile + `'
for arg; do
	[ "$previous" = --output ] && output=$arg
	previous=$arg
done
case $arg in *brokenvideo) echo "ERROR: [youtube] Sign in to confirm you're not a bot" >&2; exit 1;; esac
cp '` + audio + `' "${output%\%(ext)s}opus"
`
	os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755)
	return dir + ":" + os.Getenv("PATH"), logFile
}

// fileTags returns a file's tags with lowercase names.
func fileTags(t *testing.T, file string) map[string]string {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "format_tags:stream_tags", "-of", "json", file).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", file, err)
	}
	var info struct {
		Streams []struct{ Tags map[string]string }
		Format  struct{ Tags map[string]string }
	}
	json.Unmarshal(out, &info)
	tags := map[string]string{}
	for _, source := range []map[string]string{info.Streams[0].Tags, info.Format.Tags} {
		for k, v := range source {
			tags[strings.ToLower(k)] = v
		}
	}
	return tags
}

func TestGrabsongYouTubeFallback(t *testing.T) {
	if !hasFFprobe {
		t.Skip("ffprobe not installed")
	}
	t.Parallel()
	notFound := failing("Fresh Download", "Signal", "Broken")
	t.Run("a song missing on Soulseek is taken from the linked video", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		searchPath, calls := fakeYTDLP(t, 260)
		g := newGrabsong(t, gsOptions{env: with(d.env(), map[string]string{"PATH": searchPath}), plan: notFound})
		g.nd.AddPending(mocks.Song{ID: "yt-1", Title: "Fresh Download", Artist: "Stub Collective", Album: "Fresh Download", Duration: 260})
		j := g.grab(map[string]any{"url": "https://youtu.be/musicvideo1", "wait": 20})
		equal(t, j["state"], any("done"), j["error"])
		tags := fileTags(t, filepath.Join(d.lib, "Stub Collective - Fresh Download", "Fresh Download.opus"))
		equal(t, tags["title"]+"|"+tags["artist"]+"|"+tags["album"], "Fresh Download|Stub Collective|Fresh Download")
		equal(t, tags["musicbrainz_albumid"], "")
		equal(t, len(files(d.q)), 0, "files left in quarantine")
		args, _ := os.ReadFile(calls)
		contains(t, string(args), "-- https://www.youtube.com/watch?v=musicvideo1")
		g.svc.WaitLog(t, "No results on Soulseek")
	})
	t.Run("passes yt-dlp a copy of YOUTUBE_COOKIES", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		searchPath, calls := fakeYTDLP(t, 260)
		cookies := filepath.Join(t.TempDir(), "cookies.txt")
		os.WriteFile(cookies, []byte("# Netscape HTTP Cookie File\n"), 0o400)
		env := with(d.env(), map[string]string{"PATH": searchPath, "YOUTUBE_COOKIES": cookies})
		g := newGrabsong(t, gsOptions{env: env, plan: notFound})
		g.nd.AddPending(mocks.Song{ID: "yt-1", Title: "Fresh Download", Artist: "Stub Collective", Album: "Fresh Download", Duration: 260})
		j := g.grab(map[string]any{"url": "https://youtu.be/musicvideo1", "wait": 20})
		equal(t, j["state"], any("done"), j["error"])
		args, _ := os.ReadFile(calls)
		contains(t, string(args), "/.youtube-")
		contains(t, string(args), "/cookies.txt -- https://")
		notContains(t, string(args), cookies)
	})
	t.Run("album tracks from Soulseek and YouTube join the album in Navidrome", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		searchPath, calls := fakeYTDLP(t, 100)
		g := newGrabsong(t, gsOptions{env: with(d.env(), map[string]string{"PATH": searchPath}), plan: failing("Signal"),
			write: func(req mocks.DownloadRequest, p string) {
				os.MkdirAll(filepath.Dir(d.local(p)), 0o755)
				os.WriteFile(d.local(p), mocks.WAV(float64(*req.SongQuery.Length), 440, 4000), 0o644)
			}})
		g.nd.AddAlbum(mocks.Album{Name: "Fixtures (Deluxe)", Artist: "The Mockingbirds", SongCount: 30, MusicBrainzID: "wrong"})
		g.nd.AddAlbum(mocks.Album{Name: "Fixtures", Artist: "The Mockingbirds", SongCount: 1, MusicBrainzID: "mbid-1", ReleaseDate: map[string]int{"year": 2023, "month": 5}})
		g.nd.AddPending(mocks.Song{ID: "yt-1", Title: "Signal", Artist: "The Mockingbirds", Album: "Fixtures", Duration: 100})
		j := g.grab(map[string]any{"url": "https://music.youtube.com/playlist?list=OLAK5uy_fallback1", "wait": 20})
		equal(t, j["state"], any("done"), j["error"])
		notContains(t, j["message"].(string), "of 2 tracks")
		for i, name := range []string{"01 - Signal.opus", "02 - Fresh Download.flac"} {
			tags := fileTags(t, filepath.Join(d.lib, "The Mockingbirds - Fixtures", name))
			equal(t, tags["album"]+"|"+tags["album_artist"]+"|"+tags["musicbrainz_albumid"]+"|"+tags["releasedate"], "Fixtures|The Mockingbirds|mbid-1|2023-05", name)
			equal(t, tags["track"], fmt.Sprint(i+1), name)
		}
		args, _ := os.ReadFile(calls)
		equal(t, strings.Count(string(args), "watch?v="), 1, "YouTube downloads")
	})
	t.Run("says so when YouTube fails too", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		searchPath, _ := fakeYTDLP(t, 1)
		g := newGrabsong(t, gsOptions{env: with(d.env(), map[string]string{"PATH": searchPath}), plan: notFound})
		j := g.grab(map[string]any{"url": "https://youtu.be/brokenvideo", "wait": 20})
		equal(t, j["error"], any("No results on Soulseek; the YouTube download failed too"))
		g.svc.WaitLog(t, "YouTube download failed \\(ERROR: .*not a bot")
		equal(t, len(files(d.q)), 0, "files left in quarantine")
	})
	for name, c := range map[string]struct {
		env  map[string]string
		link string
		want string
	}{
		"links from elsewhere":         {nil, apple("300"), "No results on Soulseek"},
		"YOUTUBE_FALLBACK=false":       {map[string]string{"YOUTUBE_FALLBACK": "false"}, "https://youtu.be/musicvideo1", "No results on Soulseek"},
		"trouble with Sockseek itself": {map[string]string{"SOCKSEEK_API_KEY": "wrong"}, "https://youtu.be/musicvideo1", "Could not submit to the Sockseek daemon"},
	} {
		t.Run("does not use YouTube for "+name, func(t *testing.T) {
			t.Parallel()
			d := newQuarantine(t)
			searchPath, calls := fakeYTDLP(t, 1)
			env := with(with(d.env(), map[string]string{"PATH": searchPath}), c.env)
			g := newGrabsong(t, gsOptions{env: env, plan: func(mocks.DownloadRequest) mocks.Plan {
				return mocks.Plan{Outcome: "Failed", FailureReason: "NoSearchResults"}
			}})
			equal(t, g.grab(map[string]any{"url": c.link, "wait": 20})["error"], any(c.want))
			_, err := os.Stat(calls)
			equal(t, os.IsNotExist(err), true, "yt-dlp was not run")
		})
	}
}

// ----------------------------------------------------------------------------

const skOut = "/sockseek/quarantine" // the quarantine as Sockseek sees it

// quarantine is a quarantine and a library folder under one temporary base.
type quarantine struct{ base, q, lib string }

func newQuarantine(t *testing.T) quarantine {
	base := t.TempDir()
	d := quarantine{base, filepath.Join(base, "quarantine"), filepath.Join(base, "library")}
	os.Mkdir(d.q, 0o755)
	os.Mkdir(d.lib, 0o755)
	return d
}

func (d quarantine) env() map[string]string {
	return map[string]string{"SOCKSEEK_OUTPUT_DIR": skOut, "GRABSONG_QUARANTINE_DIR": d.q, "GRABSONG_LIBRARY_DIR": d.lib}
}

// local maps a path Sockseek reports to the real file.
func (d quarantine) local(p string) string {
	return filepath.Join(d.q, filepath.FromSlash(strings.TrimPrefix(path.Clean(p), skOut+"/")))
}

// files lists everything below dir.
func files(dir string) []string {
	var list []string
	filepath.WalkDir(dir, func(p string, _ os.DirEntry, _ error) error {
		if p != dir {
			list = append(list, p)
		}
		return nil
	})
	return list
}

type qCase struct {
	ext          string
	content      []byte
	create       func(file string) // instead of content
	downloadPath string
	env          map[string]string
	outcome      string
}

// grabWith downloads apple-200 through the quarantine and returns the finished job.
func grabWith(t *testing.T, d quarantine, c qCase) (map[string]any, *gs) {
	if c.ext == "" {
		c.ext = "wav"
	}
	if c.outcome == "" {
		c.outcome = "Succeeded"
	}
	g := newGrabsong(t, gsOptions{
		env: with(d.env(), c.env),
		plan: func(mocks.DownloadRequest) mocks.Plan {
			return mocks.Plan{Outcome: c.outcome, Ext: c.ext, DownloadPath: c.downloadPath}
		},
		write: func(req mocks.DownloadRequest, p string) {
			file := d.local(p)
			os.MkdirAll(filepath.Dir(file), 0o755)
			switch {
			case c.create != nil:
				c.create(file)
			case c.content != nil:
				os.WriteFile(file, c.content, 0o644)
			default:
				os.WriteFile(file, mocks.WAV(float64(*req.SongQuery.Length), 440, 4000), 0o644)
			}
		},
	})
	g.grab(map[string]any{"url": apple("200")})
	return g.waitState("apple-200", "done", "failed"), g
}

func TestGrabsongQuarantine(t *testing.T) {
	if !hasFFprobe {
		t.Skip("ffprobe not installed")
	}
	t.Parallel()

	t.Run("moves a verified file into the library and empties the quarantine", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		job, g := grabWith(t, d, qCase{})
		equal(t, job["state"], any("done"), job["error"])
		equal(t, len(files(d.q)), 0, "files left in quarantine")
		_, err := os.Stat(filepath.Join(d.lib, "Stub Collective", "Stub Collective - Fresh Download.wav"))
		equal(t, err, nil, "moved file")
		g.svc.WaitLog(t, `verified \(wav, pcm_s16le, 201 s\)`)
	})

	t.Run("moves a file Sockseek saved without a folder into the library folder itself", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		job, _ := grabWith(t, d, qCase{downloadPath: skOut + "/Fresh Download.wav"})
		equal(t, job["state"], any("done"), job["error"])
		_, err := os.Stat(filepath.Join(d.lib, "Fresh Download.wav"))
		equal(t, err, nil, "moved file")
	})

	for _, c := range []struct {
		name string
		c    qCase
		want string
	}{
		{"text renamed to .mp3", qCase{ext: "mp3", content: []byte(strings.Repeat("this is not audio\n", 100))}, `^Download rejected: not a valid \.mp3 file$`},
		{"an ffconcat playlist named .mp3", qCase{ext: "mp3", content: []byte("ffconcat version 1.0\nfile 'other.mp3'\n")}, `^Download rejected: not a valid \.mp3 file$`},
		{"an executable", qCase{ext: "exe", content: []byte("MZ\x90\x00 not really")}, `^Download rejected: \.exe is not an allowed file type$`},
		{"a file of the wrong length", qCase{content: mocks.WAV(30, 440, 4000)}, `^Download rejected: length 0:30 does not match 3:21$`},
		{"an extension removed from ALLOWED_EXTENSIONS", qCase{env: map[string]string{"ALLOWED_EXTENSIONS": "flac,mp3"}}, `^Download rejected: \.wav is not an allowed file type$`},
		{"a file over MAX_FILE_MB", qCase{env: map[string]string{"MAX_FILE_MB": "1"}}, `^Download rejected: file is larger than 1 MB$`},
	} {
		t.Run("rejects "+c.name+" and deletes it", func(t *testing.T) {
			t.Parallel()
			d := newQuarantine(t)
			job, _ := grabWith(t, d, c.c)
			equal(t, job["state"], any("failed"))
			matches(t, fmt.Sprint(job["error"]), c.want)
			equal(t, len(files(d.q)), 0, "files left in quarantine")
			equal(t, len(files(d.lib)), 0, "files in library")
		})
	}

	t.Run("rejects an ffconcat playlist named .mp3 that points at real audio", func(t *testing.T) {
		// Without the forced demuxer, ffprobe would read this as a valid 3:21 track
		// (the sibling file) and the playlist would be moved into the library.
		t.Parallel()
		d := newQuarantine(t)
		job, _ := grabWith(t, d, qCase{ext: "mp3", create: func(f string) {
			os.WriteFile(filepath.Join(filepath.Dir(f), "other.wav"), mocks.WAV(201, 440, 4000), 0o644)
			os.WriteFile(f, []byte("ffconcat version 1.0\nfile 'other.wav'\n"), 0o644)
		}})
		equal(t, job["state"], any("failed"))
		contains(t, fmt.Sprint(job["error"]), "not a valid .mp3 file")
		equal(t, len(files(d.lib)), 0, "files in library")
	})
	t.Run("rejects an HLS playlist named .mp3 without fetching anything", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		bait := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
		d := newQuarantine(t)
		m3u8 := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:300\n#EXTINF:201,\n" + bait + "/seg.mp3\n#EXT-X-ENDLIST\n"
		job, _ := grabWith(t, d, qCase{ext: "mp3", content: []byte(m3u8)})
		equal(t, job["state"], any("failed"))
		contains(t, fmt.Sprint(job["error"]), "not a valid .mp3 file")
		equal(t, hits.Load(), int32(0), "requests to the playlist's URL")
	})
	t.Run("rejects a path that leaves the quarantine and leaves other files alone", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		canary := filepath.Join(d.base, "canary.wav")
		os.WriteFile(canary, mocks.WAV(201, 440, 4000), 0o644)
		job, _ := grabWith(t, d, qCase{downloadPath: skOut + "/../canary.wav", create: func(string) {}})
		equal(t, job["state"], any("failed"))
		equal(t, job["error"], any("Download rejected: file is outside the quarantine folder"))
		_, err := os.Stat(canary)
		equal(t, err, nil, "canary")
	})
	t.Run("rejects a symlink without touching its target", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		target := filepath.Join(d.base, "outside.wav")
		os.WriteFile(target, mocks.WAV(201, 440, 4000), 0o644)
		job, _ := grabWith(t, d, qCase{create: func(f string) { os.Symlink(target, f) }})
		equal(t, job["state"], any("failed"))
		equal(t, job["error"], any("Download rejected: not a regular file"))
		_, err := os.Stat(target)
		equal(t, err, nil, "symlink target")
		equal(t, len(files(d.lib)), 0, "files in library")
	})
	t.Run("does not overwrite a file already in the library", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		existing := filepath.Join(d.lib, "Stub Collective", "Stub Collective - Fresh Download.wav")
		os.MkdirAll(filepath.Dir(existing), 0o755)
		os.WriteFile(existing, []byte("ORIGINAL"), 0o644)
		job, _ := grabWith(t, d, qCase{})
		equal(t, job["state"], any("done"), job["error"])
		b, _ := os.ReadFile(existing)
		equal(t, string(b), "ORIGINAL")
		equal(t, len(files(d.q)), 0, "files left in quarantine")
	})
	t.Run("carries on when Sockseek skipped the download and left no file", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		job, _ := grabWith(t, d, qCase{outcome: "Skipped", create: func(string) {}})
		equal(t, job["state"], any("done"), job["error"])
	})
	t.Run("refuses to start when half-configured or the library is not writable", func(t *testing.T) {
		t.Parallel()
		d := newQuarantine(t)
		base := map[string]string{"MODULES": "grabsong", "NAVIDROME_URL": "http://127.0.0.1:9", "NAVIDROME_PUBLIC_URL": "http://x", "NAVIDROME_USER": "u", "NAVIDROME_PASSWORD": "p", "GRABSONG_DATA_DIR": t.TempDir()}

		half := run(t, with(base, map[string]string{"GRABSONG_QUARANTINE_DIR": d.q}))
		equal(t, half.ExitCode(t), 1)
		contains(t, half.Logs(), "GRABSONG_QUARANTINE_DIR and GRABSONG_LIBRARY_DIR must be set together")
		contains(t, half.Logs(), "needs SOCKSEEK_OUTPUT_DIR")

		bad := run(t, with(with(base, d.env()), map[string]string{"ALLOWED_EXTENSIONS": "mp3,exe"}))
		equal(t, bad.ExitCode(t), 1)
		contains(t, bad.Logs(), "no check available for exe")

		if os.Getuid() != 0 {
			os.Chmod(d.lib, 0o555)
			defer os.Chmod(d.lib, 0o755)
			ro := run(t, with(base, d.env()))
			equal(t, ro.ExitCode(t), 1)
			matches(t, ro.Logs(), `GRABSONG_LIBRARY_DIR .* is not writable`)
		}
	})
}
