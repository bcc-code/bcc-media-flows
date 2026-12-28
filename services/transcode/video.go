package transcode

import (
	"fmt"
	"path/filepath"

	"github.com/bcc-code/bcc-media-flows/common"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
	"github.com/bcc-code/bcc-media-flows/utils"
)

// h264Levels lists the largest frame and the most macroblocks per second each H.264
// level allows (ITU-T H.264 table A-1), lowest first.
var h264Levels = []struct {
	name            string
	frameSize       int
	macroblocksRate int
}{
	{"3.0", 1620, 40500},
	{"3.1", 3600, 108000},
	{"3.2", 5120, 216000},
	{"4.0", 8192, 245760},
	{"4.2", 8704, 522240},
	{"5.0", 22080, 589824},
	{"5.1", 36864, 983040},
	{"5.2", 36864, 2073600},
}

// h264Level returns the lowest level that fits the video, or "" if none does. x264 limits
// the reference frames to what the level allows, so leaving it out would signal 5.0 for
// 1080p, which some devices refuse.
func h264Level(r utils.Resolution, framerate int) string {
	frameSize := ((r.Width + 15) / 16) * ((r.Height + 15) / 16)
	for _, l := range h264Levels {
		if frameSize <= l.frameSize && frameSize*framerate <= l.macroblocksRate {
			return l.name
		}
	}
	return ""
}

// VideoH264 encodes for constant quality. Bitrate caps the peaks, averaged over
// BufferSize; without a Bitrate the peaks are unbounded.
func VideoH264(input common.VideoInput, cb ffmpeg.ProgressCallback) (*common.VideoResult, error) {
	var extraInputs []ffmpeg.Input
	if input.WatermarkPath != nil {
		extraInputs = append(extraInputs, ffmpeg.Input{Path: input.WatermarkPath.Local()})
	}

	params := []string{
		"-c:v", "libx264",
		"-profile:v", "high",
		"-preset", "slow",
		"-tune", "film",
		"-fps_mode", "cfr",
		"-g", "48",
		"-pix_fmt", "yuv420p",
		"-x264opts", "no-scenecut",
		"-crf", "22",
		"-write_tmcd", "0",
	}

	info, err := ffmpeg.GetStreamInfo(input.Path.Local())
	if err != nil {
		return nil, err
	}

	framerate := input.FrameRate
	if framerate == 0 {
		if info.FrameRate > 40 {
			framerate = 50
		} else {
			framerate = 25
		}
	}

	var filterComplex string

	trcFix := ffmpeg.NormalizeColorTRCFilter(info)

	switch {
	case input.WatermarkPath != nil && trcFix != "":
		filterComplex += fmt.Sprintf("[0:0]%s[v0];[v0][1:0]overlay=main_w-overlay_w:0[main];", trcFix)
	case input.WatermarkPath != nil:
		filterComplex += "[0:0][1:0]overlay=main_w-overlay_w:0[main];"
	case trcFix != "":
		filterComplex += fmt.Sprintf("[0:0]%s[main];", trcFix)
	default:
		filterComplex += "[0:0]copy[main];"
	}

	targetResolution := input.Resolution
	sourceResolution := utils.Resolution{
		Width:  info.Width,
		Height: info.Height,
	}

	ffmpegResolution := sourceResolution.ResizedToFit(targetResolution)
	ffmpegResolution.EnsureEven()

	if level := h264Level(ffmpegResolution, framerate); level != "" {
		params = append(params, "-level:v", level)
	}

	if input.Bitrate != "" {
		params = append(params, "-maxrate", input.Bitrate)
		// x264 ignores maxrate without a buffer size.
		bufferSize := input.BufferSize
		if bufferSize == "" {
			bufferSize = input.Bitrate
		}
		params = append(params, "-bufsize", bufferSize)
	}

	filterComplex += fmt.Sprintf("[main]scale=%[1]d:%[2]d[out]", ffmpegResolution.Width, ffmpegResolution.Height)

	params = append(params,
		"-filter_complex", filterComplex,
		"-map", "[out]",
	)

	params = append(params,
		"-r", fmt.Sprintf("%d", framerate),
	)

	filename := input.Path.BaseNoExt() + fmt.Sprintf("_%dx%d.mp4", ffmpegResolution.Width, ffmpegResolution.Height)

	outputFilePath := filepath.Join(input.DestinationPath.Local(), filename)

	_, err = ffmpeg.Run(ffmpeg.Job{
		Input:       input.Path.Local(),
		ExtraInputs: extraInputs,
		Output:      outputFilePath,
		Args:        params,
		Info:        &info,
	}, cb)
	if err != nil {
		return nil, err
	}

	outputPath, err := paths.Parse(outputFilePath)
	if err != nil {
		return nil, err
	}

	return &common.VideoResult{
		OutputPath: outputPath,
		Resolution: ffmpegResolution,
	}, nil
}
