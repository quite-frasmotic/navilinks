package grabsong

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	taggingTimeout = 5 * time.Minute
	maxCoverBytes  = 20 << 20
	variousArtists = "Various Artists"
)

// albumTags are the tags Navidrome tells albums apart by. All files of an album need the same
// ones, but files from different Soulseek users rarely have them.
type albumTags struct {
	Album         string
	AlbumArtist   string
	Year          string
	ReleaseDate   string
	Version       string
	MusicBrainzID string
}

// fileTags are the tags a file gets before it goes into the library.
type fileTags struct {
	albumTags
	Artist string
	Title  string
	Track  int // 0 when unknown
}

// albumTagsFor returns the tags of the album in Navidrome, so that new tracks join it, or new
// ones when there is no such album yet.
func (s *Server) albumTagsFor(ctx context.Context, album *Meta) (albumTags, error) {
	tags := albumTags{Album: album.Title, AlbumArtist: album.Artist, Year: album.Year, ReleaseDate: album.Year}
	existing, err := s.findAlbum(ctx, album)
	if err != nil || existing == nil {
		return tags, err
	}
	return albumTags{
		Album: existing.Name, AlbumArtist: firstNonEmpty(existing.DisplayArtist, existing.Artist), Year: album.Year,
		ReleaseDate: existing.ReleaseDate.String(), Version: existing.Version, MusicBrainzID: existing.MusicBrainzID,
	}, nil
}

// Album is an album in the Navidrome library.
type Album struct {
	Name          string   `json:"name"`
	Artist        string   `json:"artist"`
	DisplayArtist string   `json:"displayArtist"`
	SongCount     int      `json:"songCount"`
	Version       string   `json:"version"`
	MusicBrainzID string   `json:"musicBrainzId"`
	ReleaseDate   itemDate `json:"releaseDate"`
}

type itemDate struct{ Year, Month, Day int }

func (d itemDate) String() string {
	switch {
	case d.Year == 0:
		return ""
	case d.Month == 0:
		return fmt.Sprintf("%04d", d.Year)
	case d.Day == 0:
		return fmt.Sprintf("%04d-%02d", d.Year, d.Month)
	}
	return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day)
}

// findAlbum returns the largest album with the name and artist, or nil.
func (s *Server) findAlbum(ctx context.Context, album *Meta) (*Album, error) {
	var res struct {
		SearchResult3 struct {
			Album []Album `json:"album"`
		} `json:"searchResult3"`
	}
	params := url.Values{"query": {album.Title}, "songCount": {"0"}, "artistCount": {"0"}, "albumCount": {"50"}}
	if err := s.navidrome.Call(ctx, "search3", params, &res); err != nil {
		return nil, navidromeErr(err)
	}
	var best *Album
	for _, a := range res.SearchResult3.Album {
		if !sameAlbum(a.Name, album.Title) || !artistMatches(album.Artist, firstNonEmpty(a.DisplayArtist, a.Artist)) {
			continue
		}
		if best == nil || a.SongCount > best.SongCount {
			best = &a
		}
	}
	return best, nil
}

// sameAlbum compares whole names: "X (Deluxe)" is not "X".
func sameAlbum(a, b string) bool {
	if norm(a) == "" { // "( )", or a script norm drops
		return strings.EqualFold(a, b)
	}
	return norm(a) == norm(b)
}

// ------------------------------------------------------------- writing

// outputFormat says how a file type is written: by which muxer, with which file extension, and
// whether ffmpeg can store its cover art there as a stream.
type outputFormat struct {
	muxer, ext, codec string
	cover             bool
}

// outputFormats has every extension in demuxers. WAV, AIFF and raw AAC cannot hold all tags:
// the first two become FLAC, which loses nothing, and AAC is put into an M4A container.
var outputFormats = map[string]outputFormat{
	"flac": {"flac", "flac", "copy", true}, "mp3": {"mp3", "mp3", "copy", true},
	"m4a": {"ipod", "m4a", "copy", true}, "aac": {"ipod", "m4a", "copy", true},
	"ogg": {"ogg", "ogg", "copy", false}, "oga": {"ogg", "oga", "copy", false},
	"opus": {"ogg", "opus", "copy", false}, "wv": {"wv", "wv", "copy", false},
	"wav": {"flac", "flac", "flac", true}, "aiff": {"flac", "flac", "flac", true},
	"aif": {"flac", "flac", "flac", true},
}

// keptTags survive from the original file. Everything else is dropped, since leftovers such as
// MusicBrainz IDs would split the album.
var keptTags = regexp.MustCompile(`^(genre|composer|lyricist|lyrics(-[a-z]{3})?|unsyncedlyrics|replaygain_track_(gain|peak)|r128_track_gain)$`)

