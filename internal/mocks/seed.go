package mocks

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// The seed data used by `go run ./dev`. The IDs are documented in the README.
var (
	SeedShares = map[string]Share{
		"demo1":   {Description: "Shared from the mock", Tracks: []Track{{ID: "tok.demo1", Title: "Test Pattern", Artist: "The Mockingbirds", Album: "Fixtures", Duration: 187}}},
		"nocover": {Tracks: []Track{{ID: "tok.nocover", Title: "No Art", Artist: "Plain Band", Album: "Blank", Duration: 95, NoCover: true}}},
		"album":   {Description: "A whole album", Tracks: albumTracks()},
		"expired": {Status: 410},
	}
	SeedLibrary = []Song{{ID: "song-1", Title: "Test Pattern", Artist: "The Mockingbirds", Album: "Fixtures", Duration: 187}}
	SeedApple   = map[string]AppleTrack{
		"111111111": {Artist: "The Mockingbirds", Title: "Test Pattern", Album: "Fixtures", DurationSec: 187, Year: "2024"}, // in the library
		"222222222": {Artist: "Stub Collective", Title: "Fresh Download", DurationSec: 201, Year: "2025"},                   // downloads
		"333333333": {Artist: "Nobody", Title: "Unfindable", Album: "Void", DurationSec: 150, Year: "2025"},                 // Sockseek finds nothing
	}
	SeedSpotify = map[string]SpotifyTrack{
		"4uLU6hMCjMI75M1A2tKUQC": {Artist: "Stub Collective", Title: "Fresh Download", DurationSec: 201, Year: "2025"},
	}
	SeedBandcamp = map[string]BandcampPage{
		"mockingbirds/track/new-single": {Artist: "The Mockingbirds", Year: "2025", Tracks: []BandcampTrack{{Title: "New Single", DurationSec: 120}}},
		"mockingbirds/album/fixtures": {Artist: "The Mockingbirds", Album: "Fixtures", Year: "2024", Tracks: []BandcampTrack{
			{Title: "Test Pattern", DurationSec: 187},      // in the library
			{Title: "Colour Bars", DurationSec: 95},        // downloads
			{Title: "Unfindable Signal", DurationSec: 142}, // Sockseek finds nothing
		}},
	}
	SeedYouTube = &YouTube{
		Videos: map[string]YouTubeVideo{
			"mockvideo01": {Title: "Stub Collective - Fresh Download (Official Video)", Channel: "Stub Collective", DurationSec: 260},
			"mockvideo03": {Title: "Fresh Download", Channel: "The Mockingbirds - Topic", DurationSec: 200, LabelInfo: "Fixtures"},
			"mockvideo02": {Title: "Test Pattern", Channel: "The Mockingbirds - Topic", DurationSec: 187, LabelInfo: "Fixtures"}, // in the library
		},
		Playlists: map[string]YouTubePlaylist{
			"OLAK5uy_mockalbum": {Title: "Fixtures", Artist: "The Mockingbirds", VideoIDs: []string{"mockvideo02", "mockvideo03"}},
			"PLmockplaylist":    {Title: "Mock Mix", VideoIDs: []string{"mockvideo01", "mockvideo02"}},
		},
	}
)

func albumTracks() []Track {
	var tracks []Track
	for i := 1; i <= 12; i++ {
		tracks = append(tracks, Track{ID: fmt.Sprintf("tok.album%d", i), Title: fmt.Sprintf("Track %d", i), Artist: "The Mockingbirds", Album: "Long Player", Duration: float64(119 + i)})
	}
	return tracks
}

// Seed fills the mock Navidrome with the seed shares and library.
func Seed(nd *Navidrome) {
	for id, s := range SeedShares {
		nd.AddShare(id, s)
	}
	for _, s := range SeedLibrary {
		nd.AddSong(s)
	}
}

var unfindable = regexp.MustCompile(`(?i)unfindable`)

// Connect makes Sockseek downloads land in Navidrome's pending list, so they show up after a
// scan. Songs titled "Unfindable" fail. When writeDir is set, a WAV of the right length is
// written where Sockseek reports it (outputDir is that folder as Sockseek sees it), so
// grabsong's quarantine check has a real file.
func Connect(sk *Sockseek, nd *Navidrome, outputDir, writeDir string) {
	var mu sync.Mutex
	n := 0
	sk.Plan = func(req DownloadRequest) Plan {
		if unfindable.MatchString(req.SongQuery.Title) {
			return Plan{Outcome: "Failed", FailureReason: "NoSearchResults", Polls: 2}
		}
		ext := "flac"
		if writeDir != "" {
			ext = "wav"
		}
		return Plan{Outcome: "Succeeded", Polls: 3, Ext: ext}
	}
	sk.OnDone = func(req DownloadRequest, downloadPath string) {
		q := req.SongQuery
		length := 30
		if q.Length != nil {
			length = *q.Length
		}
		if writeDir != "" {
			rel := strings.TrimPrefix(path.Clean(downloadPath), path.Clean(outputDir)+"/")
			file := filepath.Join(writeDir, filepath.FromSlash(rel))
			os.MkdirAll(filepath.Dir(file), 0o777)
			os.WriteFile(file, WAV(float64(length), 440, 4000), 0o666)
		}
		mu.Lock()
		n++
		id := fmt.Sprintf("dl-%d", n)
		mu.Unlock()
		album := ""
		if q.Album != nil {
			album = *q.Album
		}
		nd.AddPending(Song{ID: id, Title: q.Title, Artist: q.Artist, Album: album, Duration: length})
	}
}
