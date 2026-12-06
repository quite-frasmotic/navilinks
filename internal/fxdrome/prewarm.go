package fxdrome

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"time"

	"github.com/quite-frasmotic/navilinks/internal/subsonic"
)

var shareID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// startPrewarm polls getShares and encodes shares that appear after start-up, so the first
// embed of a new share does not wait for ffmpeg. Shares that exist at start-up are skipped.
func (s *Server) startPrewarm(client *subsonic.Client) {
	seen := map[string]bool{}
	first := true
	lastErr := ""

	poll := func() error {
		var res struct {
			Shares struct {
				Share []struct {
					ID string `json:"id"`
				} `json:"share"`
			} `json:"shares"`
		}
		if err := client.Call(context.Background(), "getShares", nil, &res); err != nil {
			return describe(err)
		}
		for _, sh := range res.Shares.Share {
			if !shareID.MatchString(sh.ID) || seen[sh.ID] {
				continue
			}
			seen[sh.ID] = true
			if !first {
				log.Printf("[prewarm] new share %s", sh.ID)
				s.videos.ensure(sh.ID, 0) // errors are logged by the builder
			}
		}
		first = false
		return nil
	}

	tick := func() {
		err := poll()
		msg := ""
		if err != nil {
			msg = err.Error()
			if msg != lastErr {
				log.Printf("[prewarm] %s", msg)
			}
		}
		lastErr = msg
	}

	go func() {
		tick()
		for range time.Tick(s.cfg.PrewarmEvery) {
			tick()
		}
	}()
	log.Printf(`[prewarm] polling getShares every %ds as "%s"`, int(s.cfg.PrewarmEvery.Seconds()), s.cfg.User)
}

// describe turns a Subsonic error into the log message.
func describe(err error) error {
	var status *subsonic.StatusError
	var failed *subsonic.FailedError
	switch {
	case errors.As(err, &status):
		return fmt.Errorf("getShares HTTP %d", status.Status)
	case errors.As(err, &failed):
		return fmt.Errorf("getShares failed: %s", failed.Message)
	}
	return err
}
