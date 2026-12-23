package export

import (
	"errors"
	"fmt"
	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/clickup"
	"github.com/bcc-code/bcc-media-flows/services/directus"
	"github.com/bcc-code/bcc-media-flows/services/vidispine/vsapi"
	"github.com/bcc-code/bcc-media-flows/services/vidispine/vscommon"
	"github.com/bcc-code/bcc-media-flows/utils"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	"go.temporal.io/sdk/workflow"
	"strconv"
	"strings"
)

type BulkExportShortsInput struct {
	CollectionVXID string `json:"collectionVXID"`
}

type ShortsData struct {
	ClickUpTaskID   string
	Label           string
	EpisodeID       string
	InHm            string
	OutHm           string
	Status          string
	EditorialStatus string

	MBMetadata   *vsapi.MetadataResult
	OriginalPath *paths.Path
}

// shortsDataFromClickUpTask converts a ClickUp task from the "Shorts Export"
// list into the workflow's ShortsData struct. The "Filename new shortfilm"
// field is used as the MB Label to match against a Vidispine item — the task
// name is the parent programme and is shared across shorts, so it can't match.
func shortsDataFromClickUpTask(t clickup.Task) *ShortsData {
	return &ShortsData{
		ClickUpTaskID:   t.ID,
		Label:           t.Field(clickup.FieldFilenameNewShortfilm).ShortText(),
		EpisodeID:       t.Field(clickup.FieldEpisodeID).ShortText(),
		InHm:            t.Field(clickup.FieldInID).ShortText(),
		OutHm:           t.Field(clickup.FieldOutID).ShortText(),
		Status:          t.Field(clickup.FieldAssetStatusID).DropDownName(),
		EditorialStatus: t.Field(clickup.FieldEditorialStatusID).DropDownName(),
	}
}

