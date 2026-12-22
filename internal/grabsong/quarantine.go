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

// probe is the part of ffprobe's JSON output that the checks and the tagging use.
type probe struct {
	Streams []stream `json:"streams"`
	Format  struct {
		FormatName string            `json:"format_name"`
		Duration   string            `json:"duration"`
		Tags       map[string]string `json:"tags"`
	} `json:"format"`
}

type stream struct {
	CodecType   string            `json:"codec_type"`
	CodecName   string            `json:"codec_name"`
	Duration    string            `json:"duration"`
	Width       int               `json:"width"`
	Height      int               `json:"height"`
	Tags        map[string]string `json:"tags"`
	Disposition struct {
		AttachedPic int `json:"attached_pic"`
	} `json:"disposition"`
}

func (st stream) isCover() bool { return st.CodecType == "video" && st.Disposition.AttachedPic == 1 }

// streamTypes counts the audio streams and lists what is neither audio nor cover art.
func (p *probe) streamTypes() (audio int, other []string) {
	for _, st := range p.Streams {
		switch {
		case st.CodecType == "audio":
			audio++
		case !st.isCover():
			other = append(other, st.CodecType)
		}
	}
	return audio, other
}

func (p *probe) audio() stream {
	i := slices.IndexFunc(p.Streams, func(st stream) bool { return st.CodecType == "audio" })
	if i < 0 {
		return stream{}
	}
	return p.Streams[i]
}

func (p *probe) cover() *stream {
	i := slices.IndexFunc(p.Streams, stream.isCover)
	if i < 0 {
		return nil
	}
	return &p.Streams[i]
}

// seconds is the length, or 0 when unknown.
func (p *probe) seconds() float64 {
	duration, _ := strconv.ParseFloat(firstNonEmpty(p.Format.Duration, p.audio().Duration), 64)
	return duration
}

// tags returns the file's tags with lowercase names. Ogg files have them on the stream.
func (p *probe) tags() map[string]string {
	tags := map[string]string{}
	for _, source := range []map[string]string{p.audio().Tags, p.Format.Tags} {
		for key, value := range source {
			tags[strings.ToLower(key)] = value
		}
	}
	return tags
}

func (p *probe) String() string {
	return fmt.Sprintf("%s, %s, %d s", p.Format.FormatName, p.audio().CodecName, int(math.Round(p.seconds())))
}

// needsCheck reports whether there is a file in quarantine to check.
func (s *Server) needsCheck(key string, file downloaded) bool {
	if s.cfg.QuarantineDir != "" && file.path == "" {
		log.Printf("[%s] Sockseek reported no file; nothing to verify", key)
	}
	return s.cfg.QuarantineDir != "" && file.path != ""
}

// verifyAndMove checks the file Sockseek downloaded into quarantine, moves it into the library
// and returns its new path.
// File and folder names come from Soulseek peers, so every path is kept inside its root,
// and nothing is followed through a symlink.
func (s *Server) verifyAndMove(ctx context.Context, g grab, download downloaded) (libraryPath string, err error) {
	// Sockseek reports its own path; map it onto ours.
	rel, ok := relativeTo(s.cfg.SockseekOutputDir, download.path)
	if !ok {
		return "", userErr("Download rejected: file is outside the quarantine folder", download.path)
	}
	file := filepath.Join(s.cfg.QuarantineDir, filepath.FromSlash(rel))
	if _, err := os.Lstat(file); err != nil && download.skipped && inside(s.cfg.QuarantineDir, file) {
		log.Printf("[%s] Sockseek skipped the download and %s is not in quarantine; nothing to verify", g.key, file)
		return "", nil
	}
	return s.checkAndMove(ctx, g, file)
}

