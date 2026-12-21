package grabsong

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// canFallBack reports whether a song Soulseek did not deliver may be downloaded from YouTube.
// Problems with the Sockseek daemon are reported instead: they would affect every song.
func (s *Server) canFallBack(meta *Meta, err error) bool {
	var ue *userError
	daemonDown := errors.As(err, &ue) && ue.daemonDown
	return err != nil && !daemonDown && s.cfg.YouTubeFallback && meta.VideoID != ""
}

// fetchFromYouTube downloads the song's video as audio, checks and tags it, and moves it into
// the library. soulseekErr is why the song is not from Soulseek.
func (s *Server) fetchFromYouTube(ctx context.Context, g grab, soulseekErr error) (libraryPath string, err error) {
	reason := failureMessage(g.key, soulseekErr)
	log.Printf("[%s] falling back to YouTube", g.key)
	if g.tags == nil {
		if err := s.tagAsSingle(ctx, &g); err != nil {
			return "", err
		}
	}
	for _, id := range s.videoIDs(ctx, g.meta) {
		if libraryPath, err = s.grabVideo(ctx, g, id); err == nil {
			return libraryPath, nil
		}
		failureMessage(g.key, err)
	}
	return "", userErr(reason + "; the YouTube download failed too")
}

// tagAsSingle gives a song that is not part of an album job its tags and place in the library.
func (s *Server) tagAsSingle(ctx context.Context, g *grab) error {
	album := &Meta{Artist: g.meta.Artist, Title: firstNonEmpty(g.meta.Album, g.meta.Title), Year: g.meta.Year}
	tags, err := s.albumTagsFor(ctx, album)
	if err != nil {
		return err
	}
	g.folder, g.name = albumFolder(album), safeName(g.meta.Title)
	g.tags = &fileTags{albumTags: tags, Artist: g.meta.Artist, Title: g.meta.Title}
	return nil
}

// videoIDs returns the videos to try. On albums YouTube often lists the music video, which can
// differ from the song, so the song itself is looked up first.
func (s *Server) videoIDs(ctx context.Context, meta *Meta) []string {
	if !meta.MusicVideo {
		return []string{meta.VideoID}
	}
	songs, err := s.youtube().Songs(ctx, meta.Artist+" "+meta.Title+" "+meta.Album)
	if err != nil {
		log.Printf("YouTube Music search: %v", err)
	}
	for _, song := range songs {
		if baseTitle(song.Title) == baseTitle(meta.Title) && artistMatches(meta.Artist, song.Artist) {
			return slices.Compact([]string{song.VideoID, meta.VideoID})
		}
	}
	return []string{meta.VideoID}
}

func (s *Server) grabVideo(ctx context.Context, g grab, videoID string) (libraryPath string, err error) {
	dir, err := os.MkdirTemp(s.cfg.QuarantineDir, ".youtube-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	file, err := s.downloadVideo(ctx, dir, videoID)
	if err != nil {
		return "", err
	}
	return s.checkAndMove(ctx, g, file)
}

// squareCover cuts the album cover out of a thumbnail that has bars around it.
const squareCover = `ThumbnailsConvertor+ffmpeg_o:-vf "crop='min(ih,iw*9/16)':'min(ih,iw*9/16)'"`

var ytdlpError = regexp.MustCompile(`(?m)^ERROR: .*$`)

// downloadVideo saves the video's audio in dir. YouTube's Opus stream is kept as it is.
func (s *Server) downloadVideo(ctx context.Context, dir, videoID string) (file string, err error) {
	if !youtubeVideo.MatchString(videoID) {
		return "", userErr("YouTube download failed", "invalid video ID")
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.DownloadTimeout)
	defer cancel()
	args, err := s.ytdlpArgs(dir)
	if err != nil {
		return "", err
	}
	args = append(args, "--", "https://www.youtube.com/watch?v="+videoID)
	cmd := exec.CommandContext(ctx, "yt-dlp", args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir} // none of our passwords
	output, err := cmd.CombinedOutput()
	if err != nil {
		detail := ytdlpError.FindString(string(output))
		return "", userErr("YouTube download failed", firstNonEmpty(detail, err.Error()))
	}
	file = filepath.Join(dir, "audio.opus")
	if _, err := os.Lstat(file); err != nil {
		return "", userErr("YouTube download failed", "no file: "+lastLine(string(output)))
	}
	return file, nil
}

func (s *Server) ytdlpArgs(dir string) ([]string, error) {
	args := []string{"--ignore-config", "--no-cache-dir", "--no-playlist", "--no-progress",
		"--js-runtimes", "quickjs", "--match-filters", "!is_live", "--max-filesize", strconv.FormatInt(s.cfg.MaxFileBytes, 10),
		"--format", "bestaudio[acodec=opus]/bestaudio", "--extract-audio", "--audio-format", "opus",
		"--embed-thumbnail", "--convert-thumbnails", "png", "--postprocessor-args", squareCover,
		"--output", filepath.Join(dir, "audio.%(ext)s")}
	if s.cfg.YouTubeCookies == "" {
		return args, nil
	}
	cookies, err := copyCookies(s.cfg.YouTubeCookies, dir)
	return append(args, "--cookies", cookies), err
}

// copyCookies gives each download its own copy, because yt-dlp writes the cookies back to the file.
func copyCookies(file, dir string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", userErr("YouTube download failed", "YOUTUBE_COOKIES: "+err.Error())
	}
	cookies := filepath.Join(dir, "cookies.txt")
	return cookies, os.WriteFile(cookies, data, 0o600)
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndex(s, "\n")+1:]
}
