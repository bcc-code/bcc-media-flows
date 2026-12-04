// Package scrub lays out and writes the scrub sprite sheets Media Brain shows when
// scrubbing a video: JPEG grids of small frames, each carrying its layout in a JPEG
// comment.
//
// A set has two levels. The coarse level is one sheet with 100 frames spread over the
// whole video. The fine level has one frame per second, over as many sheets as needed,
// and exists only for videos longer than 100 s, below which the coarse level is finer.
package scrub

import (
	"encoding/json"
	"math"
)

const (
	// FormatVersion is the version of the comment's layout, its "scrub" field.
	FormatVersion = 1

	Columns   = 10
	Rows      = 10
	TileWidth = 240

	// TilesPerSheet is how many frames one sheet holds.
	TilesPerSheet = Columns * Rows

	// FineIntervalMs is the interval of the fine level: one frame per second.
	FineIntervalMs = 1000
)

// Sheet is the layout of one sheet, as its JPEG comment carries it. Tile i, counted
// row by row from the top left, shows the frame at StartMs + i*IntervalMs. The tiles
// after Frames are black.
type Sheet struct {
	Scrub      int `json:"scrub"`
	StartMs    int `json:"startMs"`
	IntervalMs int `json:"intervalMs"`
	Frames     int `json:"frames"`
	Columns    int `json:"columns"`
	Rows       int `json:"rows"`
	TileWidth  int `json:"tileWidth"`
	TileHeight int `json:"tileHeight"`
}

// Comment is the JSON Media Brain reads from the sheet's JPEG comment.
func (s Sheet) Comment() []byte {
	// A struct of ints always encodes
	data, _ := json.Marshal(s)
	return data
}

// Width and Height are the sheet's image dimensions.
func (s Sheet) Width() int  { return s.Columns * s.TileWidth }
func (s Sheet) Height() int { return s.Rows * s.TileHeight }

func newSheet(startMs, intervalMs, frames, tileHeight int) Sheet {
	return Sheet{
		Scrub:      FormatVersion,
		StartMs:    startMs,
		IntervalMs: intervalMs,
		Frames:     frames,
		Columns:    Columns,
		Rows:       Rows,
		TileWidth:  TileWidth,
		TileHeight: tileHeight,
	}
}

// TileHeight is the height of a TileWidth wide tile that keeps the display aspect
// ratio of a width x height video with sample aspect ratio sar, rounded to an even
// number. A sar of zero or less is taken as square pixels.
func TileHeight(width, height int, sar float64) int {
	if sar <= 0 {
		sar = 1
	}
	if width <= 0 || height <= 0 {
		return 2
	}
	exact := float64(TileWidth) * float64(height) / (float64(width) * sar)
	h := int(math.Round(exact/2)) * 2
	return max(h, 2)
}

// Coarse is the one sheet with up to 100 frames spread evenly over durationMs. The
// interval is never shorter than one source frame of frameMs, so a clip of fewer than
// 100 frames shows each frame once, in fewer tiles.
func Coarse(durationMs int, frameMs float64, tileHeight int) Sheet {
	interval := max(durationMs/TilesPerSheet, int(math.Ceil(frameMs)), 1)
	return newSheet(0, interval, framesBefore(durationMs, interval, TilesPerSheet), tileHeight)
}

// Fine is the sheets with one frame per second, or none for a video of 100 s or less.
func Fine(durationMs int, tileHeight int) []Sheet {
	if durationMs <= TilesPerSheet*FineIntervalMs {
		return nil
	}
	total := framesBefore(durationMs, FineIntervalMs, math.MaxInt)
	sheets := make([]Sheet, 0, (total+TilesPerSheet-1)/TilesPerSheet)
	for first := 0; first < total; first += TilesPerSheet {
		frames := min(TilesPerSheet, total-first)
		sheets = append(sheets, newSheet(first*FineIntervalMs, FineIntervalMs, frames, tileHeight))
	}
	return sheets
}

// framesBefore counts the frames at i*interval that fall before durationMs, up to limit.
func framesBefore(durationMs, interval, limit int) int {
	if durationMs <= 0 {
		return 0
	}
	return min(limit, (durationMs+interval-1)/interval)
}
