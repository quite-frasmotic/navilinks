package grabsong

import (
	"errors"
	"fmt"

	"github.com/quite-frasmotic/navilinks/internal/subsonic"
)

// userError is an error whose message is safe to show in embeds and API responses.
// Detail goes to the logs only.
type userError struct {
	msg        string
	detail     string
	daemonDown bool // the Sockseek daemon is the problem, not the song
}

func (e *userError) Error() string { return e.msg }

func userErr(msg string, detail ...any) error {
	return &userError{msg: msg, detail: fmt.Sprint(detail...)}
}

func daemonErr(msg string, err error) error {
	return &userError{msg: msg, detail: err.Error(), daemonDown: true}
}

// navidromeErr turns a Subsonic client error into a userError.
func navidromeErr(err error) error {
	var req *subsonic.RequestError
	var status *subsonic.StatusError
	var failed *subsonic.FailedError
	switch {
	case errors.As(err, &req):
		return userErr("Could not reach Navidrome", req.Err)
	case errors.As(err, &status):
		return userErr("Navidrome request failed", status.Error())
	case errors.As(err, &failed):
		return userErr("Navidrome rejected the request", failed.Error())
	}
	return err
}
