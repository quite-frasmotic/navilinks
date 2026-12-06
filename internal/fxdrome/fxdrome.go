// Package fxdrome serves OpenGraph/Twitter-card metadata for Navidrome share links, so Discord
// and other link unfurlers show a proper embed. People who open the link are redirected to the
// real Navidrome share page.
//
// Modes (EMBED_MODE):
//
//	audio        og:audio pointing straight at Navidrome's stream, no encoding (default, experimental)
//	audio-video  og:audio plus og:video pointing at the same stream (experimental)
//	video        cover art + audio muxed into a cached MP4 by ffmpeg; Discord shows an inline player
//	image        title, artist, album and cover art only
//
// In video mode, FXDROME_PREWARM=true makes fxdrome poll Subsonic getShares and encode new
// shares before anyone posts them.
package fxdrome

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/quite-frasmotic/navilinks/internal/env"
	"github.com/quite-frasmotic/navilinks/internal/subsonic"
	"github.com/quite-frasmotic/navilinks/internal/web"
)

// Config is fxdrome's configuration, read from the environment.
type Config struct {
	Port          int
	PublicURL     string // Navidrome's public URL: redirects, cover and stream URLs
	InternalURL   string // Navidrome as seen from this container: fetches and ffmpeg input
	SelfURL       string // fxdrome's public URL; derived from request headers when empty
	Mode          string
	SiteName      string
	ThemeColor    string
	Size          int // square video/cover size in pixels, even
	AudioBitrate  string
	MaxDuration   int // seconds
	MaxBytes      int64
	WarmWait      time.Duration
	CacheDir      string
	CacheTTL      time.Duration
	FFmpegJobs    int
	FFmpegTimeout time.Duration
	Prewarm       bool
	User          string
	Password      string
	PrewarmEvery  time.Duration
}

var modes = []string{"video", "audio", "audio-video", "image"}

// Server is the fxdrome module.
type Server struct {
	cfg       Config
	navidrome *http.Client
	shares    *ttlCache[*Share]
	covers    *ttlCache[bool]
	mimes     *ttlCache[string]
	videos    *videoBuilder
}

// New returns an unconfigured fxdrome module.
func New() *Server { return &Server{} }

// Name returns "fxdrome".
func (s *Server) Name() string { return "fxdrome" }

// Port returns the configured listening port.
func (s *Server) Port() int { return s.cfg.Port }

// Configure reads the environment and returns every configuration error.
func (s *Server) Configure(getenv func(string) string) []string {
	size := env.Int(getenv("VIDEO_SIZE"), 640)
	mode := getenv("EMBED_MODE")
	if mode == "" {
		mode = "audio"
	}
	c := Config{
		Port:          env.Int(getenv("FXDROME_PORT"), 3000),
		PublicURL:     env.URL(getenv("NAVIDROME_PUBLIC_URL")),
		InternalURL:   env.URL(firstNonEmpty(getenv("NAVIDROME_URL"), getenv("NAVIDROME_PUBLIC_URL"))),
		SelfURL:       env.URL(getenv("FXDROME_PUBLIC_URL")),
		Mode:          strings.ToLower(mode),
		SiteName:      firstNonEmpty(getenv("SITE_NAME"), "Navidrome"),
		ThemeColor:    firstNonEmpty(getenv("THEME_COLOR"), "#5b5fd5"),
		Size:          size - size%2,
		AudioBitrate:  firstNonEmpty(getenv("AUDIO_BITRATE"), "128k"),
		MaxDuration:   env.Int(getenv("MAX_DURATION_S"), 600),
		MaxBytes:      int64(env.Int(getenv("MAX_VIDEO_MB"), 10)) * 1024 * 1024,
		WarmWait:      time.Duration(env.Int(getenv("FXDROME_WARM_WAIT_MS"), 4000)) * time.Millisecond,
		CacheDir:      firstNonEmpty(getenv("FXDROME_CACHE_DIR"), "/data/fxdrome"),
		CacheTTL:      time.Duration(env.Int(getenv("CACHE_TTL_HOURS"), 168)) * time.Hour,
		FFmpegJobs:    max(1, env.Int(getenv("FFMPEG_JOBS"), 2)),
		FFmpegTimeout: time.Duration(env.Int(getenv("FFMPEG_TIMEOUT_S"), 120)) * time.Second,
		Prewarm:       env.Bool(getenv("FXDROME_PREWARM"), false),
		User:          getenv("NAVIDROME_USER"),
		Password:      getenv("NAVIDROME_PASSWORD"),
		PrewarmEvery:  time.Duration(env.Int(getenv("PREWARM_INTERVAL_S"), 15)) * time.Second,
	}
	s.cfg = c

	var errs []string
	if c.PublicURL == "" {
		errs = append(errs, "NAVIDROME_PUBLIC_URL is required (e.g. https://navidrome.example.com)")
	}
	if !slices.Contains(modes, c.Mode) {
		errs = append(errs, fmt.Sprintf(`EMBED_MODE must be one of video, audio, audio-video, image; got "%s"`, c.Mode))
	}
	if c.Prewarm && (c.User == "" || c.Password == "") {
		errs = append(errs, "FXDROME_PREWARM needs NAVIDROME_USER and NAVIDROME_PASSWORD")
	}
	return errs
}

