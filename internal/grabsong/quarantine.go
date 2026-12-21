package grabsong

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/quite-frasmotic/navilinks/internal/web"
)

// demuxers maps file extensions to the ffmpeg demuxer used to read them. The demuxer is forced
// so a file cannot pick its own format: unforced, ffprobe detects an ffconcat playlist named
// .mp3 as concat and opens the files it lists.
var demuxers = map[string]string{
	"flac": "flac", "mp3": "mp3", "m4a": "mov", "aac": "aac",
	"ogg": "ogg", "oga": "ogg", "opus": "ogg",
	"wav": "wav", "aiff": "aiff", "aif": "aiff", "wv": "wv",
}

var supportedExtensions = func() string {
	var exts []string
	for ext := range demuxers {
		exts = append(exts, ext)
	}
	slices.Sort(exts)
	return strings.Join(exts, ", ")
}()

// probe is the part of ffprobe's JSON output that the checks use.
type probe struct {
	Streams []struct {
		CodecType   string `json:"codec_type"`
		CodecName   string `json:"codec_name"`
		Duration    string `json:"duration"`
		Disposition struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
	} `json:"streams"`
	Format struct {
		FormatName string `json:"format_name"`
		Duration   string `json:"duration"`
	} `json:"format"`
}

// needsCheck reports whether there is a file in quarantine to check.
func (s *Server) needsCheck(key string, file downloaded) bool {
	if s.cfg.QuarantineDir != "" && file.path == "" {
		log.Printf("[%s] Sockseek reported no file; nothing to verify", key)
	}
	return s.cfg.QuarantineDir != "" && file.path != ""
}

