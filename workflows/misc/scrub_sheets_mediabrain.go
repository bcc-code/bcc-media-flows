package miscworkflows

import (
	"fmt"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/paths"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
)

type ScrubSheetsMediaBrainInput struct {
	// AssetID is the Media Brain asset, such as AS-12345.
	AssetID string
}

type ScrubSheetsMediaBrainResult struct {
	VersionID string
	Sheets    int
}

// ScrubSheetsMediaBrain makes the scrub sprite sheets of a Media Brain asset from the
// preview of its latest version that has one, into a new folder of the scrub location,
// and sets them as that version's sheets, replacing any it had.
func ScrubSheetsMediaBrain(ctx workflow.Context, params ScrubSheetsMediaBrainInput) (*ScrubSheetsMediaBrainResult, error) {
	logger := workflow.GetLogger(ctx)
	logger.Info("Starting ScrubSheetsMediaBrain", "asset", params.AssetID)

	if params.AssetID == "" {
		return nil, temporal.NewNonRetryableApplicationError("AssetID is required", "invalid_input", nil)
	}

	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())

	source, err := wfutils.Execute(ctx, activities.MediaBrain.MediaBrainScrubSource, activities.MediaBrainScrubSourceParams{
		AssetID: params.AssetID,
	}).Result(ctx)
	if err != nil {
		return nil, fmt.Errorf("finding preview of %s in Media Brain: %w", params.AssetID, err)
	}

	created, err := wfutils.Execute(ctx, activities.Video.CreateScrubSheets, activities.CreateScrubSheetsParams{
		Input:     source.PreviewPath,
		OutputDir: source.OutputDir,
	}).Result(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating scrub sheets for %s: %w", params.AssetID, err)
	}

	sheets := make([]paths.Path, 0, len(created.Sheets))
	for _, s := range created.Sheets {
		sheets = append(sheets, s.Path)
	}

	imported, err := wfutils.Execute(ctx, activities.MediaBrain.ImportScrubSheetsToMediaBrain, activities.ImportScrubSheetsToMediaBrainParams{
		VersionID: source.VersionID,
		ScrubRoot: source.ScrubRoot,
		Sheets:    sheets,
	}).Result(ctx)
	if err != nil {
		return nil, fmt.Errorf("importing scrub sheets of %s to Media Brain: %w", params.AssetID, err)
	}

	logger.Info("Imported scrub sheets to Media Brain", "asset", params.AssetID, "version", source.VersionID, "sheets", len(imported.Sheets))
	return &ScrubSheetsMediaBrainResult{VersionID: source.VersionID, Sheets: len(imported.Sheets)}, nil
}