// Start begins serving. In video mode it also prepares the cache and the pre-encoder.
func (s *Server) Start() error {
	s.navidrome = &http.Client{Timeout: 8 * time.Second, CheckRedirect: web.NoRedirects}
	s.shares = newTTLCache[*Share](500, time.Minute)
	s.covers = newTTLCache[bool](1000, 10*time.Minute)
	s.mimes = newTTLCache[string](1000, 0)
	s.videos = newVideoBuilder(s)

	if s.cfg.Mode == "video" {
		if s.cfg.Prewarm {
			s.startPrewarm(&subsonic.Client{BaseURL: s.cfg.InternalURL, User: s.cfg.User, Password: s.cfg.Password, Name: "fxdrome", Timeout: 10 * time.Second})
		}
		if err := os.MkdirAll(s.cfg.CacheDir, 0o755); err != nil {
			return fmt.Errorf("fxdrome: %v", err)
		}
		s.videos.cleanCache()
		go func() {
			for range time.Tick(time.Hour) {
				s.videos.cleanCache()
			}
		}()
	}

	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", s.cfg.Port))
	if err != nil {
		return fmt.Errorf("fxdrome: %v", err)
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() { log.Fatal(srv.Serve(ln)) }()
	log.Printf("fxdrome on :%d (mode=%s, upstream=%s)", s.cfg.Port, s.cfg.Mode, s.cfg.InternalURL)
	return nil
}

var (
	shareRoute = regexp.MustCompile(`^/share/([A-Za-z0-9_-]{1,64})/?$`)
	videoRoute = regexp.MustCompile(`^/share/([A-Za-z0-9_-]{1,64})/video\.mp4$`)
)

// ServeHTTP routes requests. Paths are matched still percent-encoded and never cleaned.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		web.Text(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	p := r.URL.EscapedPath()
	switch {
	case p == "/healthz":
		web.Text(w, http.StatusOK, "ok")
	case p == "/":
		web.Text(w, http.StatusOK, "fxdrome\nReplace the host of a Navidrome share link with this host.\nExample: "+web.SelfBase(r, s.cfg.SelfURL)+"/share/<id>")
	case shareRoute.MatchString(p):
		s.handleShare(w, r, shareRoute.FindStringSubmatch(p)[1])
	case videoRoute.MatchString(p):
		s.handleVideo(w, r, videoRoute.FindStringSubmatch(p)[1])
	default:
		web.Text(w, http.StatusNotFound, "Not found")
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
