package grabsong

import (
	"context"
	"fmt"
	"log"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	maxAlbumTracks    = 100 // one link must not queue an unbounded number of downloads
	parallelDownloads = 3
	maxNameBytes      = 150 // leaves room for a track number and extension in a 255-byte file name
)

// AlbumTrack is one track of an album job. Error says why it is missing from the library.
type AlbumTrack struct {
	Meta        *Meta  `json:"meta"`
	SongID      string `json:"songId,omitempty"`
	LibraryPath string `json:"libraryPath,omitempty"`
	Error       string `json:"error,omitempty"`
}

// inLibrary counts the album's tracks that Navidrome has.
func (j Job) inLibrary() int {
	n := 0
	for _, t := range j.Tracks {
		if t.SongID != "" {
			n++
		}
	}
	return n
}

// partial reports whether an album was shared without some of its tracks.
func (j Job) partial() bool { return j.State == stateDone && j.inLibrary() < len(j.Tracks) }

// updateTrack changes one track. It replaces the slice, since copies of the job share it.
func (st *store) updateTrack(job *Job, i int, change func(*AlbumTrack)) {
	st.update(job, func(j *Job) {
		j.Tracks = slices.Clone(j.Tracks)
		change(&j.Tracks[i])
	})
}

// runAlbum is an album job's pipeline. Tracks that fail are left out; the album fails only
// when none of its tracks end up in the library.
func (s *Server) runAlbum(ctx context.Context, job *Job) error {
	st := s.jobs
	st.setState(job, stateResolving)
	meta, tracks, err := s.resolveAlbum(ctx, job.Link)
	if err != nil {
		return err
	}
	st.update(job, func(j *Job) { j.Meta, j.Tracks = meta, tracks })

	st.setState(job, stateChecking)
	if err := s.matchTracks(ctx, job); err != nil {
		return err
	}
	if job.inLibrary() < len(job.Tracks) {
		st.setState(job, stateDownloading)
		if err := s.downloadMissing(ctx, job); err != nil {
			return err
		}
		if err := s.scanForTracks(ctx, job); err != nil {
			return err
		}
	}
	return s.shareAlbum(ctx, job)
}

// albumToMatch is the album its tracks must be on to count as in the library, so that an album
// is complete in Navidrome even when some songs are also on a compilation. Any album will do for
// playlists, and without a quarantine, where the files keep whatever tags they have.
func (s *Server) albumToMatch(job *Job) string {
	if s.cfg.QuarantineDir == "" || job.Tracks[0].Meta.Album != job.Meta.Title {
		return ""
	}
	return job.Meta.Title
}

// matchTracks finds the tracks Navidrome already has.
func (s *Server) matchTracks(ctx context.Context, job *Job) error {
	for i, t := range job.Tracks {
		song, err := s.findInLibrary(ctx, t.Meta, s.albumToMatch(job))
		if err != nil {
			return err
		}
		if song != nil {
			s.jobs.updateTrack(job, i, func(t *AlbumTrack) { t.SongID = song.ID })
		}
	}
	return nil
}

// downloadMissing downloads the tracks that are not in the library, a few at a time.
func (s *Server) downloadMissing(ctx context.Context, job *Job) error {
	shared, err := s.albumTagsFor(ctx, job.Meta)
	if err != nil {
		return err
	}
	folder := albumFolder(job.Meta)
	missing := len(job.Tracks) - job.inLibrary()
	finished := 0
	progress := func(j *Job) { j.Detail = fmt.Sprintf("%d of %d tracks", finished, missing) }
	s.jobs.update(job, progress)

	slots := make(chan struct{}, parallelDownloads)
	var wg sync.WaitGroup
	for i, t := range job.Tracks {
		if t.SongID != "" {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			g := grab{key: fmt.Sprintf("%s #%d", job.Key, i+1), meta: t.Meta, folder: folder, name: trackFile(i+1, t.Meta),
				tags: &fileTags{albumTags: shared, Artist: t.Meta.Artist, Title: t.Meta.Title, Track: i + 1}}
			libraryPath, err := s.downloadTrack(ctx, g)
			s.jobs.updateTrack(job, i, func(t *AlbumTrack) {
				t.LibraryPath = libraryPath
				if err != nil {
					t.Error = failureMessage(g.key, err)
				}
			})
			s.jobs.update(job, func(j *Job) { finished++; progress(j) })
		})
	}
	wg.Wait()
	if s.cfg.QuarantineDir != "" {
		pruneEmptyBelow(filepath.Join(s.cfg.QuarantineDir, folder))
	}
	return nil
}

