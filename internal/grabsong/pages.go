package grabsong

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/quite-frasmotic/navilinks/internal/web"
)

var stageText = map[string]string{
	stateResolving:   "Reading the link",
	stateChecking:    "Checking your library",
	stateDownloading: "Downloading from Soulseek",
	stateVerifying:   "Checking the downloaded file",
	stateScanning:    "Waiting for Navidrome to scan",
	stateSharing:     "Creating a share",
	stateDone:        "In your library",
	stateFailed:      "Failed",
}

// trackName is "Artist — Title" (or "Artist — Album"), or "" before the metadata is known.
func trackName(j Job) string {
	if j.Meta == nil {
		return ""
	}
	return j.Meta.Artist + " — " + j.Meta.Title
}

func trackCount(j Job) string {
	switch len(j.Tracks) {
	case 0:
		return ""
	case 1:
		return "1 track"
	}
	return fmt.Sprintf("%d tracks", len(j.Tracks))
}

func inLibraryLine(j Job) string {
	if j.partial() {
		return fmt.Sprintf("%d of %d tracks are in your Navidrome library.", j.inLibrary(), len(j.Tracks))
	}
	return "In your Navidrome library."
}

func stageLine(j Job) string {
	if j.State == stateFailed {
		return "Failed: " + j.Error
	}
	if j.State == stateDownloading && j.Detail != "" {
		return fmt.Sprintf("%s (%s)", stageText[j.State], j.Detail)
	}
	return stageText[j.State]
}

// embedHTML is the page Discord's unfurler gets: green side bar while things go well, red on failure.
func (s *Server) embedHTML(r *http.Request, j Job) string {
	ok := j.State != stateFailed
	m := j.Meta

	var title string
	var lines []string
	if m != nil {
		mark := "✅"
		if !ok {
			mark = "❌"
		}
		title = mark + " " + trackName(j)
		var info []string
		for _, part := range []string{m.Album, m.Year, trackCount(j), fmtDuration(float64(m.DurationSec))} {
			if part != "" {
				info = append(info, part)
			}
		}
		if len(info) > 0 {
			lines = append(lines, strings.Join(info, " • "))
		}
		switch j.State {
		case stateDone:
			lines = append(lines, inLibraryLine(j)+" Open the link to listen.")
		case stateDownloading:
			lines = append(lines, "Download started. Open the link in a minute to listen.")
		case stateFailed:
			lines = append(lines, "Failed: "+j.Error)
		default:
			lines = append(lines, stageLine(j))
		}
	} else {
		reason := j.Error
		if reason == "" {
			reason = "Could not read this link"
		}
		title = "❌ " + reason
		lines = append(lines, j.Origin)
	}

	ogType := "music.song"
	if j.Link.Album {
		ogType = "music.album"
	}
	color := "#3ba55d"
	if !ok {
		color = "#ed4245"
	}
	ogURL := firstNonEmpty(j.ShareURL, j.Origin, web.SelfBase(r, s.cfg.SelfURL))
	tags := [][3]string{
		{"property", "og:site_name", s.cfg.SiteName},
		{"property", "og:type", ogType},
		{"property", "og:url", ogURL},
		{"property", "og:title", title},
		{"property", "og:description", strings.Join(lines, "\n")},
		{"name", "theme-color", color},
		{"name", "twitter:card", "summary"},
		{"name", "twitter:title", title},
	}
	if m != nil && m.Cover != "" {
		tags = append(tags, [3]string{"property", "og:image", m.Cover}, [3]string{"name", "twitter:image", m.Cover})
	}

	var b strings.Builder
	fmt.Fprintf(&b, "<!doctype html>\n<html lang=\"en\"><head>\n<meta charset=\"utf-8\">\n<title>%s</title>\n", web.Esc(title))
	for _, t := range tags {
		fmt.Fprintf(&b, "<meta %s=\"%s\" content=\"%s\">\n", t[0], t[1], web.Esc(t[2]))
	}
	fmt.Fprintf(&b, "</head><body><a href=\"%s\">%s</a></body></html>\n", web.Esc(firstNonEmpty(j.ShareURL, j.Origin)), web.Esc(title))
	return b.String()
}

