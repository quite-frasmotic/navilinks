// Package grabsong turns Apple Music, Spotify, YouTube and Bandcamp links into Navidrome library additions.
//
// Swap the host of a song link for grabsong's host, or put grabsong's host in front of a
// Bandcamp link (its host names the artist). Discord's unfurler requests it, which
// starts a job: resolve the song's metadata, check whether Navidrome already has it, otherwise
// download it with the Sockseek daemon (via a quarantine check), wait for Navidrome to scan it,
// and create a share. The embed shows how far the job got; once the share exists the same link
// redirects there. An HTTP API (POST /api/grab) lets Apple Shortcuts send songs too.
package grabsong

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/quite-frasmotic/navilinks/internal/env"
	"github.com/quite-frasmotic/navilinks/internal/subsonic"
)

// Config is grabsong's configuration, read from the environment.
type Config struct {
	Port    int
	SelfURL string // grabsong's public URL; derived from request headers when empty

	NavidromeURL       string // as seen from this container
	NavidromePublicURL string // used to build share links
	NavidromeUser      string
	NavidromePassword  string
	SiteName           string

	SockseekURL       string
	SockseekAPIKey    string // empty when the daemon runs with --no-auth
	SockseekOutputDir string // path inside the Sockseek container; empty = its default
	SockseekProfile   string

	FxdromeURL      string // when set, bots are redirected to fxdrome once a share exists
	APIKey          string
	SpotifyURL      string
	AppleLookupURL  string
	YouTubeURL      string
	YouTubeMusicURL string
	BandcampURL     string // {artist} stands for the subdomain

	DataDir           string
	WarmWait          time.Duration
	DownloadTimeout   time.Duration
	ScanTimeout       time.Duration
	SockseekPoll      time.Duration
	ScanPoll          time.Duration
	DurationTolerance int // seconds
	StartOnHumanVisit bool
	MaxNewJobsPerHour int
	RetryAfter        time.Duration

	// Quarantine: Sockseek writes to SockseekOutputDir (its path) = QuarantineDir (our path).
	// Each file is checked, then moved into LibraryDir. Empty = no checks.
	QuarantineDir     string
	LibraryDir        string
	AllowedExtensions []string
	MaxFileBytes      int64
	FFprobeTimeout    time.Duration
	YouTubeFallback   bool   // download from YouTube what Soulseek lacks; needs the quarantine
	YouTubeCookies    string // cookies file for yt-dlp, in Netscape format
}

// Server is the grabsong module.
type Server struct {
	cfg       Config
	navidrome *subsonic.Client
	jobs      *store
}

// New returns an unconfigured grabsong module.
func New() *Server { return &Server{} }

// Name returns "grabsong".
func (s *Server) Name() string { return "grabsong" }

// Port returns the configured listening port.
func (s *Server) Port() int { return s.cfg.Port }

