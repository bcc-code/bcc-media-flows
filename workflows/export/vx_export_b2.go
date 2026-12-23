package export

import (
	"errors"
	"fmt"
	"path"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/languages"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/b2delivery"
	"github.com/bcc-code/bcc-media-flows/services/rclone"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	"github.com/bcc-code/bcc-media-platform/backend/asset"
	"github.com/bcc-code/bcc-media-platform/backend/events"
	"github.com/samber/lo"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// publishToB2 packages the renditions to CMAF HLS, uploads the package to the
// platform's B2 bucket with the package JSON last, and sends asset.b2.delivered
// (bcc-media-platform docs/b2-delivery.md).
func (v *vxExportVodService) publishToB2(
	ctx workflow.Context,
	chapterDataWF workflow.Future,
	outputDir paths.Path,
	primaryMediaType string,
) (*VXExportResult, error) {
	logger := workflow.GetLogger(ctx)
	packageDir := outputDir.Append("package")
	metaDir := outputDir.Append("package-meta")
	for _, dir := range []paths.Path{packageDir, packageDir.Append("mux"), metaDir} {
		if err := wfutils.CreateFolder(ctx, dir); err != nil {
			return nil, err
		}
	}

	input, err := v.packageHLSInput(ctx, outputDir, packageDir)
	if err != nil {
		return nil, err
	}
	hlsResult, err := wfutils.Execute(ctx, activities.Video.PackageHLS, input).Result(ctx)
	if err != nil {
		// An activity's non-retryable error does not stop the retries of this workflow.
		if appErr := (*temporal.ApplicationError)(nil); errors.As(err, &appErr) && appErr.NonRetryable() {
			return nil, invalidB2Export(err)
		}
		return nil, err
	}

	pkg := b2delivery.Package{
		ID:               v.params.ParentParams.VXID,
		Title:            v.params.ExportData.SafeTitle,
		Duration:         formatSecondsToTimestamp(v.params.MergeResult.Duration),
		PrimaryMediaType: primaryMediaType,
		Streams: []b2delivery.Stream{{
			Path:              hlsResult.Master,
			Type:              "hls_cmaf",
			Configuration:     "cmaf",
			AudioLanguages:    nonNil(hlsResult.AudioLanguages),
			SubtitleLanguages: nonNil(hlsResult.SubtitleLanguages),
		}},
		Subtitles: hlsResult.SubtitleFiles,
	}

	files, err := v.copyFilesToPackage(ctx, outputDir, packageDir)
	if err != nil {
		return nil, err
	}
	pkg.Files = files

	if chapterDataWF != nil {
		chapters, err := wfutils.FutureResult[[]asset.TimedMetadata](ctx, chapterDataWF)
		if err != nil {
			return nil, err
		}
		// The platform rejects a chapters file without chapters.
		if len(chapters) > 0 {
			marshalled, err := wfutils.MarshalJson(ctx, chapters)
			if err != nil {
				return nil, err
			}
			if err := wfutils.WriteFile(ctx, packageDir.Append("chapters.json"), marshalled); err != nil {
				return nil, err
			}
			pkg.ChaptersFile = "chapters.json"
		}
	}

	// The export's run ID, which stays the same when this workflow is retried: a new
	// folder would be a second asset on the platform.
	folder := b2delivery.FolderName(v.params.ExportData.SafeTitle, v.params.RunID)

	marshalled, err := wfutils.MarshalJson(ctx, pkg)
	if err != nil {
		return nil, err
	}
	if err := wfutils.WriteFile(ctx, metaDir.Append(b2delivery.FileName), marshalled); err != nil {
		return nil, err
	}

	result := &VXExportResult{
		ID:           v.params.ParentParams.VXID,
		Title:        pkg.Title,
		Duration:     pkg.Duration,
		ChaptersFile: pkg.ChaptersFile,
	}

	if !v.params.Upload {
		notifyExportDone(ctx, telegram.ChatVOD, v.params, "b2 (not uploaded)", '🟩')
		return result, nil
	}

	// The platform checks that every file exists when the event arrives, so all
	// media goes up first and the package JSON last.
	destination := b2delivery.Remote + "/" + folder
	if err := wfutils.RcloneCopyDir(ctx, packageDir.Rclone(), destination, rclone.PriorityNormal); err != nil {
		return nil, fmt.Errorf("upload B2 package %s: %w", folder, err)
	}
	if err := wfutils.RcloneCopyDir(ctx, metaDir.Rclone(), destination, rclone.PriorityNormal); err != nil {
		return nil, fmt.Errorf("upload B2 package JSON %s: %w", folder, err)
	}

	jsonMetaPath := path.Join(folder, b2delivery.FileName)
	if err := wfutils.PublishEvent(ctx, b2delivery.EventType, events.AssetDelivered{JSONMetaPath: jsonMetaPath}); err != nil {
		return nil, err
	}
	logger.Info("Delivered B2 package", "folder", folder)

	notifyExportDone(ctx, telegram.ChatVOD, v.params, "b2", '🟩')
	return result, nil
}

// invalidB2Export marks an export that fails the same way however often it is retried.
// Without it the parent's retry policy repeats the whole encoding.
func invalidB2Export(err error) error {
	return temporal.NewNonRetryableApplicationError(err.Error(), "invalid_b2_export", err)
}

// checkB2Export finds what the platform would reject, before anything is encoded.
// The platform drops an invalid package without telling flows.
func checkB2Export(ctx workflow.Context, params VXExportChildWorkflowParams, chapterDataWF workflow.Future) error {
	if len(params.ParentParams.Resolutions) == 0 {
		return invalidB2Export(errors.New("a B2 export needs at least one resolution"))
	}
	if params.MergeResult.Duration < 1 {
		return invalidB2Export(errors.New("a B2 export needs a duration"))
	}
	if params.RunID == "" {
		return invalidB2Export(errors.New("a B2 export needs the run ID of its VXExport"))
	}

	audioLangs, err := wfutils.GetMapKeysSafely(ctx, params.MergeResult.AudioFiles)
	if err != nil {
		return err
	}
	subtitleLangs, err := wfutils.GetMapKeysSafely(ctx, params.MergeResult.SubtitleFiles)
	if err != nil {
		return err
	}
	for _, lang := range append(audioLangs, lo.Without(subtitleLangs, "und")...) {
		if _, err := b2delivery.PlatformLanguage(lang); err != nil {
			return invalidB2Export(err)
		}
	}

	if chapterDataWF == nil {
		return nil
	}
	chapters, err := wfutils.FutureResult[[]asset.TimedMetadata](ctx, chapterDataWF)
	if err != nil {
		return err
	}
	for _, c := range chapters {
		if c.Timestamp < 0 || c.Timestamp > params.MergeResult.Duration {
			return invalidB2Export(fmt.Errorf("chapter %q starts at %.1f s, outside the export's %.1f s", c.Title, c.Timestamp, params.MergeResult.Duration))
		}
	}
	return nil
}

// checkB2Audio reports audio that would be missing from the stream: a language whose
// encoding failed, or that no rendition has room for.
func (v *vxExportVodService) checkB2Audio(ctx workflow.Context, audioFiles map[string]paths.Path) error {
	assigned := map[string]bool{}
	for _, q := range v.qualitiesWithLanguages {
		for _, l := range q.Languages {
			assigned[l.ISO6391] = true
		}
	}

	// prepareAudioFiles has taken the silent languages out of this map.
	langs, err := wfutils.GetMapKeysSafely(ctx, v.params.MergeResult.AudioFiles)
	if err != nil {
		return err
	}
	for _, lang := range langs {
		if _, ok := audioFiles[lang]; !ok {
			return fmt.Errorf("audio for %q could not be encoded", lang)
		}
		if !assigned[lang] {
			return invalidB2Export(fmt.Errorf("no rendition has room for audio in %q: add a resolution", lang))
		}
	}
	return nil
}

// packageHLSInput lists the stream renditions in quality order with their audio
// languages, and the subtitles that go into the package.
func (v *vxExportVodService) packageHLSInput(ctx workflow.Context, outputDir, packageDir paths.Path) (activities.PackageHLSInput, error) {
	input := activities.PackageHLSInput{
		OutputDir:     packageDir,
		Subtitles:     map[string]paths.Path{},
		SubtitleNames: map[string]string{},
	}
	for _, q := range v.qualitiesWithLanguages {
		video, ok := v.smilVideos[q.Resolution]
		if !ok {
			return input, fmt.Errorf("no stream file for %s", q.Resolution)
		}
		r := activities.HLSRendition{File: outputDir.Append(video.Src)}
		for _, l := range q.Languages {
			code, err := b2delivery.PlatformLanguage(l.ISO6391)
			if err != nil {
				return input, err
			}
			r.AudioLanguages = append(r.AudioLanguages, code)
			r.AudioNames = append(r.AudioNames, l.LanguageNameSystem)
		}
		input.Renditions = append(input.Renditions, r)
	}

	langs, err := wfutils.GetMapKeysSafely(ctx, v.params.MergeResult.SubtitleFiles)
	if err != nil {
		return input, err
	}
	for _, lang := range langs {
		if lang == "und" {
			// The AI generated one, below.
			continue
		}
		code, err := b2delivery.PlatformLanguage(lang)
		if err != nil {
			return input, err
		}
		input.Subtitles[code] = v.params.MergeResult.SubtitleFiles[lang]
		input.SubtitleNames[code] = languages.LanguagesByISO[lang].LanguageNameSystem
	}

	// The platform does not know flows' code for AI subtitles, so they go in under the
	// language that was transcribed, unless there are proper subtitles in it.
	if ai, ok := v.params.MergeResult.SubtitleFiles["und"]; ok && v.params.ParentParams.SubsAllowAI {
		code, err := b2delivery.PlatformLanguage(v.params.ExportData.TranscribedLanguage)
		if err != nil {
			workflow.GetLogger(ctx).Warn("Leaving out AI subtitles: unknown transcribed language", "language", v.params.ExportData.TranscribedLanguage)
		} else if _, taken := input.Subtitles[code]; !taken {
			input.Subtitles[code] = ai
			input.SubtitleNames[code] = languages.LanguagesByISO["und"].LanguageNameSystem
		}
	}
	return input, nil
}

// copyFilesToPackage copies the download files into the package's mux folder and
// lists them with platform language codes. It copies because a move that is retried
// after it succeeded no longer finds its source.
func (v *vxExportVodService) copyFilesToPackage(ctx workflow.Context, outputDir, packageDir paths.Path) ([]asset.IngestFileMeta, error) {
	var files []asset.IngestFileMeta
	for _, f := range v.files {
		lang, err := b2delivery.PlatformLanguage(f.AudioLanguage)
		if err != nil {
			return nil, err
		}
		if err := b2delivery.CheckPath(f.Path); err != nil {
			return nil, invalidB2Export(err)
		}
		if err := wfutils.CopyFile(ctx, outputDir.Append(f.Path), packageDir.Append("mux", f.Path)); err != nil {
			return nil, err
		}
		f.Path = "mux/" + f.Path
		f.AudioLanguage = lang
		files = append(files, f)
	}
	return files, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
