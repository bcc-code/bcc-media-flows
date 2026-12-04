package scrub

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	markerPrefix = 0xFF
	markerSOI    = 0xD8
	markerEOI    = 0xD9
	markerSOS    = 0xDA
	markerCOM    = 0xFE

	// maxCommentBytes is what fits in a segment: its length field counts itself.
	maxCommentBytes = 0xFFFF - 2
)

var (
	ErrNotJPEG         = errors.New("not a JPEG")
	ErrCommentTooLarge = errors.New("JPEG comment too large")
	ErrNoComment       = errors.New("JPEG has no comment")
)

// InsertComment returns jpeg with a COM segment holding comment right after SOI.
func InsertComment(jpeg, comment []byte) ([]byte, error) {
	if len(jpeg) < 2 || jpeg[0] != markerPrefix || jpeg[1] != markerSOI {
		return nil, ErrNotJPEG
	}
	if len(comment) > maxCommentBytes {
		return nil, fmt.Errorf("%w: %d bytes, at most %d", ErrCommentTooLarge, len(comment), maxCommentBytes)
	}

	out := make([]byte, 0, len(jpeg)+4+len(comment))
	out = append(out, markerPrefix, markerSOI, markerPrefix, markerCOM)
	out = binary.BigEndian.AppendUint16(out, uint16(len(comment)+2))
	out = append(out, comment...)
	return append(out, jpeg[2:]...), nil
}

// ReadComment returns the payload of the first COM segment before the image data.
func ReadComment(jpeg []byte) ([]byte, error) {
	if len(jpeg) < 2 || jpeg[0] != markerPrefix || jpeg[1] != markerSOI {
		return nil, ErrNotJPEG
	}
	for i := 2; i+4 <= len(jpeg); {
		if jpeg[i] != markerPrefix {
			return nil, fmt.Errorf("%w: no marker at byte %d", ErrNotJPEG, i)
		}
		marker := jpeg[i+1]
		if marker == markerPrefix {
			// Fill byte before a marker
			i++
			continue
		}
		if marker == markerSOS || marker == markerEOI {
			break
		}
		length := int(binary.BigEndian.Uint16(jpeg[i+2 : i+4]))
		if length < 2 || i+2+length > len(jpeg) {
			return nil, fmt.Errorf("%w: segment at byte %d runs past the end", ErrNotJPEG, i)
		}
		if marker == markerCOM {
			return bytes.Clone(jpeg[i+4 : i+2+length]), nil
		}
		i += 2 + length
	}
	return nil, ErrNoComment
}

// WriteCommentToFile inserts comment into the JPEG at path. The file is replaced in
// one rename, so a reader never sees it half written.
func WriteCommentToFile(path string, comment []byte, mode os.FileMode) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	data, err = InsertComment(data, comment)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
