package scrub

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		img.Set(x, x%h, color.White)
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75}))
	return buf.Bytes()
}

func TestInsertComment_ReadsBackAndStillDecodes(t *testing.T) {
	original := testJPEG(t, 48, 32)
	comment := Coarse(30_000, 40, 136).Comment()

	withComment, err := InsertComment(original, comment)
	require.NoError(t, err)

	got, err := ReadComment(withComment)
	require.NoError(t, err)
	assert.Equal(t, comment, got)

	// Right after SOI
	assert.Equal(t, []byte{0xFF, 0xD8, 0xFF, 0xFE}, withComment[:4])

	cfg, err := jpeg.DecodeConfig(bytes.NewReader(withComment))
	require.NoError(t, err)
	assert.Equal(t, 48, cfg.Width)
	assert.Equal(t, 32, cfg.Height)
	_, err = jpeg.Decode(bytes.NewReader(withComment))
	require.NoError(t, err)
}

func TestInsertComment_Refuses(t *testing.T) {
	_, err := InsertComment([]byte("PNG not a jpeg"), []byte("{}"))
	assert.ErrorIs(t, err, ErrNotJPEG)

	_, err = InsertComment(testJPEG(t, 8, 8), []byte(strings.Repeat("x", 65534)))
	assert.ErrorIs(t, err, ErrCommentTooLarge)

	_, err = InsertComment(testJPEG(t, 8, 8), []byte(strings.Repeat("x", 65533)))
	assert.NoError(t, err, "the largest comment that fits")
}

func TestReadComment_None(t *testing.T) {
	_, err := ReadComment(testJPEG(t, 8, 8))
	assert.ErrorIs(t, err, ErrNoComment)
}

func TestWriteCommentToFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sheet.jpg")
	require.NoError(t, os.WriteFile(path, testJPEG(t, 16, 16), 0o600))

	require.NoError(t, WriteCommentToFile(path, []byte(`{"scrub":1}`), 0o664))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	got, err := ReadComment(data)
	require.NoError(t, err)
	assert.Equal(t, `{"scrub":1}`, string(got))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o664), info.Mode().Perm())

	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temp file left behind")
}
