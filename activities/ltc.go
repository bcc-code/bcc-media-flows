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
)

// ltcWindowSeconds is how much of the start, and of the end, of each file is decoded.
var ltcWindowSeconds = 120

type MeasureLTCOffsetInput struct {
	VideoFile paths.Path
	// AudioFile is the recording of the timecode, started together with the audio
	// the offset is meant for.
	AudioFile paths.Path
}

// MeasureLTCOffsetResult holds positions and distances in samples at 48 kHz.
type MeasureLTCOffsetResult struct {
	// OffsetSamples is how much later the audio starts than the video. As in
	// AdjustAudioToVideoStart, a positive value is silence to prepend.
	OffsetSamples int

	AudioStart string
	VideoStart string
	// VideoLTCTrack is the audio track of the video, from 1, that holds the
	// timecode. It is 0 when there is none and the embedded timecode was used.
	VideoLTCTrack int

	// EmbeddedTimecode is the timecode in the video's metadata, if it has one.
	EmbeddedTimecode string
	// EmbeddedDifference is the video start according to LTC minus EmbeddedTimecode.
	EmbeddedDifference *int

	// CurrentMethodOffset is what AdjustAudioToVideoStart computes for these files.
	CurrentMethodOffset *int

	// DriftSamples is how much OffsetSamples has changed DriftSeconds into the files.
	DriftSamples *int
	DriftSeconds int
}

// MeasureLTCOffset compares the linear timecode recorded as audio with the one in
// the video. It only measures; neither file is changed.
func (aa AudioActivities) MeasureLTCOffset(ctx context.Context, input MeasureLTCOffsetInput) (*MeasureLTCOffsetResult, error) {
	log := activity.GetLogger(ctx)
	activity.RecordHeartbeat(ctx, "MeasureLTCOffset")
	log.Info("Starting MeasureLTCOffsetActivity")

	stopChan, progressCallback := registerProgressCallback(ctx)
	defer close(stopChan)

	audio, err := measureLTC(input.AudioFile, 0, progressCallback)
	if err != nil {
		return nil, ltcError("audio", err)
	}

	result := &MeasureLTCOffsetResult{
		AudioStart: ltc.FormatTimecode(audio.Start, ltcSampleRate),
	}

	embeddedSamples, hasEmbedded := 0, false
	embedded, err := ffmpeg.GetTimeCode(input.VideoFile.Local())
	if err == nil {
		embeddedSamples, err = utils.TCToSamples(embedded, ltc.FPS, ltcSampleRate)
	}
	if err != nil {
		log.Warn("Video has no usable embedded timecode", "timecode", embedded, "error", err)
	} else {
		hasEmbedded = true
		result.EmbeddedTimecode = embedded
	}

	video, err := measureLTC(input.VideoFile, 0, progressCallback)
	switch {
	case err == nil:
		result.VideoLTCTrack = video.track
		if hasEmbedded {
			result.EmbeddedDifference = ltcDifference(video.Start, float64(embeddedSamples))
		}
	case errors.Is(err, ltc.ErrNoLTC) && hasEmbedded:
		log.Warn("Video has no LTC, using its embedded timecode", "error", err)
		video.Start = float64(embeddedSamples)
	default:
		return nil, ltcError("video", err)
	}

	result.VideoStart = ltc.FormatTimecode(video.Start, ltcSampleRate)
	result.OffsetSamples = *ltcDifference(audio.Start, video.Start)

	if reference, err := ffmpeg.GetTimeReference(input.AudioFile.Local()); err != nil {
		log.Warn("Audio has no time reference to compare with", "error", err)
	} else if hasEmbedded {
		current := reference - embeddedSamples + reaperToYouplaySamples
		result.CurrentMethodOffset = &current
	}

	if result.VideoLTCTrack == 0 {
		return result, nil
	}
	if err := measureLTCDrift(input, audio, video, result, progressCallback); err != nil {
		log.Warn("Could not measure the drift", "error", err)
	}

	return result, nil
}