// BulkExportShorts exports all shorts in a collection
//
// They must be in the CSV file, and have the editorial status of "Ready in MB" as well as a status of !"Done"
// The separate shorts are exported in parallel using the ExportShort workflow
func BulkExportShorts(ctx workflow.Context, input BulkExportShortsInput) error {
	if input.CollectionVXID == "" {
		return errors.New("collection VXID is required")
	}

	logger := workflow.GetLogger(ctx)
	logger.Info("Starting BulkExportShorts", "collectionVXID", input.CollectionVXID)

	tasks, err := wfutils.Execute(ctx, activities.ClickUp.QueryShorts, nil).Result(ctx)
	if err != nil {
		return fmt.Errorf("failed to get ClickUp shorts: %w", err)
	}

	data := make([]*ShortsData, 0, len(tasks))
	for _, t := range tasks {
		data = append(data, shortsDataFromClickUpTask(t))
	}

	vsCollectionItems, err := wfutils.Execute(ctx, activities.Vidispine.GetItemsInCollection, vsactivity.GetItemsInCollectionParams{
		CollectionID: input.CollectionVXID,
		Limit:        1000,
	}).Result(ctx)
	if err != nil {
		return fmt.Errorf("failed to get items from collection: %w", err)
	}

	shortsData := mapAndFilterShortsData(data, vsCollectionItems)

	wfs := make([]workflow.Future, len(shortsData))
	for i, short := range shortsData {
		childCtx := wfutils.WithChildSearchAttributes(ctx, short.MBMetadata.ID)
		wf := workflow.ExecuteChildWorkflow(childCtx, ExportShort, short)
		wfs[i] = wf
	}

	var errs []error
	for _, wf := range wfs {
		err = wf.Get(ctx, nil)
		if err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	return nil
}

// ExportShort exports a single short to BCCM Platform
func ExportShort(ctx workflow.Context, short *ShortsData) error {
	logger := workflow.GetLogger(ctx)
	logger.Debug("Starting export for short", "mediabankenID", short.MBMetadata.ID)

	tempFolder, err := wfutils.GetWorkflowTempFolder(ctx)
	if err != nil {
		return fmt.Errorf("failed to get temp folder: %w", err)
	}

	err = triggerShortExport(ctx, short)
	if err != nil {
		return fmt.Errorf("failed to trigger export: %w", err)
	}

	res, err := wfutils.Execute(ctx, activities.Vidispine.GetFileFromVXActivity, vsactivity.GetFileFromVXParams{
		VXID: short.MBMetadata.ID,
		Tags: []vsapi.ShapeTag{vsapi.ShapeTagOriginal},
	}).Result(ctx)
	if err != nil {
		return err
	}

	short.OriginalPath = &res.FilePath

	thumb, err := generateThumbnailForShort(ctx, tempFolder, short)
	if err != nil {
		return fmt.Errorf("failed to generate thumbnail: %w", err)
	}

	_, styledImage, err := uploadImage(ctx, activities.Directus.ShortsFolderID, true, directus.ImageStylePoster, thumb)
	if err != nil {
		return fmt.Errorf("failed to upload thumbnail: %w", err)
	}

	err = createShortInPlatform(ctx, short, styledImage)
	if err != nil {
		return err
	}

	// No write-back to ClickUp: the public-view share is read-only. Re-processing
	// is prevented by triggerShortExport short-circuiting when the asset already
	// exists in Directus.

	return nil
}

// triggerShortExport triggers the export of the video from MB to the VOD platform
func triggerShortExport(ctx workflow.Context, short *ShortsData) error {
	watermarkPath := ""

	exists, err := wfutils.Execute(ctx, activities.Directus.CheckDirectusAssetExists, short.MBMetadata.ID).Result(ctx)

	if err != nil {
		return err
	}

	if exists {
		return nil
	}

	resolutions := []utils.Resolution{
		{Width: 320, Height: 180},
		{Width: 480, Height: 270},
		{Width: 640, Height: 360},
		{Width: 960, Height: 540},
		{Width: 1280, Height: 720},
		{Width: 1920, Height: 1080},
	}

	wf := workflow.ExecuteChildWorkflow(wfutils.WithChildSearchAttributes(ctx, short.MBMetadata.ID), VXExport, VXExportParams{
		VXID:          short.MBMetadata.ID,
		Destinations:  []string{"vod"},
		WatermarkPath: watermarkPath,
		Resolutions:   resolutions,
		AudioSource:   "embedded",
		Languages:     []string{"nor"},
	})

	return wf.Get(ctx, nil)
}

// mapAndFilterShortsData matches shorts data with vx items and returns a filtered list of matched items.
// Only editorial status "Ready in Mediabanken" is allowed, and the short must be present in both datasets
func mapAndFilterShortsData(shorts []*ShortsData, mbItems []*vsapi.MetadataResult) []*ShortsData {
	var out []*ShortsData

	mbItemMap := make(map[string]*vsapi.MetadataResult, len(mbItems))
	for _, item := range mbItems {
		title := item.Get(vscommon.FieldTitle, "")
		if title == "" {
			continue
		}

		baseTitle := title
		if dotIdx := strings.IndexByte(title, '.'); dotIdx > 0 {
			baseTitle = title[:dotIdx]
		}

		mbItemMap[baseTitle] = item
	}

	for _, short := range shorts {
		if short.EditorialStatus != clickup.EditorialReadyInMediabanken {
			continue
		}

		if short.Status == clickup.AssetStatusDone {
			continue
		}

		if item, ok := mbItemMap[short.Label]; ok {
			short.MBMetadata = item
			out = append(out, short)
		}
	}

	return out
}

// createShortInPlatform creates a mediaitem, and a short in the VOD platform
//
// It also adds:
// - a poster image to the item
// - tags to the mediaitem
func createShortInPlatform(ctx workflow.Context, short *ShortsData, styledImage *directus.StyledImage) error {
	parentStartsAt, parentEndsAt, err := getInOutTime(ctx, short)
	if err != nil {
		return err
	}

	// Get asset for item
	assetResult, err := wfutils.Execute(ctx, activities.Directus.GetAssetByMediabankenID, short.MBMetadata.ID).Result(ctx)
	if err != nil {
		return fmt.Errorf("failed to get asset: %w", err)
	}

	if assetResult == nil {
		return fmt.Errorf("no asset found for mediabanken_id: %s", short.MBMetadata.ID)
	}

	assetID := strconv.Itoa(int(assetResult.ID))

	episodeID := short.EpisodeID
	if episodeID == "" {
		workflow.GetLogger(ctx).Warn("EpisodeID is empty", "mediabankenID", short.MBMetadata.ID, "label", short.Label)
	}

	label := short.Label
	if label == "" {
		label = short.MBMetadata.Get(vscommon.FieldTitle, "<NO TITLE>")
	}

	// Create media item
	mediaItemResult, err := wfutils.Execute(ctx, activities.Directus.CreateMediaItem, activities.CreateMediaItemInput{
		Label:           label,
		Type:            directus.MediaItemTypeShort,
		AssetID:         assetID,
		Title:           "",
		ParentEpisodeID: episodeID,
		ParentStartsAt:  parentStartsAt,
		ParentEndsAt:    parentEndsAt,
		StyledImageID:   styledImage.ID,
	}).Result(ctx)

	if err != nil {
		return fmt.Errorf("failed to create media item: %w", err)
	}

	if mediaItemResult == nil {
		return errors.New("failed to create media item: no data in response")
	}

	// Tag codes will be sourced from ClickUp custom fields once those are added.
	var tagCodes []string

	err = tagMediaItem(ctx, mediaItemResult.ID, tagCodes)
	if err != nil {
		return err
	}

	// Create short
	shortResult, err := wfutils.Execute(ctx, activities.Directus.CreateShort, activities.CreateShortInput{
		MediaItemID: mediaItemResult.ID,
		Status:      directus.ShortStatusDraft,
	}).Result(ctx)

	if err != nil {
		return fmt.Errorf("failed to create short: %w", err)
	}

	if shortResult == nil {
		return errors.New("failed to create short: no data in response")
	}

	return nil
}

// tagMediaItem attaches each tag to the media item, creating the tag if it is new. A
// relationship that fails to save is logged rather than returned: the short is already
// created, and losing a tag is not worth failing the export over.
func tagMediaItem(ctx workflow.Context, mediaItemID string, tagCodes []string) error {
	for _, raw := range tagCodes {
		code := strings.ToLower(strings.TrimSpace(raw))
		if code == "" {
			continue
		}

		tag, err := wfutils.Execute(ctx, activities.Directus.GetOrCreateTag, activities.GetOrCreateTagInput{
			Code: code,
			Name: code,
		}).Result(ctx)
		if err != nil {
			return err
		}

		_, err = wfutils.Execute(ctx, activities.Directus.CreateMediaItemTag, activities.CreateMediaItemTagInput{
			MediaItemID: mediaItemID,
			TagID:       tag.ID,
		}).Result(ctx)
		if err != nil {
			workflow.GetLogger(ctx).Error("Error creating media item tag relationship",
				"error", err,
				"mediaItemID", mediaItemID,
				"tagId", tag.ID,
			)
		}
	}

	return nil
}

func getInOutTime(ctx workflow.Context, short *ShortsData) (*int64, *int64, error) {
	logger := workflow.GetLogger(ctx)

	var parentStartsAt *int64
	var parentEndsAt *int64

	if strings.TrimSpace(short.InHm) != "" {
		inNum, err := convertToSeconds(short.InHm)
		parentStartsAt = inNum
		if err != nil {
			return nil, nil, err
		}
	}

	if strings.TrimSpace(short.OutHm) != "" {
		n, err := convertToSeconds(short.OutHm)
		parentEndsAt = n
		if err != nil {
			return nil, nil, err
		}
	}

	if parentStartsAt != nil && parentEndsAt != nil && *parentStartsAt > *parentEndsAt {
		logger.Warn("In > Out", "mediabankenID", short.MBMetadata.ID, "label", short.Label)
		return nil, nil, nil
	}
	if parentStartsAt == nil || parentEndsAt == nil {
		parentStartsAt = new(int64)
		*parentStartsAt = int64(0)
		parentEndsAt = new(int64)
		*parentEndsAt = int64(0)
		logger.Warn("In/Out was not found", "mediabankenID", short.MBMetadata.ID, "label", short.Label)
		//return nil
	}
	return parentStartsAt, parentEndsAt, nil
}

// convertToSeconds takes a string in the format "HH:MM:SS" and converts it to seconds.
// HH is optional
func convertToSeconds(timeStr string) (*int64, error) {
	parts := strings.Split(timeStr, ":")
	if len(parts) == 2 {
		parts = append([]string{"0"}, parts...)
	}

	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid time format: %s", timeStr)
	}

	hours, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return nil, err
	}

	minutes, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return nil, err
	}

	seconds, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return nil, err
	}

	totalSeconds := hours*60*60 + minutes*60 + seconds

	return &totalSeconds, nil
}

