package hls

import (
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildPlan(t *testing.T) {
	in := Input{
		Renditions: []Rendition{
			{File: "/out/a_1080.mp4", AudioLanguages: []string{"no", "en"}, AudioNames: []string{"Norsk", "English"}},
			{File: "/out/a_540.mp4", AudioLanguages: []string{"en", "de"}, AudioNames: []string{"English", "Deutsch"}},
			{File: "/out/a_360.mp4"},
		},
		Subtitles: map[string]string{"no": "/out/no.srt"},
		OutputDir: "/pkg",
		WorkDir:   "/pkg/.work",
	}

	p, err := buildPlan(in, []int{1080, 540, 360}, []string{"no"})
	require.NoError(t, err)

	assert.Equal(t, "cmaf/index.m3u8", p.result.Master)
	// Each language is packaged once, from the first rendition that has it.
	assert.Equal(t, []string{"no", "en", "de"}, p.result.AudioLanguages)
	assert.Equal(t, []string{"no"}, p.result.SubtitleLanguages)
	assert.Equal(t, map[string]string{"no": "subs/no.vtt"}, p.result.SubtitleFiles)

	// 3 videos + 3 audio tracks.
	assert.Len(t, p.demuxes, 6)
	assert.Equal(t, []string{"-map", "0:a:1", "-c", "copy", "-vn"}, p.demuxes[4].args, "German is the 540p file's second track")
	assert.Len(t, p.streams, 7)

	// Everything the master references sits below its folder.
	for _, s := range p.streams {
		for _, field := range strings.Split(s, ",") {
			k, v, _ := strings.Cut(field, "=")
			switch k {
			case "init_segment", "segment_template":
				assert.True(t, strings.HasPrefix(v, "/pkg/cmaf/"), s)
			case "playlist_name":
				assert.False(t, strings.HasPrefix(v, "/") || strings.Contains(v, ".."), s)
				assert.NotEqual(t, "index.m3u8", path.Base(v), "the stream-proxy takes every index.m3u8 for a master")
			}
		}
	}
	assert.Contains(t, p.packagerFlags, "/pkg/cmaf/index.m3u8")
	assert.Contains(t, strings.Join(p.packagerFlags, " "), "--default_language no")
}

func TestBuildPlanErrors(t *testing.T) {
	_, err := buildPlan(Input{}, nil, nil)
	assert.ErrorIs(t, err, ErrInvalidInput)

	in := Input{Renditions: []Rendition{{File: "a"}, {File: "b"}}}
	_, err = buildPlan(in, []int{720, 720}, nil)
	assert.Error(t, err, "two renditions with one height would overwrite each other")

	_, err = buildPlan(in, []int{720}, nil)
	assert.Error(t, err)
}
