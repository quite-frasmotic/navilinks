package grabsong

import (
	"encoding/binary"
	"errors"
	"os"
)

// atomHeader is the size (4 bytes) and type (4 bytes) every MP4 atom starts with.
const atomHeader = 8

// addM4ATags adds tags that ffmpeg cannot write, as iTunes "freeform" atoms. It relies on
// ffmpeg's layout: the moov atom, which has the tags, comes last, so it can grow in place.
func addM4ATags(file string, tags map[string]string) error {
	var atoms []byte
	for name, value := range tags {
		if value != "" {
			atoms = append(atoms, freeformAtom(name, value)...)
		}
	}
	if len(atoms) == 0 {
		return nil
	}
	f, err := os.OpenFile(file, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	offset, moov, err := lastAtom(f)
	if err != nil {
		return err
	}
	moov, err = insertTags(moov, atoms)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt(moov, offset); err != nil {
		return err
	}
	return f.Close()
}

func atom(kind string, content []byte) []byte {
	return append(append(binary.BigEndian.AppendUint32(nil, uint32(atomHeader+len(content))), kind...), content...)
}

func freeformAtom(name, value string) []byte {
	content := atom("mean", append(make([]byte, 4), "com.apple.iTunes"...))
	content = append(content, atom("name", append(make([]byte, 4), name...))...)
	isText := []byte{0, 0, 0, 1, 0, 0, 0, 0}
	content = append(content, atom("data", append(isText, value...))...)
	return atom("----", content)
}

// lastAtom reads the file's last top-level atom, which must be moov.
func lastAtom(f *os.File) (offset int64, moov []byte, err error) {
	st, err := f.Stat()
	if err != nil {
		return 0, nil, err
	}
	for {
		header := make([]byte, 16)
		if _, err := f.ReadAt(header[:atomHeader], offset); err != nil {
			return 0, nil, err
		}
		size := int64(binary.BigEndian.Uint32(header))
		if size == 1 { // the real size follows, in 8 bytes
			if _, err := f.ReadAt(header, offset); err != nil {
				return 0, nil, err
			}
			size = int64(binary.BigEndian.Uint64(header[atomHeader:]))
		}
		if size < atomHeader || offset+size > st.Size() {
			return 0, nil, errors.New("damaged MP4 file")
		}
		if offset+size == st.Size() {
			if string(header[4:8]) != "moov" {
				return 0, nil, errors.New("MP4 file does not end with its moov atom")
			}
			moov = make([]byte, size)
			_, err := f.ReadAt(moov, offset)
			return offset, moov, err
		}
		offset += size
	}
}

// insertTags adds atoms to the end of moov's tag list, and their size to all atoms around it.
func insertTags(moov, atoms []byte) ([]byte, error) {
	parents := []int{0}
	start, end := atomHeader, len(moov)
	for _, kind := range []string{"udta", "meta", "ilst"} {
		at := findAtom(moov, start, end, kind)
		if at < 0 {
			return nil, errors.New("MP4 file has no " + kind + " atom")
		}
		parents = append(parents, at)
		start, end = at+atomHeader, at+int(binary.BigEndian.Uint32(moov[at:]))
		if kind == "meta" {
			start += 4 // version and flags
		}
	}
	for _, at := range parents {
		size := binary.BigEndian.Uint32(moov[at:])
		binary.BigEndian.PutUint32(moov[at:], size+uint32(len(atoms)))
	}
	grown := append([]byte{}, moov[:end]...)
	return append(append(grown, atoms...), moov[end:]...), nil
}

// findAtom returns the position of the first such atom in data[start:end], or -1.
func findAtom(data []byte, start, end int, kind string) int {
	for start+atomHeader <= end {
		size := int(binary.BigEndian.Uint32(data[start:]))
		if size < atomHeader || start+size > end {
			return -1
		}
		if string(data[start+4:start+8]) == kind {
			return start
		}
		start += size
	}
	return -1
}
