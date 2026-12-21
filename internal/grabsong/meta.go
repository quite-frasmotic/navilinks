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

	"github.com/quite-frasmotic/navilinks/internal/bandcamp"
	"github.com/quite-frasmotic/navilinks/internal/spotgo"
	"github.com/quite-frasmotic/navilinks/internal/youtube"
)

// Meta is what grabsong knows about a song, or about an album (Title is then its name).
type Meta struct {
	Artist      string `json:"artist"`
	Title       string `json:"title"`
	Album       string `json:"album"`
	DurationSec int    `json:"durationSec"`
	Year        string `json:"year"`
	Cover       string `json:"cover"`

	VideoID    string `json:"videoId,omitempty"`    // on YouTube; downloaded when Soulseek lacks the song
	MusicVideo bool   `json:"musicVideo,omitempty"` // that video may differ from the song on the album
}

func (s *Server) resolveMeta(ctx context.Context, link Link) (*Meta, error) {
	switch link.Source {
	case "apple":
		return s.resolveApple(ctx, link)
	case "bandcamp":
		return s.resolveBandcampTrack(ctx, link)
	case "youtube":
		return s.resolveYouTube(ctx, link)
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

// bandcampRelease reads the link's Bandcamp page.
func (s *Server) bandcampRelease(ctx context.Context, link Link) (*bandcamp.Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	artist, page, _ := strings.Cut(link.ID, "/")
	release, err := (&bandcamp.Client{BaseURL: s.cfg.BandcampURL}).Release(ctx, artist, page)
	if err != nil {
		return nil, userErr("Bandcamp lookup failed", err)
	}
	return release, nil
}

func (s *Server) resolveBandcampTrack(ctx context.Context, link Link) (*Meta, error) {
	release, err := s.bandcampRelease(ctx, link)
	if err != nil {
		return nil, err
	}
	if len(release.Tracks) != 1 {
		return nil, userErr("Bandcamp lookup failed", "not a track page")
	}
	return trackMeta(release, release.Tracks[0]), nil
}

// resolveAlbum returns an album or playlist and its tracks. Its length is that of all tracks, or
// 0 when some are unknown.
func (s *Server) resolveAlbum(ctx context.Context, link Link) (*Meta, []AlbumTrack, error) {
	resolve := s.resolveBandcampAlbum
	if link.Source == "youtube" {
		resolve = s.resolveYouTubePlaylist
	}
	album, tracks, err := resolve(ctx, link)
	if err != nil {
		return nil, nil, err
	}
	for _, t := range tracks {
		if t.Meta.DurationSec == 0 {
			album.DurationSec = 0
			break
		}
		album.DurationSec += t.Meta.DurationSec
	}
	return album, tracks, nil
}

func (s *Server) resolveBandcampAlbum(ctx context.Context, link Link) (*Meta, []AlbumTrack, error) {
	release, err := s.bandcampRelease(ctx, link)
	if err != nil {
		return nil, nil, err
	}
	if len(release.Tracks) == 0 {
		return nil, nil, userErr("This album has no tracks")
	}
	if len(release.Tracks) > maxAlbumTracks {
		return nil, nil, userErr(fmt.Sprintf("This album has more than %d tracks", maxAlbumTracks))
	}
	var tracks []AlbumTrack
	for _, t := range release.Tracks {
		tracks = append(tracks, AlbumTrack{Meta: trackMeta(release, t)})
	}
	return &Meta{Artist: release.Artist, Title: release.Album, Year: release.Year, Cover: release.Cover}, tracks, nil
}

const youtubeTimeout = 20 * time.Second

func (s *Server) youtube() *youtube.Client {
	return &youtube.Client{BaseURL: s.cfg.YouTubeURL, MusicURL: s.cfg.YouTubeMusicURL}
}

func (s *Server) resolveYouTube(ctx context.Context, link Link) (*Meta, error) {
	ctx, cancel := context.WithTimeout(ctx, youtubeTimeout)
	defer cancel()
	t, err := s.youtube().Video(ctx, link.ID)
	if err != nil {
		return nil, userErr("YouTube lookup failed", err)
	}
	return youtubeMeta(*t), nil
}

func (s *Server) resolveYouTubePlaylist(ctx context.Context, link Link) (*Meta, []AlbumTrack, error) {
	ctx, cancel := context.WithTimeout(ctx, youtubeTimeout)
	defer cancel()
	p, err := s.youtube().Playlist(ctx, link.ID)
	if err != nil {
		return nil, nil, userErr("YouTube lookup failed", err)
	}
	if p.Truncated || len(p.Tracks) > maxAlbumTracks {
		return nil, nil, userErr(fmt.Sprintf("This playlist has more than %d tracks", maxAlbumTracks))
	}
	var tracks []AlbumTrack
	for _, t := range p.Tracks {
		tracks = append(tracks, AlbumTrack{Meta: youtubeMeta(t)})
	}
	return &Meta{Artist: p.Artist, Title: p.Title, Year: p.Year, Cover: p.Cover}, tracks, nil
}

func youtubeMeta(t youtube.Track) *Meta {
	return &Meta{Artist: t.Artist, Title: t.Title, Album: t.Album, DurationSec: t.DurationSec, Year: t.Year, Cover: t.Cover,
		VideoID: t.VideoID, MusicVideo: t.MusicVideo}
}

func trackMeta(release *bandcamp.Release, t bandcamp.Track) *Meta {
	return &Meta{Artist: t.Artist, Title: t.Title, Album: release.Album, DurationSec: t.DurationSec,
		Year: release.Year, Cover: release.Cover}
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
