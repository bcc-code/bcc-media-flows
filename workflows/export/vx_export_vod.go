package export

import (
	"errors"
	"fmt"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	"path/filepath"
	"strings"
	"time"

	"github.com/bcc-code/bcc-media-flows/utils"

	platform_activities "github.com/bcc-code/bcc-media-flows/activities/platform"
	"github.com/bcc-code/bcc-media-flows/services/rclone"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/common"
	"github.com/bcc-code/bcc-media-flows/common/smil"
	"github.com/bcc-code/bcc-media-flows/languages"
	"github.com/bcc-code/bcc-media-flows/paths"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	"github.com/bcc-code/bcc-media-platform/backend/asset"
	"github.com/bcc-code/bcc-media-platform/backend/events"
	"github.com/samber/lo"
	"go.temporal.io/sdk/workflow"
)

// VXExportToVOD exports the specified vx item to VOD / app.bcc.media
// It will normalize audio, create video files mux them together and upload them to S3
// After this flow, a job will be triggered in the BCC Media Platform to ingest the files
func VXExportToVOD(ctx workflow.Context, params VXExportChildWorkflowParams) (*VXExportResult, error) {
	logger := workflow.GetLogger(ctx)
	logger.Info("Starting ExportToVOD")

	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())

	// We start chapter export and pick the results up later when needed
	var chapterDataWF workflow.Future
	if params.ParentParams.WithChapters {
		chapterDataWF = wfutils.Execute(ctx, activities.Platform.GetTimedMetadataChaptersActivity, platform_activities.GetTimedMetadataChaptersParams{
			Clips: params.ExportData.Clips,
		}).Future
	}

	if params.ExportDestination == AssetExportDestinationB2 {
		// Before the encoding, which takes hours.
		if err := checkB2Export(ctx, params, chapterDataWF); err != nil {
			return nil, err
		}
	}

	err := copySubtitlesToOutput(ctx, params)
	if err != nil {
		return nil, err
	}

	audioFiles, err := prepareAudioFiles(ctx, params.MergeResult, params.TempDir, true, params.ParentParams.IgnoreSilence)
	if err != nil {
		return nil, err
	}
	audioKeys, err := wfutils.GetMapKeysSafely(ctx, audioFiles)
	if err != nil {
		return nil, err
	}

	var wm *paths.Path
	if params.ParentParams.WatermarkPath != "" {
		path := paths.MustParse(params.ParentParams.WatermarkPath)
		wm = &path
	}

	baseVideo, primaryMediaType, err := baseVideoForVOD(ctx, params, audioFiles, audioKeys)
	if err != nil {
		return nil, err
	}

	service := &vxExportVodService{
		ingestFolder:           params.ExportData.SafeTitle + "_" + params.RunID,
		params:                 params,
		fileFutures:            wfutils.NewFutureGroup(ctx),
		qualitiesWithLanguages: assignLanguagesToResolutions(audioKeys, params.ParentParams.Resolutions),
		smilVideos:             make(map[resolutionString]smil.Video),
	}

	if params.ExportDestination == AssetExportDestinationB2 {
		if err := service.checkB2Audio(ctx, audioFiles); err != nil {
			return nil, err
		}
	}

	onVideoCreated := func(f workflow.Future, resolution utils.Resolution) {
		result, err := wfutils.FutureResult[*common.VideoResult](ctx, f)
		if err != nil {
			logger.Error("Failed to get video result", "error", err)
			service.errs = append(service.errs, err)
			return
		}

		resolutionWithLanguages, found := lo.Find(service.qualitiesWithLanguages, func(q ResolutionWithLanguages) bool {
			return q.Resolution == resolutionToString(resolution)
		})
		if !found {
			logger.Error("Failed to find language for resolution", "resolution", resolution)
			service.errs = append(service.errs, fmt.Errorf("failed to find language for resolution %v", resolution))
			return
		}
		languages := resolutionWithLanguages.Languages
		future := createStreamFile(ctx, languages, result.OutputPath, params.OutputDir, audioFiles)
		onFileCreated := func(f workflow.Future) {
			service.handleStreamWorkflowFuture(ctx, resolutionWithLanguages, f)
		}
		service.fileFutures.Add(future, onFileCreated)
		encoded := result.Resolution
		if encoded.Width == 0 {
			// Encoded by a worker from before the result had a resolution.
			encoded = resolution
		}
		if resolution.IsFile {
			for _, key := range audioKeys {
				lang := key
				audioPath := audioFiles[lang]

				future := createTranslatedFile(ctx, lang, result.OutputPath, params.OutputDir, audioPath, params.MergeResult.SubtitleFiles)
				onFileCreated := func(f workflow.Future) {
					service.handleFileWorkflowFuture(ctx, lang, encoded, f)
				}
				service.fileFutures.Add(future, onFileCreated)
			}
		}
	}

	videosByQuality := getVideosByQuality(baseVideo, params.TempDir, wm, params.ParentParams.Resolutions)
	err = doVideoTasks(ctx, service.fileFutures.Add, videosByQuality, onVideoCreated)
	if err != nil {
		return nil, err
	}

	// Drains the video futures and, as their callbacks schedule them, the stream
	// and translated-file futures too (fills slices, etc.).
	service.fileFutures.Wait(ctx)

	for _, task := range service.tasks {
		err = task.Wait(ctx)
		if err != nil {
			return nil, err
		}
	}
	if len(service.errs) > 0 {
		return nil, errors.Join(service.errs...)
	}

	if params.ExportDestination == AssetExportDestinationB2 {
		return service.publishToB2(ctx, chapterDataWF, params.OutputDir, primaryMediaType)
	}

	return service.setMetadataAndPublishToVOD(
		ctx,
		chapterDataWF,
		params.OutputDir,
		primaryMediaType,
	)
}