// Configure reads the environment and returns every configuration error.
func (s *Server) Configure(getenv func(string) string) []string {
	or := func(key, def string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return def
	}
	seconds := func(key string, def int) time.Duration { return time.Duration(env.Int(getenv(key), def)) * time.Second }
	millis := func(key string, def int) time.Duration {
		return time.Duration(env.Int(getenv(key), def)) * time.Millisecond
	}

	redirect := env.Bool(getenv("GRABSONG_REDIRECT_TO_FXDROME"), false)
	c := Config{
		Port:               env.Int(getenv("GRABSONG_PORT"), 3001),
		SelfURL:            env.URL(getenv("GRABSONG_PUBLIC_URL")),
		NavidromeURL:       env.URL(getenv("NAVIDROME_URL")),
		NavidromePublicURL: env.URL(getenv("NAVIDROME_PUBLIC_URL")),
		NavidromeUser:      getenv("NAVIDROME_USER"),
		NavidromePassword:  getenv("NAVIDROME_PASSWORD"),
		SiteName:           or("SITE_NAME", "Navidrome"),
		SockseekURL:        env.URL(or("SOCKSEEK_URL", "http://sockseek:5030")),
		SockseekAPIKey:     getenv("SOCKSEEK_API_KEY"),
		SockseekOutputDir:  getenv("SOCKSEEK_OUTPUT_DIR"),
		SockseekProfile:    getenv("SOCKSEEK_PROFILE"),
		APIKey:             getenv("GRABSONG_API_KEY"),
		SpotifyURL:         env.URL(or("SPOTIFY_URL", "https://open.spotify.com")),
		AppleLookupURL:     or("APPLE_LOOKUP_URL", "https://itunes.apple.com/lookup"),
		YouTubeURL:         env.URL(or("YOUTUBE_URL", "https://www.youtube.com")),
		YouTubeMusicURL:    env.URL(or("YOUTUBE_MUSIC_URL", "https://music.youtube.com")),
		BandcampURL:        env.URL(or("BANDCAMP_URL", "https://{artist}.bandcamp.com")),
		DataDir:            or("GRABSONG_DATA_DIR", "/data/grabsong"),
		WarmWait:           millis("GRABSONG_WARM_WAIT_MS", 3500),
		DownloadTimeout:    seconds("DOWNLOAD_TIMEOUT_S", 600),
		ScanTimeout:        seconds("SCAN_TIMEOUT_S", 180),
		SockseekPoll:       millis("SOCKSEEK_POLL_MS", 3000),
		ScanPoll:           millis("SCAN_POLL_MS", 5000),
		DurationTolerance:  env.Int(getenv("DURATION_TOLERANCE_S"), 8),
		StartOnHumanVisit:  env.Bool(getenv("START_ON_HUMAN_VISIT"), false),
		MaxNewJobsPerHour:  env.Int(getenv("MAX_NEW_JOBS_PER_HOUR"), 30),
		RetryAfter:         seconds("RETRY_AFTER_S", 300),
		QuarantineDir:      env.URL(getenv("GRABSONG_QUARANTINE_DIR")),
		LibraryDir:         env.URL(getenv("GRABSONG_LIBRARY_DIR")),
		AllowedExtensions:  parseExtensions(or("ALLOWED_EXTENSIONS", "flac,mp3,m4a,aac,ogg,oga,opus,wav,aiff,aif,wv")),
		MaxFileBytes:       int64(env.Int(getenv("MAX_FILE_MB"), 500)) * 1024 * 1024,
		FFprobeTimeout:     seconds("FFPROBE_TIMEOUT_S", 30),
	}
	if redirect {
		c.FxdromeURL = env.URL(getenv("FXDROME_PUBLIC_URL"))
	}
	c.YouTubeFallback = c.QuarantineDir != "" && env.Bool(getenv("YOUTUBE_FALLBACK"), true)
	c.YouTubeCookies = strings.TrimSpace(getenv("YOUTUBE_COOKIES"))
	s.cfg = c

	var errs []string
	for _, required := range []struct{ name, value string }{
		{"NAVIDROME_URL", c.NavidromeURL},
		{"NAVIDROME_PUBLIC_URL", c.NavidromePublicURL},
		{"NAVIDROME_USER", c.NavidromeUser},
		{"NAVIDROME_PASSWORD", c.NavidromePassword},
	} {
		if required.value == "" {
			errs = append(errs, required.name+" is required")
		}
	}
	if redirect && c.FxdromeURL == "" {
		errs = append(errs, "GRABSONG_REDIRECT_TO_FXDROME needs FXDROME_PUBLIC_URL")
	}
	if c.QuarantineDir != "" || c.LibraryDir != "" {
		errs = append(errs, c.quarantineErrors()...)
	}
	if c.YouTubeCookies != "" {
		if _, err := os.ReadFile(c.YouTubeCookies); err != nil {
			errs = append(errs, "YOUTUBE_COOKIES cannot be read: "+err.Error())
		}
	}
	return errs
}

