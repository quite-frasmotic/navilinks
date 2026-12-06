package subsonic

import (
	"crypto/md5"
	"encoding/hex"
	"net/url"
	"strings"
	"testing"
)

func TestQuery(t *testing.T) {
	c := &Client{User: "u", Password: "secret", Name: "test"}
	q := c.Query(url.Values{"id": {"5"}})
	sum := md5.Sum([]byte("secret" + q.Get("s")))
	if q.Get("t") != hex.EncodeToString(sum[:]) {
		t.Error("token")
	}
	if len(q.Get("s")) != 16 || q.Get("v") != "1.16.1" || q.Get("c") != "test" || q.Get("f") != "json" || q.Get("id") != "5" {
		t.Errorf("query: %v", q)
	}
	if strings.Contains(q.Encode(), "secret") {
		t.Error("password leaked")
	}
	if c.Query(nil).Get("s") == q.Get("s") {
		t.Error("salt reused")
	}
}
