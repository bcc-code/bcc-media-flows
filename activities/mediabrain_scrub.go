package activities

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/mediabrain"
)

var (
	ErrScrubNotConfigured = errors.New("media brain scrub location not configured")
	ErrInvalidAssetID     = errors.New("invalid media brain asset id")
	ErrNotLocalPreview    = errors.New("media brain preview is not on a file:// location")
	ErrOutsideScrubRoot   = errors.New("scrub sheet is not under the scrub root")
)

// assetIDPattern keeps the asset id safe to use as a folder name.
var assetIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

type MediaBrainScrubSourceParams struct {
	AssetID string
}

type MediaBrainScrubSourceResult struct {
	// VersionID is the version the preview belongs to, which the sheets are set on.
	VersionID   string
	PreviewPath paths.Path
	// OutputDir is new for this workflow run, under the scrub root.
	OutputDir paths.Path
}

func (a *MediaBrainActivities) scrubConfigured() error {
	if a.Client == nil || a.ScrubLocationID == "" || a.ScrubRoot == nil {
		return temporal.NewNonRetryableApplicationError(
			"media brain client, MEDIABRAIN_SCRUB_LOCATION_ID or MEDIABRAIN_SCRUB_ROOT not configured",
			"mediabrain_not_configured", ErrScrubNotConfigured)
	}
	return nil
}

// MediaBrainScrubSource finds the preview of the latest version of the asset that has
// one, and the folder this run writes its scrub sheets to.
func (a *MediaBrainActivities) MediaBrainScrubSource(ctx context.Context, params MediaBrainScrubSourceParams) (*MediaBrainScrubSourceResult, error) {
	if err := a.scrubConfigured(); err != nil {
		return nil, err
	}
	if !assetIDPattern.MatchString(params.AssetID) {
		return nil, temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("%s: %q", ErrInvalidAssetID, params.AssetID), "invalid_input", ErrInvalidAssetID)
	}

	preview, err := a.Client.AssetPreview(ctx, params.AssetID)
	if err != nil {
		return nil, nonRetryableMediaBrainError(err)
	}
	previewPath, err := localPath(preview.BaseURI, preview.Path)
	if err != nil {
		return nil, temporal.NewNonRetryableApplicationError(err.Error(), "invalid_preview_location", err)
	}

	runID := activity.GetInfo(ctx).WorkflowExecution.RunID
	result := &MediaBrainScrubSourceResult{
		VersionID:   preview.VersionID,
		PreviewPath: previewPath,
		OutputDir:   a.ScrubRoot.Append(params.AssetID, runID),
	}
	activity.GetLogger(ctx).Info("Found Media Brain preview", "asset", params.AssetID, "version", preview.VersionID,
		"preview", previewPath.Local(), "output", result.OutputDir.Local())
	return result, nil
}

// localPath maps a copy in a Brain storage location to a path on this worker. Brain's
// file:// paths are the /mnt paths the Flows drives know.
func localPath(baseURI, rel string) (paths.Path, error) {
	u, err := url.Parse(baseURI)
	if err != nil {
		return paths.Path{}, fmt.Errorf("%w: %q: %w", ErrNotLocalPreview, baseURI, err)
	}
	if u.Scheme != "file" {
		return paths.Path{}, fmt.Errorf("%w: %q", ErrNotLocalPreview, baseURI)
	}
	return paths.Parse(path.Join(u.Path, rel))
}

type ImportScrubSheetsToMediaBrainParams struct {
	VersionID string
	// Sheets are every sheet of the run. They replace the version's whole set.
	Sheets []paths.Path
}

type ImportScrubSheetsToMediaBrainResult struct {
	Sheets []mediabrain.ScrubSheet
}

// ImportScrubSheetsToMediaBrain registers the sheets, which lie under the scrub root,
// as the version's scrub sheets. Brain reads each file itself, at the scrub location.
func (a *MediaBrainActivities) ImportScrubSheetsToMediaBrain(ctx context.Context, params ImportScrubSheetsToMediaBrainParams) (*ImportScrubSheetsToMediaBrainResult, error) {
	if err := a.scrubConfigured(); err != nil {
		return nil, err
	}
	if len(params.Sheets) == 0 {
		return nil, temporal.NewNonRetryableApplicationError("no scrub sheets to import", "invalid_input", nil)
	}

	inputs := make([]mediabrain.ScrubSheetInput, 0, len(params.Sheets))
	for _, sheet := range params.Sheets {
		rel, err := relativeTo(*a.ScrubRoot, sheet)
		if err != nil {
			return nil, temporal.NewNonRetryableApplicationError(err.Error(), "invalid_input", err)
		}
		inputs = append(inputs, mediabrain.ScrubSheetInput{LocationID: a.ScrubLocationID, Path: rel})
	}

	sheets, err := a.Client.SetScrubSheets(ctx, params.VersionID, inputs)
	if errors.Is(err, mediabrain.ErrForbidden) {
		msg := "media brain refused setScrubSheets: the flows service account must be a Media Brain administrator: " + err.Error()
		return nil, temporal.NewNonRetryableApplicationError(msg, "mediabrain_forbidden", err)
	}
	if err != nil {
		return nil, nonRetryableMediaBrainError(err)
	}

	activity.GetLogger(ctx).Info("Imported scrub sheets to Media Brain", "version", params.VersionID, "sheets", len(sheets))
	return &ImportScrubSheetsToMediaBrainResult{Sheets: sheets}, nil
}

// relativeTo is p's path below root, slash separated.
func relativeTo(root, p paths.Path) (string, error) {
	if p.Drive != root.Drive {
		return "", fmt.Errorf("%w: %s", ErrOutsideScrubRoot, p.Local())
	}
	rel, err := filepath.Rel(filepath.Clean("/"+root.Path), filepath.Clean("/"+p.Path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("%w: %s", ErrOutsideScrubRoot, p.Local())
	}
	return filepath.ToSlash(rel), nil
}
