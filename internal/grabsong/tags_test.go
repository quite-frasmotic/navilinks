package grabsong

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func ffmpeg(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("ffmpeg", append([]string{"-v", "error", "-y"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %v %s", args, err, out)
	}
}

// TestWriteTags gives files of every type the same tags, whatever tags they had.
func TestWriteTags(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	ctx := context.Background()
	s := &Server{cfg: Config{FFprobeTimeout: 10 * time.Second}}
	dir := t.TempDir()
	cover := filepath.Join(dir, "cover.png")
	ffmpeg(t, "-f", "lavfi", "-i", "color=red:s=16x16", "-frames:v", "1", cover)
	tags := &fileTags{Artist: "Guest; #1", Title: `A = "B" \ C`, Track: 3, albumTags: albumTags{
		Album: "Album", AlbumArtist: variousArtists, Year: "2001", ReleaseDate: "2001"}}

	for ext, codec := range map[string]string{"flac": "flac", "mp3": "libmp3lame", "m4a": "aac", "aac": "aac",
		"ogg": "flac", "opus": "libopus", "wv": "wavpack", "wav": "pcm_s16le", "aiff": "pcm_s16be"} {
		t.Run(ext, func(t *testing.T) {
			file := filepath.Join(dir, "in."+ext)
			args := []string{"-f", "lavfi", "-i", "sine=d=2:r=48000"}
			withCover := ext == "flac" || ext == "mp3" || ext == "m4a"
			if withCover {
				args = append(args, "-i", cover, "-map", "0", "-map", "1", "-c:v", "copy", "-disposition:v", "attached_pic")
			}
			ffmpeg(t, append(args, "-c:a", codec, "-metadata", "title=Old", "-metadata", "album=Old (Deluxe)", "-metadata", "genre=Jazz",
				"-metadata", "MUSICBRAINZ_ALBUMID=old", "-metadata", "ALBUMVERSION=Deluxe", "-metadata", "ALBUMARTISTS=Old", file)...)
			info, err := s.ffprobe(ctx, file, demuxers[ext])
			if err != nil {
				t.Fatal(err)
			}
			out, err := writeTags(ctx, file, t.TempDir(), info, tags)
			if err != nil {
				t.Fatal(err)
			}
			info, err = s.ffprobe(ctx, out, demuxers[extension(out)])
			if err != nil {
				t.Fatal(err)
			}
			got := info.tags()
			for key, want := range map[string]string{"title": tags.Title, "artist": tags.Artist, "album": "Album",
				"album_artist": variousArtists, "track": "3", "date": "2001", "compilation": "1",
				"musicbrainz_albumid": "", "albumversion": "", "albumartists": ""} {
				if got[key] != want {
					t.Errorf("%s = %q, want %q", key, got[key], want)
				}
			}
			if ext != "aac" && ext != "wav" && ext != "aiff" && got["genre"] != "Jazz" {
				t.Errorf("genre was lost: %v", got)
			}
			if audio, other := info.streamTypes(); audio != 1 || len(other) > 0 || info.seconds() < 1.9 {
				t.Errorf("streams: %d audio, other %v, %v s", audio, other, info.seconds())
			}
			if withCover && info.cover() == nil {
				t.Error("cover was lost")
			}
		})
	}
}

// TestWriteAlbumID checks the tags that make a file join an existing album.
func TestWriteAlbumID(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	ctx := context.Background()
	s := &Server{cfg: Config{FFprobeTimeout: 10 * time.Second}}
	tags := &fileTags{Title: "T", albumTags: albumTags{Album: "A", MusicBrainzID: "mbid", Version: "Deluxe"}}
	for ext, name := range map[string]string{"m4a": "musicbrainz album id", "mp3": "musicbrainz album id",
		"flac": "musicbrainz_albumid", "opus": "musicbrainz_albumid", "wv": "musicbrainz_albumid"} {
		file := filepath.Join(t.TempDir(), "in."+ext)
		ffmpeg(t, "-f", "lavfi", "-i", "sine=d=2:r=48000", file)
		info, err := s.ffprobe(ctx, file, demuxers[ext])
		if err != nil {
			t.Fatal(err)
		}
		out, err := writeTags(ctx, file, t.TempDir(), info, tags)
		if err != nil {
			t.Fatalf("%s: %v", ext, err)
		}
		ffmpeg(t, "-xerror", "-i", out, "-f", "null", "-") // still decodes
		info, err = s.ffprobe(ctx, out, demuxers[ext])
		if err != nil {
			t.Fatal(err)
		}
		if got := info.tags(); got[name] != "mbid" || got["albumversion"] != "Deluxe" || got["album"] != "A" {
			t.Errorf("%s: %v", ext, got)
		}
	}
}

func TestOggKeepsCover(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	var img bytes.Buffer
	png.Encode(&img, image.NewGray(image.Rect(0, 0, 300, 300)))
	file := filepath.Join(t.TempDir(), "in.opus")
	ffmpeg(t, "-f", "lavfi", "-i", "sine=d=1:r=48000", "-c:a", "libopus",
		"-metadata", "METADATA_BLOCK_PICTURE="+pictureBlock("image/png", 300, 300, img.Bytes()), file)

	ctx := context.Background()
	s := &Server{cfg: Config{FFprobeTimeout: 10 * time.Second}}
	info, err := s.ffprobe(ctx, file, "ogg")
	if err != nil || info.cover() == nil {
		t.Fatalf("test file has no cover: %v", err)
	}
	out, err := writeTags(ctx, file, t.TempDir(), info, &fileTags{Title: "T"})
	if err != nil {
		t.Fatal(err)
	}
	info, err = s.ffprobe(ctx, out, "ogg")
	if err != nil || info.cover() == nil || info.cover().Width != 300 || info.tags()["title"] != "T" {
		t.Errorf("got %+v, %v", info, err)
	}
}

func TestSameAlbum(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Motomami +", "MOTOMAMI", true}, {"X (Deluxe)", "X", false}, {"봄날", "봄날", true}, {"봄날", "화양연화", false}, {"( )", "", false},
	} {
		if got := sameAlbum(c.a, c.b); got != c.want {
			t.Errorf("sameAlbum(%q, %q) = %v", c.a, c.b, got)
		}
	}
	if d := (itemDate{Year: 2001, Month: 3, Day: 4}).String(); d != "2001-03-04" || !strings.HasPrefix(d, "2001") {
		t.Error(d)
	}
}
