package ingestworkflows

import (
	"fmt"
	"github.com/bcc-code/bcc-media-flows/services/vidispine/vsapi"
	"strconv"
	"strings"
	"time"

	"github.com/bcc-code/bcc-media-flows/services/telegram"
	miscworkflows "github.com/bcc-code/bcc-media-flows/workflows/misc"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/activities/cantemo"
	vsactivity "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/common"
	"github.com/bcc-code/bcc-media-flows/languages"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/vidispine/vscommon"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	"go.temporal.io/sdk/workflow"
)

type RelateAudioToVideoParams struct {
	VideoVXID    string
	AudioList    map[string]paths.Path
	PreviewDelay time.Duration
	SkipPreview  bool
}

func RelateAudioToVideo(ctx workflow.Context, params RelateAudioToVideoParams) error {
	logger := workflow.GetLogger(ctx)
	logger.Info("Starting RelateAudioToVideo activity")

	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())
	previewCtx := wfutils.WithAbandonChildOptions(ctx)

	langs, err := wfutils.GetMapKeysSafely(ctx, params.AudioList)
	if err != nil {
		return err
	}

	for _, lang := range langs {
		path := params.AudioList[lang]

		// Wait for file to be available on storage
		fileOK, err := wfutils.Execute(ctx, activities.Util.WaitForFile, activities.FileInput{
			Path: path,
		}).Result(ctx)
		if err != nil {
			return err
		}
		if !fileOK {
			return fmt.Errorf("file %s is reported not OK by the system", path)
		}

		// Reaper exports have no uploader, so the report lands next to the file.
		demuxCheckBeforeImport(ctx, []paths.Path{path}, nil)

		// Create placeholder
		assetResult, err := wfutils.Execute(ctx, activities.Vidispine.CreatePlaceholderActivity, vsactivity.CreatePlaceholderParams{
			Title: path.Base(),
		}).Result(ctx)
		if err != nil {
			return err
		}
		wfutils.UpsertVXID(ctx, assetResult.AssetID)

		// Ingest to placeholder
		importJob, err := wfutils.Execute(ctx, activities.Vidispine.AddFileToPlaceholder, vsactivity.AddFileToPlaceholderParams{
			FilePath: path,
			AssetID:  assetResult.AssetID,
			Growing:  false,
		}).Result(ctx)
		if err != nil {
			return err
		}

		// We do *not* wait for the preview to be ready, but we must wait for the child to
		// actually start. It uses ParentClosePolicy ABANDON, so if the parent closes before
		// the start is processed the child is dropped and never runs.
		if !params.SkipPreview {
			previewFuture := workflow.ExecuteChildWorkflow(previewCtx, miscworkflows.TranscodePreviewVX, miscworkflows.TranscodePreviewVXInput{
				VXID:  assetResult.AssetID,
				Delay: params.PreviewDelay,
			})
			if err = previewFuture.GetChildWorkflowExecution().Get(ctx, nil); err != nil {
				return err
			}
		}

		// Add relation
		err = wfutils.Execute(ctx, activities.Cantemo.AddRelation, cantemo.AddRelationParams{
			Child:  assetResult.AssetID,
			Parent: params.VideoVXID,
		}).Wait(ctx)
		if err != nil {
			return err
		}

		err = wfutils.Execute(ctx, activities.Vidispine.SetVXMetadataFieldActivity, vsactivity.VXMetadataFieldParams{
			ItemID:  params.VideoVXID,
			GroupID: "System",
			Key:     languages.LanguagesByISO[lang].RelatedMBFieldID,
			Value:   assetResult.AssetID,
		}).Wait(ctx)
		if err != nil {
			logger.Error(fmt.Sprintf("SetVXMetadataFieldActivity: %s", err.Error()))
		}

		err = wfutils.Execute(ctx, activities.Vidispine.SetVXMetadataFieldActivity, vsactivity.VXMetadataFieldParams{
			ItemID: assetResult.AssetID,
			Key:    vscommon.FieldLanguagesRecorded.Value,
			Value:  lang,
		}).Wait(ctx)

		if err != nil {
			return err
		}

		// Until the job is done the item has no original shape, so nothing that looks
		// for the audio of this video, such as IngestSyncFix, can find the file.
		if err := wfutils.WaitForVidispineJob(ctx, importJob.JobID); err != nil {
			return fmt.Errorf("importing %s to %s: %w", path.Base(), assetResult.AssetID, err)
		}
	}

	return nil
}

