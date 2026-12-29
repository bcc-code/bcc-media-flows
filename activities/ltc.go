package activities

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
	"github.com/bcc-code/bcc-media-flows/services/ltc"
	"github.com/bcc-code/bcc-media-flows/utils"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
)

const (
	ltcSampleRate = 48000
	ltcDaySamples = 24 * 60 * 60 * ltcSampleRate

	// ltcWindowSeconds is how much of the recording is decoded, from its start.
	ltcWindowSeconds = 120
)

type MeasureLTCOffsetInput struct {
	VideoFile paths.Path
	// AudioFile is the recording of the timecode, started together with the audio
	// the offset is meant for.
	AudioFile paths.Path
}

// MeasureLTCOffsetResult holds distances in samples at 48 kHz.
type MeasureLTCOffsetResult struct {
	// OffsetSamples is how much later the audio starts than the video. As in
	// AdjustAudioToVideoStart, a positive value is silence to prepend.
	OffsetSamples int

	// AudioStart is the LTC at the start of the audio, to the nearest frame.
	AudioStart string
	// VideoStart is the timecode embedded in the video.
	VideoStart string

	// CurrentMethodOffset is what AdjustAudioToVideoStart computes for these files.
	// It is nil when the audio has no time reference.
	CurrentMethodOffset *int
}

// MeasureLTCOffset compares the linear timecode recorded as audio with the timecode
// embedded in the video. It only measures; neither file is changed.
func (aa AudioActivities) MeasureLTCOffset(ctx context.Context, input MeasureLTCOffsetInput) (*MeasureLTCOffsetResult, error) {
	log := activity.GetLogger(ctx)
	activity.RecordHeartbeat(ctx, "MeasureLTCOffset")
	log.Info("Starting MeasureLTCOffsetActivity")

	stopChan, progressCallback := registerProgressCallback(ctx)
	defer close(stopChan)

	videoStart, err := ffmpeg.GetTimeCode(input.VideoFile.Local())
	if err != nil {
		return nil, err
	}
	videoSamples, err := utils.TCToSamples(videoStart, ltc.FPS, ltcSampleRate)
	if err != nil {
		err = fmt.Errorf("video has no usable timecode (%q): %w", videoStart, err)
		return nil, temporal.NewNonRetryableApplicationError(err.Error(), "video_timecode_not_found", err)
	}

	samples, err := readLTCAudio(input.AudioFile, progressCallback)
	if err != nil {
		return nil, err
	}
	audio, err := ltc.Measure(samples, ltcSampleRate)
	if err != nil {
		err = fmt.Errorf("reading %s: %w", input.AudioFile.Base(), err)
		if errors.Is(err, ltc.ErrNoLTC) {
			return nil, temporal.NewNonRetryableApplicationError(err.Error(), "ltc_not_found", err)
		}
		return nil, err
	}

	result := &MeasureLTCOffsetResult{
		OffsetSamples: int(math.Round(ltc.WrapDay(audio.Start-float64(videoSamples), ltcDaySamples))),
		AudioStart:    ltc.FormatTimecode(audio.Start, ltcSampleRate),
		VideoStart:    videoStart,
	}

	if reference, err := ffmpeg.GetTimeReference(input.AudioFile.Local()); err != nil {
		log.Warn("Audio has no time reference to compare with", "error", err)
	} else {
		current := reference - videoSamples + reaperToYouplaySamples
		result.CurrentMethodOffset = &current
	}

	return result, nil
}

// readLTCAudio returns the start of the file's first audio channel.
func readLTCAudio(file paths.Path, cb ffmpeg.ProgressCallback) ([]int16, error) {
	tempDir, err := os.MkdirTemp("", "ltc-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tempDir) }()
	raw := filepath.Join(tempDir, "ltc.raw")

	_, err = ffmpeg.Do([]string{
		"-hide_banner", "-progress", "pipe:1", "-y",
		"-t", strconv.Itoa(ltcWindowSeconds),
		"-i", file.Local(),
		"-map", "0:a:0", "-af", "pan=mono|c0=c0",
		"-ar", strconv.Itoa(ltcSampleRate), "-f", "s16le", raw,
	}, ffmpeg.StreamInfo{}, cb)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(raw)
	if err != nil {
		return nil, err
	}
	samples := make([]int16, len(data)/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(data[i*2:]))
	}
	return samples, nil
}