func uploadImage(ctx workflow.Context, directusFolderID string, createStyledImages bool, imageStyle directus.ImageStyle, image paths.Path) (*directus.File, *directus.StyledImage, error) {
	if !strings.HasSuffix(image.Ext(), ".jpg") {
		return nil, nil, fmt.Errorf("invalid image extension: %s", image.Ext())
	}

	res, err := wfutils.Execute(ctx, activities.Directus.UploadFile,
		activities.UploadFileInput{
			DirectusFolderID: directusFolderID,
			File:             image.Local(),
		}).Result(ctx)

	if err != nil {
		return nil, nil, err
	}

	if createStyledImages && imageStyle.Value != "" {
		styledImage, err := wfutils.Execute(ctx, activities.Directus.CreateStyledImage, activities.CreateStyledImageInput{
			ImageID: res.ID,
			Style:   imageStyle,
		}).Result(ctx)

		return res, styledImage, err
	}

	return res, nil, err
}

func generateThumbnailForShort(ctx workflow.Context, destFolder paths.Path, short *ShortsData) (paths.Path, error) {

	filePath := short.OriginalPath

	outputFilePath := destFolder.Append(short.MBMetadata.ID + ".jpg")

	exists, err := wfutils.FileExists(ctx, outputFilePath)
	if err != nil {
		return outputFilePath, err
	}
	if exists {
		return outputFilePath, nil
	}

	ffmpegArgs := []string{"-y", "-i", filePath.Local(), "-vf", "select=eq(n\\,29)", "-vframes", "1", "-q:v", "3", "-update", "1", outputFilePath.Local()}

	err = wfutils.Execute(ctx, activities.Video.ExecuteFFmpeg, activities.ExecuteFFmpegInput{Arguments: ffmpegArgs}).Wait(ctx)
	return outputFilePath, err
}
