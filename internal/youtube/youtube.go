// Package youtube reads songs, albums and playlists from YouTube's public pages, without an
// API key. This is an unofficial interface that YouTube can change without notice.
package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Track is the song in a video. Album and Year are known only for the uploads YouTube makes
// from record labels' deliveries ("Artist - Topic" channels). DurationSec is 0 when the video
// may be longer or shorter than the song, as music videos are.
type Track struct {
	Artist      string
	Title       string
	Album       string
	Year        string
	DurationSec int
	Cover       string
	VideoID     string
	MusicVideo  bool // on albums: VideoID is not the song itself but a video of it
}

// Playlist is a playlist or an album from YouTube Music.
type Playlist struct {
	Title     string
	Artist    string // "Various Artists" when a playlist's tracks have different ones
	Year      string // albums only
	Cover     string
	Truncated bool // the page lists only the first 100 tracks of a longer playlist
	Tracks    []Track
}

const (
	albumPrefix    = "OLAK5uy_"
	browsePrefix   = "MPREb_"
	variousArtists = "Various Artists"
	maxPage        = 16 << 20
)

// Client fetches pages under its base URLs.
type Client struct {
	BaseURL  string // https://www.youtube.com
	MusicURL string // https://music.youtube.com
}

// Video looks up a video. YouTube sometimes hides the details from servers ("confirm you're not
// a bot"); the oEmbed API, which knows only title and channel, is used then.
func (c *Client) Video(ctx context.Context, id string) (*Track, error) {
	page, err := c.get(ctx, c.BaseURL+"/watch?v="+url.QueryEscape(id))
	if err != nil {
		return nil, err
	}
	if v := parseVideo(page); v.Title != "" {
		return v.track(id), nil
	}
	v, err := c.oEmbed(ctx, id)
	if err != nil {
		return nil, err
	}
	return v.track(id), nil
}

func (c *Client) oEmbed(ctx context.Context, id string) (video, error) {
	query := url.Values{"format": {"json"}, "url": {"https://www.youtube.com/watch?v=" + id}}
	body, err := c.get(ctx, c.BaseURL+"/oembed?"+query.Encode())
	if err != nil {
		return video{}, err
	}
	var data struct {
		Title  string `json:"title"`
		Author string `json:"author_name"`
	}
	if err := json.Unmarshal(body, &data); err != nil || data.Title == "" {
		return video{}, errors.New("oEmbed answer has no title")
	}
	return video{Title: data.Title, Channel: data.Author}, nil
}

// Playlist looks up a playlist by its list ID, or an album also by its browse ID (MPREb_...).
//
// It reads YouTube Music's page: on albums, YouTube's own replaces songs with music videos and
// other people's uploads, under their titles and lengths.
func (c *Client) Playlist(ctx context.Context, id string) (*Playlist, error) {
	path := "/playlist?list="
	if strings.HasPrefix(id, browsePrefix) {
		path = "/browse/"
	}
	page, err := c.get(ctx, c.MusicURL+path+url.QueryEscape(id))
	if err != nil {
		return nil, err
	}
	return parsePlaylist(page, strings.HasPrefix(id, albumPrefix) || strings.HasPrefix(id, browsePrefix))
}

// Songs searches YouTube Music and returns the songs, not videos, with artist, title and video ID.
func (c *Client) Songs(ctx context.Context, query string) ([]Track, error) {
	page, err := c.get(ctx, c.MusicURL+"/search?q="+url.QueryEscape(query))
	if err != nil {
		return nil, err
	}
	data, err := musicData(page, "search")
	if err != nil {
		return nil, err
	}
	var songs []Track
	collect(data, "musicResponsiveListItemRenderer", func(node any) {
		var row playlistRow
		convert(node, &row)
		if videoType(node) == labelAudio && row.Item.VideoID != "" {
			artist := strings.TrimPrefix(row.column(1).String(), "Song • ")
			songs = append(songs, Track{Artist: artist, Title: withoutGuests(row.column(0).String()), VideoID: row.Item.VideoID})
		}
	})
	return songs, nil
}

