package grabsong

import (
	"net/url"
	"regexp"
	"strings"
)

// Link is a parsed song link.
type Link struct {
	Source string `json:"source"`       // apple or spotify
	ID     string `json:"id"`           // Apple track ID or Spotify track ID
	CC     string `json:"cc,omitempty"` // Apple storefront (country code)
	Key    string `json:"key"`          // job key, e.g. apple-1798345540
	Origin string `json:"origin"`       // the original link, rebuilt from validated parts
}

var (
	countryCode = regexp.MustCompile(`^[A-Za-z]{2}$`)
	appleID     = regexp.MustCompile(`^\d{1,20}$`)
	spotifyID   = regexp.MustCompile(`^[A-Za-z0-9]{22}$`)
	spotifyIntl = regexp.MustCompile(`(?i)^intl-[a-z]{2}$`)
)

// parseLink accepts the fixed link, the original Apple Music / Spotify link, or just the path.
// It returns nil for anything else.
func parseLink(input string) *Link {
	u, err := url.Parse(strings.TrimSpace(input))
	if err != nil || u.Scheme == "" {
		return nil
	}
	return parsePath(u.EscapedPath(), u.Query())
}

// parsePath recognises
//
//	Apple:   /{cc}/song/{slug}/{id}, /{cc}/song/{id}, /{cc}/album/{slug}/{albumId}?i={trackId}
//	Spotify: /track/{id}, /intl-xx/track/{id}
//
// The path is still percent-encoded, as in the original link.
func parsePath(escapedPath string, query url.Values) *Link {
	var parts []string
	for _, p := range strings.Split(escapedPath, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	part := func(i int) string {
		if i < len(parts) {
			return parts[i]
		}
		return ""
	}

	if countryCode.MatchString(part(0)) {
		cc := strings.ToLower(part(0))
		if part(1) == "song" {
			id, slug := part(2), "song"
			if len(parts) >= 4 {
				id, slug = part(3), part(2)
			}
			if appleID.MatchString(id) {
				return &Link{Source: "apple", ID: id, CC: cc, Key: "apple-" + id,
					Origin: "https://music.apple.com/" + cc + "/song/" + encodeURIComponent(slug) + "/" + id}
			}
		}
		track := query.Get("i")
		if part(1) == "album" && appleID.MatchString(track) && appleID.MatchString(part(3)) {
			return &Link{Source: "apple", ID: track, CC: cc, Key: "apple-" + track,
				Origin: "https://music.apple.com/" + cc + "/album/" + encodeURIComponent(part(2)) + "/" + part(3) + "?i=" + track}
		}
	}

	i := 0
	if spotifyIntl.MatchString(part(0)) {
		i = 1
	}
	if part(i) == "track" && spotifyID.MatchString(part(i+1)) {
		id := part(i + 1)
		return &Link{Source: "spotify", ID: id, Key: "spotify-" + id, Origin: "https://open.spotify.com/track/" + id}
	}
	return nil
}

// encodeURIComponent escapes like JavaScript's function of the same name.
func encodeURIComponent(s string) string {
	escaped := strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	return strings.NewReplacer("%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*").Replace(escaped)
}