// measureLTCDrift measures both files again near the end of the shorter one.
func measureLTCDrift(input MeasureLTCOffsetInput, audio, video ltcMeasurement, result *MeasureLTCOffsetResult, cb ffmpeg.ProgressCallback) error {
	duration := math.Inf(1)
	for _, file := range []paths.Path{input.AudioFile, input.VideoFile} {
		probe, err := ffmpeg.ProbeFile(file.Local())
		if err != nil {
			return err
		}
		seconds, err := strconv.ParseFloat(probe.Format.Duration, 64)
		if err != nil {
			return fmt.Errorf("duration of %s: %w", file.Base(), err)
		}
		duration = min(duration, seconds)
	}

	position := int(duration) - ltcWindowSeconds
	if position < ltcWindowSeconds {
		// Too short for two separate windows, and for drift to matter.
		return nil
	}

	audioEnd, err := measureLTC(input.AudioFile, position, cb)
	if err != nil {
		return fmt.Errorf("end of audio: %w", err)
	}
	videoEnd, err := measureLTC(input.VideoFile, position, cb)
	if err != nil {
		return fmt.Errorf("end of video: %w", err)
	}

	result.DriftSamples = ltcDifference(audioEnd.Start-videoEnd.Start, audio.Start-video.Start)
	result.DriftSeconds = position
	return nil
}

// ltcDifference is a - b, taking the short way around midnight.
func ltcDifference(a, b float64) *int {
	d := int(math.Round(ltc.WrapDay(a-b, ltcDaySamples)))
	return &d
}

// ltcError stops the retries when the file was read fine but holds no timecode.
func ltcError(source string, err error) error {
	err = fmt.Errorf("measuring LTC in the %s: %w", source, err)
	if errors.Is(err, ltc.ErrNoLTC) {
		return temporal.NewNonRetryableApplicationError(err.Error(), "ltc_not_found", err)
	}
	return err
}

type ltcMeasurement struct {
	ltc.Result
	track int
}

// measureLTC decodes one window of every audio channel in the file, starting
// fromSeconds in, and returns the channel with the most timecode.
func measureLTC(file paths.Path, fromSeconds int, cb ffmpeg.ProgressCallback) (ltcMeasurement, error) {
	probe, err := ffmpeg.ProbeFile(file.Local())
	if err != nil {
		return ltcMeasurement{}, err
	}
	streams := probe.AudioStreams()
	if len(streams) == 0 {
		return ltcMeasurement{}, fmt.Errorf("%s has no audio: %w", file.Base(), ltc.ErrNoLTC)
	}

	tempDir, err := os.MkdirTemp("", "ltc-")
	if err != nil {
		return ltcMeasurement{}, err
	}
	defer os.RemoveAll(tempDir)

	// All tracks are written in one pass, because in the video they are interleaved
	// with the picture and every pass reads all of it.
	args := []string{
		"-hide_banner", "-progress", "pipe:1", "-y",
		"-ss", strconv.Itoa(fromSeconds),
		"-t", strconv.Itoa(ltcWindowSeconds),
		"-i", file.Local(),
	}
	rawFile := func(i int) string { return filepath.Join(tempDir, fmt.Sprintf("%d.raw", i)) }
	for i := range streams {
		args = append(args,
			"-map", fmt.Sprintf("0:a:%d", i),
			"-ar", strconv.Itoa(ltcSampleRate), "-f", "s16le", rawFile(i))
	}
	if _, err := ffmpeg.Do(args, ffmpeg.StreamInfo{}, cb); err != nil {
		return ltcMeasurement{}, err
	}

	var best ltcMeasurement
	for i, stream := range streams {
		data, err := os.ReadFile(rawFile(i))
		if err != nil {
			return ltcMeasurement{}, err
		}
		channels := max(stream.Channels, 1)
		for channel := range channels {
			found, err := ltc.Measure(pcmChannel(data, channel, channels), ltcSampleRate)
			if err == nil && found.Frames > best.Frames {
				best = ltcMeasurement{Result: found, track: i + 1}
			}
		}
	}
	if best.Frames == 0 {
		return ltcMeasurement{}, fmt.Errorf("%s, %d audio tracks: %w", file.Base(), len(streams), ltc.ErrNoLTC)
	}

	// Start is where the window begins; callers want where the file does.
	best.Start -= float64(fromSeconds * ltcSampleRate)
	if best.Start < 0 {
		best.Start += ltcDaySamples
	}
	return best, nil
}

func pcmChannel(data []byte, channel, channels int) []int16 {
	samples := make([]int16, len(data)/2/channels)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(data[(i*channels+channel)*2:]))
	}
	return samples
}
