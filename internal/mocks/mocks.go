// Package mocks fakes the services navilinks talks to, for local development and tests:
// Navidrome (share pages, artwork, streams, Subsonic API), the Sockseek daemon, Apple's
// iTunes Lookup API, Spotify's embed page, and Bandcamp's and YouTube's pages.
//
// The response shapes follow what navilinks parses; they are not recordings of the real
// services. The package deliberately shares no code with navilinks itself, so a bug in
// navilinks cannot hide behind the same bug in its fakes.
package mocks

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"math"
	"net/http"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// PNG returns a solid-colour square RGB PNG.
func PNG(size int, r, g, b byte) []byte {
	chunk := func(buf *bytes.Buffer, kind string, data []byte) {
		binary.Write(buf, binary.BigEndian, uint32(len(data)))
		body := append([]byte(kind), data...)
		buf.Write(body)
		binary.Write(buf, binary.BigEndian, crc32.ChecksumIEEE(body))
	}
	var raw bytes.Buffer
	for y := 0; y < size; y++ {
		raw.WriteByte(0) // no filter
		for x := 0; x < size; x++ {
			raw.Write([]byte{r, g, b})
		}
	}
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	zw.Write(raw.Bytes())
	zw.Close()

	header := make([]byte, 13)
	binary.BigEndian.PutUint32(header[0:], uint32(size))
	binary.BigEndian.PutUint32(header[4:], uint32(size))
	header[8], header[9] = 8, 2 // 8-bit RGB

	var out bytes.Buffer
	out.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	chunk(&out, "IHDR", header)
	chunk(&out, "IDAT", compressed.Bytes())
	chunk(&out, "IEND", nil)
	return out.Bytes()
}

// WAV returns a 16-bit mono PCM WAV file with a sine tone.
func WAV(seconds float64, hz float64, rate int) []byte {
	n := int(math.Round(seconds * float64(rate)))
	var b bytes.Buffer
	le := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	b.WriteString("RIFF")
	le(uint32(36 + n*2))
	b.WriteString("WAVEfmt ")
	le(uint32(16))
	le(uint16(1)) // PCM
	le(uint16(1)) // mono
	le(uint32(rate))
	le(uint32(rate * 2))
	le(uint16(2))
	le(uint16(16))
	b.WriteString("data")
	le(uint32(n * 2))
	for i := 0; i < n; i++ {
		le(int16(math.Round(math.Sin(2*math.Pi*hz*float64(i)/float64(rate)) * 8000)))
	}
	return b.Bytes()
}
