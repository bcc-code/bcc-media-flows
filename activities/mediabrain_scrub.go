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
	ErrScrubLocation      = errors.New("media brain scrub location cannot be written here")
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
	// ScrubRoot is the scrub location's folder on this worker, from its base URI.
	ScrubRoot paths.Path
	// OutputDir is new for this workflow run, under ScrubRoot.
	OutputDir paths.Path
}

func (a *MediaBrainActivities) scrubConfigured() error {
	if a.Client == nil || a.ScrubLocationID == "" {
		return temporal.NewNonRetryableApplicationError(
			"media brain client or MEDIABRAIN_SCRUB_LOCATION_ID not configured",
			"mediabrain_not_configured", ErrScrubNotConfigured)
	}
	return nil
}

// MediaBrainScrubSource finds the preview of the latest version of the asset that has
// one, and the folder this run writes its scrub sheets to: below the scrub location's
// base URI, so Brain finds them where the location says they are.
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

	root, err := a.scrubRoot(ctx)
	if err != nil {
		return nil, err
	}

	runID := activity.GetInfo(ctx).WorkflowExecution.RunID
	result := &MediaBrainScrubSourceResult{
		VersionID:   preview.VersionID,
		PreviewPath: previewPath,
		ScrubRoot:   root,
		OutputDir:   root.Append(append(scrubShard(params.AssetID), params.AssetID, runID)...),
	}
	activity.GetLogger(ctx).Info("Found Media Brain preview", "asset", params.AssetID, "version", preview.VersionID,
		"preview", previewPath.Local(), "output", result.OutputDir.Local())
	return result, nil
}

// scrubShard is the two folders an asset's sheets lie in below the scrub root, so no
// folder holds more than 1024 entries: listing one with many thousands brings most
// machines to a halt. They are the id's last four characters, from the end, because a
// Brain id ends in random characters (a ULID) and starts with the time, which would put
// assets made together in the same folder.
func scrubShard(assetID string) []string {
	id := strings.ToUpper(assetID)
	if len(id) < 4 {
		id = strings.Repeat("0", 4-len(id)) + id
	}
	n := len(id)
	return []string{id[n-2:], id[n-4 : n-2]}
}

// scrubRoot is the scrub location's folder on this worker. An offline location, or one
// that is not a file:// folder on a drive Flows knows, is refused.
func (a *MediaBrainActivities) scrubRoot(ctx context.Context) (paths.Path, error) {
	loc, err := a.Client.StorageLocation(ctx, a.ScrubLocationID)
	if errors.Is(err, mediabrain.ErrForbidden) {
		msg := "media brain refused to list storage locations: the flows service account must be a Media Brain administrator: " + err.Error()
		return paths.Path{}, temporal.NewNonRetryableApplicationError(msg, "mediabrain_forbidden", err)
	}
	if err != nil {
		return paths.Path{}, nonRetryableMediaBrainError(err)
	}
	if !loc.Online {
		err := fmt.Errorf("%w: %s is offline", ErrScrubLocation, loc.ID)
		return paths.Path{}, temporal.NewNonRetryableApplicationError(err.Error(), "invalid_scrub_location", err)
	}
	root, err := localPath(loc.BaseURI, "")
	if err != nil {
		err = fmt.Errorf("%w: %s: %w", ErrScrubLocation, loc.ID, err)
		return paths.Path{}, temporal.NewNonRetryableApplicationError(err.Error(), "invalid_scrub_location", err)
	}
	return root, nil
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
	p := path.Join(u.Path, rel)
	// The drives' prefixes end in a slash: a location at a drive's root is /mnt/isilon/,
	// and path.Join drops that slash.
	if rel == "" {
		p += "/"
	}
	parsed, err := paths.Parse(p)
	if err != nil {
		// paths.Parse does not say which path; the location's address is what to fix.
		return paths.Path{}, fmt.Errorf("%q is %s, on no drive this worker knows (/mnt/isilon/, ...): %w", baseURI, p, err)
	}
	return parsed, nil
}

type ImportScrubSheetsToMediaBrainParams struct {
	VersionID string
	// ScrubRoot is MediaBrainScrubSourceResult.ScrubRoot: the sheets' paths are sent
	// relative to it.
	ScrubRoot paths.Path
	// Sheets are every sheet of the run. They replace the version's whole set.
	Sheets []paths.Path
}

type ImportScrubSheetsToMediaBrainResult struct {
	Sheets []mediabrain.ScrubSheet
}

// ImportScrubSheetsToMediaBrain registers the sheets, which lie under ScrubRoot,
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
		rel, err := relativeTo(params.ScrubRoot, sheet)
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
