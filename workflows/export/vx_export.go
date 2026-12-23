package export

import (
	"fmt"
	"github.com/bcc-code/bcc-media-flows/activities"
	"strings"

	"github.com/bcc-code/bcc-media-flows/utils"

	avidispine "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	"github.com/bcc-code/bcc-media-flows/services/vidispine"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	"github.com/orsinium-labs/enum"
	"github.com/samber/lo"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

type AssetExportDestination enum.Member[string]

var (
	AssetExportDestinationXDCAM          = AssetExportDestination{Value: "xdcam"}
	AssetExportDestinationVOD            = AssetExportDestination{Value: "vod"}
	AssetExportDestinationBMM            = AssetExportDestination{Value: "bmm"}
	AssetExportDestinationBMMIntegration = AssetExportDestination{Value: "bmm-integration"}
	AssetExportDestinationIsilon         = AssetExportDestination{Value: "isilon"}
	AssetExportDestinationB2             = AssetExportDestination{Value: "b2"}
	AssetExportDestinations              = enum.New(
		AssetExportDestinationXDCAM,
		AssetExportDestinationVOD,
		AssetExportDestinationBMM,
		AssetExportDestinationBMMIntegration,
		AssetExportDestinationIsilon,
		AssetExportDestinationB2,
	)
)

type VXExportParams struct {
	VXID          string
	WithChapters  bool
	WatermarkPath string
	// Destinations are AssetExportDestination values; VXExport rejects anything else.
	Destinations              []string
	AudioSource               string
	Languages                 []string
	Subclip                   string
	IgnoreSilence             bool
	Resolutions               []utils.Resolution
	SubsAllowAI               bool
	ForceReplaceTranscription bool
}

type VXExportResult struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Duration     string `json:"duration"`
	SmilFile     string `json:"smil_file"`
	ChaptersFile string `json:"chapters_file"`
}

type VXExportChildWorkflowParams struct {
	RunID                     string
	ParentParams              VXExportParams       `json:"parent_params"`
	ExportData                vidispine.ExportData `json:"export_data"`
	MergeResult               MergeExportDataResult
	TempDir                   paths.Path
	OutputDir                 paths.Path
	Upload                    bool
	ExportDestination         AssetExportDestination
	ForceReplaceTranscription bool
}

// announceExportStarted reports the warnings the export data came with, then that the
// export started. An export with no clips has nothing to export, so it is reported and
// refused instead; another attempt would find the same.
func announceExportStarted(ctx workflow.Context, chat telegram.Chat, params VXExportParams, data *vidispine.ExportData) error {
	for _, warning := range data.Warnings {
		wfutils.SendTelegramText(ctx, chat,
			fmt.Sprintf("Warning during export of `%s`:\n%s", params.VXID, warning))
	}

	destinations := strings.Join(params.Destinations, ", ")
	runID := workflow.GetInfo(ctx).OriginalRunID

	if len(data.Clips) == 0 {
		wfutils.SendTelegramText(ctx, chat,
			fmt.Sprintf("🟥 Export of `%s` failed: no clips found.\nTitle: `%s`\nDestinations: `%s`\n\nRunID: `%s`",
				params.VXID, data.Title, destinations, runID))
		return temporal.NewNonRetryableApplicationError(fmt.Sprintf("no clips found for %s", params.VXID), "no_clips", nil)
	}

	wfutils.SendTelegramText(ctx, chat,
		fmt.Sprintf("🟦 Export of `%s` started.\nTitle: `%s`\nDestinations: `%s`\n\nRunID: `%s`",
			params.VXID, data.Title, destinations, runID))
	return nil
}

func createExportFolders(ctx workflow.Context) (tempDir, outputDir, subtitlesDir paths.Path, err error) {
	tempDir, err = wfutils.GetWorkflowTempFolder(ctx)
	if err != nil {
		return
	}

	outputDir = tempDir.Append("output")
	err = wfutils.CreateFolder(ctx, outputDir)
	if err != nil {
		return
	}

	subtitlesDir = outputDir.Append("subtitles")
	err = wfutils.CreateFolder(ctx, subtitlesDir)

	return
}

