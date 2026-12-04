package scrub

import (
	"encoding/json"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
)

func TestSourceFromProbe(t *testing.T) {
	probe := &ffmpeg.FFProbeResult{Streams: []ffmpeg.FFProbeStream{
		{CodecType: "audio", Duration: "9.0"},
		{CodecType: "video", Width: 720, Height: 576, SampleAspectRatio: "64:45", RFrameRate: "25/1", Duration: "12.3456"},
	}}
	src, err := SourceFromProbe(probe)
	require.NoError(t, err)
	assert.Equal(t, 12_345, src.DurationMs)
	assert.InDelta(t, 40, src.FrameMs, 0.001)
	assert.InDelta(t, 64.0/45, src.SampleAspectRatio, 0.0001)

	probe.Streams[1].Duration = ""
	probe.Streams[1].RFrameRate = "0/0"
	probe.Streams[1].AvgFrameRate = "30000/1001"
	probe.Streams[1].SampleAspectRatio = "0:1"
	probe.Format.Duration = "200.5"
	src, err = SourceFromProbe(probe)
	require.NoError(t, err)
	assert.Equal(t, 200_500, src.DurationMs, "falls back to the container's duration")
	assert.InDelta(t, 33.367, src.FrameMs, 0.001)
	assert.Zero(t, src.SampleAspectRatio)

	_, err = SourceFromProbe(&ffmpeg.FFProbeResult{Streams: []ffmpeg.FFProbeStream{{CodecType: "audio"}}})
	assert.ErrorIs(t, err, ErrNoVideo)
}

func makeClip(t *testing.T, dir, name, size string, rate int, seconds int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=size="+size+":rate="+strconv.Itoa(rate)+":duration="+strconv.Itoa(seconds),
		"-c:v", "mpeg4", "-q:v", "5", "-y", path).CombinedOutput()
	require.NoError(t, err, string(out))
	return path
}

func generateFrom(t *testing.T, clip string) (string, Plan) {
	t.Helper()
	probe, err := ffmpeg.ProbeFile(clip)
	require.NoError(t, err)
	src, err := SourceFromProbe(probe)
	require.NoError(t, err)
	plan := NewPlan(src)

	out := filepath.Join(t.TempDir(), "sheets")
	require.NoError(t, Generate(clip, out, plan, ffmpeg.ProbeResultToInfo(probe), nil))
	return out, plan
}

func assertSheet(t *testing.T, path string, want Sheet) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	comment, err := ReadComment(data)
	require.NoError(t, err)
	var got Sheet
	require.NoError(t, json.Unmarshal(comment, &got))
	assert.Equal(t, want, got)

	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	cfg, err := jpeg.DecodeConfig(f)
	require.NoError(t, err)
	assert.Equal(t, got.Columns*got.TileWidth, cfg.Width, path)
	assert.Equal(t, got.Rows*got.TileHeight, cfg.Height, path)
}

func requireFFmpeg(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
}

func TestGenerate_ShortClip(t *testing.T) {
	requireFFmpeg(t)
	clip := makeClip(t, t.TempDir(), "short.mp4", "320x180", 25, 3)

	out, plan := generateFrom(t, clip)

	assert.Empty(t, plan.Fine)
	assert.Equal(t, 40, plan.Coarse.Sheet.IntervalMs, "never shorter than a frame")
	assert.Equal(t, 75, plan.Coarse.Sheet.Frames)
	assertSheet(t, filepath.Join(out, CoarseFileName), plan.Coarse.Sheet)

	entries, err := os.ReadDir(out)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestGenerate_LongClip(t *testing.T) {
	requireFFmpeg(t)
	clip := makeClip(t, t.TempDir(), "long.mp4", "160x90", 5, 105)

	out, plan := generateFrom(t, clip)

	require.Len(t, plan.Fine, 2)
	assert.Equal(t, 5, plan.Fine[1].Sheet.Frames)
	for _, f := range plan.Files() {
		assertSheet(t, filepath.Join(out, f.Name), f.Sheet)
	}

	entries, err := os.ReadDir(out)
	require.NoError(t, err)
	assert.Len(t, entries, 3)
}

// Each tile must show the frame on screen at StartMs + i*IntervalMs. The clip's
// brightness counts its frames, so a tile's brightness says which frame it shows.
// At 30 fps and an 80 ms interval the frame due and the frame half an interval later
// differ, so this catches the sampling being off.
func TestGenerate_TilesShowTheFrameAtTheirTime(t *testing.T) {
	requireFFmpeg(t)
	clip := filepath.Join(t.TempDir(), "counter.mkv")
	out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=black:size=64x64:rate=30:duration=8,format=gray,geq=lum='mod(N,50)*5'",
		"-c:v", "ffv1", "-y", clip).CombinedOutput()
	require.NoError(t, err, string(out))

	dir, plan := generateFrom(t, clip)
	sheet := plan.Coarse.Sheet
	require.Equal(t, 80, sheet.IntervalMs)
	require.Equal(t, 100, sheet.Frames)

	f, err := os.Open(filepath.Join(dir, CoarseFileName))
	require.NoError(t, err)
	defer f.Close()
	img, err := jpeg.Decode(f)
	require.NoError(t, err)

	for i := 0; i < sheet.Frames; i++ {
		x := (i%sheet.Columns)*sheet.TileWidth + sheet.TileWidth/2
		y := (i/sheet.Columns)*sheet.TileHeight + sheet.TileHeight/2
		r, _, _, _ := img.At(x, y).RGBA()
		frame := (sheet.StartMs + i*sheet.IntervalMs) * 30 / 1000
		assert.InDelta(t, (frame%50)*5, int(r>>8), 2, "tile %d should show frame %d", i, frame)
	}
}
