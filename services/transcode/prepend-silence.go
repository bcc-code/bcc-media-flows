package transcode

import (
	"errors"
	"fmt"
	"math"

	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
)

// PrependSilence writes the first audio stream of file to outputPath with the given
// length of silence, in seconds, in front of it.
//
// The channels and the level are those of the input, and so is the bit depth if the
// input is PCM. The output is resampled to sampleRate.
func PrependSilence(file paths.Path, outputPath paths.Path, length float64, sampleRate int, cb ffmpeg.ProgressCallback) (*paths.Path, error) {
	probe, err := ffmpeg.ProbeFile(file.Local())
	if err != nil {
		return nil, err
	}
	streams := probe.AudioStreams()
	if len(streams) == 0 {
		return nil, errors.New("no audio stream to prepend silence to")
	}

	// Delaying the stream leaves its samples as they are. Joining it to generated
	// silence would convert both to one common format.
	args := []string{
		"-map", "0:a:0",
		"-af", fmt.Sprintf("aresample=%d,adelay=delays=%dS:all=1", sampleRate, int(math.Round(length*float64(sampleRate)))),
		// The input's time reference is wrong for the new start.
		"-map_metadata", "-1",
	}
	args = append(args, keepPCMCodec(streams[:1])...)

	_, err = ffmpeg.Run(ffmpeg.Job{
		Input:  file.Local(),
		Output: outputPath.Local(),
		Args:   args,
		Info:   &ffmpeg.StreamInfo{},
	}, cb)
	if err != nil {
		return nil, err
	}
	return &outputPath, nil
}