func copySubtitlesToOutput(ctx workflow.Context, params VXExportChildWorkflowParams) error {
	langs, err := wfutils.GetMapKeysSafely(ctx, params.MergeResult.SubtitleFiles)
	if err != nil {
		return err
	}

	for _, lang := range langs {
		if lang == "und" && !params.ParentParams.SubsAllowAI {
			// "und" is the AI generated one.
			continue
		}

		subtitle := params.MergeResult.SubtitleFiles[lang]
		err = wfutils.CopyFile(ctx, subtitle, params.OutputDir.Append(subtitle.Base()))
		if err != nil {
			return err
		}
	}

	return nil
}

// baseVideoForVOD is the video every rendition is derived from, and what kind of media
// this export really is. An audio-only export has no video, so one is rendered from the
// audio instead.
func baseVideoForVOD(
	ctx workflow.Context,
	params VXExportChildWorkflowParams,
	audioFiles map[string]paths.Path,
	audioKeys []string,
) (paths.Path, string, error) {
	if params.MergeResult.VideoFile != nil {
		return *params.MergeResult.VideoFile, "video", nil
	}

	// Prefer the original language, else whatever there is.
	lang := params.ExportData.OriginalLanguage
	if lang == "" || audioFiles[lang].Path == "" {
		if len(audioKeys) == 0 {
			return paths.Path{}, "", errors.New("no audio available to generate visualization video")
		}
		lang = audioKeys[0]
	}

	// Render at the largest resolution asked for, so every rendition downscales.
	width, height := 1920, 1080
	for _, r := range params.ParentParams.Resolutions {
		if r.Width*r.Height > width*height {
			width, height = r.Width, r.Height
		}
	}

	outPath := params.TempDir.Append("viz_source.mp4")

	jobID, err := wfutils.Execute(ctx, activities.Vizualizer.SubmitVisualization, activities.SubmitVisualizationArgs{
		AudioPath:    audioFiles[lang],
		OutputPath:   outPath,
		Width:        width,
		Height:       height,
		FPS:          50,
		IncludeAudio: false,
	}).Result(ctx)
	if err != nil {
		return paths.Path{}, "", fmt.Errorf("submit vizualizer job: %w", err)
	}

	_, err = wfutils.Execute(ctx, activities.Vizualizer.WaitForVisualization, activities.WaitForVisualizationArgs{
		JobID:        jobID,
		PollInterval: 5 * time.Second,
		Timeout:      2 * time.Hour,
	}).Result(ctx)
	if err != nil {
		return paths.Path{}, "", fmt.Errorf("vizualizer job failed: %w", err)
	}

	return outPath, "audio", nil
}

