package youtube

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestSplitTitle(t *testing.T) {
	for _, c := range []struct{ title, channel, artist, song string }{
		{"Rick Astley - Never Gonna Give You Up (Official Video) (4K Remaster)", "Rick Astley", "Rick Astley", "Never Gonna Give You Up"},
		{"Together Forever [4K Remaster]", "RickAstleyVEVO", "RickAstley", "Together Forever"},
		{"C418  - Sweden - Minecraft Volume Alpha", "SMORT", "C418", "Sweden"},
		{"BELLAKEO (Video Oficial) - Peso Pluma, Anitta", "Peso Pluma", "Peso Pluma, Anitta", "BELLAKEO"},
		{"Becky G - Song (Performance Video) ft. X, Y", "Becky G", "Becky G", "Song"},
		{"Artist – Song (Someone Remix)", "Label", "Artist", "Song (Someone Remix)"},
		{"Artist - Song Official Music Video", "Label", "Artist", "Song"},
		{"A-ha - Take On Me (Live)", "a-ha", "A-ha", "Take On Me (Live)"},
		{"A - B (feat. C) [Official Audio]", "A", "A", "B"},
		{"(Official Video)", "Someone", "Someone", "(Official Video)"},
	} {
		if artist, song := splitTitle(c.title, c.channel); artist != c.artist || song != c.song {
			t.Errorf("splitTitle(%q) = %q, %q", c.title, artist, song)
		}
	}
}

const (
	topicPage = `<script>var ytInitialPlayerResponse = {"videoDetails":{"title":"Sweden; {x}","author":"C418 - Topic","lengthSeconds":"215",
"shortDescription":"Provided to YouTube by Label\n\nSweden · C418 · Guest\n\nVolume Alpha\n\n℗ 2011\n\nReleased on: 2011-03-04"}};var meta = 1;</script>`
	videoPage   = `<script>var ytInitialPlayerResponse = {"videoDetails":{"title":"A - B (Official Video)","author":"A","lengthSeconds":"300","shortDescription":""}};</script>`
	audioPage   = `<script>var ytInitialPlayerResponse = {"videoDetails":{"title":"A - B (Official Audio)","author":"A","lengthSeconds":"200","shortDescription":""}};</script>`
	blockedPage = `<script>var ytInitialPlayerResponse = {"playabilityStatus":{"status":"LOGIN_REQUIRED"}};</script>`
)

func TestVideo(t *testing.T) {
	pages := map[string]string{"topic": topicPage, "video": videoPage, "audio": audioPage, "blocked": blockedPage, "gone": blockedPage}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/watch":
			w.Write([]byte(pages[r.URL.Query().Get("v")]))
		case r.URL.Query().Get("url") == "https://www.youtube.com/watch?v=blocked":
			w.Write([]byte(`{"title":"A - B","author_name":"A"}`))
		default:
			http.Error(w, "Bad Request", 400)
		}
	}))
	defer s.Close()
	c := &Client{BaseURL: s.URL}
	cover := func(id string) string { return "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg" }
	for id, want := range map[string]Track{
		"topic":   {Artist: "C418", Title: "Sweden; {x}", Album: "Volume Alpha", Year: "2011", DurationSec: 215},
		"video":   {Artist: "A", Title: "B"},
		"audio":   {Artist: "A", Title: "B", DurationSec: 200},
		"blocked": {Artist: "A", Title: "B"},
	} {
		want.Cover, want.VideoID = cover(id), id
		if got, err := c.Video(context.Background(), id); err != nil || *got != want {
			t.Errorf("%s: got %+v, %v", id, got, err)
		}
	}
	if got, err := c.Video(context.Background(), "gone"); err == nil {
		t.Errorf("gone: %+v", got)
	}
}

func row(title, artists, album, length, kind string) string {
	return fmt.Sprintf(`{"musicResponsiveListItemRenderer":{"playlistItemData":{"videoId":"id"},"x":{"musicVideoType":"%s"},
"flexColumns":[{"musicResponsiveListItemFlexColumnRenderer":{"text":{"runs":[{"text":%q}]}}},
{"musicResponsiveListItemFlexColumnRenderer":{"text":%s}},
{"musicResponsiveListItemFlexColumnRenderer":{"text":{"runs":[{"text":%q}]}}}],
"fixedColumns":[{"musicResponsiveListItemFixedColumnRenderer":{"text":{"runs":[{"text":"%s"}]}}}]}}`,
		kind, title, artists, album, length)
}

