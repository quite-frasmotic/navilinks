// Package spotgo looks up Spotify tracks without an API key. It reads the public embed page
// (open.spotify.com/embed/track/<id>), whose __NEXT_DATA__ JSON holds the title, artists, release
// date, duration and cover. The embed page has no album name. This is an
// unofficial interface that Spotify can change without notice.
package spotgo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
)

// Meta is what the embed page tells about a track.
type Meta struct {
	Artist      string // the first artist
	Artists     []string
	Title       string
	DurationSec int
	Year        string
	Cover       string // the largest cover image
}

// Client fetches track metadata from the embed page under BaseURL.
type Client struct {
	BaseURL string // https://open.spotify.com
	HTTP    *http.Client
}

var (
	idRE       = regexp.MustCompile(`^[A-Za-z0-9]{22}$`)
	nextDataRE = regexp.MustCompile(`(?s)<script id="__NEXT_DATA__"[^>]*>(.*?)</script>`)
)

type entity struct {
	Title   string `json:"title"`
	Name    string `json:"name"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
	ReleaseDate struct {
		ISO string `json:"isoString"`
	} `json:"releaseDate"`
	Duration       float64 `json:"duration"` // milliseconds
	VisualIdentity struct {
		Image []struct {
			URL      string `json:"url"`
			MaxWidth int    `json:"maxWidth"`
		} `json:"image"`
	} `json:"visualIdentity"`
}

// Track returns the metadata for a track ID. A failed fetch is retried once.
func (c *Client) Track(ctx context.Context, id string) (*Meta, error) {
	if !idRE.MatchString(id) {
		return nil, errors.New("invalid track ID")
	}
	meta, err := c.fetch(ctx, id)
	if err != nil && ctx.Err() == nil {
		meta, err = c.fetch(ctx, id)
	}
	return meta, err
}

func (c *Client) fetch(ctx context.Context, id string) (*Meta, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.BaseURL+"/embed/track/"+id, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0")
	req.Header.Set("Accept-Language", "en")
	res, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("Spotify answered HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return parse(body)
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func parse(page []byte) (*Meta, error) {
	m := nextDataRE.FindSubmatch(page)
	if m == nil {
		return nil, errors.New("embed page has no __NEXT_DATA__ (Spotify changed it?)")
	}
	var data struct {
		Props struct {
			PageProps struct {
				State struct {
					Data struct {
						Entity entity `json:"entity"`
					} `json:"data"`
				} `json:"state"`
			} `json:"pageProps"`
		} `json:"props"`
	}
	if err := json.Unmarshal(m[1], &data); err != nil {
		return nil, fmt.Errorf("embed data is not JSON: %w", err)
	}
	e := data.Props.PageProps.State.Data.Entity
	title := e.Title
	if title == "" {
		title = e.Name
	}
	if title == "" {
		return nil, errors.New("embed page has no track (Spotify changed it?)")
	}
	artists := []string{}
	for _, a := range e.Artists {
		if a.Name != "" {
			artists = append(artists, a.Name)
		}
	}
	artist := ""
	if len(artists) > 0 {
		artist = artists[0]
	}
	images := e.VisualIdentity.Image
	sort.SliceStable(images, func(i, j int) bool { return images[i].MaxWidth > images[j].MaxWidth })
	cover := ""
	if len(images) > 0 {
		cover = images[0].URL
	}
	year := ""
	if len(e.ReleaseDate.ISO) >= 4 {
		year = e.ReleaseDate.ISO[:4]
	}
	return &Meta{
		Artist: artist, Artists: artists, Title: title,
		DurationSec: int(math.Round(e.Duration / 1000)),
		Year:        year, Cover: cover,
	}, nil
}
