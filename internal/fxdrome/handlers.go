package fxdrome

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/quite-frasmotic/navilinks/internal/env"
	"github.com/quite-frasmotic/navilinks/internal/web"
)

// handleShare redirects people to Navidrome and gives bots an embed page.
func (s *Server) handleShare(w http.ResponseWriter, r *http.Request, id string) {
	realURL := s.cfg.PublicURL + "/share/" + id
	if !web.IsBot(r) || r.URL.Query().Has("direct") {
		web.Redirect(w, realURL)
		return
	}

	share, err := s.loadShare(id)
	if err != nil {
		log.Printf("[share] %s: %v", id, err)
		status := statusOf(err, 502)
		msg := "Upstream error"
		switch status {
		case 410:
			msg = "Share expired"
		case 404:
			msg = "Share not found"
		}
		web.Text(w, status, msg)
		return
	}

	t := trackIndex(r, share)
	track := share.Tracks[t]
	started := time.Now()
	e := embed{id: id, share: share, t: t, selfBase: web.SelfBase(r, s.cfg.SelfURL)}
	outcome := "-"

	switch s.cfg.Mode {
	case "audio", "audio-video":
		e.audio = &audioStream{
			url:     s.cfg.PublicURL + "/share/s/" + track.ID,
			mime:    s.streamMIME(track),
			asVideo: s.cfg.Mode == "audio-video",
		}
	case "video":
		// Start (or join) the encode and wait briefly. If it fails, fall back to an image-only
		// embed; if it is still running, advertise the video anyway and let the video.mp4
		// request wait for it.
		job := s.videos.ensure(id, t)
		select {
		case <-job.done:
			outcome = "ok"
			if job.err != nil {
				outcome = "fail"
			}
		case <-time.After(s.cfg.WarmWait):
			outcome = "pending"
		}
		e.video = outcome != "fail"
	}

	e.cover = s.hasCover(track)
	log.Printf(`[embed] %s:%d mode=%s video=%s cover=%t in %d ms ua="%s"`,
		id, t, s.cfg.Mode, outcome, e.cover, time.Since(started).Milliseconds(), web.ShortUA(r))
	web.HTML(w, "public, max-age=60", s.embedHTML(e))
}