func musicPage(header, shelf, rows string) []byte {
	data := `{"a":{"musicResponsiveHeaderRenderer":` + header + `},"b":[{"` + shelf + `":{"contents":[` + rows + `]}}]}`
	data = strings.NewReplacer(`\`, `\\`, `"`, `\x22`, `{`, `\x7b`, `'`, `\x27`, "\n", "").Replace(data)
	return []byte(`<script>initialData.push({path: '\/guide', params: JSON.parse('\x7b\x7d'), data: '\x7b\x7d'});` +
		`initialData.push({path: '\/browse', params: JSON.parse('\x7b\x7d'), data: '` + data + `'});</script>`)
}

func TestParseAlbum(t *testing.T) {
	header := `{"title":{"runs":[{"text":"Things"}]},"subtitle":{"runs":[{"text":"Album"},{"text":" • "},{"text":"2001"}]},
"straplineTextOne":{"runs":[{"text":"Band"}]},"thumbnail":{"musicThumbnailRenderer":{"thumbnail":{"thumbnails":[{"url":"small"},{"url":"big"}]}}}}`
	rows := strings.Join([]string{
		row(`It's "One" (feat. X)`, `{}`, "5M plays", "3:34", musicVideo),
		row("Two – Résumé", `{"runs":[{"text":"Guest"},{"text":" & "},{"text":"Band"}]}`, "5M plays", "1:02:03", labelAudio),
		row("Three - 2011 Remaster", `{"runs":[{"text":"Other"},{"text":", "},{"text":"Guest"}]}`, "", "2:00", labelAudio),
	}, ",")
	got, err := parsePlaylist(musicPage(header, "musicShelfRenderer", rows), true)
	want := &Playlist{Title: "Things", Artist: "Band", Year: "2001", Cover: "big", Tracks: []Track{
		{Artist: "Band", Title: `It's "One"`, Album: "Things", Year: "2001", DurationSec: 214, Cover: "big", VideoID: "id", MusicVideo: true},
		{Artist: "Band", Title: "Two – Résumé", Album: "Things", Year: "2001", DurationSec: 3723, Cover: "big", VideoID: "id"},
		{Artist: "Other", Title: "Three - 2011 Remaster", Album: "Things", Year: "2001", DurationSec: 120, Cover: "big", VideoID: "id"},
	}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestParseAlbumWithoutArtist(t *testing.T) {
	header := `{"title":{"runs":[{"text":"Things"}]}}`
	rows := row("One", `{"runs":[{"text":"A"}]}`, "", "3:34", labelAudio)
	got, err := parsePlaylist(musicPage(header, "musicShelfRenderer", rows), true)
	if err != nil || got.Artist != "A" || got.Tracks[0].Artist != "A" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestParsePlaylist(t *testing.T) {
	header := `{"title":{"runs":[{"text":"Mix"}]},"subtitle":{"runs":[{"text":"Playlist • 2014"}]}}`
	rows := strings.Join([]string{
		row("One", `{"runs":[{"text":"A"},{"text":" & "},{"text":"B"}]}`, "Record", "3:34", labelAudio),
		row("Two", `{"runs":[{"text":"A"}]}`, "", "4:00", musicVideo),
		row("C - Three (Official Video)", `{"runs":[{"text":"Uploader"}]}`, "", "4:00", "MUSIC_VIDEO_TYPE_UGC"),
		row("[Deleted video]", `{}`, "", "", ""),
		`{"continuationItemRenderer":{}}`,
	}, ",")
	got, err := parsePlaylist(musicPage(header, "musicPlaylistShelfRenderer", rows), false)
	cover := coverURL("id")
	want := &Playlist{Title: "Mix", Artist: variousArtists, Truncated: true, Tracks: []Track{
		{Artist: "A", Title: "One", Album: "Record", DurationSec: 214, Cover: cover, VideoID: "id"},
		{Artist: "A", Title: "Two", Cover: cover, VideoID: "id"},
		{Artist: "C", Title: "Three", Cover: cover, VideoID: "id"},
	}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	for _, bad := range [][]byte{nil, []byte("initialData.push({path: '/browse', data: 'x'"), musicPage(header, "musicShelfRenderer", "")} {
		if p, err := parsePlaylist(bad, false); err == nil {
			t.Errorf("parsePlaylist(%q) = %+v", bad, p)
		}
	}
}
