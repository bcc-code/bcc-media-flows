package transcode

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/bcc-code/bcc-media-flows/common"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
	"github.com/bcc-code/bcc-media-flows/utils"
	"github.com/stretchr/testify/require"
)

func Test_h264Level(t *testing.T) {
	for _, c := range []struct {
		width, height, fps int
		level              string
	}{
		{320, 180, 25, "3.0"},
		{1280, 720, 25, "3.1"},
		{1280, 720, 50, "3.2"},
		{1920, 1080, 25, "4.0"},
		{1080, 1920, 25, "4.0"},
		{1920, 1080, 50, "4.2"},
		{3840, 2160, 25, "5.1"},
		{3840, 2160, 50, "5.2"},
		{7680, 4320, 50, ""},
	} {
		require.Equal(t, c.level, h264Level(utils.Resolution{Width: c.width, Height: c.height}, c.fps))
	}
}

// Noise cannot be compressed, so without the cap it far exceeds any sensible bitrate.
func Test_VideoH264_CapsBitrate(t *testing.T) {
	src := paths.MustParse("./testdata/generated/h264_noise.mov")
	out, err := exec.Command("ffmpeg", "-y", "-f", "lavfi", "-i",
		"nullsrc=s=640x360:r=25:d=8,geq=random(1)*255:128:128",
		"-c:v", "libx264", "-preset", "ultrafast", "-qp", "10", "-pix_fmt", "yuv420p", src.Local()).CombinedOutput()
	require.NoError(t, err, string(out))

	encode := func(bitrate, buffer string) (int, string) {
		dir := filepath.Join(filepath.Dir(src.Local()), "cap_"+bitrate)
		require.NoError(t, exec.Command("mkdir", "-p", dir).Run())
		r, err := VideoH264(common.VideoInput{
			Path: src, DestinationPath: paths.MustParse(dir), FrameRate: 25,
			Bitrate: bitrate, BufferSize: buffer,
			Resolution: utils.Resolution{Width: 640, Height: 360},
		}, func(ffmpeg.Progress) {})
		require.NoError(t, err)
		out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v", "-show_entries",
			"stream=profile,level,bit_rate", "-of", "csv=p=0", r.OutputPath.Local()).Output()
		require.NoError(t, err)
		f := strings.Split(strings.TrimSpace(string(out)), ",")
		rate, err := strconv.Atoi(f[2])
		require.NoError(t, err)
		return rate, f[0] + " " + f[1]
	}

	uncapped, _ := encode("", "")
	capped, signalled := encode("980k", "1960k")
	require.Greater(t, uncapped, 3_000_000)
	// The buffer may add up to its own size on top of the rate.
	require.Less(t, capped, 980_000+1_960_000/8+50_000)
	require.Equal(t, "High 30", signalled)
}