// VXExport is the main workflow for exporting assets from vidispine
// It will create a child workflow for each destination
func VXExport(ctx workflow.Context, params VXExportParams) ([]wfutils.ResultOrError[VXExportResult], error) {
	logger := workflow.GetLogger(ctx)
	logger.Info("Starting VXExport")

	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())

	telegramChat := telegram.ChatVOD
	if len(params.Destinations) == 1 &&
		(params.Destinations[0] == AssetExportDestinationBMM.Value || params.Destinations[0] == AssetExportDestinationBMMIntegration.Value) {
		telegramChat = telegram.ChatBMM
	}

	var destinations []*AssetExportDestination
	for _, dest := range params.Destinations {
		d := AssetExportDestinations.Parse(dest)
		if d == nil {
			return nil, fmt.Errorf("invalid destination: %s", dest)
		}
		destinations = append(destinations, d)
	}

	data, err := wfutils.Execute(ctx, avidispine.Vidispine.GetExportDataActivity, avidispine.GetExportDataParams{
		VXID:        params.VXID,
		Languages:   params.Languages,
		AudioSource: params.AudioSource,
		Subclip:     params.Subclip,
		SubsAllowAI: params.SubsAllowAI,
	}).Result(ctx)
	if err != nil {
		return nil, err
	}

	if err := announceExportStarted(ctx, telegramChat, params, data); err != nil {
		return nil, err
	}

	logger.Info("Retrieved data from vidispine")

	tempDir, outputDir, subtitlesOutputDir, err := createExportFolders(ctx)
	if err != nil {
		return nil, err
	}

	firstClip, err := paths.Parse(data.Clips[0].VideoFile)
	if err != nil {
		return nil, err
	}

	fileInfo, err := wfutils.Execute(ctx, activities.Audio.AnalyzeFile, activities.AnalyzeFileParams{
		FilePath: firstClip,
	}).Result(ctx)

	if err != nil {
		return nil, err
	}

	ctx = workflow.WithChildOptions(ctx, wfutils.GetVXDefaultWorkflowOptions(ctx, params.VXID))

	bmmOnly := len(params.Destinations) == 1 && (params.Destinations[0] == AssetExportDestinationBMM.Value || params.Destinations[0] == AssetExportDestinationBMMIntegration.Value)

	mergeResult, err := wfutils.FutureResult[*MergeExportDataResult](ctx, workflow.ExecuteChildWorkflow(ctx, MergeExportData, MergeExportDataParams{
		ExportData:       data,
		TempDir:          tempDir,
		SubtitlesDir:     subtitlesOutputDir,
		MakeVideo:        !bmmOnly && fileInfo.HasVideo,
		MakeAudio:        true,
		MakeSubtitles:    true,
		MakeTranscript:   true,
		Languages:        params.Languages,
		OriginalLanguage: data.OriginalLanguage,
	}))
	if err != nil {
		wfutils.SendTelegramText(ctx, telegramChat, fmt.Sprintf("🟥 Export of `%s` failed:\n```\n%s\n```", params.VXID, err.Error()))
		return nil, err
	}

	hasDestination := func(d AssetExportDestination) bool {
		return lo.SomeBy(destinations, func(dest *AssetExportDestination) bool {
			return *dest == d
		})
	}

	// Destination branching:  VOD, playout, bmm, etc.
	var resultFutures []workflow.Future
	for _, dest := range destinations {
		childParams := VXExportChildWorkflowParams{
			ParentParams:              params,
			ExportData:                *data,
			MergeResult:               *mergeResult,
			TempDir:                   tempDir,
			OutputDir:                 outputDir.Append(dest.Value),
			RunID:                     workflow.GetInfo(ctx).OriginalRunID,
			Upload:                    true,
			ExportDestination:         *dest,
			ForceReplaceTranscription: params.ForceReplaceTranscription,
		}

		var w interface{}
		switch *dest {
		case AssetExportDestinationIsilon:
			if hasDestination(AssetExportDestinationVOD) {
				// this is just a subflow of VOD
				continue
			}
			childParams.Upload = false
			childParams.OutputDir = wfutils.GetIsilonExportFolder(ctx, data.SafeTitle)
			w = VXExportToVOD
		case AssetExportDestinationB2:
			// The same workflow as VOD, which can run next to it: apart, so they do not
			// write the same temp files.
			childParams.TempDir = tempDir.Append("b2")
			err = wfutils.CreateFolder(ctx, childParams.TempDir)
			if err != nil {
				return nil, err
			}
			w = VXExportToVOD
		case AssetExportDestinationVOD:
			w = VXExportToVOD
		case AssetExportDestinationXDCAM:
			w = VXExportToXDCAM
		case AssetExportDestinationBMM, AssetExportDestinationBMMIntegration:
			w = VXExportToBMM
		default:
			return nil, fmt.Errorf("destination not implemented: %s", dest)
		}

		err = wfutils.CreateFolder(ctx, childParams.OutputDir)
		if err != nil {
			return nil, err
		}

		ctx = workflow.WithChildOptions(ctx, wfutils.GetVXDefaultWorkflowOptions(ctx, params.VXID))
		future := workflow.ExecuteChildWorkflow(ctx, w, childParams)
		resultFutures = append(resultFutures, future)
	}

	return wfutils.CollectChildResults[VXExportResult](ctx, resultFutures, func(err error) {
		wfutils.SendTelegramText(ctx, telegramChat, fmt.Sprintf("🟥 Export of `%s` failed:\n```\n%s\n```", params.VXID, err.Error()))
	})
}
