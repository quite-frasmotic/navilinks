package grabsong

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"sort"
	"sync"
	"time"
)

// Job states, in pipeline order.
const (
	stateResolving   = "resolving"   // reading the song's metadata
	stateChecking    = "checking"    // is it already in Navidrome?
	stateDownloading = "downloading" // Sockseek
	stateVerifying   = "verifying"   // quarantine check
	stateScanning    = "scanning"    // waiting for Navidrome to scan
	stateSharing     = "sharing"     // createShare
	stateDone        = "done"
	stateFailed      = "failed"
)

func terminal(state string) bool { return state == stateDone || state == stateFailed }

// Job is one song or album being grabbed. It is saved to jobs.json with the same field names the
// Node version used, so existing files load unchanged. Times are Unix milliseconds.
type Job struct {
	Key             string `json:"key"`
	Link            Link   `json:"link"`
	Origin          string `json:"origin"`
	State           string `json:"state"`
	Meta            *Meta  `json:"meta"`
	Error           string `json:"error,omitempty"`
	Detail          string `json:"detail,omitempty"`
	Created         int64  `json:"created"`
	Updated         int64  `json:"updated"`
	Finished        int64  `json:"finished,omitempty"`
	SockseekJobID   string `json:"sockseekJobId,omitempty"`
	SockseekSkipped bool   `json:"sockseekSkipped,omitempty"`
	DownloadPath    string `json:"downloadPath,omitempty"`
	LibraryPath     string `json:"libraryPath,omitempty"`
	SongID          string `json:"songId,omitempty"`
	ShareID         string `json:"shareId,omitempty"`
	ShareURL        string `json:"shareUrl,omitempty"`

	Tracks []AlbumTrack `json:"tracks,omitempty"` // albums only; Meta.Title is then the album
}

func nowMillis() int64 { return time.Now().UnixMilli() }

// store holds the jobs and saves them to disk. Only a job's own pipeline changes a job,
// always through update; everyone else reads copies from get and list.
type store struct {
	file string

	mu        sync.Mutex
	jobs      map[string]*Job
	starts    []time.Time // job starts in the last hour, for MAX_NEW_JOBS_PER_HOUR
	saveTimer *time.Timer
}

func newStore(file string) *store {
	return &store{file: file, jobs: map[string]*Job{}}
}

func (st *store) get(key string) (Job, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	j, ok := st.jobs[key]
	if !ok {
		return Job{}, false
	}
	return *j, true
}

// list returns up to n jobs, most recently updated first.
func (st *store) list(n int) []Job {
	st.mu.Lock()
	all := make([]Job, 0, len(st.jobs))
	for _, j := range st.jobs {
		all = append(all, *j)
	}
	st.mu.Unlock()
	sort.Slice(all, func(a, b int) bool { return all[a].Updated > all[b].Updated })
	return all[:min(n, len(all))]
}

// update changes a job. Changes are saved with the next state change.
func (st *store) update(job *Job, change func(*Job)) {
	st.mu.Lock()
	change(job)
	st.mu.Unlock()
}

// setState moves a job to a new state, logs it and schedules a save.
func (st *store) setState(job *Job, state string) {
	st.update(job, func(j *Job) {
		j.State = state
		j.Updated = nowMillis()
		if terminal(state) {
			j.Finished = j.Updated
		}
	})
	st.save()
	if job.Error != "" {
		log.Printf("[%s] -> %s: %s", job.Key, state, job.Error)
	} else {
		log.Printf("[%s] -> %s", job.Key, state)
	}
}

// prune removes the oldest finished jobs once there are more than high, down to low.
// Call with st.mu held.
func (st *store) prune(high, low int) {
	if len(st.jobs) <= high {
		return
	}
	var finished []*Job
	for _, j := range st.jobs {
		if terminal(j.State) {
			finished = append(finished, j)
		}
	}
	sort.Slice(finished, func(a, b int) bool { return finished[a].Updated < finished[b].Updated })
	for _, j := range finished {
		if len(st.jobs) <= low {
			return
		}
		delete(st.jobs, j.Key)
	}
}

// flush writes pending changes now (at shutdown).
func (st *store) flush() {
	st.mu.Lock()
	pending := st.saveTimer != nil && st.saveTimer.Stop()
	st.mu.Unlock()
	if pending {
		st.write()
	}
}

// save writes jobs.json half a second after the last change.
func (st *store) save() {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.saveTimer != nil {
		st.saveTimer.Stop()
	}
	st.saveTimer = time.AfterFunc(500*time.Millisecond, st.write)
}

func (st *store) write() {
	st.mu.Lock()
	list := make([]*Job, 0, len(st.jobs))
	for _, j := range st.jobs {
		list = append(list, j)
	}
	data, err := json.Marshal(list)
	st.mu.Unlock()
	if err == nil {
		tmp := st.file + ".tmp"
		if err = os.WriteFile(tmp, data, 0o644); err == nil {
			err = os.Rename(tmp, st.file)
		}
	}
	if err != nil {
		log.Printf("[jobs] save failed: %v", err)
	}
}

// load reads jobs.json. Jobs that were still running are marked as interrupted.
func (st *store) load() {
	data, err := os.ReadFile(st.file)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("[jobs] load failed: %v", err)
		}
		return
	}
	var list []*Job
	if err := json.Unmarshal(data, &list); err != nil {
		log.Printf("[jobs] load failed: %v", err)
		return
	}
	for _, j := range list {
		if !terminal(j.State) {
			j.State = stateFailed
			j.Error = "Interrupted by a restart"
		}
		st.jobs[j.Key] = j
	}
	log.Printf("[jobs] loaded %d", len(st.jobs))
}

