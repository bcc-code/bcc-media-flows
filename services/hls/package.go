// Package hls packages rendition MP4s into CMAF HLS with Shaka Packager,
// without re-encoding.
package hls

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
	"github.com/bcc-code/bcc-media-flows/utils"
)

// SegmentDuration is 3 GOPs of 1.92 s: the VOD renditions use -g 48 at 25 fps.
const SegmentDuration = 5.76

// ErrInvalidInput marks input that cannot be packaged however often it is tried.
var ErrInvalidInput = errors.New("invalid HLS package input")

// Rendition is one muxed MP4: a video track and, in order, its audio tracks.
type Rendition struct {
	File string
	// AudioLanguages are the language codes of the audio tracks, in track order.
	AudioLanguages []string
	// AudioNames are the display names of the audio tracks, in track order.
	AudioNames []string
}

type Input struct {
	Renditions []Rendition
	// Subtitles maps a language code to an SRT or WebVTT file.
	Subtitles map[string]string
	// SubtitleNames maps a language code to the subtitle track's display name.
	SubtitleNames map[string]string
	// OutputDir is the package folder. The master is written to
	// OutputDir/cmaf/index.m3u8, everything it references below it, and each
	// subtitle as a whole file to OutputDir/subs/<lang>.vtt.
	OutputDir string
	// WorkDir is where the package is built before it is moved to OutputDir. It has to
	// be on the same filesystem, outside OutputDir (which gets uploaded) and used by one
	// attempt only. It is removed afterwards.
	WorkDir string
}

type Result struct {
	// Master is the master playlist, relative to OutputDir.
	Master            string
	AudioLanguages    []string
	SubtitleLanguages []string
	// SubtitleFiles maps a language to its WebVTT file, relative to OutputDir.
	SubtitleFiles map[string]string
}

// demux is one ffmpeg stream copy into a single-track file.
type demux struct {
	in, out string
	args    []string
}

// plan is everything Package runs, in order.
type plan struct {
	demuxes       []demux
	subtitles     []demux
	streams       []string
	defaultLang   string
	result        Result
	cmafDir       string
	packagerFlags []string
}

func streamDescriptor(fields ...string) string {
	return strings.Join(fields, ",")
}

// buildPlan works out the commands from the input and the video heights. It
// does no I/O, so it can be tested.
func buildPlan(in Input, heights []int, subtitleLangs []string) (*plan, error) {
	if len(in.Renditions) == 0 {
		return nil, fmt.Errorf("%w: no renditions", ErrInvalidInput)
	}
	if len(heights) != len(in.Renditions) {
		return nil, fmt.Errorf("%w: %d heights for %d renditions", ErrInvalidInput, len(heights), len(in.Renditions))
	}

	p := &plan{
		cmafDir: filepath.Join(in.OutputDir, "cmaf"),
		result: Result{
			Master:        "cmaf/index.m3u8",
			SubtitleFiles: map[string]string{},
		},
	}
	// Only the master may be called index.m3u8: the platform's stream-proxy treats every
	// playlist with that name as a master and leaves its segments unsigned.
	segments := func(name, ext string) []string {
		return []string{
			"init_segment=" + filepath.Join(p.cmafDir, name, "init.mp4"),
			"segment_template=" + filepath.Join(p.cmafDir, name, "$Number$."+ext),
			"playlist_name=" + name + ".m3u8",
		}
	}

	seenVideo := map[string]bool{}
	seenAudio := map[string]bool{}
	for i, r := range in.Renditions {
		v := fmt.Sprintf("video_%dp", heights[i])
		if seenVideo[v] {
			return nil, fmt.Errorf("%w: two renditions are %dp", ErrInvalidInput, heights[i])
		}
		seenVideo[v] = true
		vFile := filepath.Join(in.WorkDir, v+".mp4")
		p.demuxes = append(p.demuxes, demux{in: r.File, out: vFile, args: []string{"-map", "0:v:0", "-c", "copy", "-an"}})
		p.streams = append(p.streams, streamDescriptor(append([]string{"in=" + vFile, "stream=video"}, segments(v, "m4s")...)...))

		for a, lang := range r.AudioLanguages {
			// A language is packaged once, from the first rendition that has it.
			if seenAudio[lang] {
				continue
			}
			seenAudio[lang] = true
			name := lang
			if a < len(r.AudioNames) && r.AudioNames[a] != "" {
				name = r.AudioNames[a]
			}
			if p.defaultLang == "" {
				p.defaultLang = lang
			}
			an := "audio_" + lang
			aFile := filepath.Join(in.WorkDir, an+".mp4")
			p.demuxes = append(p.demuxes, demux{in: r.File, out: aFile, args: []string{"-map", "0:a:" + strconv.Itoa(a), "-c", "copy", "-vn"}})
			p.streams = append(p.streams, streamDescriptor(append([]string{
				"in=" + aFile, "stream=audio", "language=" + lang,
				"hls_name=" + strings.ReplaceAll(name, ",", " "), "hls_group_id=audio",
			}, segments(an, "m4s")...)...))
			p.result.AudioLanguages = append(p.result.AudioLanguages, lang)
		}
	}

	for _, lang := range subtitleLangs {
		t := "text_" + lang
		name := in.SubtitleNames[lang]
		if name == "" {
			name = lang
		}
		vtt := filepath.Join(in.OutputDir, "subs", lang+".vtt")
		p.subtitles = append(p.subtitles, demux{in: in.Subtitles[lang], out: vtt})
		p.streams = append(p.streams, streamDescriptor(
			"in="+vtt, "stream=text", "language="+lang,
			"hls_name="+strings.ReplaceAll(name, ",", " "), "hls_group_id=subs",
			"segment_template="+filepath.Join(p.cmafDir, t, "$Number$.vtt"),
			"playlist_name="+t+".m3u8",
		))
		p.result.SubtitleLanguages = append(p.result.SubtitleLanguages, lang)
		p.result.SubtitleFiles[lang] = "subs/" + lang + ".vtt"
	}

	if p.defaultLang == "" {
		p.defaultLang = "und"
	}
	seg := strconv.FormatFloat(SegmentDuration, 'f', -1, 64)
	p.packagerFlags = []string{
		"--segment_duration", seg,
		"--fragment_duration", seg,
		"--default_language", p.defaultLang,
		// Without this, subtitles in the default audio language are on by default.
		"--default_text_language", "zxx",
		"--hls_playlist_type", "VOD",
		"--hls_master_playlist_output", filepath.Join(in.OutputDir, p.result.Master),
	}
	return p, nil
}

