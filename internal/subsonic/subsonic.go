// Package subsonic calls Navidrome's Subsonic API with salted-MD5 token authentication.
package subsonic

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Client is a Subsonic API client for one account.
type Client struct {
	BaseURL  string // e.g. http://navidrome:4533
	User     string
	Password string
	Name     string // the "c" parameter: fxdrome or grabsong
	Timeout  time.Duration
}

// Query returns the authentication parameters plus params. The password itself is never sent.
func (c *Client) Query(params url.Values) url.Values {
	salt := make([]byte, 8)
	rand.Read(salt)
	s := hex.EncodeToString(salt)
	token := md5.Sum([]byte(c.Password + s))

	q := url.Values{}
	for k, v := range params {
		q[k] = v
	}
	q.Set("u", c.User)
	q.Set("t", hex.EncodeToString(token[:]))
	q.Set("s", s)
	q.Set("v", "1.16.1")
	q.Set("c", c.Name)
	q.Set("f", "json")
	return q
}

// RequestError means Navidrome could not be reached.
type RequestError struct {
	Method string
	Err    error
}

func (e *RequestError) Error() string { return fmt.Sprintf("%s: %v", e.Method, e.Err) }

// StatusError means Navidrome answered with a non-2xx HTTP status.
type StatusError struct {
	Method string
	Status int
}

func (e *StatusError) Error() string { return fmt.Sprintf("%s: HTTP %d", e.Method, e.Status) }

// FailedError means Navidrome answered with status "failed" (wrong password, missing song, ...).
type FailedError struct {
	Method  string
	Message string
}

func (e *FailedError) Error() string { return fmt.Sprintf("%s: %s", e.Method, e.Message) }

// Call runs an API method and decodes the "subsonic-response" object into out (which may be nil).
func (c *Client) Call(ctx context.Context, method string, params url.Values, out any) error {
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	u := fmt.Sprintf("%s/rest/%s?%s", c.BaseURL, method, c.Query(params).Encode())
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return &RequestError{method, err}
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return &RequestError{method, err}
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return &StatusError{method, res.StatusCode}
	}

	var envelope struct {
		Response json.RawMessage `json:"subsonic-response"`
	}
	if err := json.NewDecoder(res.Body).Decode(&envelope); err != nil {
		return &RequestError{method, err}
	}
	var status struct {
		Status string `json:"status"`
		Error  struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if envelope.Response == nil || json.Unmarshal(envelope.Response, &status) != nil || status.Status != "ok" {
		msg := status.Error.Message
		if msg == "" {
			msg = "unknown error"
		}
		return &FailedError{method, msg}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(envelope.Response, out)
}