// ensureJob returns the existing job for the link, or starts one. A failed job is restarted
// when retry is set or RETRY_AFTER_S has passed; an album with missing tracks only when retry is
// set. When the hourly limit is reached it returns
// an unsaved failed job.
func (s *Server) ensureJob(link Link, retry bool) Job {
	st := s.jobs
	st.mu.Lock()
	existing, ok := st.jobs[link.Key]
	stale := ok && existing.State == stateFailed && (retry || time.Since(time.UnixMilli(existing.Updated)) > s.cfg.RetryAfter)
	stale = stale || (ok && retry && existing.partial())
	if ok && !stale {
		defer st.mu.Unlock()
		return *existing
	}

	hourAgo := time.Now().Add(-time.Hour)
	for len(st.starts) > 0 && st.starts[0].Before(hourAgo) {
		st.starts = st.starts[1:]
	}
	if len(st.starts) >= s.cfg.MaxNewJobsPerHour {
		defer st.mu.Unlock()
		if ok {
			return *existing
		}
		return Job{Key: link.Key, Link: link, State: stateFailed, Error: "Rate limit reached, try again later", Updated: nowMillis()}
	}
	st.starts = append(st.starts, time.Now())

	now := nowMillis()
	job := &Job{Key: link.Key, Link: link, Origin: link.Origin, State: stateResolving, Created: now, Updated: now}
	st.jobs[link.Key] = job
	st.prune(500, 400)
	snapshot := *job
	st.mu.Unlock()

	go s.run(job)
	return snapshot
}

// run runs a job's pipeline and records its failure.
func (s *Server) run(job *Job) {
	pipeline := s.runSong
	if job.Link.Album {
		pipeline = s.runAlbum
	}
	if err := pipeline(context.Background(), job); err != nil {
		msg := failureMessage(job.Key, err)
		s.jobs.update(job, func(j *Job) { j.Error = msg })
		s.jobs.setState(job, stateFailed)
	}
}

// runSong is a single song's pipeline.
func (s *Server) runSong(ctx context.Context, job *Job) error {
	st := s.jobs
	st.setState(job, stateResolving)
	meta, err := s.resolveMeta(ctx, job.Link)
	if err != nil {
		return err
	}
	st.update(job, func(j *Job) { j.Meta = meta })

	st.setState(job, stateChecking)
	song, err := s.findInLibrary(ctx, meta, "")
	if err != nil {
		return err
	}
	if song == nil {
		if song, err = s.fetchSong(ctx, job); err != nil {
			return err
		}
	}
	return s.share(ctx, job, []string{song.ID})
}

// fetchSong downloads and checks a single song, and waits until Navidrome has it.
func (s *Server) fetchSong(ctx context.Context, job *Job) (*Song, error) {
	st := s.jobs
	st.setState(job, stateDownloading)
	g := grab{key: job.Key, meta: job.Meta}
	libraryPath, err := s.fetchFromSoulseek(ctx, job, g)
	if s.canFallBack(g.meta, err) {
		st.update(job, func(j *Job) { j.Detail = "YouTube" })
		st.setState(job, stateDownloading)
		libraryPath, err = s.fetchFromYouTube(ctx, g, err)
	}
	if err != nil {
		return nil, err
	}
	st.update(job, func(j *Job) { j.LibraryPath = libraryPath })

	st.setState(job, stateScanning)
	songs, err := s.waitForLibrary(ctx, job.Key, []*Meta{job.Meta}, "")
	if err != nil {
		return nil, err
	}
	if songs[0] == nil {
		return nil, userErr(s.scanTimeoutMessage())
	}
	return songs[0], nil
}

// fetchFromSoulseek downloads a single song and, with a quarantine, checks it and moves it into
// the library.
func (s *Server) fetchFromSoulseek(ctx context.Context, job *Job, g grab) (libraryPath string, err error) {
	st := s.jobs
	file, err := s.download(ctx, g, func(sockseekJobID, detail string) {
		st.update(job, func(j *Job) { j.SockseekJobID, j.Detail = sockseekJobID, detail })
	})
	if err != nil {
		return "", err
	}
	st.update(job, func(j *Job) { j.DownloadPath, j.SockseekSkipped = file.path, file.skipped })
	if !s.needsCheck(job.Key, file) {
		return "", nil
	}
	st.setState(job, stateVerifying)
	return s.verifyAndMove(ctx, g, file)
}

// share creates the job's share and finishes the job.
func (s *Server) share(ctx context.Context, job *Job, songIDs []string) error {
	s.jobs.setState(job, stateSharing)
	shareID, shareURL, err := s.createShare(ctx, songIDs)
	if err != nil {
		return err
	}
	s.jobs.update(job, func(j *Job) {
		j.SongID, j.ShareID, j.ShareURL, j.Error = songIDs[0], shareID, shareURL, ""
	})
	s.jobs.setState(job, stateDone)
	return nil
}

// failureMessage logs err and returns the message people may see.
func failureMessage(key string, err error) string {
	var ue *userError
	if !errors.As(err, &ue) {
		log.Printf("[%s] %v", key, err)
		return "Unexpected error"
	}
	if ue.detail != "" {
		log.Printf("[%s] %s (%s)", key, ue.msg, ue.detail)
	} else {
		log.Printf("[%s] %s", key, ue.msg)
	}
	return ue.msg
}

// waitFor polls the job until done(job) is true or the time is up, and returns the latest copy.
// A job that is not stored (refused by the rate limit) is returned as it is.
func (s *Server) waitFor(job Job, done func(Job) bool, limit time.Duration) Job {
	end := time.Now().Add(limit)
	for !done(job) && time.Now().Before(end) {
		time.Sleep(100 * time.Millisecond)
		latest, ok := s.jobs.get(job.Key)
		if !ok {
			break
		}
		job = latest
	}
	return job
}
