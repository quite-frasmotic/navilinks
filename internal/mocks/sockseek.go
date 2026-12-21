package mocks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"sync"
)

// Plan decides a mock download's fate.
type Plan struct {
	Outcome        string // Succeeded (default), PartialSuccess, Skipped, Failed
	Polls          int    // status polls before the job ends (default 1)
	FailureReason  string
	FailureMessage string
	SkipReason     string // default AlreadyExists
	SubmitStatus   int    // non-zero: the submit call fails with this status
	Hang           bool   // never finishes
	DownloadPath   string // overrides the reported path
	Ext            string // extension of the default path (default flac)
}

// DownloadRequest is the body of POST /api/jobs, with the job's fields moved up.
type DownloadRequest struct {
	SongQuery SongQuery
	Options   *DownloadOptions
}

// SongQuery is what a song job looks for.
type SongQuery struct {
	Artist string  `json:"artist"`
	Title  string  `json:"title"`
	Album  *string `json:"album"`
	Length *int    `json:"length"`
}

// DownloadOptions are the submission options navilinks uses.
type DownloadOptions struct {
	OutputParentDir string `json:"outputParentDir"`
}

// Sockseek fakes the Sockseek daemon's job API. The answers follow what a real 4.0.0-beta.9
// daemon returned for the same requests, reduced to the fields around those navilinks reads.
type Sockseek struct {
	// APIKey is required in X-API-Key unless empty (like --no-auth).
	APIKey string
	// Plan decides each job (default: succeed after one poll).
	Plan func(DownloadRequest) Plan
	// OnDone runs once when a job succeeds, before the response: write the file, add the song.
	// The default path is <outputParentDir or /music>/<artist>/<artist> - <title>.<ext>.
	OnDone func(req DownloadRequest, downloadPath string)

	mu        sync.Mutex
	jobs      map[string]*mockJob
	next      int
	submitted []json.RawMessage
	cancelled []string
}

type mockJob struct {
	req       DownloadRequest
	plan      Plan
	polls     int
	done      bool
	cancelled bool
}

// NewSockseek returns a mock where every download succeeds.
func NewSockseek() *Sockseek {
	return &Sockseek{jobs: map[string]*mockJob{}, next: 1}
}

// Submitted returns the raw bodies of all download requests.
func (s *Sockseek) Submitted() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]json.RawMessage(nil), s.submitted...)
}

// Cancelled returns the IDs of cancelled jobs.
func (s *Sockseek) Cancelled() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.cancelled...)
}

var (
	jobPath    = regexp.MustCompile(`^/api/jobs/([^/]+)$`)
	cancelPath = regexp.MustCompile(`^/api/jobs/([^/]+)/cancel$`)
)

func (s *Sockseek) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case s.APIKey != "" && r.Header.Get("X-API-Key") != s.APIKey:
		sockseekError(w, 401, "Authentication is required.", "authentication-required")

	case r.Method == "POST" && p == "/api/jobs":
		body, _ := io.ReadAll(r.Body)
		req, ok := parseSongRequest(body)
		if !ok {
			sockseekError(w, 400, "The request body is not valid at '$.job'.", "invalid-request")
			return
		}
		plan := Plan{}
		if s.Plan != nil {
			plan = s.Plan(req)
		}
		s.mu.Lock()
		s.submitted = append(s.submitted, body)
		if plan.SubmitStatus != 0 {
			s.mu.Unlock()
			sockseekError(w, plan.SubmitStatus, "mock submit failure", "mock")
			return
		}
		id := fmt.Sprintf("job-%d", s.next)
		s.next++
		s.jobs[id] = &mockJob{req: req, plan: plan}
		s.mu.Unlock()
		writeJSON(w, 202, sockseekSummary(id, map[string]any{"lifecycleState": "Pending", "activityPhase": "None", "terminalOutcome": "None", "skipReason": "None"}))

	case r.Method == "GET" && jobPath.MatchString(p):
		s.status(w, jobPath.FindStringSubmatch(p)[1])

	case r.Method == "POST" && cancelPath.MatchString(p):
		id := cancelPath.FindStringSubmatch(p)[1]
		s.mu.Lock()
		if j := s.jobs[id]; j != nil {
			j.cancelled = true
		}
		s.cancelled = append(s.cancelled, id)
		s.mu.Unlock()
		w.WriteHeader(202)

	default:
		sockseekError(w, 404, "Not found.", "not-found")
	}
}

