// Package env parses configuration values from environment variables.
package env

import "strings"

// Int returns the integer at the start of s (like JavaScript's parseInt: "42abc" is 42),
// or def when s does not start with one.
func Int(s string, def int) int {
	s = strings.TrimSpace(s)
	sign := 1
	if s != "" && (s[0] == '-' || s[0] == '+') {
		if s[0] == '-' {
			sign = -1
		}
		s = s[1:]
	}
	n, digits := 0, 0
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
		digits++
	}
	if digits == 0 {
		return def
	}
	return sign * n
}

// Bool reports whether s is 1, true, yes or on (any case). An empty s returns def.
func Bool(s string, def bool) bool {
	if s == "" {
		return def
	}
	switch strings.ToLower(s) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// URL removes trailing slashes, so paths can be appended with "/".
func URL(s string) string {
	return strings.TrimRight(s, "/")
}
