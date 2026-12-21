package bandcamp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const albumPage = `<html><script type="application/ld+json">{"@type":"MusicAlbum","name":"Swim",
"byArtist":{"name":"Various Artists"},"datePublished":"27 Jan 2009 00:00:00 GMT","image":"https://f4.bcbits.com/img/a1_10.jpg",
"track":{"numberOfItems":2,"itemListElement":[
{"position":1,"item":{"@type":"MusicRecording","name":"Chrome","duration":"P00H03M20S","byArtist":{"name":"Michna"}}},
{"position":2,"item":{"@type":"MusicRecording","name":"Long One","duration":"P01H00M05S"}}]}}</script></html>`

const trackPage = `<script type="application/ld+json">{"@type":"MusicRecording","name":"Sweden","duration":"P00H03M35S",
"byArtist":{"name":"C418"},"inAlbum":{"name":"Volume Alpha"},"datePublished":"04 Mar 2011 00:00:00 GMT"}</script>`

func TestParse(t *testing.T) {
	for page, want := range map[string]*Release{
		albumPage: {Artist: "Various Artists", Album: "Swim", Year: "2009", Cover: "https://f4.bcbits.com/img/a1_10.jpg",
			Tracks: []Track{{"Michna", "Chrome", 200}, {"Various Artists", "Long One", 3605}}},
		trackPage: {Artist: "C418", Album: "Volume Alpha", Year: "2011", Tracks: []Track{{"C418", "Sweden", 215}}},
	} {
		got, err := parse([]byte(page))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, %v; want %+v", got, err, want)
		}
	}
	for _, bad := range []string{"", `<script type="application/ld+json">{</script>`,
		`<script type="application/ld+json">{"@type":"MusicGroup","name":"x"}</script>`} {
		if r, err := parse([]byte(bad)); err == nil {
			t.Errorf("parse(%q) = %+v", bad, r)
		}
	}
}

func TestReleaseFollowsOnlySameHostRedirects(t *testing.T) {
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed a redirect to another host")
	}))
	defer outside.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/c418/track/old":
			http.Redirect(w, r, "/c418/track/sweden", http.StatusFound)
		case "/c418/track/sweden":
			w.Write([]byte(trackPage))
		case "/c418/track/away":
			http.Redirect(w, r, outside.URL, http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	c := &Client{BaseURL: s.URL + "/{artist}"}

	if r, err := c.Release(context.Background(), "c418", "track/old"); err != nil || r.Tracks[0].Title != "Sweden" {
		t.Errorf("same-host redirect: %+v, %v", r, err)
	}
	for path, want := range map[string]string{"track/away": "another host", "track/nope": "HTTP 404"} {
		if _, err := c.Release(context.Background(), "c418", path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", path, err)
		}
	}
}
