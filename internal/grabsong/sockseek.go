package grabsong

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"time"
)

// failureText explains Sockseek's failure reasons.
var failureText = map[string]string{
	"NoSearchResults":      "No results on Soulseek",
	"NoMatchingResults":    "Soulseek had results, but none matched this song",
	"AllDownloadsFailed":   "Every download attempt failed",
	"OutOfDownloadRetries": "Ran out of download retries",
	"InvalidSearchString":  "Invalid search",
	"ExtractionFailed":     "Could not extract the song",
	"Cancelled":            "Download was cancelled",
}

type songDownload struct {
	SongQuery struct {
		Artist string  `json:"artist"`
		Title  string  `json:"title"`
		Album  *string `json:"album"`  // null when unknown
		Length *int    `json:"length"` // seconds; null when unknown
	} `json:"songQuery"`
	DownloadBehavior struct {
		Default string `json:"default"`
	} `json:"downloadBehavior"`
	Options *downloadOptions `json:"options,omitempty"`
}

type downloadOptions struct {
	OutputParentDir string   `json:"outputParentDir,omitempty"`
	ProfileNames    []string `json:"profileNames,omitempty"`
}

type jobStatus struct {
	Summary struct {
		LifecycleState  string `json:"lifecycleState"`
		TerminalOutcome string `json:"terminalOutcome"`
		ActivityPhase   string `json:"activityPhase"`
		FailureReason   string `json:"failureReason"`
		FailureMessage  string `json:"failureMessage"`
		FailureDetail   string `json:"failureDetail"`
		SkipReason      string `json:"skipReason"`
	} `json:"summary"`
	Payload *struct {
		DownloadPath string `json:"downloadPath"`
	} `json:"payload"`
}

// download submits the song to the Sockseek daemon and polls until the job ends.
func (s *Server) download(ctx context.Context, job *Job) error {
	var req songDownload
	req.SongQuery.Artist = job.Meta.Artist
	req.SongQuery.Title = job.Meta.Title
	if job.Meta.Album != "" {
		req.SongQuery.Album = &job.Meta.Album
	}
	if job.Meta.DurationSec > 0 {
		req.SongQuery.Length = &job.Meta.DurationSec
	}
	req.DownloadBehavior.Default = "Automatic"
	if s.cfg.SockseekOutputDir != "" || s.cfg.SockseekProfile != "" {
		req.Options = &downloadOptions{OutputParentDir: s.cfg.SockseekOutputDir}
		if s.cfg.SockseekProfile != "" {
			req.Options.ProfileNames = []string{s.cfg.SockseekProfile}
		}
	}

	var submitted struct {
		JobID string `json:"jobId"`
	}
	if err := s.sockseek(ctx, "POST", "/api/jobs/downloads/song", req, &submitted); err != nil {
		return userErr("Could not submit to the Sockseek daemon", err)
	}
	s.jobs.update(job, func(j *Job) { j.SockseekJobID = submitted.JobID })

	deadline := time.Now().Add(s.cfg.DownloadTimeout)
	failures := 0
	for {
		time.Sleep(s.cfg.SockseekPoll)
		var st jobStatus
		if err := s.sockseek(ctx, "GET", "/api/jobs/"+submitted.JobID, nil, &st); err != nil {
			if failures++; failures >= 5 {
				return userErr("Lost contact with the Sockseek daemon", err)
			}
			continue
		}
		failures = 0

		sum := st.Summary
		s.jobs.update(job, func(j *Job) {
			j.Detail = ""
			if sum.ActivityPhase != "" && sum.ActivityPhase != "None" {
				j.Detail = sum.ActivityPhase
			}
		})
		if sum.LifecycleState == "Terminal" {
			switch sum.TerminalOutcome {
			case "Succeeded", "PartialSuccess", "Skipped":
				s.jobs.update(job, func(j *Job) {
					if st.Payload != nil {
						j.DownloadPath = st.Payload.DownloadPath
					}
					j.SockseekSkipped = sum.TerminalOutcome == "Skipped"
				})
				if sum.TerminalOutcome == "Skipped" {
					log.Printf("[%s] sockseek skipped: %s", job.Key, sum.SkipReason)
				}
				return nil
			}
			msg := failureText[sum.FailureReason]
			if msg == "" {
				msg = sum.FailureMessage
			}
			if msg == "" {
				msg = "Download " + sum.TerminalOutcome
			}
			return userErr(msg, sum.FailureDetail)
		}
		if time.Now().After(deadline) {
			go s.sockseek(context.Background(), "POST", "/api/jobs/"+submitted.JobID+"/cancel", nil, nil)
			return userErr(fmt.Sprintf("Download did not finish within %d s", int(math.Round(s.cfg.DownloadTimeout.Seconds()))))
		}
	}
}

// sockseek makes one JSON request to the daemon. Its API has no authentication.
func (s *Server) sockseek(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.cfg.SockseekURL+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))

	if res.StatusCode < 200 || res.StatusCode > 299 {
		var e struct {
			Message string `json:"message"`
		}
		json.Unmarshal(text, &e)
		if e.Message == "" {
			e.Message = prefix(string(text), 200)
		}
		return fmt.Errorf("HTTP %d %s", res.StatusCode, e.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(text, out)
}
