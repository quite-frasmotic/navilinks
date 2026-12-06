package mocks

import (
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
	FailureDetail  string
	SubmitStatus   int    // non-zero: the submit call fails with this status
	Hang           bool   // never finishes
	DownloadPath   string // overrides the reported path
	Ext            string // extension of the default path (default flac)
}

// DownloadRequest is the body of POST /api/jobs/downloads/song.
type DownloadRequest struct {
	SongQuery struct {
		Artist string  `json:"artist"`
		Title  string  `json:"title"`
		Album  *string `json:"album"`
		Length *int    `json:"length"`
	} `json:"songQuery"`
	Options *struct {
		OutputParentDir string `json:"outputParentDir"`
	} `json:"options"`
}

// Sockseek fakes the Sockseek daemon's job API.
type Sockseek struct {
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
	case r.Method == "POST" && p == "/api/jobs/downloads/song":
		body, _ := io.ReadAll(r.Body)
		var req DownloadRequest
		json.Unmarshal(body, &req)
		plan := Plan{}
		if s.Plan != nil {
			plan = s.Plan(req)
		}
		s.mu.Lock()
		s.submitted = append(s.submitted, body)
		if plan.SubmitStatus != 0 {
			s.mu.Unlock()
			writeJSON(w, plan.SubmitStatus, map[string]string{"message": "mock submit failure"})
			return
		}
		id := fmt.Sprintf("job-%d", s.next)
		s.next++
		s.jobs[id] = &mockJob{req: req, plan: plan}
		s.mu.Unlock()
		writeJSON(w, 202, map[string]string{"jobId": id, "lifecycleState": "Queued"})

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
		writeJSON(w, 200, map[string]bool{"ok": true})

	default:
		writeJSON(w, 404, map[string]string{"message": "not found"})
	}
}

func (s *Sockseek) status(w http.ResponseWriter, id string) {
	s.mu.Lock()
	j := s.jobs[id]
	if j == nil {
		s.mu.Unlock()
		writeJSON(w, 404, map[string]string{"message": "no such job"})
		return
	}
	j.polls++
	plan, polls, cancelled := j.plan, j.polls, j.cancelled
	s.mu.Unlock()

	if cancelled {
		writeJSON(w, 200, map[string]any{"summary": map[string]string{"lifecycleState": "Terminal", "terminalOutcome": "Failed", "failureReason": "Cancelled"}})
		return
	}
	if plan.Hang || polls < max(plan.Polls, 1) {
		writeJSON(w, 200, map[string]any{"summary": map[string]string{"lifecycleState": "Running", "activityPhase": "Downloading"}})
		return
	}

	outcome := plan.Outcome
	if outcome == "" {
		outcome = "Succeeded"
	}
	ok := outcome == "Succeeded" || outcome == "PartialSuccess" || outcome == "Skipped"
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

	summary := map[string]any{
		"lifecycleState": "Terminal", "terminalOutcome": outcome,
		"failureReason": plan.FailureReason, "failureMessage": plan.FailureMessage, "failureDetail": plan.FailureDetail,
	}
	if outcome == "Skipped" {
		summary["skipReason"] = "AlreadyExists"
	}
	var payload any
	if ok {
		payload = map[string]string{"downloadPath": downloadPath}
	}
	writeJSON(w, 200, map[string]any{"summary": summary, "payload": payload})
}