// statusPage is what a browser sees before the share exists. It refreshes every 3 seconds.
func statusPage(j Job) string {
	failed := j.State == stateFailed
	name := firstNonEmpty(trackName(j), "Your song")
	refresh, stateColor, note := `<meta http-equiv="refresh" content="3">`, "var(--ok)",
		"<p>This page refreshes automatically and redirects to Navidrome when the song is ready.</p>"
	if failed {
		refresh, stateColor, note = "", "var(--bad)", ""
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en"><head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
%s
<title>%s</title>
<style>
:root { color-scheme: light dark; --bg:#fff; --fg:#1f2328; --ok:#1a7f37; --bad:#cf222e; }
@media (prefers-color-scheme: dark) { :root { --bg:#0d1117; --fg:#e6edf3; --ok:#3fb950; --bad:#f85149; } }
body { font: 16px/1.5 system-ui, sans-serif; background: var(--bg); color: var(--fg); max-width: 32rem; margin: 4rem auto; padding: 0 1rem; }
.state { color: %s; font-weight: 600; }
a { color: inherit; }
</style></head><body>
<h1>%s</h1>
<p class="state">%s</p>
%s
<p><a href="%s">Open original link</a></p>
</body></html>
`, refresh, web.Esc(name), stateColor, web.Esc(name), web.Esc(stageLine(j)), note, web.Esc(firstNonEmpty(j.Origin, "#")))
}

// jobView is a job as the API returns it.
type jobView struct {
	OK         bool             `json:"ok"`
	ID         string           `json:"id"`
	State      string           `json:"state"`
	Message    string           `json:"message"`
	Track      *trackView       `json:"track"`
	Tracks     []albumTrackView `json:"tracks,omitempty"` // albums only
	ShareURL   *string          `json:"shareUrl"`
	FxdromeURL *string          `json:"fxdromeUrl"`
	Error      *string          `json:"error"`
	UpdatedAt  string           `json:"updatedAt"`
}

type trackView struct {
	Artist      string `json:"artist"`
	Title       string `json:"title"`
	Album       string `json:"album"`
	DurationSec int    `json:"durationSec"`
}

type albumTrackView struct {
	Artist    string  `json:"artist"`
	Title     string  `json:"title"`
	InLibrary bool    `json:"inLibrary"`
	Error     *string `json:"error"`
}

func (s *Server) view(j Job) jobView {
	name := firstNonEmpty(trackName(j), j.Key)
	v := jobView{
		OK:        true,
		ID:        j.Key,
		State:     j.State,
		ShareURL:  optional(j.ShareURL),
		Error:     optional(j.Error),
		UpdatedAt: time.UnixMilli(j.Updated).UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	switch j.State {
	case stateDone:
		if j.partial() {
			name = fmt.Sprintf("%s (%d of %d tracks)", name, j.inLibrary(), len(j.Tracks))
		}
		v.Message = fmt.Sprintf("✅ %s is in your library: %s", name, j.ShareURL)
	case stateFailed:
		v.Message = fmt.Sprintf("❌ %s: %s", name, j.Error)
	default:
		v.Message = fmt.Sprintf("⏳ %s: %s", name, stageLine(j))
	}
	if j.Meta != nil {
		v.Track = &trackView{j.Meta.Artist, j.Meta.Title, j.Meta.Album, j.Meta.DurationSec}
	}
	for _, t := range j.Tracks {
		v.Tracks = append(v.Tracks, albumTrackView{t.Meta.Artist, t.Meta.Title, t.SongID != "", optional(t.Error)})
	}
	if j.ShareID != "" && s.cfg.FxdromeURL != "" {
		v.FxdromeURL = optional(s.cfg.FxdromeURL + "/share/" + j.ShareID)
	}
	return v
}

// optional returns nil for "", so JSON has null.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
