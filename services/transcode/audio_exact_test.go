package transcode

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/bcc-code/bcc-media-flows/common"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
	"github.com/bcc-code/bcc-media-flows/utils/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeCountingWAV writes a 24-bit mono WAV in which every sample holds its own
// position, starting at 1, so an output shows exactly what was cut or changed.
func writeCountingWAV(t *testing.T, out paths.Path, samples int) {
	t.Helper()
	require.NoError(t, os.MkdirAll(out.Dir().Local(), 0755))

	raw := make([]byte, 0, samples*3)
	for i := 1; i <= samples; i++ {
		raw = append(raw, byte(i), byte(i>>8), byte(i>>16))
	}
	rawFile := filepath.Join(t.TempDir(), "in.raw")
	require.NoError(t, os.WriteFile(rawFile, raw, 0644))
	output, err := exec.Command("ffmpeg", "-f", "s24le", "-ar", "48000", "-ac", "1", "-i", rawFile,
		"-c:a", "pcm_s24le", "-y", out.Local()).CombinedOutput()
	require.NoError(t, err, string(output))
}

// readMono24 returns the samples of a WAV that must still be 24-bit mono.
func readMono24(t *testing.T, file paths.Path) []int {
	t.Helper()
	probe, err := ffmpeg.ProbeFile(file.Local())
	require.NoError(t, err)
	require.Equal(t, "pcm_s24le", probe.AudioStreams()[0].CodecName)
	require.Equal(t, 1, probe.AudioStreams()[0].Channels)

	data, err := exec.Command("ffmpeg", "-v", "error", "-i", file.Local(), "-c:a", "pcm_s32le", "-f", "s32le", "-").Output()
	require.NoError(t, err)
	samples := make([]int, len(data)/4)
	for i := range samples {
		samples[i] = int(binary.LittleEndian.Uint32(data[i*4:]) >> 8)
	}
	return samples
}

// The sync fix trims by amounts far smaller than the 4096-sample packets of a WAV.
func Test_TrimFile_CutsPCMAtTheExactSample(t *testing.T) {
	in := paths.MustParse("./testdata/generated/trim_in.wav")
	out := paths.MustParse("./testdata/generated/trim_out.wav")
	writeCountingWAV(t, in, 48000)

	for name, tc := range map[string]struct {
		start, end  float64
		first, last int
	}{
		"start only":    {0.086, 0, 4129, 48000},
		"start and end": {0.086, 0.5, 4129, 24000},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, TrimFile(in, out, tc.start, tc.end, nil))
			samples := readMono24(t, out)
			assert.Len(t, samples, tc.last-tc.first+1)
			assert.Equal(t, tc.first, samples[0])
			assert.Equal(t, tc.last, samples[len(samples)-1])
		})
	}
}

// Reaper records 24-bit mono. It used to come out as 16-bit stereo, 3 dB quieter.
func Test_PrependSilence_LeavesTheAudioAsItIs(t *testing.T) {
	in := paths.MustParse("./testdata/generated/prepend_in.wav")
	out := paths.MustParse("./testdata/generated/prepend_out.wav")
	writeCountingWAV(t, in, 48000)

	for _, silence := range []int{0, 4080, 2070584} {
		_, err := PrependSilence(in, out, float64(silence)/48000, 48000, nil)
		require.NoError(t, err)

		samples := readMono24(t, out)
		require.Len(t, samples, silence+48000)
		for i, got := range samples {
			if want := max(0, i-silence+1); got != want {
				t.Fatalf("%d samples of silence: sample %d is %d, want %d", silence, i, got, want)
			}
		}
	}
}

// Exports merge items whose audio may be mono or, from before PrependSilence kept the
// channels, stereo.
func Test_MergeAudio_MonoAndStereoItems(t *testing.T) {
	mono := paths.MustParse("./testdata/generated/merge_mono.wav")
	stereo := paths.MustParse("./testdata/generated/merge_stereo.wav")
	writeCountingWAV(t, mono, 2*48000)
	testutils.GenerateMultichannelAudioFile(stereo, 2, 2)

	monoItem := common.MergeInputItem{Path: mono, End: 1, Streams: []common.AudioStream{{}}}
	stereoItem := common.MergeInputItem{Path: stereo, End: 1, Streams: []common.AudioStream{{}, {ChannelID: 1}}}

	for name, items := range map[string][]common.MergeInputItem{
		"mono":       {monoItem},
		"mono first": {monoItem, stereoItem},
		"mono last":  {stereoItem, monoItem},
	} {
		t.Run(name, func(t *testing.T) {
			dir := paths.MustParse("./testdata/generated/")
			result, err := MergeAudio(common.MergeInput{
				Title: "merged " + name, Items: items, OutputDir: dir, WorkDir: dir, Duration: float64(len(items)),
			}, nil)
			require.NoError(t, err)
			info, err := ffmpeg.GetStreamInfo(result.Path.Local())
			require.NoError(t, err)
			assert.InDelta(t, len(items), info.TotalSeconds, 0.01)
		})
	}
}