func (c *Client) get(ctx context.Context, pageURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", pageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0")
	req.Header.Set("Accept-Language", "en")
	req.Header.Set("Cookie", "SOCS=CAI") // no cookie consent page in the EU
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("YouTube answered HTTP %d", res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, maxPage))
}

// ------------------------------------------------------------- videos

// video is what YouTube says about a video, before the song is worked out from it.
type video struct {
	Title       string
	Channel     string
	Description string
	Seconds     int
}

// parseVideo returns an empty video when the page has no details.
func parseVideo(page []byte) video {
	var data struct {
		Details struct {
			Title       string `json:"title"`
			Author      string `json:"author"`
			Description string `json:"shortDescription"`
			Seconds     string `json:"lengthSeconds"`
		} `json:"videoDetails"`
	}
	if embedded(page, "ytInitialPlayerResponse", &data) != nil {
		return video{}
	}
	d := data.Details
	seconds, _ := strconv.Atoi(d.Seconds)
	return video{Title: d.Title, Channel: d.Author, Description: d.Description, Seconds: seconds}
}

const topicSuffix = " - Topic"

func coverURL(id string) string { return "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg" }

func (v video) track(id string) *Track {
	t := &Track{Cover: coverURL(id), VideoID: id}
	if artist, isTopic := strings.CutSuffix(v.Channel, topicSuffix); isTopic {
		t.Artist, t.Title, t.DurationSec = artist, withoutGuests(v.Title), v.Seconds
		t.addLabelInfo(v.Description)
		return t
	}
	t.Artist, t.Title = splitTitle(v.Title, v.Channel)
	if audioOnly.MatchString(v.Title) {
		t.DurationSec = v.Seconds
	}
	return t
}

var releasedOn = regexp.MustCompile(`(?m)^Released on: (\d{4})`)

// addLabelInfo reads the description of a label's upload:
//
//	Provided to YouTube by <label>
//
//	<title> · <artist> · <other artists>
//
//	<album>
func (t *Track) addLabelInfo(description string) {
	paragraphs := strings.Split(description, "\n\n")
	if len(paragraphs) < 3 || !strings.HasPrefix(paragraphs[0], "Provided to YouTube by") {
		return
	}
	if names := strings.Split(paragraphs[1], " · "); len(names) > 1 {
		t.Artist = names[1]
	}
	t.Album = paragraphs[2]
	if m := releasedOn.FindStringSubmatch(description); m != nil {
		t.Year = m[1]
	}
}

var (
	audioOnly = regexp.MustCompile(`(?i)[(\[][^)\]]*\b(audio|lyrics?)\b[^)\]]*[)\]]`)
	// "(Official Video)", "[4K Remaster]", ... but not "(Remix)" or "(Live)".
	videoNote = regexp.MustCompile(`(?i)\s*[(\[][^)\]]*\b(official|oficial|video|audio|lyrics?|visuali[sz]er|remaster(ed)?|m/?v|4k|hd|hq)\b[^)\]]*[)\]]`)
	bareNote  = regexp.MustCompile(`(?i)\s+official\s+(music\s+|lyrics?\s+)?(video|audio|visuali[sz]er)\s*$`)
	featuring = regexp.MustCompile(`(?i)\s+(ft|feat)\.?\s.*$`)
	dash      = regexp.MustCompile(`\s+[-\x{2013}\x{2014}]\s+`)
)

// splitTitle works out the song from a title such as "Artist - Song (Official Video) ft. X".
// Without a dash the channel is taken as the artist.
func splitTitle(title, channel string) (artist, song string) {
	clean := bareNote.ReplaceAllString(videoNote.ReplaceAllString(title, ""), "")
	parts := dash.Split(strings.TrimSpace(clean), -1)
	artist, song = strings.TrimSuffix(channel, "VEVO"), parts[0]
	if len(parts) > 1 { // what follows a second dash is the album or a slogan
		artist, song = parts[0], parts[1]
		if containsFold(song, channel) && !containsFold(artist, channel) {
			artist, song = song, artist // "Song - Artist"
		}
	}
	song = withoutGuests(featuring.ReplaceAllString(song, ""))
	if song == "" {
		song = title
	}
	return strings.TrimSpace(artist), song
}

