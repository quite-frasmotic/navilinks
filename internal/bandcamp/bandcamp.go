// Package bandcamp reads tracks and albums from Bandcamp's public pages. Every page describes
// itself in schema.org JSON (a ld+json script): title, artist, release date, cover, and for
// albums each track with its length. Compilations name the artist per track.
package bandcamp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// Track is one song. DurationSec is 0 when Bandcamp does not say.
type Track struct {
	Artist      string
	Title       string
	DurationSec int
}

// Release is a track page (one track; Album is empty for a standalone track) or an album page.
type Release struct {
	Artist string // the album artist, e.g. "Various Artists"
	Album  string
	Year   string
	Cover  string
	Tracks []Track
}

// Client fetches pages. In BaseURL, {artist} stands for the artist's subdomain.
type Client struct {
	BaseURL string // https://{artist}.bandcamp.com
}

var (
	linkedData = regexp.MustCompile(`(?s)<script type="application/ld\+json"[^>]*>(.*?)</script>`)
	duration   = regexp.MustCompile(`^PT?(\d+)H(\d+)M(\d+)S$`)
	year       = regexp.MustCompile(`\b\d{4}\b`)
)

const maxPage = 8 << 20

// Release reads artist's page at path ("album/<slug>" or "track/<slug>"). The caller validates both.
func (c *Client) Release(ctx context.Context, artist, path string) (*Release, error) {
	url := strings.ReplaceAll(c.BaseURL, "{artist}", artist) + "/" + path
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	res, err := (&http.Client{CheckRedirect: sameHost}).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Bandcamp answered HTTP %d", res.StatusCode)
	}
	page, err := io.ReadAll(io.LimitReader(res.Body, maxPage))
	if err != nil {
		return nil, err
	}
	return parse(page)
}

// sameHost refuses redirects to other hosts: an artist can point a custom domain anywhere,
// including at addresses on this server's own network.
func sameHost(req *http.Request, via []*http.Request) error {
	if req.URL.Host != via[0].URL.Host {
		return fmt.Errorf("redirects to another host (%s)", req.URL.Host)
	}
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	return nil
}

type named struct {
	Name string `json:"name"`
}

type recording struct {
	Name     string `json:"name"`
	Duration string `json:"duration"`
	ByArtist named  `json:"byArtist"`
}

type document struct {
	recording
	Type          string `json:"@type"`
	DatePublished string `json:"datePublished"`
	Image         string `json:"image"`
	InAlbum       named  `json:"inAlbum"`
	Track         struct {
		Items []struct {
			Item recording `json:"item"`
		} `json:"itemListElement"`
	} `json:"track"`
}

func parse(page []byte) (*Release, error) {
	m := linkedData.FindSubmatch(page)
	if m == nil {
		return nil, errors.New("page has no ld+json (Bandcamp changed it?)")
	}
	var d document
	if err := json.Unmarshal(m[1], &d); err != nil {
		return nil, fmt.Errorf("page data is not valid: %w", err)
	}
	if d.Name == "" {
		return nil, errors.New("page has no title (Bandcamp changed it?)")
	}

	release := &Release{Artist: d.ByArtist.Name, Year: year.FindString(d.DatePublished), Cover: d.Image}
	switch d.Type {
	case "MusicRecording":
		release.Album = d.InAlbum.Name
		release.Tracks = []Track{d.track(release.Artist)}
	case "MusicAlbum":
		release.Album = d.Name
		for _, t := range d.Track.Items {
			release.Tracks = append(release.Tracks, t.Item.track(release.Artist))
		}
	default:
		return nil, fmt.Errorf("page is a %q, not a track or album", d.Type)
	}
	return release, nil
}

func (r recording) track(albumArtist string) Track {
	artist := r.ByArtist.Name
	if artist == "" {
		artist = albumArtist
	}
	return Track{Artist: artist, Title: r.Name, DurationSec: seconds(r.Duration)}
}

// seconds parses Bandcamp's durations, "P00H03M35S" (ISO 8601 without the T).
func seconds(s string) int {
	m := duration.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	total := 0
	for _, part := range m[1:] {
		n, _ := strconv.Atoi(part)
		total = total*60 + n
	}
	return total
}
