// Package ltc reads linear timecode (SMPTE 12M) that was recorded as audio.
//
// Only 25 fps timecode running forwards is supported, which is what the live
// recordings use.
package ltc

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

const (
	// FPS is the frame rate of the timecode this package decodes.
	FPS = 25

	// FramesPerDay is the number of frames after which the timecode wraps.
	FramesPerDay = 24 * 60 * 60 * FPS

	bitsPerFrame = 80

	// minRun is how many consecutive frames must decode before any of them is
	// believed. Noise can produce a sync word, but not a counting timecode.
	minRun = 10

	// maxFrameLengthError is how far a frame may be from its nominal length. It
	// allows for clock drift and varispeed and rejects 24 and 30 fps timecode.
	maxFrameLengthError = 0.02
)

// ErrNoLTC is returned when the audio has no usable 25 fps timecode.
var ErrNoLTC = errors.New("no 25 fps LTC found")

// syncWord is the last 16 bits of every frame, in the order they are transmitted.
var syncWord = [16]byte{0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 0, 1}

// Frame is one decoded timecode frame.
type Frame struct {
	// Number is the timecode as frames since midnight.
	Number int
	// Sample is where the frame starts in the audio.
	Sample float64
}

// Result describes the timecode in a piece of audio.
type Result struct {
	// Start is the timecode of the first sample, in samples since midnight. It is
	// also defined when the timecode only begins later in the audio.
	Start float64
	// Frames is how many frames were decoded and believed.
	Frames int
}

// Measure decodes the timecode in mono audio and returns what it says about the
// first sample. The median over all frames is used, so damaged frames and jitter
// in single edges have no effect.
func Measure(samples []int16, sampleRate int) (Result, error) {
	frames := Decode(samples, sampleRate)
	if len(frames) == 0 {
		return Result{}, ErrNoLTC
	}

	samplesPerFrame := float64(sampleRate) / FPS
	day := float64(FramesPerDay) * samplesPerFrame

	// Midnight can fall inside the audio, so the starts are compared as distances
	// from the first one.
	first := float64(frames[0].Number)*samplesPerFrame - frames[0].Sample
	distances := make([]float64, len(frames))
	for i, f := range frames {
		distances[i] = WrapDay(float64(f.Number)*samplesPerFrame-f.Sample-first, day)
	}
	slices.Sort(distances)

	start := math.Mod(first+distances[len(distances)/2], day)
	if start < 0 {
		start += day
	}
	return Result{Start: start, Frames: len(frames)}, nil
}

// WrapDay returns the shortest signed distance equal to difference on a clock
// that wraps after day.
func WrapDay(difference, day float64) float64 {
	return math.Remainder(difference, day)
}