var guests = regexp.MustCompile(`(?i)\s*[(\[](ft|feat|featuring)\b[^)\]]*[)\]]`)

// withoutGuests removes "(feat. X)", which files on Soulseek often lack.
func withoutGuests(title string) string {
	return strings.TrimSpace(guests.ReplaceAllString(title, ""))
}

func containsFold(s, part string) bool {
	return part != "" && strings.Contains(strings.ToLower(s), strings.ToLower(part))
}

// ------------------------------------------------------------- playlists

// runs is a text in pieces: names of artists are separate from the ", " and " & " between them.
type runs struct {
	Runs []struct {
		Text string `json:"text"`
	} `json:"runs"`
}

func (r runs) String() string {
	var b strings.Builder
	for _, run := range r.Runs {
		b.WriteString(run.Text)
	}
	return b.String()
}

type playlistHeader struct {
	Title     runs `json:"title"`
	Subtitle  runs `json:"subtitle"`         // "Album • 2001"
	Artist    runs `json:"straplineTextOne"` // albums only
	Thumbnail struct {
		Renderer struct {
			Thumbnail struct {
				Thumbnails []struct {
					URL string `json:"url"`
				} `json:"thumbnails"` // smallest first
			} `json:"thumbnail"`
		} `json:"musicThumbnailRenderer"`
	} `json:"thumbnail"`
}

func (h playlistHeader) cover() string {
	images := h.Thumbnail.Renderer.Thumbnail.Thumbnails
	if len(images) == 0 {
		return ""
	}
	return images[len(images)-1].URL
}

// playlistRow is a track. Its columns are title, artists (empty on albums by one artist) and
// album (on albums: the number of plays), then the length.
type playlistRow struct {
	Columns []struct {
		Column struct {
			Text runs `json:"text"`
		} `json:"musicResponsiveListItemFlexColumnRenderer"`
	} `json:"flexColumns"`
	FixedColumns []struct {
		Column struct {
			Text runs `json:"text"`
		} `json:"musicResponsiveListItemFixedColumnRenderer"`
	} `json:"fixedColumns"`
	Item struct {
		VideoID string `json:"videoId"`
	} `json:"playlistItemData"`
}

func (r playlistRow) column(i int) runs {
	if i >= len(r.Columns) {
		return runs{}
	}
	return r.Columns[i].Column.Text
}

func (r playlistRow) seconds() int {
	if len(r.FixedColumns) == 0 {
		return 0
	}
	return clockSeconds(r.FixedColumns[0].Column.Text.String())
}

var releaseYear = regexp.MustCompile(`\b\d{4}$`)

func parsePlaylist(page []byte, isAlbum bool) (*Playlist, error) {
	data, err := musicData(page, "browse")
	if err != nil {
		return nil, err
	}
	var header playlistHeader
	collect(data, "musicResponsiveHeaderRenderer", func(node any) { convert(node, &header) })
	p := &Playlist{Title: header.Title.String(), Artist: header.Artist.String(), Cover: header.cover()}
	if isAlbum {
		p.Year = releaseYear.FindString(header.Subtitle.String())
	}
	for _, shelf := range []string{"musicShelfRenderer", "musicPlaylistShelfRenderer"} {
		collect(data, shelf, func(node any) { p.addTracks(node, isAlbum) })
	}
	if p.Title == "" || len(p.Tracks) == 0 {
		return nil, errors.New("playlist page has no title or tracks (private, or YouTube changed it?)")
	}
	if p.Artist == "" {
		p.Artist = commonArtist(p.Tracks)
	}
	return p, nil
}

func (p *Playlist) addTracks(shelf any, isAlbum bool) {
	collect(shelf, "continuationItemRenderer", func(any) { p.Truncated = true })
	collect(shelf, "musicResponsiveListItemRenderer", func(node any) {
		var row playlistRow
		convert(node, &row)
		track := row.playlistTrack(videoType(node))
		if isAlbum {
			track = row.albumTrack(p)
			track.MusicVideo = videoType(node) != labelAudio
		}
		if track.Title != "" && track.Artist != "" { // deleted videos have no artist
			p.Tracks = append(p.Tracks, track)
		}
	})
}

