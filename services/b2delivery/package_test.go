package b2delivery

import (
	"testing"

	"github.com/bcc-code/bcc-media-flows/languages"
	"github.com/stretchr/testify/assert"
)

func TestFolderName(t *testing.T) {
	folder := FolderName("My_title", "0b6f2c3a-1c1e-4b7e-9a39-2f5d5d8c1e11")
	assert.Equal(t, "MY_TITLE-0b6f2c3a-1c1e-4b7e-9a39-2f5d5d8c1e11", folder)
	assert.NoError(t, CheckPath(folder))
}

func TestCheckPath(t *testing.T) {
	assert.NoError(t, CheckPath("mux/MY_TITLE-no_1080.mp4"))
	for _, p := range []string{"", "mux/a b.mp4", "mux/æ.mp4", "mux/a?.mp4"} {
		assert.ErrorIs(t, CheckPath(p), ErrInvalidPackage, p)
	}
}

func TestPlatformLanguage(t *testing.T) {
	for in, want := range map[string]string{"nor": "no", "no": "no", "eng": "en", "deu": "de", "nob": "nb", "no-x-tolk": "nb", "yue": "yue", "kha": "kha"} {
		got, err := PlatformLanguage(in)
		assert.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, code := range []string{"xx-not-a-language", "", "und"} {
		_, err := PlatformLanguage(code)
		assert.ErrorIs(t, err, ErrInvalidPackage, code)
	}
	for code := range languages.LanguagesByISO {
		if code == "und" {
			continue
		}
		got, err := PlatformLanguage(code)
		assert.NoError(t, err, code)
		assert.NotEmpty(t, got, code)
	}
}
