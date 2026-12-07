package grabsong

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/quite-frasmotic/navilinks/internal/spotgo"
)

// Meta is what grabsong knows about a song from Apple or Spotify.
type Meta struct {
	Artist      string `json:"artist"`
	Title       string `json:"title"`
	Album       string `json:"album"`
	DurationSec int    `json:"durationSec"`
	Year        string `json:"year"`
	Cover       string `json:"cover"`
}

func (s *Server) resolveMeta(ctx context.Context, link Link) (*Meta, error) {
	if link.Source == "apple" {
		return s.resolveApple(ctx, link)
	}
	return s.resolveSpotify(ctx, link)
}

var artworkSize = regexp.MustCompile(`\d+x\d+bb`)

// resolveApple uses the iTunes Lookup API for the link's storefront.
func (s *Server) resolveApple(ctx context.Context, link Link) (*Meta, error) {
	q := url.Values{"id": {link.ID}, "country": {link.CC}}
	res, err := getWithTimeout(ctx, s.cfg.AppleLookupURL+"?"+q.Encode(), 8*time.Second)
	if err != nil {
		return nil, userErr("Could not reach Apple Music", err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, userErr("Apple Music lookup failed", fmt.Sprintf("HTTP %d", res.StatusCode))
	}
	var data struct {
		Results []struct {
			TrackID         int64  `json:"trackId"`
			ArtistName      string `json:"artistName"`
			TrackName       string `json:"trackName"`
			CollectionName  string `json:"collectionName"`
			TrackTimeMillis int64  `json:"trackTimeMillis"`
			ReleaseDate     string `json:"releaseDate"`
			ArtworkURL100   string `json:"artworkUrl100"`
		} `json:"results"`
	}
	if err := json.NewDecoder(res.Body).Decode(&data); err != nil {
		return nil, fmt.Errorf("apple lookup: %w", err)
	}
	for _, t := range data.Results {
		if fmt.Sprint(t.TrackID) != link.ID {
			continue
		}
		cover := t.ArtworkURL100
		if loc := artworkSize.FindStringIndex(cover); loc != nil {
			cover = cover[:loc[0]] + "600x600bb" + cover[loc[1]:] // upscale the 100x100 artwork
		}
		return &Meta{
			Artist:      t.ArtistName,
			Title:       t.TrackName,
			Album:       t.CollectionName,
			DurationSec: int(math.Round(float64(t.TrackTimeMillis) / 1000)),
			Year:        prefix(t.ReleaseDate, 4),
			Cover:       cover,
		}, nil
	}
	return nil, userErr(fmt.Sprintf("Song not found in the %s Apple Music storefront", strings.ToUpper(link.CC)))
}

// resolveSpotify reads Spotify's public embed page (unofficial, no API key). It has no album name.
func (s *Server) resolveSpotify(ctx context.Context, link Link) (*Meta, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	t, err := (&spotgo.Client{BaseURL: s.cfg.SpotifyURL}).Track(ctx, link.ID)
	if err != nil {
		return nil, userErr("Spotify lookup failed", err.Error())
	}
	return &Meta{Artist: t.Artist, Title: t.Title, DurationSec: t.DurationSec, Year: t.Year, Cover: t.Cover}, nil
}

func getWithTimeout(ctx context.Context, u string, timeout time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	res.Body = &cancelOnClose{res.Body, cancel}
	return res, nil
}

// cancelOnClose releases the request's timeout when the body is closed.
type cancelOnClose struct {
	body   io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Read(p []byte) (int, error) { return c.body.Read(p) }
func (c *cancelOnClose) Close() error {
	c.cancel()
	return c.body.Close()
}

func prefix(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