func prepareAudioFiles(ctx workflow.Context, mergeResult MergeExportDataResult, tempDir paths.Path, normalizeAudio, ignoreSilence bool) (map[string]paths.Path, error) {
	prepareFilesSelector := workflow.NewSelector(ctx)

	if normalizeAudio {
		var silentAudioLanguages []string
		langs, err := wfutils.GetMapKeysSafely(ctx, mergeResult.AudioFiles)
		if err != nil {
			return nil, err
		}
		normalizedFutures := map[string]wfutils.Task[*activities.NormalizeAudioResult]{}
		// Normalize audio
		for _, lang := range langs {
			audio := mergeResult.AudioFiles[lang]
			future := wfutils.Execute(ctx, activities.Audio.NormalizeAudioActivity, activities.NormalizeAudioParams{
				FilePath:              audio,
				TargetLUFS:            -24,
				PerformOutputAnalysis: true,
				OutputPath:            tempDir,
			})
			normalizedFutures[lang] = future
		}

		for _, lang := range langs {
			future := normalizedFutures[lang]
			normalizedRes, err := future.Result(ctx)
			if err != nil {
				workflow.GetLogger(ctx).Error("Failed to get normalized audio result", "error", err)
				return nil, fmt.Errorf("failed to normalize audio for language %s: %w", lang, err)
			}

			if normalizedRes.IsSilent {
				silentAudioLanguages = append(silentAudioLanguages, lang)
				delete(mergeResult.AudioFiles, lang)
			} else {
				mergeResult.AudioFiles[lang] = normalizedRes.FilePath
			}
		}

		if len(silentAudioLanguages) > 0 && !ignoreSilence {
			return nil, fmt.Errorf("audio for languages `%s` is silent", strings.Join(silentAudioLanguages, ", "))
		}
	}

	var audioFiles = map[string]paths.Path{}
	audioKeys, err := startAudioTasks(ctx, prepareFilesSelector, mergeResult.AudioFiles, tempDir, func(f workflow.Future, l string) {
		result, err := wfutils.FutureResult[*common.AudioResult](ctx, f)
		if err != nil {
			workflow.GetLogger(ctx).Error("Failed to get audio result", "error", err)
			return
		}
		audioFiles[l] = result.OutputPath
	})
	if err != nil {
		return nil, err
	}

	for range audioKeys {
		prepareFilesSelector.Select(ctx)
	}

	return audioFiles, nil
}

type vxExportVodService struct {
	params                 VXExportChildWorkflowParams
	ingestFolder           string
	qualitiesWithLanguages []ResolutionWithLanguages
	// fileFutures tracks the stream and translated-file futures. onVideoCreated
	// registers them itself and returns early when a transcode fails, so the count
	// cannot be derived from the resolution and language lists — see
	// wfutils.FutureGroup.
	fileFutures *wfutils.FutureGroup
	smilVideos  map[resolutionString]smil.Video
	files       []asset.IngestFileMeta
	tasks       []wfutils.Task[bool]
	errs        []error
}

func (v *vxExportVodService) setMetadataAndPublishToVOD(
	ctx workflow.Context,
	chapterDataWF workflow.Future,
	outputDir paths.Path,
	primaryMediaType string,
) (*VXExportResult, error) {
	ingestData := asset.IngestJSONMeta{
		Title:            v.params.ExportData.SafeTitle,
		ID:               v.params.ParentParams.VXID,
		Duration:         formatSecondsToTimestamp(v.params.MergeResult.Duration),
		PrimaryMediaType: primaryMediaType,
	}
	var smilData smil.Smil
	smilData.XMLName.Local = "smil"
	smilData.XMLName.Space = "http://www.w3.org/2001/SMIL20/Language"
	smilData.Head.Meta.Name = "formats"
	smilData.Head.Meta.Content = "mp4"

	smilData.Body.Switch.Videos = sortedVideos(v.smilVideos, v.qualitiesWithLanguages)
	smilData.Body.Switch.TextStreams = getSubtitlesResult(ctx, v.params.MergeResult.SubtitleFiles)

	xmlData, _ := wfutils.MarshalXml(ctx, smilData)
	xmlData = append([]byte("<?xml version=\"1.0\" encoding=\"utf-8\" standalone=\"yes\"?>\n"), xmlData...)
	err := wfutils.WriteFile(ctx, outputDir.Append("aws.smil"), xmlData)
	if err != nil {
		return nil, err
	}

	ingestData.Files = v.files
	ingestData.SmilFile = "aws.smil"
	if chapterDataWF != nil {
		ingestData.ChaptersFile = "chapters.json"
		chaptersData, err := wfutils.FutureResult[[]asset.TimedMetadata](ctx, chapterDataWF)
		if err != nil {
			return nil, err
		}
		marshalled, err := wfutils.MarshalJson(ctx, chaptersData)
		if err != nil {
			return nil, err
		}
		err = wfutils.WriteFile(ctx, outputDir.Append("chapters.json"), marshalled)
		if err != nil {
			return nil, err
		}
	}

	marshalled, err := wfutils.MarshalJson(ctx, ingestData)
	if err != nil {
		return nil, err
	}

	err = wfutils.WriteFile(ctx, outputDir.Append("ingest.json"), marshalled)
	if err != nil {
		return nil, err
	}

	if v.params.Upload {
		// Copies created files and any remaining files needed.
		err = wfutils.RcloneCopyDir(ctx, outputDir.Rclone(), fmt.Sprintf("s3prod:vod-asset-ingest-prod/%s", v.ingestFolder), rclone.PriorityNormal)
		if err != nil {
			return nil, err
		}

		err = wfutils.PublishEvent(ctx, events.TypeAssetDelivered, events.AssetDelivered{
			JSONMetaPath: filepath.Join(v.ingestFolder, "ingest.json"),
		})
		if err != nil {
			return nil, err
		}
		notifyExportDone(ctx, telegram.ChatVOD, v.params, "vod", '🟩')
	} else {
		notifyExportDone(ctx, telegram.ChatVOD, v.params, "isilon", '🟩')
	}

	//err = DeletePath(ctx, tempFolder)
	return &VXExportResult{
		ID:           v.params.ParentParams.VXID,
		ChaptersFile: ingestData.ChaptersFile,
		SmilFile:     ingestData.SmilFile,
		Duration:     ingestData.Duration,
		Title:        ingestData.Title,
	}, nil
}