func (c Config) quarantineErrors() []string {
	var errs []string
	if c.QuarantineDir == "" || c.LibraryDir == "" {
		errs = append(errs, "GRABSONG_QUARANTINE_DIR and GRABSONG_LIBRARY_DIR must be set together")
	}
	if c.SockseekOutputDir == "" {
		errs = append(errs, "GRABSONG_QUARANTINE_DIR needs SOCKSEEK_OUTPUT_DIR (the same folder, as Sockseek sees it)")
	}
	for _, d := range []struct{ name, value string }{{"GRABSONG_QUARANTINE_DIR", c.QuarantineDir}, {"GRABSONG_LIBRARY_DIR", c.LibraryDir}} {
		if d.value != "" && !filepath.IsAbs(d.value) {
			errs = append(errs, d.name+" must be an absolute path")
		}
	}
	var unknown []string
	for _, ext := range c.AllowedExtensions {
		if demuxers[ext] == "" {
			unknown = append(unknown, ext)
		}
	}
	if len(unknown) > 0 {
		errs = append(errs, fmt.Sprintf("ALLOWED_EXTENSIONS: no check available for %s; supported: %s", strings.Join(unknown, ", "), supportedExtensions))
	}
	return errs
}

func parseExtensions(list string) []string {
	var exts []string
	for _, x := range strings.Split(list, ",") {
		x = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(x)), ".")
		if x != "" {
			exts = append(exts, x)
		}
	}
	return exts
}

// Stop saves pending job changes. It is called on SIGTERM/SIGINT.
func (s *Server) Stop() {
	if s.jobs != nil {
		s.jobs.flush()
	}
}

// Start checks the folders, loads saved jobs and begins serving.
func (s *Server) Start() error {
	c := s.cfg
	s.navidrome = &subsonic.Client{BaseURL: c.NavidromeURL, User: c.NavidromeUser, Password: c.NavidromePassword, Name: "grabsong"}

	if err := os.MkdirAll(c.DataDir, 0o755); err != nil {
		return fmt.Errorf("grabsong: %v", err)
	}
	if err := checkWritable(c.DataDir, "GRABSONG_DATA_DIR"); err != nil {
		return err
	}
	if c.QuarantineDir != "" {
		if err := os.MkdirAll(c.QuarantineDir, 0o755); err != nil {
			return fmt.Errorf("grabsong: %v", err)
		}
		if err := checkWritable(c.QuarantineDir, "GRABSONG_QUARANTINE_DIR"); err != nil {
			return err
		}
		if err := checkWritable(c.LibraryDir, "GRABSONG_LIBRARY_DIR"); err != nil {
			return err
		}
		for _, tool := range []string{"ffprobe", "ffmpeg"} {
			if _, err := exec.LookPath(tool); err != nil {
				return fmt.Errorf("grabsong: %s not found (needed for GRABSONG_QUARANTINE_DIR)", tool)
			}
		}
		if _, err := exec.LookPath("yt-dlp"); err != nil && c.YouTubeFallback {
			log.Print("grabsong: yt-dlp not found; songs missing on Soulseek are not taken from YouTube")
			s.cfg.YouTubeFallback = false
		}
	} else {
		log.Print("grabsong: GRABSONG_QUARANTINE_DIR is not set; downloads go into the library unchecked")
	}

	s.jobs = newStore(filepath.Join(c.DataDir, "jobs.json"))
	s.jobs.load()

	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", c.Port))
	if err != nil {
		return fmt.Errorf("grabsong: %v", err)
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() { log.Fatal(srv.Serve(ln)) }()
	api := "off"
	if c.APIKey != "" {
		api = "on"
	}
	log.Printf("grabsong on :%d (navidrome=%s, sockseek=%s, api=%s)", c.Port, c.NavidromeURL, c.SockseekURL, api)
	return nil
}