// writeTags writes a copy of the file with new tags into dir and returns its path. The audio is
// not re-encoded, apart from the lossless conversions in outputFormats.
func writeTags(ctx context.Context, file, dir string, info *probe, tags *fileTags) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, taggingTimeout)
	defer cancel()
	in := extension(file)
	format := outputFormats[in]
	values := tags.values(format.ext)
	for key, value := range info.tags() {
		if keptTags.MatchString(key) {
			values[key] = value
		}
	}
	if format.muxer == "ogg" {
		if picture := oggPicture(ctx, file, in, info); picture != "" {
			values["METADATA_BLOCK_PICTURE"] = picture
		}
	}
	metadata := filepath.Join(dir, "tags.txt")
	if err := os.WriteFile(metadata, ffmetadata(values), 0o600); err != nil {
		return "", err
	}

	out := filepath.Join(dir, "tagged."+format.ext)
	args := []string{"-v", "error", "-nostdin", "-n", "-protocol_whitelist", "file",
		"-f", demuxers[in], "-i", "file:" + file, "-f", "ffmetadata", "-i", "file:" + metadata, "-map", "0:a:0"}
	if format.cover {
		args = append(args, "-map", "0:v:0?", "-c:v", "copy", "-metadata:s:v:0", "comment=Cover (front)")
	}
	args = append(args, "-c:a", format.codec, "-map_metadata", "1", "-map_metadata:s:a:0", "1:g",
		"-map_chapters", "-1", "-f", format.muxer, "file:"+out)
	if _, err := runTool(ctx, 1<<20, "ffmpeg", args...); err != nil {
		return "", err
	}
	if format.ext == "m4a" {
		err := addM4ATags(out, map[string]string{"MusicBrainz Album Id": tags.MusicBrainzID, "ALBUMVERSION": tags.Version})
		return out, err
	}
	return out, nil
}

// values returns the tags under ffmpeg's names, or the format's own where ffmpeg has none.
func (t *fileTags) values(ext string) map[string]string {
	releaseDate, musicBrainzID := "RELEASEDATE", "MUSICBRAINZ_ALBUMID"
	date := t.Year
	switch ext {
	case "mp3":
		releaseDate, musicBrainzID = "TDRL", "MusicBrainz Album Id"
	case "m4a": // has one date, which Navidrome reads as the release date
		releaseDate, date = "date", ""
	}
	values := map[string]string{
		"title": t.Title, "artist": t.Artist, "album": t.Album, "album_artist": t.AlbumArtist, "date": date,
		"ALBUMVERSION": t.Version, musicBrainzID: t.MusicBrainzID,
	}
	values[releaseDate] = t.ReleaseDate
	if t.Track > 0 {
		values["track"] = fmt.Sprint(t.Track)
	}
	if t.AlbumArtist == variousArtists {
		values["compilation"] = "1"
	}
	return values
}

var ffmetadataEscaper = strings.NewReplacer(`\`, `\\`, "=", `\=`, ";", `\;`, "#", `\#`, "\n", "\\\n", "\r", "", "\x00", "")

// ffmetadata is ffmpeg's file format for tags. Values can be too long for an argument.
func ffmetadata(values map[string]string) []byte {
	text := ";FFMETADATA1\n"
	for key, value := range values {
		if value != "" {
			text += ffmetadataEscaper.Replace(key) + "=" + ffmetadataEscaper.Replace(value) + "\n"
		}
	}
	return []byte(text)
}

var coverTypes = map[string]string{"mjpeg": "image/jpeg", "png": "image/png"}

// oggPicture returns the file's cover as the tag Ogg files keep it in: a base64-encoded FLAC
// picture block. ffmpeg reads it but does not write it.
func oggPicture(ctx context.Context, file, ext string, info *probe) string {
	cover := info.cover()
	if cover == nil || coverTypes[cover.CodecName] == "" {
		return ""
	}
	image, err := runTool(ctx, maxCoverBytes, "ffmpeg", "-v", "error", "-nostdin", "-protocol_whitelist", "file,pipe",
		"-f", demuxers[ext], "-i", "file:"+file, "-map", "0:v:0", "-c", "copy", "-f", "image2pipe", "pipe:1")
	if err != nil {
		return ""
	}
	return pictureBlock(coverTypes[cover.CodecName], cover.Width, cover.Height, image)
}

func pictureBlock(mime string, width, height int, image []byte) string {
	const frontCover = 3
	block := binary.BigEndian.AppendUint32(nil, frontCover)
	block = binary.BigEndian.AppendUint32(block, uint32(len(mime)))
	block = append(block, mime...)
	for _, n := range []int{0, width, height, 24, 0, len(image)} { // no description; no palette
		block = binary.BigEndian.AppendUint32(block, uint32(n))
	}
	return base64.StdEncoding.EncodeToString(append(block, image...))
}