func sortedVideos(streams map[resolutionString]smil.Video, qualities []ResolutionWithLanguages) []smil.Video {
	var videos []smil.Video
	for _, q := range qualities {
		videos = append(videos, streams[q.Resolution])
	}
	return videos
}

func (v *vxExportVodService) handleFileWorkflowFuture(ctx workflow.Context, lang string, resolution utils.Resolution, f workflow.Future) {
	logger := workflow.GetLogger(ctx)

	result, err := wfutils.FutureResult[*common.MuxResult](ctx, f)
	if err != nil {
		logger.Error("Failed to get mux result", "error", err)
		v.errs = append(v.errs, err)
		return
	}
	code := languages.LanguagesByISO[lang].PlatformCode()
	if code == "" {
		code = lang
	}
	v.files = append(v.files, asset.IngestFileMeta{
		Resolution:    fmt.Sprintf("%dx%d", resolution.Width, resolution.Height),
		AudioLanguage: code,
		Mime:          "video/mp4",
		Path:          result.Path.Base(),
	})

	v.copyToIngest(ctx, result.Path)
}

func (v *vxExportVodService) handleStreamWorkflowFuture(ctx workflow.Context, resolutionWithLanguages ResolutionWithLanguages, f workflow.Future) {
	logger := workflow.GetLogger(ctx)
	result, err := wfutils.FutureResult[*common.MuxResult](ctx, f)
	if err != nil {
		logger.Error("Failed to get mux result", "error", err)
		v.errs = append(v.errs, err)
		return
	}

	fileLanguages := resolutionWithLanguages.Languages
	v.smilVideos[resolutionWithLanguages.Resolution] = smil.Video{
		Src:          result.Path.Base(),
		IncludeAudio: fmt.Sprintf("%t", len(fileLanguages) > 0),
		SystemLanguage: strings.Join(lo.Map(fileLanguages, func(i languages.Language, _ int) string {
			return i.ISO6391
		}), ","),
		AudioName: strings.Join(lo.Map(fileLanguages, func(i languages.Language, _ int) string {
			return i.LanguageNameSystem
		}), ","),
	}

	v.copyToIngest(ctx, result.Path)
}

func (v *vxExportVodService) copyToIngest(ctx workflow.Context, path paths.Path) {
	if !v.params.Upload || v.params.ExportDestination == AssetExportDestinationB2 {
		return
	}
	jobID, err := wfutils.Execute(ctx, activities.Util.RcloneCopyFile, activities.RcloneFileInput{
		Source:      path,
		Destination: paths.New(paths.AssetIngestDrive, filepath.Join(v.ingestFolder, path.Base())),
		Priority:    rclone.PriorityNormal,
	}).Result(ctx)
	if err != nil {
		v.errs = append(v.errs, err)
		return
	}
	v.tasks = append(v.tasks, wfutils.Execute(ctx, activities.Util.RcloneWaitForJob, activities.RcloneWaitForJobInput{JobID: jobID}))
}