// albumTrack names the album's artist when they take part, as files are usually tagged that way,
// and else the first artist. The length is that of the song, even if YouTube plays a music video.
func (r playlistRow) albumTrack(album *Playlist) Track {
	artist := album.Artist
	names := r.column(1)
	if len(names.Runs) > 0 && (artist == "" || !strings.Contains(names.String(), artist)) {
		artist = names.Runs[0].Text
	}
	return Track{Artist: artist, Title: withoutGuests(r.column(0).String()), Album: album.Title,
		Year: album.Year, DurationSec: r.seconds(), Cover: album.Cover, VideoID: r.Item.VideoID}
}

const (
	labelAudio = "MUSIC_VIDEO_TYPE_ATV"
	musicVideo = "MUSIC_VIDEO_TYPE_OMV"
)

func videoType(row any) (kind string) {
	collect(row, "musicVideoType", func(node any) { kind, _ = node.(string) })
	return kind
}

func (r playlistRow) playlistTrack(kind string) Track {
	title, artists := r.column(0).String(), r.column(1)
	if kind != labelAudio && kind != musicVideo { // somebody's upload
		return *video{Title: title, Channel: artists.String(), Seconds: r.seconds()}.track(r.Item.VideoID)
	}
	t := Track{Title: withoutGuests(title), Album: r.column(2).String(), Cover: coverURL(r.Item.VideoID),
		VideoID: r.Item.VideoID}
	if len(artists.Runs) > 0 {
		t.Artist = artists.Runs[0].Text
	}
	if kind == labelAudio {
		t.DurationSec = r.seconds()
	}
	return t
}

// clockSeconds parses "3:34" and "1:02:03".
func clockSeconds(s string) int {
	total := 0
	for _, part := range strings.Split(s, ":") {
		n, _ := strconv.Atoi(part)
		total = total*60 + n
	}
	return total
}

func commonArtist(tracks []Track) string {
	for _, t := range tracks {
		if t.Artist != tracks[0].Artist {
			return variousArtists
		}
	}
	return tracks[0].Artist
}

// ------------------------------------------------------------- page data

// embedded decodes the JSON object that the page's script assigns to name.
func embedded(page []byte, name string, out any) error {
	assignment := regexp.MustCompile(`\b` + name + `\s*=\s*\{`).FindIndex(page)
	if assignment == nil {
		return fmt.Errorf("page has no %s (YouTube changed it?)", name)
	}
	return json.NewDecoder(bytes.NewReader(page[assignment[1]-1:])).Decode(out)
}

var (
	pageData = regexp.MustCompile(`initialData\.push\(\{path: '(?:\\/|\\x2f|/)(browse|search)',.*?data: '((?:[^'\\]|\\.)*)'`)
	jsEscape = regexp.MustCompile(`\\(?:x[0-9a-fA-F]{2}|.)`)
)

// musicData decodes the JSON that a YouTube Music page holds in a JavaScript string. kind is
// "browse" or "search".
func musicData(page []byte, kind string) (data any, err error) {
	literal := pageData.FindSubmatch(page)
	if literal == nil || string(literal[1]) != kind {
		return nil, fmt.Errorf("page has no %s data (YouTube changed it?)", kind)
	}
	decoded := jsEscape.ReplaceAllFunc(literal[2], func(escape []byte) []byte {
		if escape[1] == 'x' {
			code, _ := strconv.ParseUint(string(escape[2:]), 16, 8)
			return []byte(string(rune(code)))
		}
		return escape[1:]
	})
	err = json.Unmarshal(decoded, &data)
	return data, err
}

// collect calls found for every value stored under key. Lists keep their order.
func collect(node any, key string, found func(any)) {
	switch n := node.(type) {
	case []any:
		for _, child := range n {
			collect(child, key, found)
		}
	case map[string]any:
		for name, child := range n {
			if name == key {
				found(child)
			} else {
				collect(child, key, found)
			}
		}
	}
}

// convert fills out from decoded JSON, leaving out what does not fit.
func convert(node, out any) {
	encoded, _ := json.Marshal(node)
	_ = json.Unmarshal(encoded, out)
}
