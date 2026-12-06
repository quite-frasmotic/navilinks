package tests

import (
	"fmt"
	"net/http"
	"testing"
)

// The navilinks command: module selection, shared config, healthcheck mode.

var appBase = map[string]string{
	"NAVIDROME_URL":        "http://127.0.0.1:9",
	"NAVIDROME_PUBLIC_URL": "https://nd.test",
	"NAVIDROME_USER":       "u",
	"NAVIDROME_PASSWORD":   "p",
	"EMBED_MODE":           "image",
}

func with(base map[string]string, extra map[string]string) map[string]string {
	m := map[string]string{}
	for k, v := range base {
		m[k] = v
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestAppRunsBothModulesAndHealthcheckSeesBoth(t *testing.T) {
	t.Parallel()
	fx, gs := freePort(t), freePort(t)
	env := with(appBase, map[string]string{"FXDROME_PORT": fmt.Sprint(fx), "GRABSONG_PORT": fmt.Sprint(gs), "GRABSONG_DATA_DIR": t.TempDir()})
	run(t, env)
	until(t, "both ports", func() bool {
		for _, port := range []int{fx, gs} {
			res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
			if err != nil {
				return false
			}
			res.Body.Close()
		}
		return true
	})
	matches(t, get(t, fmt.Sprintf("http://127.0.0.1:%d/", fx)).Body, `^fxdrome`)
	matches(t, get(t, fmt.Sprintf("http://127.0.0.1:%d/", gs)).Body, `^grabsong`)

	equal(t, run(t, env, "--healthcheck").ExitCode(t), 0, "healthcheck")
	down := with(env, map[string]string{"GRABSONG_PORT": fmt.Sprint(freePort(t))})
	equal(t, run(t, down, "--healthcheck").ExitCode(t), 1, "healthcheck with grabsong down")
}

func TestAppReportsEveryConfigError(t *testing.T) {
	t.Parallel()
	p := run(t, map[string]string{"EMBED_MODE": "gif"})
	equal(t, p.ExitCode(t), 1)
	contains(t, p.Logs(), "fxdrome: NAVIDROME_PUBLIC_URL is required")
	contains(t, p.Logs(), "fxdrome: EMBED_MODE must be one of")
	contains(t, p.Logs(), "grabsong: NAVIDROME_USER is required")
}

func TestAppOnlyValidatesEnabledModules(t *testing.T) {
	t.Parallel()
	s := start(t, "fxdrome", map[string]string{"NAVIDROME_PUBLIC_URL": "https://nd.test", "EMBED_MODE": "image"})
	notContains(t, s.Logs(), "grabsong")
}

func TestAppRejectsBadConfig(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"unknown module", with(appBase, map[string]string{"MODULES": "fxdrome,nope"}), "unknown module(s) nope"},
		{"port clash", with(appBase, map[string]string{"FXDROME_PORT": "4000", "GRABSONG_PORT": "4000"}), "different ports"},
		{"prewarm without credentials", map[string]string{"MODULES": "fxdrome", "NAVIDROME_PUBLIC_URL": "https://nd.test", "FXDROME_PREWARM": "true"}, "FXDROME_PREWARM needs NAVIDROME_USER and NAVIDROME_PASSWORD"},
		{"redirect without fxdrome URL", with(appBase, map[string]string{"MODULES": "grabsong", "GRABSONG_REDIRECT_TO_FXDROME": "true"}), "GRABSONG_REDIRECT_TO_FXDROME needs FXDROME_PUBLIC_URL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := run(t, c.env)
			equal(t, p.ExitCode(t), 1)
			contains(t, p.Logs(), c.want)
		})
	}
}