// checkAndMove checks a file in quarantine, gives it the grab's tags, if any, and moves it into
// the library.
func (s *Server) checkAndMove(ctx context.Context, g grab, file string) (libraryPath string, err error) {
	root, err := filepath.EvalSymlinks(s.cfg.QuarantineDir)
	if err != nil {
		return "", err
	}
	if !inside(s.cfg.QuarantineDir, file) {
		return "", userErr("Download rejected: file is outside the quarantine folder", file)
	}
	rel, err := filepath.Rel(s.cfg.QuarantineDir, file)
	if err != nil {
		return "", err
	}
	file = filepath.Join(root, rel)
	if err := checkRegularFile(root, file); err != nil {
		return "", err
	}
	discard := func() {
		os.Remove(file)
		if g.folder == "" { // an album's other tracks may be about to use the same folders
			pruneEmpty(filepath.Dir(file), root)
		}
	}

	info, err := s.checkAudio(ctx, file, g.meta.DurationSec)
	if err != nil {
		discard()
		return "", err
	}
	source := file
	if g.tags != nil {
		dir, err := os.MkdirTemp(root, ".tagging-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(dir)
		if source, err = writeTags(ctx, file, dir, info, g.tags); err != nil {
			discard()
			return "", userErr("Could not write the file's tags", fmt.Sprintf("%s: %v", file, err))
		}
	}
	if g.folder != "" {
		rel = filepath.Join(g.folder, g.name+"."+extension(source))
	}
	dest, err := s.moveToLibrary(g.key, source, rel)
	if err != nil {
		return "", err
	}
	discard()
	log.Printf("[%s] verified (%s) -> %s", g.key, info, dest)
	return dest, nil
}

func checkRegularFile(root, file string) error {
	st, err := os.Lstat(file)
	if err != nil {
		return userErr("Downloaded file not found in quarantine", err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		os.Remove(file) // removes the link, not its target
		return userErr("Download rejected: not a regular file", file)
	}
	if !st.Mode().IsRegular() {
		return userErr("Download rejected: not a regular file", file)
	}
	if real, err := filepath.EvalSymlinks(file); err != nil || !inside(root, real) {
		return userErr("Download rejected: file is outside the quarantine folder", file)
	}
	return nil
}

// checkAudio checks type, size, contents and length. An expected length of 0 is not compared.
func (s *Server) checkAudio(ctx context.Context, file string, expectedSec int) (*probe, error) {
	reject := func(detail any, format string, args ...any) (*probe, error) {
		return nil, userErr("Download rejected: "+fmt.Sprintf(format, args...), detail)
	}
	ext := extension(file)
	if !slices.Contains(s.cfg.AllowedExtensions, ext) || demuxers[ext] == "" {
		return reject(file, ".%s is not an allowed file type", firstNonEmpty(ext, "(none)"))
	}
	st, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if st.Size() > s.cfg.MaxFileBytes {
		return reject(file, "file is larger than %d MB", s.cfg.MaxFileBytes/1048576)
	}
	info, err := s.ffprobe(ctx, file, demuxers[ext])
	if err != nil {
		return reject(fmt.Sprintf("%s: %v", file, err), "not a valid .%s file", ext)
	}
	audio, other := info.streamTypes()
	if audio != 1 {
		return reject(file, "expected one audio stream, found %d", audio)
	}
	if len(other) > 0 {
		return reject(file, "unexpected %s stream", strings.Join(other, ", "))
	}
	duration := info.seconds()
	if duration <= 0 {
		return reject(file, "could not read the duration")
	}
	if expectedSec > 0 && math.Abs(duration-float64(expectedSec)) > float64(s.cfg.DurationTolerance) {
		return reject(file, "length %s does not match %s", fmtDuration(duration), fmtDuration(float64(expectedSec)))
	}
	return info, nil
}

// moveToLibrary links or copies source to rel in the library. A file that is already there is kept.
func (s *Server) moveToLibrary(key, source, rel string) (string, error) {
	root, err := filepath.EvalSymlinks(s.cfg.LibraryDir)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(root, rel)
	if !inside(root, dest) {
		return "", userErr("Download rejected: unsafe file name", dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", userErr("Could not move the file into the library", err)
	}
	if real, err := filepath.EvalSymlinks(filepath.Dir(dest)); err != nil || (real != root && !inside(root, real)) {
		return "", userErr("Download rejected: unsafe folder name", dest)
	}
	if _, err := os.Lstat(dest); err == nil {
		log.Printf("[%s] %s already exists; keeping it", key, dest)
		return dest, nil
	}
	if err := linkOrCopy(source, dest); err != nil {
		return "", userErr("Could not move the file into the library", fmt.Sprintf("%s: %v", dest, err))
	}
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
	output, err := runTool(ctx, 1<<20, "ffprobe", "-v", "error", "-protocol_whitelist", "file",
		"-f", demuxer, "-show_format", "-show_streams", "-of", "json", "file:"+file)
	if err != nil {
		return nil, err
	}
	var info probe
	if err := json.Unmarshal(output, &info); err != nil {
		return nil, errors.New("ffprobe output is not JSON")
	}
	return &info, nil
}

// runTool runs a program without a shell and returns its output, at most maxOutput bytes.
func runTool(ctx context.Context, maxOutput int, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{&stdout, maxOutput}
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("%s exited with %d: %s", name, exit.ExitCode(), msg)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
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

// pruneEmpty removes empty folders from dir up to, but not including, root.
func pruneEmpty(dir, root string) {
	for inside(root, dir) && os.Remove(dir) == nil {
		dir = filepath.Dir(dir)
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

// fmtDuration is web.FmtDuration, but empty for 0.
func fmtDuration(sec float64) string {
	if math.Round(sec) == 0 {
		return ""
	}
	return web.FmtDuration(sec)
}
