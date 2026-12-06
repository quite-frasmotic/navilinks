// Package web holds the HTTP helpers shared by fxdrome and grabsong.
package web

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strings"
)

// BotRE matches the User-Agents of link unfurlers (Discord, Telegram, Slack, Mastodon, ...).
var BotRE = regexp.MustCompile(`(?i)discordbot|twitterbot|slackbot|slack-imgproxy|telegrambot|whatsapp|facebookexternalhit|facebot|mastodon|misskey|pleroma|akkoma|bluesky|cardyb|linkedinbot|embedly|iframely|revolt|guilded|skypeuripreview|redditbot|vkshare|synapse|matrix`)

// IsBot reports whether the request comes from a link unfurler.
func IsBot(r *http.Request) bool {
	return BotRE.MatchString(r.UserAgent())
}

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")

// Esc escapes text for use in HTML content and attribute values.
func Esc(s string) string {
	return htmlEscaper.Replace(s)
}

// FmtDuration formats seconds as m:ss (187 -> "3:07").
func FmtDuration(sec float64) string {
	s := int(math.Round(sec))
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// Text sends a plain-text response that is never cached.
func Text(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintln(w, body)
}

// JSON sends a JSON response that is never cached.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// HTML sends an HTML response with the given Cache-Control.
func HTML(w http.ResponseWriter, cacheControl, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, body)
}

// Redirect sends a 302 that is never cached.
func Redirect(w http.ResponseWriter, location string) {
	w.Header().Set("Location", location)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusFound)
}

// SelfBase returns the service's public base URL: the configured one, or one derived from
// the (forwarded) request headers.
func SelfBase(r *http.Request, configured string) string {
	if configured != "" {
		return configured
	}
	proto := firstValue(r.Header.Get("X-Forwarded-Proto"), "http")
	host := firstValue(r.Header.Get("X-Forwarded-Host"), firstValue(r.Host, "localhost"))
	return proto + "://" + host
}

func firstValue(header, def string) string {
	if header == "" {
		return def
	}
	return strings.TrimSpace(strings.Split(header, ",")[0])
}

// ShortUA returns the first 40 characters of the User-Agent, for logs.
func ShortUA(r *http.Request) string {
	ua := []rune(r.UserAgent())
	if len(ua) > 40 {
		ua = ua[:40]
	}
	return string(ua)
}

// NoRedirects is an http.Client CheckRedirect that returns redirects as responses.
func NoRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}
