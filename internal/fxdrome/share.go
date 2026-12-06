package fxdrome

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// Share is the share info Navidrome embeds in its share page.
type Share struct {
	Description string  `json:"description"`
	Tracks      []Track `json:"tracks"`
}

// Track is one track of a share. ID is the share token Navidrome uses in /share/s and /share/img.
type Track struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Artist    string  `json:"artist"`
	Album     string  `json:"album"`
	Duration  float64 `json:"duration"`
	UpdatedAt string  `json:"updatedAt"`
}

// statusError is an error that maps to an HTTP status.
type statusError struct {
	status int
	msg    string
}

func (e *statusError) Error() string { return e.msg }

func errStatus(status int, format string, args ...any) error {
	return &statusError{status, fmt.Sprintf(format, args...)}
}

// statusOf returns the HTTP status for err (def when it has none).
func statusOf(err error, def int) int {
	if se, ok := err.(*statusError); ok {
		return se.status
	}
	return def
}

var (
	jsStringLiteral = regexp.MustCompile(`^"(?:[^"\\]|\\.)*"`)
	hexEscape       = regexp.MustCompile(`\\x([0-9a-fA-F]{2})`)
	trackToken      = regexp.MustCompile(`^[\w.-]+$`)
)

// parseShare extracts the share info from a Navidrome share page. Navidrome renders
// `window.__SHARE_INFO__ = {{ .ShareInfo }}` through Go's html/template, and ShareInfo is a
// JSON *string*, so the page holds a quoted JS string whose content is JSON: decode twice.
func parseShare(page string) (*Share, error) {
	const marker = "window.__SHARE_INFO__"
	i := strings.Index(page, marker)
	if i < 0 {
		return nil, errStatus(502, "share info not found in upstream page")
	}
	rest := strings.TrimLeft(page[i+len(marker):], " \t\r\n")
	rest = strings.TrimLeft(strings.TrimPrefix(rest, "="), " \t\r\n")
	literal := jsStringLiteral.FindString(rest)
	if literal == "" {
		return nil, errStatus(502, "unexpected share info format")
	}

	var inner string
	if err := json.Unmarshal([]byte(literal), &inner); err != nil {
		// \xNN escapes are valid JavaScript but not JSON.
		fixed := hexEscape.ReplaceAllString(literal, `\u00$1`)
		if err := json.Unmarshal([]byte(fixed), &inner); err != nil {
			return nil, errStatus(502, "unexpected share info format")
		}
	}
	if inner == "" {
		return nil, errStatus(404, "not a share page")
	}

	var share Share
	if err := json.Unmarshal([]byte(inner), &share); err != nil || len(share.Tracks) == 0 {
		return nil, errStatus(404, "share has no tracks")
	}
	for _, t := range share.Tracks {
		if !trackToken.MatchString(t.ID) {
			return nil, errStatus(502, "unexpected track token format")
		}
	}
	return &share, nil
}

// navidromeGet fetches a path from Navidrome without following redirects.
func (s *Server) navidromeGet(path string) (*http.Response, error) {
	req, err := http.NewRequest("GET", s.cfg.InternalURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "fxdrome")
	return s.navidrome.Do(req)
}

// loadShare returns the share, cached for a minute.
func (s *Server) loadShare(id string) (*Share, error) {
	if share, ok := s.shares.get(id); ok {
		return share, nil
	}
	res, err := s.navidromeGet("/share/" + id)
	if err != nil {
		return nil, errStatus(502, "upstream: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		status := 502
		if res.StatusCode == 404 || res.StatusCode == 410 {
			status = res.StatusCode
		}
		return nil, errStatus(status, "upstream returned %d", res.StatusCode)
	}
	page, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, errStatus(502, "upstream: %v", err)
	}
	share, err := parseShare(string(page))
	if err != nil {
		return nil, err
	}
	s.shares.set(id, share)
	return share, nil
}

// hasCover reports whether Navidrome has artwork for the track (it answers 404 when not).
// Transient failures are not remembered.
func (s *Server) hasCover(t Track) bool {
	if ok, cached := s.covers.get(t.ID); cached {
		return ok
	}
	res, err := s.navidromeGet(fmt.Sprintf("/share/img/%s?size=%d", t.ID, s.cfg.Size))
	if err != nil {
		return false
	}
	res.Body.Close()
	ok := res.StatusCode >= 200 && res.StatusCode <= 299 && strings.HasPrefix(res.Header.Get("Content-Type"), "image/")
	s.covers.set(t.ID, ok)
	return ok
}

// streamMIME returns the Content-Type of the track's raw stream, for og:audio:type.
func (s *Server) streamMIME(t Track) string {
	if mime, ok := s.mimes.get(t.ID); ok {
		return mime
	}
	res, err := s.navidromeGet("/share/s/" + t.ID)
	if err != nil {
		return "audio/mpeg"
	}
	res.Body.Close()
	mime := strings.TrimSpace(strings.Split(res.Header.Get("Content-Type"), ";")[0])
	ok := res.StatusCode >= 200 && res.StatusCode <= 299 && (strings.HasPrefix(mime, "audio/") || strings.HasPrefix(mime, "application/"))
	if !ok {
		mime = "audio/mpeg"
	}
	s.mimes.set(t.ID, mime)
	return mime
}