// parseSongRequest accepts only song jobs whose "kind" comes first, as the real daemon does.
func parseSongRequest(body []byte) (req DownloadRequest, ok bool) {
	var raw struct {
		Job     json.RawMessage  `json:"job"`
		Options *DownloadOptions `json:"options"`
	}
	var job struct {
		SongQuery SongQuery `json:"songQuery"`
	}
	if json.Unmarshal(body, &raw) != nil || !bytes.HasPrefix(raw.Job, []byte(`{"kind":"Song"`)) || json.Unmarshal(raw.Job, &job) != nil {
		return req, false
	}
	return DownloadRequest{SongQuery: job.SongQuery, Options: raw.Options}, true
}

func sockseekError(w http.ResponseWriter, status int, message, code string) {
	writeJSON(w, status, map[string]string{"error": message, "code": code})
}

func sockseekSummary(id string, lifecycle map[string]any) map[string]any {
	return map[string]any{"jobId": id, "display": map[string]any{"kind": "Song"}, "lifecycle": lifecycle}
}

// writeSockseekJob answers with a job's details. Like the daemon, it leaves out unknown values.
func writeSockseekJob(w http.ResponseWriter, id string, lifecycle map[string]any, downloadPath string) {
	file := map[string]any{"bytesTransferred": 0, "reused": false}
	if downloadPath != "" {
		file["downloadPath"] = downloadPath
	}
	writeJSON(w, 200, map[string]any{
		"summary": sockseekSummary(id, lifecycle),
		"payload": map[string]any{"kind": "Song", "file": file},
	})
}

func (s *Sockseek) status(w http.ResponseWriter, id string) {
	s.mu.Lock()
	j := s.jobs[id]
	if j == nil {
		s.mu.Unlock()
		sockseekError(w, 404, "Not found.", "not-found")
		return
	}
	j.polls++
	plan, polls, cancelled := j.plan, j.polls, j.cancelled
	s.mu.Unlock()

	if cancelled {
		writeSockseekJob(w, id, map[string]any{"lifecycleState": "Terminal", "activityPhase": "None", "terminalOutcome": "Cancelled", "failureReason": "Cancelled", "skipReason": "None"}, "")
		return
	}
	if plan.Hang || polls < max(plan.Polls, 1) {
		writeSockseekJob(w, id, map[string]any{"lifecycleState": "Running", "activityPhase": "Downloading", "terminalOutcome": "None", "skipReason": "None"}, "")
		return
	}

	outcome := plan.Outcome
	if outcome == "" {
		outcome = "Succeeded"
	}
	skippedMissing := outcome == "Skipped" && plan.SkipReason != "" && plan.SkipReason != "AlreadyExists"
	ok := outcome != "Failed" && !skippedMissing
	downloadPath := plan.DownloadPath
	if downloadPath == "" {
		dir, ext := "/music", plan.Ext
		if j.req.Options != nil && j.req.Options.OutputParentDir != "" {
			dir = j.req.Options.OutputParentDir
		}
		if ext == "" {
			ext = "flac"
		}
		q := j.req.SongQuery
		downloadPath = path.Join(dir, q.Artist, fmt.Sprintf("%s - %s.%s", q.Artist, q.Title, ext))
	}

	s.mu.Lock()
	first := ok && !j.done
	j.done = j.done || ok
	s.mu.Unlock()
	if first && s.OnDone != nil {
		s.OnDone(j.req, downloadPath)
	}

	lifecycle := map[string]any{"lifecycleState": "Terminal", "activityPhase": "None", "terminalOutcome": outcome, "skipReason": "None"}
	switch outcome {
	case "Skipped":
		lifecycle["skipReason"] = plan.SkipReason
		if plan.SkipReason == "" {
			lifecycle["skipReason"] = "AlreadyExists"
		}
	case "Failed":
		lifecycle["failureReason"], lifecycle["failureMessage"] = plan.FailureReason, plan.FailureMessage
	}
	if !ok {
		downloadPath = ""
	}
	writeSockseekJob(w, id, lifecycle, downloadPath)
}
