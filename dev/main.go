// Command dev runs navilinks locally against mock upstreams (package mocks).
//
//	go run ./dev                starts the mocks and navilinks (both modules)
//	go run ./dev -mocks-only    starts only the mocks (used by dev/compose.yaml)
//
//	fxdrome    http://localhost:3001
//	grabsong   http://localhost:3002   (API key: dev)
//	mocks      Navidrome :4533, Sockseek :5030, spotify :8000, iTunes :8001, Bandcamp :8002, YouTube :8003
//
// EMBED_MODE and GRABSONG_REDIRECT_TO_FXDROME are taken from the environment.
// Data goes to dev/.data (git-ignored); downloads pass the quarantine into dev/.data/library.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/quite-frasmotic/navilinks/internal/app"
	"github.com/quite-frasmotic/navilinks/internal/mocks"
)

// sockseekKey is the API key the mock Sockseek asks for (also in dev/compose.yaml).
const sockseekKey = "dev-sockseek"

func main() {
	mocksOnly := flag.Bool("mocks-only", false, "run only the mock upstreams")
	host := flag.String("host", "127.0.0.1", "address the mocks listen on")
	data := flag.String("data", "dev/.data", "folder for navilinks' data, the quarantine and the library")
	// Where mock Sockseek writes downloads, and the same folder as it reports it.
	writeDir := flag.String("sockseek-write-dir", "", "folder mock Sockseek writes downloads to (default <data>/quarantine)")
	outputDir := flag.String("sockseek-output-dir", "/quarantine", "that folder as Sockseek reports it")
	flag.Parse()
	log.SetFlags(0)

	dataDir, err := filepath.Abs(*data)
	if err != nil {
		log.Fatal(err)
	}
	quarantine := filepath.Join(dataDir, "quarantine")
	if *writeDir == "" {
		*writeDir = quarantine
	}

	if *mocksOnly {
		// In Docker, navilinks runs as another user and must be able to delete what we write.
		syscall.Umask(0)
	}
	if err := os.MkdirAll(*writeDir, 0o777); err != nil {
		log.Fatal(err)
	}
	if *mocksOnly {
		os.Chmod(*writeDir, 0o777)
	}
	startMocks(*host, *outputDir, *writeDir)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if *mocksOnly {
		<-ctx.Done()
		return
	}

	library := filepath.Join(dataDir, "library")
	if err := os.MkdirAll(library, 0o755); err != nil {
		log.Fatal(err)
	}
	env := map[string]string{
		"FXDROME_PORT":         "3001",
		"GRABSONG_PORT":        "3002",
		"NAVIDROME_URL":        "http://127.0.0.1:4533",
		"NAVIDROME_PUBLIC_URL": "http://localhost:4533",
		"NAVIDROME_USER":       "dev",
		"NAVIDROME_PASSWORD":   "dev",

		"FXDROME_PUBLIC_URL": "http://localhost:3001",
		"EMBED_MODE":         firstNonEmpty(os.Getenv("EMBED_MODE"), "audio"),
		"FXDROME_PREWARM":    "true",
		"FXDROME_CACHE_DIR":  filepath.Join(dataDir, "fxdrome"),

		"GRABSONG_PUBLIC_URL":          "http://localhost:3002",
		"GRABSONG_API_KEY":             "dev",
		"GRABSONG_DATA_DIR":            filepath.Join(dataDir, "grabsong"),
		"GRABSONG_REDIRECT_TO_FXDROME": os.Getenv("GRABSONG_REDIRECT_TO_FXDROME"),
		"SOCKSEEK_URL":                 "http://127.0.0.1:5030",
		"SOCKSEEK_API_KEY":             sockseekKey,
		"SOCKSEEK_OUTPUT_DIR":          *outputDir,
		"GRABSONG_QUARANTINE_DIR":      quarantine,
		"GRABSONG_LIBRARY_DIR":         library,
		"SPOTIFY_URL":                  "http://127.0.0.1:8000",
		"APPLE_LOOKUP_URL":             "http://127.0.0.1:8001/lookup",
		"BANDCAMP_URL":                 "http://127.0.0.1:8002/{artist}",
		"YOUTUBE_URL":                  "http://127.0.0.1:8003",
		"YOUTUBE_MUSIC_URL":            "http://127.0.0.1:8003",
		"YOUTUBE_FALLBACK":             "false", // the seeded videos do not exist
		"SOCKSEEK_POLL_MS":             "500",
		"SCAN_POLL_MS":                 "1000",
		"START_ON_HUMAN_VISIT":         "true",
	}
	fmt.Print(`
fxdrome   http://localhost:3001    try: curl -A Discordbot http://localhost:3001/share/demo1
grabsong  http://localhost:3002    try: curl -A Discordbot http://localhost:3002/us/song/fresh-download/222222222
Mock data: internal/mocks/seed.go. Ctrl-C to stop.

`)
	os.Exit(app.Run(ctx, func(k string) string { return env[k] }, nil))
}

// startMocks starts the mock upstreams on their usual ports, with the seed data.
func startMocks(host, outputDir, writeDir string) {
	nd := mocks.NewNavidrome("dev", "dev", 2)
	mocks.Seed(nd)
	sk := mocks.NewSockseek()
	sk.APIKey = sockseekKey
	mocks.Connect(sk, nd, outputDir, writeDir)

	for _, m := range []struct {
		name    string
		port    int
		handler http.Handler
	}{
		{"navidrome", 4533, nd},
		{"sockseek", 5030, sk},
		{"spotify", 8000, mocks.NewSpotify(mocks.SeedSpotify)},
		{"itunes", 8001, mocks.NewITunes(mocks.SeedApple)},
		{"bandcamp", 8002, mocks.NewBandcamp(mocks.SeedBandcamp)},
		{"youtube", 8003, mocks.SeedYouTube},
	} {
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, m.port))
		if err != nil {
			log.Fatalf("mock %s: %v", m.name, err)
		}
		name, handler := m.name, m.handler
		go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.Printf("[mock %s] %s %s", name, r.Method, r.URL.RequestURI())
			handler.ServeHTTP(w, r)
		}))
	}
	log.Printf("[mock] navidrome :4533  sockseek :5030  spotify :8000  itunes :8001  bandcamp :8002  youtube :8003  (on %s)", host)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
