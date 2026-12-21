package grabsong

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/quite-frasmotic/navilinks/internal/env"
	"github.com/quite-frasmotic/navilinks/internal/web"
)

// ServeHTTP routes requests. Song-link paths are matched still percent-encoded, never cleaned.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.EscapedPath()
	switch {
	case p == "/healthz":
		web.Text(w, http.StatusOK, "ok")
	case strings.HasPrefix(p, "/api/"):
		s.handleAPI(w, r)
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		web.Text(w, http.StatusMethodNotAllowed, "Method not allowed")
	case p == "/":
		web.Text(w, http.StatusOK, "grabsong\nReplace the host of an Apple Music, Spotify or YouTube link with this host.\nExample: "+web.SelfBase(r, s.cfg.SelfURL)+"/us/song/artist-title/123456789\nFor Bandcamp, put this host in front of the link: "+web.SelfBase(r, s.cfg.SelfURL)+"/artist.bandcamp.com/album/title")
	default:
		link := parsePath(p, r.URL.Query())
		if link == nil {
			web.Text(w, http.StatusNotFound, "Not a supported link")
			return
		}
		s.handleLink(w, r, *link)
	}
}

// handleLink serves a song link. Bots start the job and get an embed; people get the share,
// a status page, or the original link.
func (s *Server) handleLink(w http.ResponseWriter, r *http.Request, link Link) {
	bot := web.IsBot(r)
	job, exists := s.jobs.get(link.Key)
	retryable := exists && job.State == stateFailed && time.Since(time.UnixMilli(job.Updated)) > s.cfg.RetryAfter

	if r.Method == http.MethodHead && !exists {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	if (!exists || retryable) && (bot || s.cfg.StartOnHumanVisit) {
		job, exists = s.ensureJob(link, false), true
	}
	if !exists {
		web.Redirect(w, link.Origin)
		return
	}

	if !bot {
		if job.State == stateDone && job.ShareURL != "" {
			web.Redirect(w, job.ShareURL)
			return
		}
		web.HTML(w, "no-store", statusPage(job))
		return
	}

	// Give metadata lookup and the library check a moment, then report the stage reached.
	job = s.waitFor(job, func(j Job) bool { return j.State != stateResolving && j.State != stateChecking }, s.cfg.WarmWait)

	if job.State == stateDone && job.ShareID != "" && s.cfg.FxdromeURL != "" {
		web.Redirect(w, s.cfg.FxdromeURL+"/share/"+job.ShareID)
		return
	}
	log.Printf(`[%s] embed served (state=%s, ua="%s")`, job.Key, job.State, web.ShortUA(r))
	web.HTML(w, "no-store", s.embedHTML(r, job))
}

var jobPath = regexp.MustCompile(`^/api/jobs/([a-z]+-[A-Za-z0-9._-]+)$`)

// handleAPI serves the HTTP API used by Apple Shortcuts.
func (s *Server) handleAPI(w http.ResponseWriter, r *http.Request) {
	if s.cfg.APIKey == "" {
		web.JSON(w, http.StatusNotFound, apiError("API disabled: set GRABSONG_API_KEY"))
		return
	}
	if !s.authorized(r) {
		web.JSON(w, http.StatusUnauthorized, apiError("Unauthorized"))
		return
	}

	p := r.URL.EscapedPath()
	switch {
	case r.Method == http.MethodGet && p == "/api/jobs":
		views := []jobView{} // [] rather than null when there are no jobs
		for _, j := range s.jobs.list(25) {
			views = append(views, s.view(j))
		}
		web.JSON(w, http.StatusOK, map[string]any{"ok": true, "jobs": views})
	case r.Method == http.MethodGet && jobPath.MatchString(p):
		if job, ok := s.jobs.get(jobPath.FindStringSubmatch(p)[1]); ok {
			web.JSON(w, http.StatusOK, s.view(job))
		} else {
			web.JSON(w, http.StatusNotFound, apiError("Unknown job"))
		}
	case r.Method == http.MethodPost && p == "/api/grab":
		s.handleGrab(w, r)
	default:
		web.JSON(w, http.StatusNotFound, apiError("Not found"))
	}
}

func apiError(msg string) map[string]any {
	return map[string]any{"ok": false, "message": msg}
}

// authorized checks "Authorization: Bearer <key>" or "X-API-Key: <key>" in constant time.
func (s *Server) authorized(r *http.Request) bool {
	key := r.Header.Get("X-API-Key")
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		key = strings.TrimSpace(auth[len("Bearer "):])
	}
	return subtle.ConstantTimeCompare([]byte(key), []byte(s.cfg.APIKey)) == 1
}

const maxBody = 8192

// handleGrab starts a job. The link comes from ?url=, a JSON or form body, or a plain-text body.
func (s *Server) handleGrab(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		web.JSON(w, http.StatusBadRequest, apiError(err.Error()))
		return
	}
	if len(body) > maxBody {
		// Read and discard the rest rather than closing the connection, so the client gets the 413.
		io.Copy(io.Discard, r.Body)
		web.JSON(w, http.StatusRequestEntityTooLarge, apiError("Body too large"))
		return
	}

	input := map[string]string{}
	contentType := r.Header.Get("Content-Type")
	text := strings.TrimSpace(string(body))
	switch {
	case strings.Contains(strings.ToLower(contentType), "json") || strings.HasPrefix(text, "{"):
		var raw map[string]any
		if err := json.Unmarshal(body, &raw); err != nil {
			web.JSON(w, http.StatusBadRequest, apiError("Invalid JSON"))
			return
		}
		for k, v := range raw {
			if v != nil {
				input[k] = fmt.Sprint(v)
			}
		}
	case strings.Contains(strings.ToLower(contentType), "x-www-form-urlencoded"):
		form, _ := url.ParseQuery(string(body))
		for k := range form {
			input[k] = form.Get(k)
		}
	default:
		input["url"] = text
	}

	query := r.URL.Query()
	param := func(name string) string {
		if query.Has(name) {
			return query.Get(name)
		}
		return input[name]
	}
	wait := max(0, min(env.Int(param("wait"), 0), 120))
	retry := env.Bool(param("retry"), false)

	link := parseLink(firstNonEmpty(query.Get("url"), input["url"]))
	if link == nil {
		web.JSON(w, http.StatusBadRequest, apiError("❌ Unsupported link. Send an Apple Music song, a Spotify track, a YouTube video or playlist, or a Bandcamp track or album."))
		return
	}
	job := s.ensureJob(*link, retry)
	if wait > 0 {
		job = s.waitFor(job, func(j Job) bool { return terminal(j.State) }, time.Duration(wait)*time.Second)
	}
	web.JSON(w, http.StatusOK, s.view(job))
}
