package activities

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/hls"
	"github.com/google/uuid"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
)

type HLSRendition struct {
	File paths.Path
	// AudioLanguages are the audio tracks' language codes, in track order.
	AudioLanguages []string
	AudioNames     []string
}

type PackageHLSInput struct {
	Renditions []HLSRendition
	// Subtitles maps a language code to an SRT or WebVTT file.
	Subtitles map[string]paths.Path
	// SubtitleNames maps a language code to the subtitle track's display name.
	SubtitleNames map[string]string
	// OutputDir is the package folder: the master goes to cmaf/index.m3u8 in it,
	// the subtitles to subs/<lang>.vtt.
	OutputDir paths.Path
}

type PackageHLSResult struct {
	// Master is the master playlist, relative to OutputDir.
	Master            string
	AudioLanguages    []string
	SubtitleLanguages []string
	// SubtitleFiles maps a language to its WebVTT file, relative to OutputDir.
	SubtitleFiles map[string]string
}

// PackageHLS packages rendition MP4s into CMAF HLS with Shaka Packager, without
// re-encoding.
func (va VideoActivities) PackageHLS(ctx context.Context, input PackageHLSInput) (*PackageHLSResult, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting PackageHLS", "outputDir", input.OutputDir.Local(), "renditions", len(input.Renditions))
	activity.RecordHeartbeat(ctx, "PackageHLS")

	// One demux or the packaging of a long programme can outlast the heartbeat timeout.
	stop, progress := newHeartBeater[string](ctx)
	defer close(stop)

	in := hls.Input{
		Subtitles:     map[string]string{},
		SubtitleNames: input.SubtitleNames,
		OutputDir:     input.OutputDir.Local(),
		// Next to the package, not in it, so that a crashed attempt's files are not uploaded.
		WorkDir: fmt.Sprintf("%s-work-%d-%s", input.OutputDir.Local(), activity.GetInfo(ctx).Attempt, uuid.NewString()),
	}
	for _, r := range input.Renditions {
		in.Renditions = append(in.Renditions, hls.Rendition{
			File:           r.File.Local(),
			AudioLanguages: r.AudioLanguages,
			AudioNames:     r.AudioNames,
		})
	}
	var subtitleLangs []string
	for lang, p := range input.Subtitles {
		in.Subtitles[lang] = p.Local()
		subtitleLangs = append(subtitleLangs, lang)
	}
	sort.Strings(subtitleLangs)

	result, err := hls.Package(ctx, in, subtitleLangs, progress)
	if errors.Is(err, hls.ErrInvalidInput) {
		return nil, temporal.NewNonRetryableApplicationError(err.Error(), "invalid_hls_input", err)
	}
	if err != nil {
		return nil, err
	}

	log.Info("PackageHLS finished", "master", result.Master, "audio", result.AudioLanguages, "subtitles", result.SubtitleLanguages)
	return &PackageHLSResult{
		Master:            result.Master,
		AudioLanguages:    result.AudioLanguages,
		SubtitleLanguages: result.SubtitleLanguages,
		SubtitleFiles:     result.SubtitleFiles,
	}, nil
}
