package spotgo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const trackID = "4uLU6hMCjMI75M1A2tKUQC"

const page = `<html><script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"state":{"data":{"entity":{
"title":"Fresh Download","name":"Fresh Download","artists":[{"name":"Stub Collective"},{"name":"Guest"},{"name":""}],
"releaseDate":{"isoString":"2025-03-01T00:00:00Z"},"duration":201400,
"visualIdentity":{"image":[{"url":"small","maxWidth":64},{"url":"big","maxWidth":640},{"url":"mid","maxWidth":300}]}}}}}}}</script></html>`

func server(t *testing.T, fails *atomic.Int32, body string) *Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/embed/track/"+trackID {
			w.WriteHeader(404)
			return
		}
		if fails != nil && fails.Add(-1) >= 0 {
			w.WriteHeader(500)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return &Client{BaseURL: s.URL}
}

func TestTrack(t *testing.T) {
	m, err := server(t, nil, page).Track(context.Background(), trackID)
	if err != nil {
		t.Fatal(err)
	}
	want := Meta{Artist: "Stub Collective", Artists: []string{"Stub Collective", "Guest"}, Title: "Fresh Download", DurationSec: 201, Year: "2025", Cover: "big"}
	if !reflect.DeepEqual(*m, want) {
		t.Fatalf("%+v", *m)
	}
}

func TestBadIDsAreRejectedWithoutARequest(t *testing.T) {
	c := &Client{BaseURL: "http://127.0.0.1:1"}
	for _, id := range []string{"short", strings.Repeat("a", 23), "4uLU6hMCjMI75M1A2tKU-C", "../etc/passwd", ""} {
		if _, err := c.Track(context.Background(), id); err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Errorf("%q: %v", id, err)
		}
	}
}

func TestRetriesOnce(t *testing.T) {
	var fails atomic.Int32
	fails.Store(1)
	if _, err := server(t, &fails, page).Track(context.Background(), trackID); err != nil {
		t.Fatal(err)
	}
	fails.Store(2)
	if _, err := server(t, &fails, page).Track(context.Background(), trackID); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatal(err)
	}
}

func TestChangedPageIsAnError(t *testing.T) {
	for _, body := range []string{"<html></html>", `<script id="__NEXT_DATA__">not json</script>`, `<script id="__NEXT_DATA__">{}</script>`} {
		if _, err := server(t, nil, body).Track(context.Background(), trackID); err == nil {
			t.Errorf("%q: no error", body)
		}
	}
}
