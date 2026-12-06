package tests

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/quite-frasmotic/navilinks/internal/mocks"
)

const (
	ndPublic = "https://navidrome.example.test"
	fxPublic = "https://fxdrome.example.test"
)

func track(n int, edit ...func(*mocks.Track)) mocks.Track {
	t := mocks.Track{ID: fmt.Sprintf("tok.t%d", n), Title: fmt.Sprintf("Song %d", n), Artist: "Artist", Album: "Album", Duration: 187}
	for _, e := range edit {
		e(&t)
	}
	return t
}

// fxNavidrome is a mock Navidrome with the shares the fxdrome tests use.
func fxNavidrome(t *testing.T) (*mocks.Navidrome, string) {
	nd := mocks.NewNavidrome("dev", "dev", 2)
	nd.AddShare("single", mocks.Share{Description: "hello", Tracks: []mocks.Track{track(1)}})
	nd.AddShare("nocover", mocks.Share{Tracks: []mocks.Track{track(2, func(t *mocks.Track) { t.NoCover = true })}})
	var album []mocks.Track
	for i := 0; i < 12; i++ {
		album = append(album, track(100+i))
	}
	nd.AddShare("album", mocks.Share{Description: "Whole album", Tracks: album})
	nd.AddShare("three", mocks.Share{Tracks: []mocks.Track{track(201), track(202), track(203)}})
	nd.AddShare("evil", mocks.Share{Tracks: []mocks.Track{track(3, func(t *mocks.Track) {
		t.Title, t.Artist = `<script>alert("x")</script>`, "Tom & Jerry's"
	})}})
	nd.AddShare("xescape", mocks.Share{HexEscapes: true, Tracks: []mocks.Track{track(4, func(t *mocks.Track) { t.Title = "A <b> & C" })}})
	nd.AddShare("gone", mocks.Share{Status: 410})
	nd.AddShare("broken", mocks.Share{Status: 500})
	nd.AddShare("noinfo", mocks.Share{RawHTML: "<html><body>no share here</body></html>"})
	nd.AddShare("badtoken", mocks.Share{Tracks: []mocks.Track{track(5, func(t *mocks.Track) { t.ID = "tok/../etc" })}})
	nd.AddShare("cached", mocks.Share{Tracks: []mocks.Track{track(6)}})
	nd.AddShare("flac", mocks.Share{Tracks: []mocks.Track{track(7)}})
	nd.SetMIME("tok.t7", "audio/flac; charset=binary")
	return nd, serve(t, nd)
}

func fxEnv(t *testing.T, ndURL string, extra map[string]string) map[string]string {
	return with(map[string]string{
		"NAVIDROME_PUBLIC_URL": ndPublic,
		"NAVIDROME_URL":        ndURL,
		"FXDROME_PUBLIC_URL":   fxPublic,
		"FXDROME_CACHE_DIR":    t.TempDir(),
	}, extra)
}

func TestFxdromeConfiguration(t *testing.T) {
	t.Parallel()
	t.Run("exits 1 without NAVIDROME_PUBLIC_URL", func(t *testing.T) {
		p := run(t, map[string]string{"MODULES": "fxdrome"})
		equal(t, p.ExitCode(t), 1)
		contains(t, p.Logs(), "NAVIDROME_PUBLIC_URL is required")
	})
	t.Run("exits 1 on an unknown EMBED_MODE", func(t *testing.T) {
		p := run(t, map[string]string{"MODULES": "fxdrome", "NAVIDROME_PUBLIC_URL": ndPublic, "EMBED_MODE": "gif"})
		equal(t, p.ExitCode(t), 1)
		contains(t, p.Logs(), "EMBED_MODE must be one of")
	})
}

