package grabsong

import (
	"context"
	"fmt"
	"log"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	unorm "golang.org/x/text/unicode/norm"
)

// Song is a song in the Navidrome library.
type Song struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	AlbumID  string  `json:"albumId"`
	Duration float64 `json:"duration"`
}

// findInLibrary returns the library song that matches meta best, or nil. When album is set, only
// songs on that album count.
// Titles are compared without "(feat. X)", "[Remix]" and " - 2011 Remaster" style suffixes,
// artists by shared words, and durations within DURATION_TOLERANCE_S.
func (s *Server) findInLibrary(ctx context.Context, meta *Meta, album string) (*Song, error) {
	var res struct {
		SearchResult3 struct {
			Song []Song `json:"song"`
		} `json:"searchResult3"`
	}
	params := url.Values{"query": {meta.Title}, "songCount": {"50"}, "artistCount": {"0"}, "albumCount": {"0"}}
	if err := s.navidrome.Call(ctx, "search3", params, &res); err != nil {
		return nil, navidromeErr(err)
	}

	want := baseTitle(meta.Title)
	var best *Song
	bestDiff := math.Inf(1)
	for _, song := range res.SearchResult3.Song {
		if baseTitle(song.Title) != want || !artistMatches(meta.Artist, song.Artist) {
			continue
		}
		if album != "" && !sameAlbum(song.Album, album) {
			continue
		}
		diff := 0.0
		if meta.DurationSec > 0 && song.Duration > 0 {
			diff = math.Abs(float64(meta.DurationSec) - song.Duration)
			if diff > float64(s.cfg.DurationTolerance) {
				continue
			}
		}
		if diff < bestDiff {
			best, bestDiff = &song, diff
		}
	}
	return best, nil
}

// createShare shares the songs and returns the share ID and its public URL. The URL is built
// here because the one Navidrome returns uses the (internal) request host.
func (s *Server) createShare(ctx context.Context, songIDs []string) (id, shareURL string, err error) {
	var res struct {
		Shares struct {
			Share []struct {
				ID string `json:"id"`
			} `json:"share"`
		} `json:"shares"`
	}
	if err := s.navidrome.Call(ctx, "createShare", url.Values{"id": songIDs}, &res); err != nil {
		return "", "", navidromeErr(err)
	}
	if len(res.Shares.Share) == 0 || res.Shares.Share[0].ID == "" {
		return "", "", userErr("Navidrome did not return a share")
	}
	id = res.Shares.Share[0].ID
	return id, s.cfg.NavidromePublicURL + "/share/" + id, nil
}

// waitForLibrary asks Navidrome to scan (once a minute) until every wanted song shows up or
// SCAN_TIMEOUT_S passes. album is as in findInLibrary. The result has a nil for each song that did not appear.
func (s *Server) waitForLibrary(ctx context.Context, key string, wanted []*Meta, album string) ([]*Song, error) {
	songs := make([]*Song, len(wanted))
	deadline := time.Now().Add(s.cfg.ScanTimeout)
	var nextScan time.Time
	for time.Now().Before(deadline) {
		if time.Now().After(nextScan) {
			go s.startScan(ctx, key)
			nextScan = time.Now().Add(time.Minute)
		}
		time.Sleep(s.cfg.ScanPoll)
		if err := s.findMissing(ctx, wanted, album, songs); err != nil {
			return nil, err
		}
		if !slices.Contains(songs, nil) {
			break
		}
	}
	return songs, nil
}

func (s *Server) startScan(ctx context.Context, key string) {
	if err := s.navidrome.Call(ctx, "startScan", nil, nil); err != nil {
		log.Printf("[%s] startScan: %v", key, err)
	}
}

// findMissing looks up the wanted songs that are still nil in songs.
func (s *Server) findMissing(ctx context.Context, wanted []*Meta, album string, songs []*Song) error {
	for i, meta := range wanted {
		if songs[i] != nil {
			continue
		}
		song, err := s.findInLibrary(ctx, meta, album)
		if err != nil {
			return err
		}
		songs[i] = song
	}
	return nil
}

func (s *Server) scanTimeoutMessage() string {
	return fmt.Sprintf("Downloaded, but it did not appear in Navidrome within %d s", int(math.Round(s.cfg.ScanTimeout.Seconds())))
}

// ------------------------------------------------------------- matching

var (
	nonAlnum      = regexp.MustCompile(`[^a-z0-9]+`)
	bracketed     = regexp.MustCompile(`[(\[].*?[)\]]`)
	dashedSuffix  = regexp.MustCompile(`\s[-\x{2013}\x{2014}]\s.*$`)
	combiningMark = regexp.MustCompile(`[\x{0300}-\x{036f}]`)
)

// norm lowercases, removes accents, spells "&" as "and" and keeps only letters and digits.
// Accents are removed by decomposing (NFD: "é" becomes "e" + U+0301) and dropping the marks.
func norm(s string) string {
	s = combiningMark.ReplaceAllString(unorm.NFD.String(s), "")
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, "&", " and ")
	return strings.TrimSpace(nonAlnum.ReplaceAllString(s, " "))
}

// baseTitle is the normalised title without bracketed parts and " - ..." suffixes.
func baseTitle(s string) string {
	return norm(dashedSuffix.ReplaceAllString(bracketed.ReplaceAllString(s, " "), ""))
}

// artistMatches reports whether at least half the words of the shorter artist name appear in
// the other ("Beyoncé" matches "Beyoncé & Jay-Z").
func artistMatches(a, b string) bool {
	wa, wb := words(norm(a)), words(norm(b))
	if len(wa) == 0 || len(wb) == 0 {
		return false
	}
	shared := 0
	for w := range wa {
		if wb[w] {
			shared++
		}
	}
	return float64(shared)/float64(min(len(wa), len(wb))) >= 0.5
}

func words(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(s) {
		set[w] = true
	}
	return set
}
