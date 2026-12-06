package env

import "testing"

func TestInt(t *testing.T) {
	cases := map[string]int{"42": 42, " 7 ": 7, "42abc": 42, "1e309": 1, "-3": -3, "x": 99, "": 99}
	for in, want := range cases {
		if got := Int(in, 99); got != want {
			t.Errorf("Int(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestBool(t *testing.T) {
	if !Bool("YES", false) || Bool("0", true) || !Bool("", true) || Bool("", false) {
		t.Error("Bool")
	}
}

func TestURL(t *testing.T) {
	if got := URL("https://a.test//"); got != "https://a.test" {
		t.Errorf("URL = %q", got)
	}
}