func TestFxdromeImageMode(t *testing.T) {
	t.Parallel()
	nd, ndURL := fxNavidrome(t)
	svc := start(t, "fxdrome", fxEnv(t, ndURL, map[string]string{"EMBED_MODE": "image"}))
	u := svc.URL

	t.Run("answers /healthz and /", func(t *testing.T) {
		equal(t, get(t, u+"/healthz").Body, "ok\n")
		root := get(t, u+"/")
		equal(t, root.Status, 200)
		contains(t, root.Body, fxPublic+"/share/<id>")
	})
	t.Run("rejects other methods and unknown paths", func(t *testing.T) {
		equal(t, request(t, "POST", u+"/share/single", "", nil, "").Status, 405)
		equal(t, get(t, u+"/nope").Status, 404)
		equal(t, botGet(t, u+"/share/bad.id").Status, 404)
		equal(t, botGet(t, u+"/share/"+strings.Repeat("a", 65)).Status, 404)
	})
	t.Run("redirects humans to the real share without touching Navidrome", func(t *testing.T) {
		before := len(nd.Hits("/share/single"))
		r := get(t, u+"/share/single")
		equal(t, r.Status, 302)
		equal(t, r.Header.Get("Location"), ndPublic+"/share/single")
		equal(t, len(nd.Hits("/share/single")), before)
	})
	t.Run("redirects bots too when ?direct is set", func(t *testing.T) {
		r := botGet(t, u+"/share/single?direct")
		equal(t, r.Status, 302)
		equal(t, r.Header.Get("Location"), ndPublic+"/share/single")
	})
	t.Run("recognises the other bot user agents", func(t *testing.T) {
		for _, ua := range []string{"TelegramBot (like TwitterBot)", "Slackbot-LinkExpanding 1.0", "facebookexternalhit/1.1", "Mastodon/4.2.0"} {
			equal(t, request(t, "GET", u+"/share/single", ua, nil, "").Status, 200, ua)
		}
	})
	t.Run("serves an embed for a single track", func(t *testing.T) {
		r := botGet(t, u+"/share/single")
		equal(t, r.Status, 200)
		contains(t, r.Header.Get("Content-Type"), "text/html")
		m := metaTags(r.Body)
		equal(t, tag(m, "og:title"), "Artist — Song 1")
		equal(t, tag(m, "og:description"), "hello\nAlbum • 3:07")
		equal(t, tag(m, "og:url"), ndPublic+"/share/single")
		equal(t, tag(m, "og:type"), "music.song")
		equal(t, tag(m, "twitter:card"), "summary")
		equal(t, tag(m, "og:image"), ndPublic+"/share/img/tok.t1?size=640")
		equal(t, len(m["og:video"])+len(m["og:audio"]), 0, "player tags")
		contains(t, r.Body, `<meta http-equiv="refresh" content="0;url=`+ndPublic+`/share/single">`)
	})
	t.Run("answers HEAD with headers only", func(t *testing.T) {
		r := request(t, "HEAD", u+"/share/single", botUA, nil, "")
		equal(t, r.Status, 200)
		equal(t, r.Body, "")
	})
	t.Run("omits og:image when the track has no artwork", func(t *testing.T) {
		m := metaTags(botGet(t, u+"/share/nocover").Body)
		equal(t, len(m["og:image"]), 0)
		equal(t, tag(m, "og:title"), "Artist — Song 2")
	})
	t.Run("escapes HTML in share metadata", func(t *testing.T) {
		r := botGet(t, u+"/share/evil")
		equal(t, r.Status, 200)
		notContains(t, r.Body, "<script>")
		contains(t, r.Body, "&lt;script&gt;alert(&quot;x&quot;)&lt;/script&gt;")
		equal(t, tag(metaTags(r.Body), "og:title"), `Tom & Jerry's — <script>alert("x")</script>`)
	})
	t.Run(`parses share info with \xNN escapes`, func(t *testing.T) {
		r := botGet(t, u+"/share/xescape")
		equal(t, r.Status, 200)
		equal(t, tag(metaTags(r.Body), "og:title"), "Artist — A <b> & C")
	})
	t.Run("lists at most 10 tracks for multi-track shares", func(t *testing.T) {
		m := metaTags(botGet(t, u+"/share/album").Body)
		equal(t, tag(m, "og:title"), "Whole album")
		lines := strings.Split(tag(m, "og:description"), "\n")
		equal(t, len(lines), 11)
		equal(t, lines[0], "1. Artist — Song 100 (3:07)")
		equal(t, lines[9], "10. Artist — Song 109 (3:07)")
		equal(t, lines[10], "+2 more")
	})
	t.Run("selects the track with ?t and clamps it", func(t *testing.T) {
		for q, token := range map[string]string{"?t=1": "tok.t202", "?t=99": "tok.t203", "?t=-4": "tok.t201", "?t=abc": "tok.t201"} {
			contains(t, tag(metaTags(botGet(t, u+"/share/three"+q).Body), "og:image"), token, q)
		}
	})
	t.Run("maps upstream errors", func(t *testing.T) {
		for path, want := range map[string]response{
			"doesnotexist": {Status: 404, Body: "Share not found\n"},
			"gone":         {Status: 410, Body: "Share expired\n"},
			"broken":       {Status: 502, Body: "Upstream error\n"},
		} {
			r := botGet(t, u+"/share/"+path)
			equal(t, r.Status, want.Status, path)
			equal(t, r.Body, want.Body, path)
		}
	})
	t.Run("returns 502 when the page has no share info", func(t *testing.T) {
		equal(t, botGet(t, u+"/share/noinfo").Status, 502)
	})
	t.Run("rejects track tokens that are not URL-safe", func(t *testing.T) {
		equal(t, botGet(t, u+"/share/badtoken").Status, 502)
	})
	t.Run("caches share pages for repeated bot requests", func(t *testing.T) {
		botGet(t, u+"/share/cached")
		botGet(t, u+"/share/cached")
		equal(t, len(nd.Hits("/share/cached")), 1)
	})
	t.Run("reports video.mp4 as disabled", func(t *testing.T) {
		r := get(t, u+"/share/single/video.mp4")
		equal(t, r.Status, 404)
		equal(t, r.Body, "Video mode disabled\n")
	})
}

