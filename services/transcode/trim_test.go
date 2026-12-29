package transcode

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The sync fix trims by amounts far smaller than the 4096-sample packets of a WAV.
func Test_TrimFile_CutsPCMAtTheExactSample(t *testing.T) {
	in := paths.MustParse("./testdata/generated/trim_in.wav")
	out := paths.MustParse("./testdata/generated/trim_out.wav")
	require.NoError(t, os.MkdirAll(in.Dir().Local(), 0755))

	// Every sample holds its own position, so the output shows what was cut.
	const total = 48000
	raw := make([]byte, 0, total*3)
	for i := range total {
		raw = append(raw, byte(i), byte(i>>8), byte(i>>16))
	}
	rawFile := filepath.Join(t.TempDir(), "in.raw")
	require.NoError(t, os.WriteFile(rawFile, raw, 0644))
	output, err := exec.Command("ffmpeg", "-f", "s24le", "-ar", "48000", "-ac", "1", "-i", rawFile,
		"-c:a", "pcm_s24le", "-y", in.Local()).CombinedOutput()
	require.NoError(t, err, string(output))

	for name, tc := range map[string]struct {
		start, end  float64
		first, last int
	}{
		"start only":    {0.086, 0, 4128, total - 1},
		"start and end": {0.086, 0.5, 4128, 23999},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, TrimFile(in, out, tc.start, tc.end, nil))

			probe, err := ffmpeg.ProbeFile(out.Local())
			require.NoError(t, err)
			assert.Equal(t, "pcm_s24le", probe.AudioStreams()[0].CodecName)

			data, err := exec.Command("ffmpeg", "-v", "error", "-i", out.Local(), "-c:a", "pcm_s32le", "-f", "s32le", "-").Output()
			require.NoError(t, err)
			sample := func(i int) int { return int(binary.LittleEndian.Uint32(data[i*4:]) >> 8) }
			n := len(data) / 4
			assert.Equal(t, tc.last-tc.first+1, n)
			assert.Equal(t, tc.first, sample(0))
			assert.Equal(t, tc.last, sample(n-1))
		})
	}
}
