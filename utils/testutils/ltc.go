package testutils

import (
	"encoding/binary"
	"math"
	"os"
	"os/exec"

	"github.com/bcc-code/bcc-media-flows/paths"
)

// GenerateLTC returns mono 48 kHz audio carrying 25 fps linear timecode. start is
// the timecode of the first sample, in samples since midnight, and may lie inside
// a frame. speed is the clock of the recorder: 1.001 records 0.1% too few samples.
func GenerateLTC(start float64, seconds float64, amplitude int16, speed float64) []int16 {
	const (
		samplesPerHalfBit = 12
		halfBitsPerFrame  = 160
		framesPerDay      = 24 * 60 * 60 * 25
	)

	out := make([]int16, int(seconds*48000))
	level := amplitude
	last := int(math.Floor(start / samplesPerHalfBit))
	for i := range out {
		for half := int(math.Floor((start + float64(i)*speed) / samplesPerHalfBit)); last < half; {
			last++
			frame := last / halfBitsPerFrame % framesPerDay
			// Every bit starts with a change; a 1 also has one in the middle.
			if last%2 == 0 || ltcFrameBits(frame)[last%halfBitsPerFrame/2] == 1 {
				level = -level
			}
		}
		out[i] = level
	}
	return out
}

func ltcFrameBits(frame int) [80]byte {
	var bits [80]byte
	put := func(from, count, value int) {
		for i := range count {
			bits[from+i] = byte(value >> i & 1)
		}
	}
	seconds := frame / 25
	put(0, 4, frame%25%10)
	put(8, 2, frame%25/10)
	put(16, 4, seconds%60%10)
	put(24, 3, seconds%60/10)
	put(32, 4, seconds/60%60%10)
	put(40, 3, seconds/60%60/10)
	put(48, 4, seconds/3600%10)
	put(56, 2, seconds/3600/10)
	copy(bits[64:], []byte{0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 0, 1})
	return bits
}

// WriteWAV writes mono 48 kHz samples to a WAV file, with extra ffmpeg output
// arguments such as metadata.
func WriteWAV(outFile paths.Path, samples []int16, extraArgs ...string) paths.Path {
	if err := os.MkdirAll(outFile.Dir().Local(), 0755); err != nil {
		panic(err)
	}

	raw := outFile.Local() + ".raw"
	data := make([]byte, 0, len(samples)*2)
	for _, s := range samples {
		data = binary.LittleEndian.AppendUint16(data, uint16(s))
	}
	if err := os.WriteFile(raw, data, 0644); err != nil {
		panic(err)
	}
	defer os.Remove(raw)

	args := append([]string{"-f", "s16le", "-ar", "48000", "-ac", "1", "-i", raw}, extraArgs...)
	runFFmpeg(append(args, "-y", outFile.Local())...)
	return outFile
}

// GenerateLTCVideo writes an MXF with an embedded timecode and three mono audio
// tracks: tone, ltc, tone. A nil ltc leaves only the tones.
func GenerateLTCVideo(outFile paths.Path, timecode string, seconds string, ltc []int16) paths.Path {
	args := []string{
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=25:duration=" + seconds,
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=" + seconds,
	}
	maps := []string{"-map", "0:v", "-map", "1:a", "-map", "1:a"}
	if ltc != nil {
		wav := WriteWAV(outFile.Dir().Append(outFile.Base()+".ltc.wav"), ltc)
		args = append(args, "-i", wav.Local())
		maps = []string{"-map", "0:v", "-map", "1:a", "-map", "2:a", "-map", "1:a"}
	} else if err := os.MkdirAll(outFile.Dir().Local(), 0755); err != nil {
		panic(err)
	}

	args = append(args, maps...)
	runFFmpeg(append(args, "-c:v", "mpeg2video", "-c:a", "pcm_s24le", "-timecode", timecode, "-y", outFile.Local())...)
	return outFile
}

func runFFmpeg(args ...string) {
	if output, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		panic(string(output))
	}
}
