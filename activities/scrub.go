package activities

import (
	"context"
	"errors"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
	"github.com/bcc-code/bcc-media-flows/services/scrub"
)

type CreateScrubSheetsParams struct {
	Input paths.Path
	// OutputDir should be new for every run: Brain treats sheets as immutable.
	OutputDir paths.Path
}

type ScrubSheetFile struct {
	Path  paths.Path
	Sheet scrub.Sheet
}

type CreateScrubSheetsResult struct {
	// Sheets is the coarse sheet, then the fine ones in order.
	Sheets []ScrubSheetFile
}

// CreateScrubSheets writes the scrub sprite sheets of a video into OutputDir: one
// coarse sheet over the whole video and, for videos over 100 s, fine sheets with a
// frame a second. Each carries its layout in a JPEG comment.
func (va VideoActivities) CreateScrubSheets(ctx context.Context, params CreateScrubSheetsParams) (*CreateScrubSheetsResult, error) {
	logger := activity.GetLogger(ctx)
	activity.RecordHeartbeat(ctx, "CreateScrubSheets")

	probe, err := ffmpeg.ProbeFile(params.Input.Local())
	if err != nil {
		return nil, err
	}
	src, err := scrub.SourceFromProbe(probe)
	if errors.Is(err, scrub.ErrNoVideo) {
		return nil, temporal.NewNonRetryableApplicationError(err.Error(), "invalid_input", err)
	}
	if err != nil {
		return nil, err
	}
	plan := scrub.NewPlan(src)

	stop, progressCallback := registerProgressCallback(ctx)
	defer close(stop)

	err = scrub.Generate(params.Input.Local(), params.OutputDir.Local(), plan, ffmpeg.ProbeResultToInfo(probe), progressCallback)
	if errors.Is(err, scrub.ErrSheetCount) {
		// The same file gives the same count on a retry
		return nil, temporal.NewNonRetryableApplicationError(err.Error(), "scrub_sheet_count", err)
	}
	if err != nil {
		return nil, err
	}

	result := &CreateScrubSheetsResult{}
	for _, f := range plan.Files() {
		result.Sheets = append(result.Sheets, ScrubSheetFile{Path: params.OutputDir.Append(f.Name), Sheet: f.Sheet})
	}

	logger.Info("Created scrub sheets", "input", params.Input.Local(), "output", params.OutputDir.Local(),
		"durationMs", src.DurationMs, "sheets", len(result.Sheets), "coarseIntervalMs", plan.Coarse.Sheet.IntervalMs)
	return result, nil
}