// Packager is the Shaka Packager binary; PACKAGER overrides it.
func Packager() string {
	if p := os.Getenv("PACKAGER"); p != "" {
		return p
	}
	return "packager"
}

// Package demuxes the renditions, converts the subtitles to WebVTT and packages
// everything into one CMAF HLS master. heartbeat is called between the steps.
func Package(ctx context.Context, in Input, subtitleLangs []string, heartbeat func(string)) (*Result, error) {
	if heartbeat == nil {
		heartbeat = func(string) {}
	}
	heights := make([]int, len(in.Renditions))
	for i, r := range in.Renditions {
		info, err := ffmpeg.GetStreamInfo(r.File)
		if err != nil {
			return nil, fmt.Errorf("probe %s: %w", r.File, err)
		}
		if !info.HasVideo || info.Height == 0 {
			return nil, fmt.Errorf("%w: %s has no video", ErrInvalidInput, r.File)
		}
		heights[i] = info.Height
	}

	staged := in
	staged.OutputDir = filepath.Join(in.WorkDir, "out")
	p, err := buildPlan(staged, heights, subtitleLangs)
	if err != nil {
		return nil, err
	}

	if err := os.RemoveAll(in.WorkDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(in.WorkDir, ffmpeg.OutputDirMode); err != nil {
		return nil, err
	}
	defer os.RemoveAll(in.WorkDir)

	for _, d := range p.demuxes {
		// ffmpeg.Run takes no context, so a cancelled attempt stops between the steps.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		heartbeat("demux " + filepath.Base(d.out))
		if _, err := ffmpeg.Run(ffmpeg.Job{Input: d.in, Output: d.out, Args: d.args}, nil); err != nil {
			return nil, fmt.Errorf("demux %s: %w", d.out, err)
		}
	}
	for _, d := range p.subtitles {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		heartbeat("subtitles " + filepath.Base(d.out))
		if _, err := ffmpeg.Run(ffmpeg.Job{Input: d.in, Output: d.out, Info: &ffmpeg.StreamInfo{}}, nil); err != nil {
			return nil, fmt.Errorf("convert subtitles %s: %w", d.in, err)
		}
	}

	heartbeat("package")
	args := append(append([]string{}, p.streams...), p.packagerFlags...)
	cmd := exec.CommandContext(ctx, Packager(), args...)
	if _, err := utils.ExecuteCmd(cmd, nil); err != nil {
		return nil, fmt.Errorf("shaka packager: %w", err)
	}

	if _, err := os.Stat(filepath.Join(staged.OutputDir, p.result.Master)); err != nil {
		return nil, fmt.Errorf("shaka packager wrote no master: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(in.OutputDir, ffmpeg.OutputDirMode); err != nil {
		return nil, err
	}
	for _, dir := range []string{"cmaf", "subs"} {
		if err := os.RemoveAll(filepath.Join(in.OutputDir, dir)); err != nil {
			return nil, err
		}
		if dir == "subs" && len(subtitleLangs) == 0 {
			continue
		}
		if err := os.Rename(filepath.Join(staged.OutputDir, dir), filepath.Join(in.OutputDir, dir)); err != nil {
			return nil, err
		}
	}
	return &p.result, nil
}