type ImportAudioFileFromReaperParams struct {
	Path       string
	VideoVXID  string
	BaseName   string
	OutputPath paths.Path
}

// reaperTrackLanguage reads the track number from a Reaper file name, which
// looks like "22-240122_1526.wav", and returns the language recorded on that
// track. ok is false when the track has no language.
func reaperTrackLanguage(fileName string) (track int, lang languages.Language, ok bool, err error) {
	track, err = strconv.Atoi(strings.Split(fileName, "-")[0])
	if err != nil {
		return 0, languages.Language{}, false, fmt.Errorf("reaper file %q has no track number: %w", fileName, err)
	}
	lang, ok = languages.LanguagesByReaper[track]
	if lang.ISO6391 == "" {
		ok = false
	}
	return track, lang, ok, nil
}

func ImportAudioFileFromReaper(ctx workflow.Context, params ImportAudioFileFromReaperParams) error {
	logger := workflow.GetLogger(ctx)
	logger.Info("Starting import of audio file from Reaper")

	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())

	err := doImportAudioFileFromReaper(ctx, params)

	if err != nil {
		wfutils.SendTelegramText(ctx, telegram.ChatOther, fmt.Sprintf("🟥 Import of audio file from Reaper failed: ```%s```", err.Error()))
		return err
	}
	return nil
}

func doImportAudioFileFromReaper(ctx workflow.Context, params ImportAudioFileFromReaperParams) error {
	inputFile := paths.MustParse(params.Path)

	fileOK, err := wfutils.Execute(ctx, activities.Util.WaitForFile, activities.FileInput{
		Path: inputFile,
	}).Result(ctx)
	if err != nil {
		return err
	}

	if !fileOK {
		return fmt.Errorf("file %s is reported not OK by the system", inputFile)
	}

	reaperTrackNumber, lang, ok, err := reaperTrackLanguage(inputFile.Base())
	if err != nil {
		return err
	}

	// A track with no language is not one we import. Without this every such
	// track would be written to the same "<base>-.wav" and all but the first
	// would be refused by Vidispine. doIncremental already leaves these out and
	// reports them once, so this only logs.
	if !ok {
		workflow.GetLogger(ctx).Warn("Reaper track has no language, skipping", "track", reaperTrackNumber, "file", inputFile.Base())
		return nil
	}

	tempFolder, _ := wfutils.GetWorkflowTempFolder(ctx)
	tempFile := tempFolder.Append(inputFile.Base())
	err = wfutils.CopyFile(ctx, inputFile, tempFile)
	if err != nil {
		return err
	}

	isSilent, err := wfutils.Execute(ctx, activities.Audio.DetectSilence, common.DetectSilenceInput{
		Path: tempFile,
	}).Result(ctx)

	if err != nil {
		return err
	}

	if isSilent {
		wfutils.SendTelegramText(ctx, telegram.ChatOther, fmt.Sprintf("🟧 File %s is silent, skipping", lang.LanguageName))

		// This is not a fail, so we should not send an error
		return nil
	}

	outputFolder := params.OutputPath

	getFileResult, err := wfutils.Execute(ctx, activities.Vidispine.GetFileFromVXActivity, vsactivity.GetFileFromVXParams{
		VXID: params.VideoVXID,
		Tags: []vsapi.ShapeTag{vsapi.ShapeTagOriginal},
	}).Result(ctx)
	if err != nil {
		return err
	}

	// Generate a filename with the language code
	outPath := outputFolder.Append(fmt.Sprintf("%s-%s.wav", params.BaseName, strings.ToUpper(lang.ISO6391)))
	err = wfutils.Execute(ctx, activities.Audio.AdjustAudioToVideoStart, activities.AdjustAudioToVideoStartInput{
		AudioFile:  tempFile,
		VideoFile:  getFileResult.FilePath,
		OutputFile: outPath,
	}).Wait(ctx)
	if err != nil {
		return err
	}

	return RelateAudioToVideo(ctx, RelateAudioToVideoParams{
		AudioList: map[string]paths.Path{
			lang.ISO6391: outPath,
		},
		PreviewDelay: 2 * time.Hour,
		VideoVXID:    params.VideoVXID,
		SkipPreview:  true,
	})
}
