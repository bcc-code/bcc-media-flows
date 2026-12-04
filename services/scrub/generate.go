package scrub

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
)

const (
	CoarseFileName = "coarse.jpg"
	// finePattern is the ffmpeg image2 pattern of the fine sheets' names.
	finePattern = "fine-%04d.jpg"

	// jpegQuality is ffmpeg's -q:v for mjpeg: 2 is best, 31 worst. 5 is about quality 75.
	jpegQuality = "5"
)

var ErrNoVideo = errors.New("no video to make scrub sheets from")

// File is one written sheet: its name in the output folder and its layout.
type File struct {
	Name  string
	Sheet Sheet
}

// FineFileName is the name of the fine sheet at index i.
func FineFileName(i int) string { return fmt.Sprintf(finePattern, i) }

// Source is what the layout needs to know about a video.
type Source struct {
	DurationMs int
	// FrameMs is the length of one source frame. Zero when unknown.
	FrameMs float64
	Width   int
	Height  int
	// SampleAspectRatio is 1 for square pixels.
	SampleAspectRatio float64
}

// SourceFromProbe reads the first video stream of a probe.
func SourceFromProbe(probe *ffmpeg.FFProbeResult) (Source, error) {
	streams := probe.VideoStreams()
	if len(streams) == 0 {
		return Source{}, fmt.Errorf("%w: the file has no video stream", ErrNoVideo)
	}
	stream := streams[0]

	seconds, err := strconv.ParseFloat(stream.Duration, 64)
	if err != nil || seconds <= 0 {
		seconds, err = strconv.ParseFloat(probe.Format.Duration, 64)
	}
	if err != nil || seconds <= 0 {
		return Source{}, fmt.Errorf("%w: the file has no duration", ErrNoVideo)
	}
	if stream.Width <= 0 || stream.Height <= 0 {
		return Source{}, fmt.Errorf("%w: the video stream has no size", ErrNoVideo)
	}

	frameMs := 0.0
	for _, rate := range []string{stream.RFrameRate, stream.AvgFrameRate} {
		if fps := parseRatio(rate, "/"); fps > 0 {
			frameMs = 1000 / fps
			break
		}
	}

	return Source{
		DurationMs:        int(seconds * 1000),
		FrameMs:           frameMs,
		Width:             stream.Width,
		Height:            stream.Height,
		SampleAspectRatio: parseRatio(stream.SampleAspectRatio, ":"),
	}, nil
}

// parseRatio reads "25/1" or "64:45"; anything else, or a zero, gives 0.
func parseRatio(value, sep string) float64 {
	num, den, ok := strings.Cut(value, sep)
	if !ok {
		return 0
	}
	n, err1 := strconv.ParseFloat(num, 64)
	d, err2 := strconv.ParseFloat(den, 64)
	if err1 != nil || err2 != nil || n <= 0 || d <= 0 {
		return 0
	}
	return n / d
}

// Plan is the set of sheets for a video.
type Plan struct {
	Coarse File
	Fine   []File
}

// Files is every sheet of the plan, coarse first.
func (p Plan) Files() []File {
	return append([]File{p.Coarse}, p.Fine...)
}

func NewPlan(src Source) Plan {
	tileHeight := TileHeight(src.Width, src.Height, src.SampleAspectRatio)
	plan := Plan{Coarse: File{Name: CoarseFileName, Sheet: Coarse(src.DurationMs, src.FrameMs, tileHeight)}}
	for i, sheet := range Fine(src.DurationMs, tileHeight) {
		plan.Fine = append(plan.Fine, File{Name: FineFileName(i), Sheet: sheet})
	}
	return plan
}

// filter samples one frame every intervalMs, keeps the first frames of them and tiles
// them. tile writes a last, partly filled sheet at the end, with black in the rest.
//
// round=up makes output frame n the last input frame at or before n*intervalMs, which
// is the frame on screen at that time. With round=near fps would take the last frame
// before (n+0.5)*intervalMs, half an interval late.
func filter(intervalMs, frames, tileHeight int) string {
	return fmt.Sprintf("fps=fps=1000/%d:round=up,trim=end_frame=%d,scale=%d:%d,setsar=1,tile=%dx%d",
		intervalMs, frames, TileWidth, tileHeight, Columns, Rows)
}

func coarseArgs(input, output string, sheet Sheet) []string {
	return []string{
		"-progress", "pipe:1", "-hide_banner",
		"-i", input,
		"-an", "-sn", "-dn",
		"-vf", filter(sheet.IntervalMs, sheet.Frames, sheet.TileHeight),
		"-frames:v", "1",
		"-q:v", jpegQuality,
		"-y", output,
	}
}

func fineArgs(input, outputDir string, fine []File) []string {
	total := 0
	for _, f := range fine {
		total += f.Sheet.Frames
	}
	return []string{
		"-progress", "pipe:1", "-hide_banner",
		"-i", input,
		"-an", "-sn", "-dn",
		"-vf", filter(FineIntervalMs, total, fine[0].Sheet.TileHeight),
		"-q:v", jpegQuality,
		"-start_number", "0",
		"-y", filepath.Join(outputDir, finePattern),
	}
}

// Generate writes the sheets of plan into outputDir, each with its layout in a JPEG
// comment.
func Generate(input, outputDir string, plan Plan, info ffmpeg.StreamInfo, cb ffmpeg.ProgressCallback) error {
	if err := os.MkdirAll(outputDir, ffmpeg.OutputDirMode); err != nil {
		return err
	}

	if _, err := ffmpeg.Do(coarseArgs(input, filepath.Join(outputDir, CoarseFileName), plan.Coarse.Sheet), info, cb); err != nil {
		return fmt.Errorf("making coarse scrub sheet: %w", err)
	}
	if len(plan.Fine) > 0 {
		if _, err := ffmpeg.Do(fineArgs(input, outputDir, plan.Fine), info, cb); err != nil {
			return fmt.Errorf("making fine scrub sheets: %w", err)
		}
	}

	if err := checkFiles(outputDir, plan); err != nil {
		return err
	}

	for _, f := range plan.Files() {
		if err := WriteCommentToFile(filepath.Join(outputDir, f.Name), f.Sheet.Comment(), ffmpeg.OutputFileMode); err != nil {
			return fmt.Errorf("writing layout of scrub sheet: %w", err)
		}
	}
	return nil
}

var ErrSheetCount = errors.New("ffmpeg wrote a different number of scrub sheets than planned")

// checkFiles makes sure ffmpeg wrote exactly the planned sheets. When the decoder and
// the probe disagree on the duration, the comments would describe tiles that are not
// there.
func checkFiles(outputDir string, plan Plan) error {
	for _, f := range plan.Files() {
		if _, err := os.Stat(filepath.Join(outputDir, f.Name)); err != nil {
			return fmt.Errorf("%w: %w", ErrSheetCount, err)
		}
	}
	extra := FineFileName(len(plan.Fine))
	if _, err := os.Stat(filepath.Join(outputDir, extra)); err == nil {
		return fmt.Errorf("%w: found %s", ErrSheetCount, extra)
	}
	return nil
}
