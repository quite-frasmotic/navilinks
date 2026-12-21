package grabsong

import (
	"net/url"
	"regexp"
	"strings"
)

// Link is a parsed song or album link.
type Link struct {
	Source string `json:"source"`          // apple, spotify, bandcamp or youtube
	ID     string `json:"id"`              // Apple, Spotify or YouTube ID, or Bandcamp "artist/album/slug"
	CC     string `json:"cc,omitempty"`    // Apple storefront (country code)
	Key    string `json:"key"`             // job key, e.g. apple-1798345540
	Album  bool   `json:"album,omitempty"` // an album or playlist
	Origin string `json:"origin"`          // the original link, rebuilt from validated parts
}

var (
	countryCode  = regexp.MustCompile(`^[A-Za-z]{2}$`)
	appleID      = regexp.MustCompile(`^\d{1,20}$`)
	spotifyID    = regexp.MustCompile(`^[A-Za-z0-9]{22}$`)
	bandcampHost = regexp.MustCompile(`(?i)^([a-z0-9][a-z0-9-]{0,62})\.bandcamp\.com$`)
	bandcampSlug = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)
	youtubeVideo = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	youtubeAlbum = regexp.MustCompile(`^MPREb_[A-Za-z0-9_-]{11}$`)
	youtubeList  = regexp.MustCompile(`^[A-Za-z0-9_-]{13,64}$`)
	spotifyIntl  = regexp.MustCompile(`(?i)^intl-[a-z]{2}$`)
)

// parseLink accepts the fixed link, the original link, or just the path.
// It returns nil for anything else.
func parseLink(input string) *Link {
	u, err := url.Parse(strings.TrimSpace(input))
	if err != nil || u.Scheme == "" {
		return nil
	}
	if bandcampHost.MatchString(u.Host) { // the host names the artist
		return parseBandcamp(u.Host, u.EscapedPath())
	}
	return parsePath(u.EscapedPath(), u.Query())
}

// parsePath recognises
//
//	Apple:   /{cc}/song/{slug}/{id}, /{cc}/song/{id}, /{cc}/album/{slug}/{albumId}?i={trackId}
//	Spotify: /track/{id}, /intl-xx/track/{id}
//	Bandcamp: /{artist}.bandcamp.com/album/{slug}, /{artist}.bandcamp.com/track/{slug},
//	YouTube: /watch?v={id}, /shorts/{id}, /live/{id}, /{id} (youtu.be), /playlist?list={id},
//	         /browse/{id} (albums on YouTube Music)
//
// The path may also be a whole link, "/https://host/...".
//
// The path is still percent-encoded, as in the original link.
func parsePath(escapedPath string, query url.Values) *Link {
	parts := splitPath(escapedPath)
	wholeLink := len(parts) > 1 && (parts[0] == "https:" || parts[0] == "http:")
	if wholeLink {
		parts = parts[1:]
	}
	if len(parts) > 0 && bandcampHost.MatchString(parts[0]) {
		return parseBandcamp(parts[0], strings.Join(parts[1:], "/"))
	}
	if wholeLink {
		parts = parts[1:]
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
	return parseYouTube(parts, query)
}

func parseYouTube(parts []string, query url.Values) *Link {
	id := ""
	switch {
	case len(parts) == 1 && parts[0] == "playlist":
		list := query.Get("list")
		if !youtubeList.MatchString(list) {
			return nil
		}
		return &Link{Source: "youtube", ID: list, Album: true, Key: "youtube-playlist." + list,
			Origin: "https://www.youtube.com/playlist?list=" + list}
	case len(parts) == 2 && parts[0] == "browse":
		if !youtubeAlbum.MatchString(parts[1]) {
			return nil
		}
		return &Link{Source: "youtube", ID: parts[1], Album: true, Key: "youtube-album." + parts[1],
			Origin: "https://music.youtube.com/browse/" + parts[1]}
	case len(parts) == 1 && parts[0] == "watch":
		id = query.Get("v")
	case len(parts) == 1:
		id = parts[0]
	case len(parts) == 2 && (parts[0] == "shorts" || parts[0] == "live"):
		id = parts[1]
	}
	if !youtubeVideo.MatchString(id) {
		return nil
	}
	return &Link{Source: "youtube", ID: id, Key: "youtube-" + id, Origin: "https://www.youtube.com/watch?v=" + id}
}

// parseBandcamp parses an artist's host and the path of an album or track on it.
func parseBandcamp(host, escapedPath string) *Link {
	parts := splitPath(escapedPath)
	if len(parts) != 2 || (parts[0] != "album" && parts[0] != "track") || !bandcampSlug.MatchString(parts[1]) {
		return nil
	}
	artist := strings.ToLower(bandcampHost.FindStringSubmatch(host)[1])
	page := parts[0] + "/" + strings.ToLower(parts[1])
	id := artist + "/" + page
	return &Link{Source: "bandcamp", ID: id, Album: parts[0] == "album",
		Key: "bandcamp-" + strings.ReplaceAll(id, "/", "."), Origin: "https://" + artist + ".bandcamp.com/" + page}
}

// splitPath returns the path's non-empty segments.
func splitPath(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r == '/' })
}

// encodeURIComponent escapes like JavaScript's function of the same name.
func encodeURIComponent(s string) string {
	escaped := strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	return strings.NewReplacer("%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*").Replace(escaped)
}