func (s *Server) downloadTrack(ctx context.Context, g grab) (libraryPath string, err error) {
	libraryPath, err = s.trackFromSoulseek(ctx, g)
	if s.canFallBack(g.meta, err) {
		return s.fetchFromYouTube(ctx, g, err)
	}
	return libraryPath, err
}

func (s *Server) trackFromSoulseek(ctx context.Context, g grab) (libraryPath string, err error) {
	file, err := s.download(ctx, g, func(string, string) {})
	if err != nil || !s.needsCheck(g.key, file) {
		return "", err
	}
	return s.verifyAndMove(ctx, g, file)
}

// scanForTracks waits until Navidrome has the downloaded tracks.
func (s *Server) scanForTracks(ctx context.Context, job *Job) error {
	var indexes []int
	var wanted []*Meta
	for i, t := range job.Tracks {
		if t.SongID == "" && t.Error == "" {
			indexes, wanted = append(indexes, i), append(wanted, t.Meta)
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	s.jobs.setState(job, stateScanning)
	songs, err := s.waitForLibrary(ctx, job.Key, wanted, s.albumToMatch(job))
	if err != nil {
		return err
	}
	// A file that was there before may have other album tags.
	if err := s.findMissing(ctx, wanted, "", songs); err != nil {
		return err
	}
	for n, song := range songs {
		s.jobs.updateTrack(job, indexes[n], func(t *AlbumTrack) {
			if song == nil {
				t.Error = s.scanTimeoutMessage()
			} else {
				t.SongID = song.ID
			}
		})
	}
	warnIfSplit(job.Key, songs)
	return nil
}

func warnIfSplit(key string, songs []*Song) {
	albums := map[string]bool{}
	for _, song := range songs {
		if song != nil {
			albums[song.AlbumID] = true
		}
	}
	if len(albums) > 1 {
		log.Printf("[%s] Navidrome shows the new tracks as %d albums", key, len(albums))
	}
}

func (s *Server) shareAlbum(ctx context.Context, job *Job) error {
	var ids []string
	firstError := ""
	for i, t := range job.Tracks {
		if t.SongID != "" {
			ids = append(ids, t.SongID)
			continue
		}
		log.Printf("[%s] missing track %d, %s: %s", job.Key, i+1, t.Meta.Title, t.Error)
		firstError = firstNonEmpty(firstError, t.Error)
	}
	if len(ids) == 0 {
		return userErr("No track could be added: " + firstError)
	}
	return s.share(ctx, job, ids)
}

// ------------------------------------------------------------- file names

// albumFolder is the library subfolder an album's tracks go into.
func albumFolder(album *Meta) string {
	return safeName(album.Artist + " - " + album.Title)
}

// trackFile is an album track's file name without its extension.
func trackFile(number int, track *Meta) string {
	return fmt.Sprintf("%02d - %s", number, safeName(track.Title))
}

// safeName turns text from a web page into a single file or folder name.
func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, s)
	for len(s) > maxNameBytes {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	if s = strings.Trim(s, " ."); s == "" {
		return "Unknown"
	}
	return s
}

// outputDir is where Sockseek is told to write. Albums get their own folder, in the quarantine too,
// so that cleaning up does not remove folders other jobs are using.
func (s *Server) outputDir(folder string) string {
	if s.cfg.SockseekOutputDir == "" {
		return ""
	}
	return path.Join(s.cfg.SockseekOutputDir, folder)
}
