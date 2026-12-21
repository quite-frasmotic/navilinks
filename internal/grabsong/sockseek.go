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
	"Interrupted":          "Sockseek stopped during the download",
}

// jobRequest is the body of POST /api/jobs (Sockseek 4.0.0-beta.4 and later).
type jobRequest struct {
	Job     songJob         `json:"job"`
	Options *requestOptions `json:"options,omitempty"`
}

type songJob struct {
	Kind      string    `json:"kind"` // must stay the first field: Sockseek picks the job type from it
	SongQuery songQuery `json:"songQuery"`
}

type songQuery struct {
	Artist string `json:"artist"`
	Title  string `json:"title"`
	Album  string `json:"album,omitempty"`
	Length int    `json:"length,omitempty"` // seconds
}

type requestOptions struct {
	OutputParentDir string   `json:"outputParentDir,omitempty"`
	ProfileNames    []string `json:"profileNames,omitempty"`
}

// jobDetail is the answer of GET /api/jobs/{id}.
type jobDetail struct {
	Summary struct {
		Lifecycle jobLifecycle `json:"lifecycle"`
	} `json:"summary"`
	Payload struct {
		File struct {
			DownloadPath string `json:"downloadPath"`
		} `json:"file"`
	} `json:"payload"`
}

type jobLifecycle struct {
	LifecycleState  string `json:"lifecycleState"`
	TerminalOutcome string `json:"terminalOutcome"`
	ActivityPhase   string `json:"activityPhase"`
	FailureReason   string `json:"failureReason"`
	FailureMessage  string `json:"failureMessage"`
	SkipReason      string `json:"skipReason"`
}

// grab is one song to download. Album tracks have a library folder and a file name (without
// extension); single songs keep the path Sockseek chose.
type grab struct {
	key    string // for logs
	meta   *Meta
	folder string
	name   string
	tags   *fileTags // nil: keep the file's own
}

// downloaded is what Sockseek reports about a finished download.
type downloaded struct {
	path    string // as Sockseek sees it; may be empty
	skipped bool
}

// download submits the song to the Sockseek daemon and polls until the job ends. It calls
// progress with the Sockseek job ID and what that job is doing.
func (s *Server) download(ctx context.Context, g grab, progress func(sockseekJobID, detail string)) (downloaded, error) {
	var submitted struct {
		JobID string `json:"jobId"`
	}
	if err := s.sockseek(ctx, "POST", "/api/jobs", s.songRequest(g), &submitted); err != nil {
		return downloaded{}, daemonErr("Could not submit to the Sockseek daemon", err)
	}
	progress(submitted.JobID, "")

	deadline := time.Now().Add(s.cfg.DownloadTimeout)
	failures := 0
	for {
		time.Sleep(s.cfg.SockseekPoll)
		var detail jobDetail
		if err := s.sockseek(ctx, "GET", "/api/jobs/"+submitted.JobID, nil, &detail); err != nil {
			if failures++; failures >= 5 {
				return downloaded{}, daemonErr("Lost contact with the Sockseek daemon", err)
			}
			continue
		}
		failures = 0

		lifecycle := detail.Summary.Lifecycle
		phase := lifecycle.ActivityPhase
		if phase == "None" {
			phase = ""
		}
		progress(submitted.JobID, phase)
		if lifecycle.LifecycleState == "Terminal" {
			return finishedDownload(g.key, detail)
		}
		if time.Now().After(deadline) {
			go s.sockseek(context.Background(), "POST", "/api/jobs/"+submitted.JobID+"/cancel", nil, nil)
			return downloaded{}, userErr(fmt.Sprintf("Download did not finish within %d s", int(math.Round(s.cfg.DownloadTimeout.Seconds()))))
		}
	}
}

func (s *Server) songRequest(g grab) jobRequest {
	req := jobRequest{Job: songJob{Kind: "Song", SongQuery: songQuery{
		Artist: g.meta.Artist, Title: g.meta.Title, Album: g.meta.Album, Length: g.meta.DurationSec,
	}}}
	if s.cfg.SockseekOutputDir != "" || s.cfg.SockseekProfile != "" {
		req.Options = &requestOptions{OutputParentDir: s.outputDir(g.folder)}
		if s.cfg.SockseekProfile != "" {
			req.Options.ProfileNames = []string{s.cfg.SockseekProfile}
		}
	}
	return req
}

// finishedDownload turns a finished Sockseek job into its file, or the reason there is none.
func finishedDownload(key string, detail jobDetail) (downloaded, error) {
	lifecycle := detail.Summary.Lifecycle
	file := downloaded{path: detail.Payload.File.DownloadPath}
	switch lifecycle.TerminalOutcome {
	case "Succeeded", "PartialSuccess":
		return file, nil
	case "Skipped":
		log.Printf("[%s] sockseek skipped: %s", key, lifecycle.SkipReason)
		if lifecycle.SkipReason != "AlreadyExists" {
			return downloaded{}, userErr("Sockseek skipped the download", lifecycle.SkipReason)
		}
		file.skipped = true
		return file, nil
	}
	msg := firstNonEmpty(failureText[lifecycle.FailureReason], lifecycle.FailureMessage, "Download "+lifecycle.TerminalOutcome)
	return downloaded{}, userErr(msg, lifecycle.FailureMessage)
}

// sockseek makes one JSON request to the daemon.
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
	if s.cfg.SockseekAPIKey != "" { // not needed when the daemon runs with --no-auth
		req.Header.Set("X-API-Key", s.cfg.SockseekAPIKey)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))

	if res.StatusCode < 200 || res.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(text, &e)
		if res.StatusCode == http.StatusUnauthorized {
			e.Error += " Check SOCKSEEK_API_KEY."
		}
		return fmt.Errorf("HTTP %d %s", res.StatusCode, firstNonEmpty(e.Error, prefix(string(text), 200)))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(text, out)
}
