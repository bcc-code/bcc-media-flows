package scrub

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCoarse(t *testing.T) {
	cases := []struct {
		name       string
		durationMs int
		frameMs    float64
		interval   int
		frames     int
	}{
		{"30 s at 25 fps", 30_000, 40, 300, 100},
		{"an hour", 3_600_000, 40, 36_000, 100},
		{"interval rounds down", 30_999, 40, 309, 100},
		{"2 s clip at 25 fps shows every frame", 2_000, 40, 40, 50},
		{"short 29.97 fps clip never goes below a frame", 1_000, 1000 / 29.97, 34, 30},
		{"exactly 100 frames", 4_000, 40, 40, 100},
		{"unknown frame rate", 50, 0, 1, 50},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sheet := Coarse(c.durationMs, c.frameMs, 136)
			assert.Equal(t, c.interval, sheet.IntervalMs)
			assert.Equal(t, c.frames, sheet.Frames)
			assert.Equal(t, 0, sheet.StartMs)
			// Every tile shows a frame inside the video
			assert.Less(t, (sheet.Frames-1)*sheet.IntervalMs, c.durationMs)
		})
	}
}

func TestFine(t *testing.T) {
	assert.Empty(t, Fine(60_000, 136), "shorter than 100 s")
	assert.Empty(t, Fine(100_000, 136), "exactly 100 s")

	sheets := Fine(100_001, 136)
	require.Len(t, sheets, 2)
	assert.Equal(t, Sheet{Scrub: 1, StartMs: 0, IntervalMs: 1000, Frames: 100, Columns: 10, Rows: 10, TileWidth: 240, TileHeight: 136}, sheets[0])
	assert.Equal(t, 100_000, sheets[1].StartMs)
	assert.Equal(t, 1, sheets[1].Frames)

	sheets = Fine(195_500, 136)
	require.Len(t, sheets, 2)
	assert.Equal(t, 96, sheets[1].Frames, "frames at 100..195 s")

	sheets = Fine(3_600_000, 136)
	require.Len(t, sheets, 36)
	for i, s := range sheets {
		assert.Equal(t, i*100_000, s.StartMs)
		assert.Equal(t, 100, s.Frames)
	}
}

func TestTileHeight(t *testing.T) {
	assert.Equal(t, 136, TileHeight(1920, 1080, 1), "16:9, 135 rounds to even")
	assert.Equal(t, 136, TileHeight(640, 360, 0), "unknown SAR is square")
	assert.Equal(t, 180, TileHeight(640, 480, 1), "4:3")
	assert.Equal(t, 136, TileHeight(720, 576, 64.0/45), "anamorphic PAL 16:9")
	assert.Equal(t, 180, TileHeight(720, 576, 16.0/15), "PAL 4:3")
	assert.Equal(t, 426, TileHeight(1080, 1920, 1), "portrait")
	assert.Equal(t, 2, TileHeight(10000, 10, 1), "never below 2")
}

func TestCommentIsTheContract(t *testing.T) {
	sheet := Fine(195_500, 136)[1]
	assert.JSONEq(t,
		`{"scrub":1,"startMs":100000,"intervalMs":1000,"frames":96,"columns":10,"rows":10,"tileWidth":240,"tileHeight":136}`,
		string(sheet.Comment()))

	var back Sheet
	require.NoError(t, json.Unmarshal(sheet.Comment(), &back))
	assert.Equal(t, sheet, back)
	assert.Equal(t, 2400, sheet.Width())
	assert.Equal(t, 1360, sheet.Height())
}

func TestPlanNamesFiles(t *testing.T) {
	plan := NewPlan(Source{DurationMs: 250_000, FrameMs: 40, Width: 1920, Height: 1080, SampleAspectRatio: 1})
	var names []string
	for _, f := range plan.Files() {
		names = append(names, f.Name)
	}
	assert.Equal(t, []string{"coarse.jpg", "fine-0000.jpg", "fine-0001.jpg", "fine-0002.jpg"}, names)
	assert.Equal(t, 2_500, plan.Coarse.Sheet.IntervalMs)
	assert.Equal(t, 50, plan.Fine[2].Sheet.Frames)
}