// FormatTimecode writes samples since midnight as HH:MM:SS:FF, rounded to
// the nearest frame.
func FormatTimecode(samples float64, sampleRate int) string {
	frame := int(math.Round(samples * FPS / float64(sampleRate)))
	frame = ((frame % FramesPerDay) + FramesPerDay) % FramesPerDay
	seconds := frame / FPS
	return fmt.Sprintf("%02d:%02d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60, frame%FPS)
}

// Decode returns the timecode frames in mono audio, leaving out any that are not
// part of a run of consecutive ones.
func Decode(samples []int16, sampleRate int) []Frame {
	bitLength := float64(sampleRate) / (FPS * bitsPerFrame)
	return keepRuns(decodeFrames(edges(samples), bitLength), float64(sampleRate)/FPS)
}

// edges returns the positions, between samples, where the signal changes sign. A
// change counts only once the signal has clearly reached the other side.
func edges(samples []int16) []float64 {
	if len(samples) == 0 {
		return nil
	}

	var sum float64
	for _, s := range samples {
		sum += float64(s)
	}
	mean := sum / float64(len(samples))

	const (
		// About 40 ms at 48 kHz: long against a bit, short against a level change.
		peakDecay = 0.9995
		threshold = 0.3
		// About -60 dBFS. Anything quieter is treated as silence.
		minLevel = 33
	)

	var (
		result     []float64
		peak       float64
		crossing   float64
		side       int
		previous   = float64(samples[0]) - mean
		hasCrossed bool
	)
	for i, s := range samples {
		v := float64(s) - mean
		peak = max(math.Abs(v), peak*peakDecay)

		if i > 0 && (v >= 0) != (previous >= 0) {
			crossing = float64(i-1) + previous/(previous-v)
			hasCrossed = true
		}
		previous = v

		if math.Abs(v) < max(peak*threshold, minLevel) {
			continue
		}
		newSide := 1
		if v < 0 {
			newSide = -1
		}
		if side != 0 && newSide != side && hasCrossed {
			result = append(result, crossing)
		}
		side = newSide
	}
	return result
}

type bit struct {
	value byte
	start float64
}

// decodeFrames turns edges into bits and bits into frames. The signal changes sign
// at the start of every bit, and once more in the middle of a 1.
func decodeFrames(edges []float64, bitLength float64) []Frame {
	var (
		frames []Frame
		bits   []bit
		// halfStart is where a 1 began, when only its first half has been seen.
		halfStart float64
		inHalf    bool
	)

	for i := 1; i < len(edges); i++ {
		start, length := edges[i-1], (edges[i]-edges[i-1])/bitLength

		switch {
		case length > 0.25 && length < 0.75:
			if !inHalf {
				halfStart, inHalf = start, true
				continue
			}
			bits = append(bits, bit{1, halfStart})
			inHalf = false
		case length >= 0.75 && length < 1.5:
			if inHalf {
				// Half a bit is missing, or decoding began in the middle of a 1.
				// A whole 0 always starts on a bit boundary, so continue from it.
				bits, inHalf = bits[:0], false
			}
			bits = append(bits, bit{0, start})
		default:
			bits, inHalf = bits[:0], false
			continue
		}

		if len(bits) > bitsPerFrame {
			bits = bits[1:]
		}
		if len(bits) == bitsPerFrame {
			if number, ok := parseFrame(bits); ok {
				frames = append(frames, Frame{Number: number, Sample: bits[0].start})
			}
		}
	}
	return frames
}

// parseFrame reads the time from 80 bits that end in the sync word.
func parseFrame(bits []bit) (int, bool) {
	for i, want := range syncWord {
		if bits[bitsPerFrame-len(syncWord)+i].value != want {
			return 0, false
		}
	}

	field := func(from, count int) int {
		value := 0
		for i := range count {
			value |= int(bits[from+i].value) << i
		}
		return value
	}

	// The gaps are user bits and flags.
	frameUnits, frameTens := field(0, 4), field(8, 2)
	secondUnits, secondTens := field(16, 4), field(24, 3)
	minuteUnits, minuteTens := field(32, 4), field(40, 3)
	hourUnits, hourTens := field(48, 4), field(56, 2)
	if frameUnits > 9 || secondUnits > 9 || minuteUnits > 9 || hourUnits > 9 {
		return 0, false
	}

	frame, second := frameTens*10+frameUnits, secondTens*10+secondUnits
	minute, hour := minuteTens*10+minuteUnits, hourTens*10+hourUnits
	if frame >= FPS || second > 59 || minute > 59 || hour > 23 {
		return 0, false
	}
	return ((hour*60+minute)*60+second)*FPS + frame, true
}

// keepRuns drops frames that are not part of at least minRun consecutive ones.
func keepRuns(frames []Frame, samplesPerFrame float64) []Frame {
	var kept []Frame
	runStart := 0
	for i := 1; i <= len(frames); i++ {
		if i < len(frames) {
			previous, current := frames[i-1], frames[i]
			lengthError := math.Abs(current.Sample-previous.Sample-samplesPerFrame) / samplesPerFrame
			if current.Number == (previous.Number+1)%FramesPerDay && lengthError < maxFrameLengthError {
				continue
			}
		}
		if i-runStart >= minRun {
			kept = append(kept, frames[runStart:i]...)
		}
		runStart = i
	}
	return kept
}