func TestFxdromeAudioModes(t *testing.T) {
	t.Parallel()
	_, ndURL := fxNavidrome(t)
	audio := start(t, "fxdrome", fxEnv(t, ndURL, map[string]string{"EMBED_MODE": "audio"}))
	audioVideo := start(t, "fxdrome", fxEnv(t, ndURL, map[string]string{"EMBED_MODE": "audio-video"}))

	t.Run("audio: og:audio points at the public stream with the upstream MIME type", func(t *testing.T) {
		m := metaTags(botGet(t, audio.URL+"/share/flac").Body)
		equal(t, tag(m, "og:audio"), ndPublic+"/share/s/tok.t7")
		equal(t, tag(m, "og:audio:type"), "audio/flac")
		equal(t, len(m["og:video"]), 0)
		equal(t, tag(m, "twitter:card"), "summary")
	})
	t.Run("audio is the default mode", func(t *testing.T) {
		svc := start(t, "fxdrome", fxEnv(t, ndURL, nil))
		m := metaTags(botGet(t, svc.URL+"/share/single").Body)
		equal(t, tag(m, "og:audio"), ndPublic+"/share/s/tok.t1")
		equal(t, len(m["og:video"]), 0)
		svc.WaitLog(t, "mode=audio")
	})
	t.Run("audio: defaults to the stream content type", func(t *testing.T) {
		equal(t, tag(metaTags(botGet(t, audio.URL+"/share/single").Body), "og:audio:type"), "audio/wav")
	})
	t.Run("audio-video: the stream is also advertised as og:video", func(t *testing.T) {
		m := metaTags(botGet(t, audioVideo.URL+"/share/flac").Body)
		equal(t, tag(m, "og:video"), ndPublic+"/share/s/tok.t7")
		equal(t, tag(m, "og:video:type"), "audio/flac")
		equal(t, tag(m, "og:type"), "video.other")
		equal(t, tag(m, "twitter:card"), "player")
	})
}

