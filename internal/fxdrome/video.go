package fxdrome

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// videoBuilder encodes cover art + audio into cached MP4 files, at most FFmpegJobs at a time.
// Concurrent requests for the same track share one encode; a failure is remembered for 30 s.
type videoBuilder struct {
	s     *Server
	slots chan struct{}

	mu   sync.Mutex
	jobs map[string]*videoJob
}

type videoJob struct {
	done chan struct{} // closed when file/err are set
	file string
	err  error
}

func newVideoBuilder(s *Server) *videoBuilder {
	return &videoBuilder{s: s, slots: make(chan struct{}, s.cfg.FFmpegJobs), jobs: map[string]*videoJob{}}
}

// ensure starts (or joins) the encode of track t of share id. Wait on job.done for the result.
func (v *videoBuilder) ensure(id string, t int) *videoJob {
	key := fmt.Sprintf("%s:%d", id, t)
	v.mu.Lock()
	defer v.mu.Unlock()
	if job, ok := v.jobs[key]; ok {
		return job
	}
	job := &videoJob{done: make(chan struct{})}
	v.jobs[key] = job

	go func() {
		job.file, job.err = v.build(id, t)
		close(job.done)
		if job.err == nil {
			v.forget(key)
			return
		}
		log.Printf("[video] %s: %v", key, job.err)
		time.AfterFunc(30*time.Second, func() { v.forget(key) }) // don't retry failures immediately
	}()
	return job
}

func (v *videoBuilder) forget(key string) {
	v.mu.Lock()
	delete(v.jobs, key)
	v.mu.Unlock()
}

// wait blocks until the encode finishes and returns the MP4 path.
func (job *videoJob) wait() (string, error) {
	<-job.done
	return job.file, job.err
}

func (v *videoBuilder) build(id string, t int) (string, error) {
	cfg := v.s.cfg
	t0 := time.Now()
	share, err := v.s.loadShare(id)
	if err != nil {
		return "", err
	}
	if t >= len(share.Tracks) {
		return "", errStatus(404, "no such track")
	}
	track := share.Tracks[t]
	cover := v.s.hasCover(track)

	file := filepath.Join(cfg.CacheDir, cacheKey(cfg, id, t, track, cover)+".mp4")
	if exists(file) {
		return file, nil
	}

	v.slots <- struct{}{}
	defer func() { <-v.slots }()
	if exists(file) {
		return file, nil
	}

	tmp := fmt.Sprintf("%s.%d.tmp.mp4", file, os.Getpid())
	tEnc := time.Now()
	if err := v.ffmpeg(ffmpegArgs(cfg, track, cover, tmp)); err != nil {
		os.Remove(tmp)
		return "", err
	}
	st, err := os.Stat(tmp)
	if err != nil {
		return "", err
	}
	log.Printf("[video] %s:%d encoded: ffmpeg %d ms, total %d ms, %d KiB, cover=%t",
		id, t, time.Since(tEnc).Milliseconds(), time.Since(t0).Milliseconds(), (st.Size()+512)/1024, cover)
	if st.Size() > cfg.MaxBytes {
		os.Remove(tmp)
		return "", errStatus(413, "video is %.1f MiB, over MAX_VIDEO_MB", float64(st.Size())/1048576)
	}
	if err := os.Rename(tmp, file); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return file, nil
}

// cacheKey covers everything that changes the output, so stale files are never served.
// It is the same key the Node version used, so its cached files are reused.
func cacheKey(cfg Config, id string, t int, track Track, cover bool) string {
	sum := sha1.Sum(fmt.Appendf(nil, "%s|%d|%s|%t|%d|%s|%d", id, t, track.UpdatedAt, cover, cfg.Size, cfg.AudioBitrate, cfg.MaxDuration))
	return hex.EncodeToString(sum[:])
}

func ffmpegArgs(cfg Config, track Track, cover bool, out string) []string {
	size := cfg.Size
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-y"}
	// Video source: the cover art, or a plain dark background when the track has none.
	if cover {
		args = append(args, "-loop", "1", "-framerate", "5", "-i", fmt.Sprintf("%s/share/img/%s?size=%d", cfg.InternalURL, track.ID, size))
	} else {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("color=c=0x1f2937:s=%dx%d:r=5", size, size))
	}
	filter := "format=yuv420p"
	if cover {
		filter = fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=black,format=yuv420p", size, size, size, size)
	}
	return append(args,
		"-i", fmt.Sprintf("%s/share/s/%s", cfg.InternalURL, track.ID),
		"-map", "0:v:0", "-map", "1:a:0",
		"-vf", filter,
		"-c:v", "libx264", "-tune", "stillimage", "-preset", "veryfast", "-r", "5",
		"-c:a", "aac", "-b:a", cfg.AudioBitrate,
		"-shortest", "-t", fmt.Sprint(cfg.MaxDuration),
		"-movflags", "+faststart", "-f", "mp4", out,
	)
}

// ffmpeg runs ffmpeg (no shell) and returns the end of its error output on failure.
func (v *videoBuilder) ffmpeg(args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), v.s.cfg.FFmpegTimeout)
	defer cancel()
	var stderr strings.Builder
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(stderr.String())
	if len(msg) > 2000 {
		msg = msg[len(msg)-2000:]
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("ffmpeg exited with %d: %s", exit.ExitCode(), msg)
	}
	return err
}

// cleanCache deletes cached files older than CACHE_TTL_HOURS.
func (v *videoBuilder) cleanCache() {
	entries, err := os.ReadDir(v.s.cfg.CacheDir)
	if err != nil {
		log.Printf("[cache] cleanup failed: %v", err)
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err == nil && time.Since(info.ModTime()) > v.s.cfg.CacheTTL {
			os.RemoveAll(filepath.Join(v.s.cfg.CacheDir, e.Name()))
		}
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
