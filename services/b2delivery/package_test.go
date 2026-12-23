package b2delivery

import (
	"errors"
	"testing"

	"github.com/bcc-code/bcc-media-flows/languages"
	"github.com/stretchr/testify/assert"
)

func validPackage() Package {
	return Package{
		Title:    "MY_TITLE",
		Duration: "00:42:10:00",
		Streams:  []Stream{{Path: MasterPath, Type: StreamTypeCMAF, AudioLanguages: []string{"no"}}},
		Files:    []File{{Path: "mux/MY_TITLE_no_1080.mp4", Mime: "video/mp4"}},
		Subtitles: map[string]string{
			"no": "subs/no.vtt",
		},
	}
}

func TestValidate(t *testing.T) {
	p := validPackage()
	assert.NoError(t, p.Validate())

	cases := map[string]func(*Package){
		"no title":          func(p *Package) { p.Title = " " },
		"zero duration":     func(p *Package) { p.Duration = "00:00:00:00" },
		"no streams":        func(p *Package) { p.Streams = nil },
		"master not index":  func(p *Package) { p.Streams[0].Path = "cmaf/master.m3u8" },
		"absolute file":     func(p *Package) { p.Files[0].Path = "/mux/a.mp4" },
		"parent file":       func(p *Package) { p.Files[0].Path = "../a.mp4" },
		"space in file":     func(p *Package) { p.Files[0].Path = "mux/a b.mp4" },
		"no mime":           func(p *Package) { p.Files[0].Mime = "" },
		"bad subtitle path": func(p *Package) { p.Subtitles["no"] = "subs//no.vtt" },
		"bad chapters path": func(p *Package) { p.ChaptersFile = "../chapters.json" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := validPackage()
			mutate(&p)
			err := p.Validate()
			assert.Error(t, err)
			assert.True(t, errors.Is(err, ErrInvalidPackage))
		})
	}
}

func TestFolderName(t *testing.T) {
	id := "0b6f2c3a-1c1e-4b7e-9a39-2f5d5d8c1e11"
	assert.Equal(t, "MY_TITLE_2026-"+id, FolderName("my title (2026)", id))
	assert.Equal(t, "WAIT...-"+id, FolderName("wait...", id))
	assert.Equal(t, "ASSET-"+id, FolderName("ÆØÅ", id))
	assert.NoError(t, CheckFolder(FolderName("Ein Titel: ÄÖÜ / 1", id)))
	assert.LessOrEqual(t, len(FolderName(string(make([]byte, 300)), id)), 80+1+len(id))
}

func TestCheckFolder(t *testing.T) {
	assert.NoError(t, CheckFolder("A_B.C-1"))
	for _, f := range []string{"", "a b", "/a", "a/", "a/../b", "..", "a//b", "æ"} {
		assert.Error(t, CheckFolder(f), f)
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