func TestFxdromeVideoMode(t *testing.T) {
	if !hasFFmpeg {
		t.Skip("ffmpeg not installed")
	}
	t.Parallel()
	nd, ndURL := fxNavidrome(t)
	cacheDir := t.TempDir()
	// No FXDROME_PUBLIC_URL: the video URL is derived from forwarded headers.
	env := fxEnv(t, ndURL, map[string]string{"EMBED_MODE": "video", "FXDROME_CACHE_DIR": cacheDir, "VIDEO_SIZE": "64"})
	delete(env, "FXDROME_PUBLIC_URL")
	svc := start(t, "fxdrome", env)
	u := svc.URL

	t.Run("advertises an MP4 player built from forwarded headers", func(t *testing.T) {
		r := request(t, "GET", u+"/share/single", botUA, map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Host": "fx.example.test"}, "")
		m := metaTags(r.Body)
		equal(t, tag(m, "og:video"), "https://fx.example.test/share/single/video.mp4?t=0")
		equal(t, tag(m, "og:video:type"), "video/mp4")
		equal(t, tag(m, "og:video:width"), "64")
		equal(t, tag(m, "og:type"), "video.other")
		equal(t, tag(m, "twitter:card"), "player")
	})
	t.Run("serves the encoded MP4, with range support", func(t *testing.T) {
		video := u + "/share/single/video.mp4"
		full := get(t, video)
		equal(t, full.Status, 200)
		equal(t, full.Header.Get("Content-Type"), "video/mp4")
		equal(t, full.Header.Get("Accept-Ranges"), "bytes")
		equal(t, full.Body[4:8], "ftyp")
		size := len(full.Body)
		equal(t, full.Header.Get("Content-Length"), fmt.Sprint(size))

		rng := func(r string) response { return request(t, "GET", video, "", map[string]string{"Range": r}, "") }
		part := rng("bytes=0-99")
		equal(t, part.Status, 206)
		equal(t, part.Header.Get("Content-Range"), fmt.Sprintf("bytes 0-99/%d", size))
		equal(t, part.Body, full.Body[:100])
		tail := rng("bytes=-10")
		equal(t, tail.Status, 206)
		equal(t, tail.Body, full.Body[size-10:])
		open := rng(fmt.Sprintf("bytes=%d-", size-5))
		equal(t, open.Status, 206)
		equal(t, len(open.Body), 5)
		bad := rng(fmt.Sprintf("bytes=%d-", size))
		equal(t, bad.Status, 416)
		equal(t, bad.Header.Get("Content-Range"), fmt.Sprintf("bytes */%d", size))

		head := request(t, "HEAD", video, "", nil, "")
		equal(t, head.Status, 200)
		equal(t, head.Body, "")
	})
	t.Run("encodes each track once and caches the file", func(t *testing.T) {
		get(t, u+"/share/single/video.mp4")
		get(t, u+"/share/single/video.mp4")
		svc.WaitLog(t, `\[video\] single:0 requested \(full\)(.|\n)*requested \(full\)(.|\n)*requested \(full\)`)
		equal(t, strings.Count(svc.Logs(), "[video] single:0 encoded"), 1)
		entries, _ := os.ReadDir(cacheDir)
		mp4, tmp := 0, 0
		for _, e := range entries {
			if regexp.MustCompile(`^[0-9a-f]{40}\.mp4$`).MatchString(e.Name()) {
				mp4++
			}
			if strings.HasSuffix(e.Name(), ".tmp.mp4") {
				tmp++
			}
		}
		equal(t, mp4 > 0, true, "cached mp4")
		equal(t, tmp, 0, "temporary files")
	})
	t.Run("encodes tracks without artwork on a plain background", func(t *testing.T) {
		equal(t, get(t, u+"/share/nocover/video.mp4").Status, 200)
		svc.WaitLog(t, `nocover:0 encoded: .*cover=false`)
	})
	t.Run("encodes the track chosen with ?t", func(t *testing.T) {
		equal(t, get(t, u+"/share/three/video.mp4?t=2").Status, 200)
		svc.WaitLog(t, "three:2 encoded")
	})
	t.Run("returns an error for a missing share", func(t *testing.T) {
		equal(t, get(t, u+"/share/doesnotexist/video.mp4").Status, 404)
	})
	t.Run("falls back to an image embed when the video is too large", func(t *testing.T) {
		small := start(t, "fxdrome", fxEnv(t, ndURL, map[string]string{"EMBED_MODE": "video", "MAX_VIDEO_MB": "0", "VIDEO_SIZE": "64"}))
		m := metaTags(botGet(t, small.URL+"/share/single").Body)
		equal(t, len(m["og:video"]), 0)
		equal(t, tag(m, "twitter:card"), "summary")
		equal(t, get(t, small.URL+"/share/single/video.mp4").Status, 413)
	})
	t.Run("pre-encodes shares created after startup, and only those", func(t *testing.T) {
		before := len(nd.Hits("/rest/getShares"))
		pre := start(t, "fxdrome", fxEnv(t, ndURL, map[string]string{
			"EMBED_MODE": "video", "VIDEO_SIZE": "64", "FXDROME_PREWARM": "true",
			"NAVIDROME_USER": "dev", "NAVIDROME_PASSWORD": "dev", "PREWARM_INTERVAL_S": "1",
		}))
		until(t, "first getShares poll", func() bool { return len(nd.Hits("/rest/getShares")) > before })
		nd.AddShare("fresh", mocks.Share{Tracks: []mocks.Track{track(300)}})
		pre.WaitLog(t, `\[video\] fresh:0 encoded`)
		pre.WaitLog(t, `\[prewarm\] new share fresh`)
		notContains(t, pre.Logs(), "new share single")
		q := nd.Hits("/rest/getShares")[before].Query
		equal(t, q.Get("u"), "dev")
		equal(t, q.Get("v"), "1.16.1")
		equal(t, q.Get("c"), "fxdrome")
		equal(t, q.Has("p"), false, "password sent in plain text")
	})
	t.Run("logs prewarm authentication failures once", func(t *testing.T) {
		pre := start(t, "fxdrome", fxEnv(t, ndURL, map[string]string{
			"EMBED_MODE": "video", "FXDROME_PREWARM": "true",
			"NAVIDROME_USER": "dev", "NAVIDROME_PASSWORD": "wrong", "PREWARM_INTERVAL_S": "1",
		}))
		n := len(nd.Hits("/rest/getShares"))
		until(t, "two polls", func() bool { return len(nd.Hits("/rest/getShares")) >= n+2 })
		pre.WaitLog(t, "getShares failed")
		time.Sleep(50 * time.Millisecond)
		equal(t, strings.Count(pre.Logs(), "getShares failed: Wrong username or password"), 1)
	})
}

func TestMockSharePageEscapesLikeGoTemplates(t *testing.T) {
	page := mocks.SharePage("x", mocks.Share{Tracks: []mocks.Track{{Title: "</script>"}}}, false)
	literal := strings.SplitN(strings.SplitN(page, "__SHARE_INFO__ = ", 2)[1], ";\n", 2)[0]
	notContains(t, literal, "<")
}