// handleVideo serves the encoded MP4 (with range requests), waiting for the encode if needed.
func (s *Server) handleVideo(w http.ResponseWriter, r *http.Request, id string) {
	if s.cfg.Mode != "video" {
		web.Text(w, http.StatusNotFound, "Video mode disabled")
		return
	}
	share, err := s.loadShare(id)
	if err != nil {
		web.Text(w, statusOf(err, 502), "Share unavailable")
		return
	}
	t := trackIndex(r, share)

	waitStart := time.Now()
	file, err := s.videos.ensure(id, t).wait()
	if err != nil {
		web.Text(w, statusOf(err, 503), "Video unavailable")
		return
	}
	requested := "full"
	if rng := r.Header.Get("Range"); rng != "" {
		requested = "range " + rng
	}
	log.Printf("[video] %s:%d requested (%s), waited %d ms", id, t, requested, time.Since(waitStart).Milliseconds())

	f, err := os.Open(file)
	if err != nil {
		web.Text(w, http.StatusServiceUnavailable, "Video unavailable")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		web.Text(w, http.StatusServiceUnavailable, "Video unavailable")
		return
	}
	w.Header().Set("Content-Type", "video/mp4") // set first, or ServeContent sniffs one
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// trackIndex returns ?t= clamped to the share's tracks (0 when missing or invalid).
func trackIndex(r *http.Request, share *Share) int {
	t := env.Int(r.URL.Query().Get("t"), 0)
	return max(0, min(t, len(share.Tracks)-1))
}

// ------------------------------------------------------------------ embed

type audioStream struct {
	url, mime string
	asVideo   bool // also advertise the stream as og:video
}

type embed struct {
	id       string
	share    *Share
	t        int
	selfBase string
	video    bool
	audio    *audioStream
	cover    bool
}

type meta struct{ attr, name, content string }

func (s *Server) embedHTML(e embed) string {
	cfg := s.cfg
	track := e.share.Tracks[e.t]
	single := len(e.share.Tracks) == 1
	playable := e.video || (e.audio != nil && e.audio.asVideo)
	realURL := cfg.PublicURL + "/share/" + e.id

	var title string
	var lines []string
	if single {
		title = joinNonEmpty(" — ", track.Artist, track.Title)
		if title == "" {
			title = "Untitled"
		}
		if e.share.Description != "" {
			lines = append(lines, e.share.Description)
		}
		lines = append(lines, joinNonEmpty(" • ", track.Album, web.FmtDuration(track.Duration)))
	} else {
		title = firstNonEmpty(e.share.Description, track.Album, fmt.Sprintf("%d tracks", len(e.share.Tracks)))
		if e.share.Description != "" && e.share.Description != title {
			lines = append(lines, e.share.Description)
		}
		for i, x := range e.share.Tracks[:min(10, len(e.share.Tracks))] {
			artist := ""
			if x.Artist != "" {
				artist = x.Artist + " — "
			}
			lines = append(lines, fmt.Sprintf("%d. %s%s (%s)", i+1, artist, x.Title, web.FmtDuration(x.Duration)))
		}
		if len(e.share.Tracks) > 10 {
			lines = append(lines, fmt.Sprintf("+%d more", len(e.share.Tracks)-10))
		}
	}

	ogType, card := "music.song", "summary"
	if playable {
		ogType, card = "video.other", "player"
	}
	size := fmt.Sprint(cfg.Size)
	tags := []meta{
		{"property", "og:site_name", cfg.SiteName},
		{"property", "og:type", ogType},
		{"property", "og:url", realURL},
		{"property", "og:title", title},
		{"property", "og:description", strings.Join(lines, "\n")},
		{"name", "theme-color", cfg.ThemeColor},
		{"name", "twitter:card", card},
		{"name", "twitter:title", title},
	}
	if e.cover {
		cover := fmt.Sprintf("%s/share/img/%s?size=%d", cfg.PublicURL, track.ID, cfg.Size)
		tags = append(tags,
			meta{"property", "og:image", cover},
			meta{"property", "og:image:width", size},
			meta{"property", "og:image:height", size},
			meta{"name", "twitter:image", cover},
		)
	}
	if e.video {
		v := fmt.Sprintf("%s/share/%s/video.mp4?t=%d", e.selfBase, e.id, e.t)
		tags = append(tags, videoTags(v, "video/mp4")...)
		tags = append(tags,
			meta{"property", "og:video:width", size},
			meta{"property", "og:video:height", size},
		)
	}
	if e.audio != nil {
		tags = append(tags,
			meta{"property", "og:audio", e.audio.url},
			meta{"property", "og:audio:secure_url", e.audio.url},
			meta{"property", "og:audio:type", e.audio.mime},
		)
		if e.audio.asVideo {
			tags = append(tags, videoTags(e.audio.url, e.audio.mime)...)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "<!doctype html>\n<html lang=\"en\"><head>\n<meta charset=\"utf-8\">\n<title>%s</title>\n", web.Esc(title))
	for _, m := range tags {
		fmt.Fprintf(&b, "<meta %s=\"%s\" content=\"%s\">\n", m.attr, m.name, web.Esc(m.content))
	}
	fmt.Fprintf(&b, "<meta http-equiv=\"refresh\" content=\"0;url=%s\">\n", web.Esc(realURL))
	fmt.Fprintf(&b, "<link rel=\"canonical\" href=\"%s\">\n", web.Esc(realURL))
	fmt.Fprintf(&b, "</head><body><a href=\"%s\">%s</a></body></html>\n", web.Esc(realURL), web.Esc(title))
	return b.String()
}

func videoTags(url, mime string) []meta {
	return []meta{
		{"property", "og:video", url},
		{"property", "og:video:url", url},
		{"property", "og:video:secure_url", url},
		{"property", "og:video:type", mime},
		{"name", "twitter:player:stream", url},
		{"name", "twitter:player:stream:content_type", mime},
	}
}

func joinNonEmpty(sep string, parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, sep)
}