// verifyAndMove checks the downloaded file in quarantine, moves it into the library and
// returns its new path.
// File and folder names come from Soulseek peers, so every path is kept inside its root,
// and nothing is followed through a symlink.
func (s *Server) verifyAndMove(ctx context.Context, g grab, download downloaded) (libraryPath string, err error) {
	cfg := s.cfg
	q, err := filepath.EvalSymlinks(cfg.QuarantineDir)
	if err != nil {
		return "", err
	}
	lib, err := filepath.EvalSymlinks(cfg.LibraryDir)
	if err != nil {
		return "", err
	}

	// Sockseek reports its own path; map it onto ours.
	rel, ok := relativeTo(cfg.SockseekOutputDir, download.path)
	if !ok {
		return "", userErr("Download rejected: file is outside the quarantine folder", download.path)
	}
	file := filepath.Join(q, filepath.FromSlash(rel))
	if !inside(q, file) {
		return "", userErr("Download rejected: file is outside the quarantine folder", download.path)
	}

	st, err := os.Lstat(file)
	if err != nil {
		if download.skipped {
			log.Printf("[%s] Sockseek skipped the download and %s is not in quarantine; nothing to verify", g.key, file)
			return "", nil
		}
		return "", userErr("Downloaded file not found in quarantine", err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		os.Remove(file) // removes the link, not its target
		return "", userErr("Download rejected: not a regular file", file)
	}
	if !st.Mode().IsRegular() {
		return "", userErr("Download rejected: not a regular file", file)
	}
	if real, err := filepath.EvalSymlinks(file); err != nil || !inside(q, real) {
		return "", userErr("Download rejected: file is outside the quarantine folder", file)
	}

	reject := func(reason string, detail any) error {
		os.Remove(file)
		pruneSongFolders(g, file, q)
		return userErr("Download rejected: "+reason, detail)
	}

	ext := extension(file)
	if !slices.Contains(cfg.AllowedExtensions, ext) || demuxers[ext] == "" {
		shown := ext
		if shown == "" {
			shown = "(none)"
		}
		return "", reject(fmt.Sprintf(".%s is not an allowed file type", shown), file)
	}
	if st.Size() > cfg.MaxFileBytes {
		return "", reject(fmt.Sprintf("file is larger than %d MB", cfg.MaxFileBytes/1048576), file)
	}

	info, err := s.ffprobe(ctx, file, demuxers[ext])
	if err != nil {
		return "", reject(fmt.Sprintf("not a valid .%s file", ext), fmt.Sprintf("%s: %v", file, err))
	}
	var audio []int
	var other []string
	for i, st := range info.Streams {
		switch {
		case st.CodecType == "audio":
			audio = append(audio, i)
		case st.CodecType == "video" && st.Disposition.AttachedPic == 1: // embedded cover art
		default:
			other = append(other, st.CodecType)
		}
	}
	if len(audio) != 1 {
		return "", reject(fmt.Sprintf("expected one audio stream, found %d", len(audio)), file)
	}
	if len(other) > 0 {
		return "", reject(fmt.Sprintf("unexpected %s stream", strings.Join(other, ", ")), file)
	}

	stream := info.Streams[audio[0]]
	durationText := info.Format.Duration
	if durationText == "" {
		durationText = stream.Duration
	}
	duration, err := strconv.ParseFloat(durationText, 64)
	if err != nil || duration <= 0 {
		return "", reject("could not read the duration", file)
	}
	expected := g.meta.DurationSec
	if expected > 0 && math.Abs(duration-float64(expected)) > float64(cfg.DurationTolerance) {
		return "", reject(fmt.Sprintf("length %s does not match %s", fmtDuration(duration), fmtDuration(float64(expected))), file)
	}

	dest := filepath.Join(lib, filepath.FromSlash(rel))
	if g.folder != "" {
		dest = filepath.Join(lib, g.folder, g.name+"."+ext)
	}
	if !inside(lib, dest) {
		return "", reject("unsafe file name", dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", userErr("Could not move the file into the library", err)
	}
	if real, err := filepath.EvalSymlinks(filepath.Dir(dest)); err != nil || !inside(lib, real) {
		return "", reject("unsafe folder name", dest)
	}

	if _, err := os.Lstat(dest); err == nil {
		log.Printf("[%s] %s already exists; keeping it", g.key, dest)
		os.Remove(file)
	} else {
		if err := linkOrCopy(file, dest); err != nil {
			return "", userErr("Could not move the file into the library", fmt.Sprintf("%s: %v", dest, err))
		}
		os.Remove(file)
		log.Printf("[%s] verified (%s, %s, %d s) -> %s", g.key, info.Format.FormatName, stream.CodecName, int(math.Round(duration)), dest)
	}
	pruneSongFolders(g, file, q)
	return dest, nil
}

// relativeTo returns p relative to dir (both slash-separated), and false if p is not inside dir.
func relativeTo(dir, p string) (string, bool) {
	dir, p = path.Clean(dir), path.Clean(p)
	rel, found := strings.CutPrefix(p, strings.TrimSuffix(dir, "/")+"/")
	if !found || rel == "" {
		return "", false
	}
	return rel, true
}

// inside reports whether p is below root.
func inside(root, p string) bool {
	return strings.HasPrefix(p, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}

// extension returns the lowercased extension without the dot ("" for ".bashrc").
func extension(file string) string {
	base := filepath.Base(file)
	i := strings.LastIndex(base, ".")
	if i <= 0 {
		return ""
	}
	return strings.ToLower(base[i+1:])
}

// ffprobe reads the file with the given demuxer and file access only, without a shell.
func (s *Server) ffprobe(ctx context.Context, file, demuxer string) (*probe, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.FFprobeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-protocol_whitelist", "file",
		"-f", demuxer, "-show_format", "-show_streams", "-of", "json", "file:"+file)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{&stdout, 1 << 20}
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("ffprobe exited with %d: %s", exit.ExitCode(), msg)
		}
		return nil, err
	}
	var info probe
	if err := json.Unmarshal(stdout.Bytes(), &info); err != nil {
		return nil, errors.New("ffprobe output is not JSON")
	}
	return &info, nil
}

// limitedWriter fails once more than n bytes were written.
type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if len(p) > l.n {
		return 0, errors.New("output too large")
	}
	l.n -= len(p)
	return l.w.Write(p)
}

// linkOrCopy hard-links src to dst, or copies it when they are on different mounts.
// Neither overwrites an existing dst.
func linkOrCopy(src, dst string) error {
	err := os.Link(src, dst)
	if err == nil || !(errors.Is(err, syscall.EXDEV) || errors.Is(err, syscall.EPERM)) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	return out.Close()
}

// pruneSongFolders removes the empty folders a song leaves behind. An album's are removed once
// all its tracks are done, as the other tracks may be about to use them.
func pruneSongFolders(g grab, file, root string) {
	if g.folder == "" {
		pruneEmpty(filepath.Dir(file), root)
	}
}

// pruneEmptyBelow removes dir and the folders in it, except those that have files.
func pruneEmptyBelow(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if entry.IsDir() {
			pruneEmptyBelow(filepath.Join(dir, entry.Name()))
		}
	}
	os.Remove(dir)
}

// pruneEmpty removes empty folders from dir up to, but not including, root.
func pruneEmpty(dir, root string) {
	for inside(root, dir) && os.Remove(dir) == nil {
		dir = filepath.Dir(dir)
	}
}

// fmtDuration is web.FmtDuration, but empty for 0.
func fmtDuration(sec float64) string {
	if math.Round(sec) == 0 {
		return ""
	}
	return web.FmtDuration(sec)
}
