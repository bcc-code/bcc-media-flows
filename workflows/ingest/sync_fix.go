package ingestworkflows

import (
	"errors"
	"fmt"
	"strings"

	"github.com/bcc-code/bcc-media-flows/services/vidispine/vsapi"

	vsactivity "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/common"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/rclone"
	"github.com/bcc-code/bcc-media-flows/services/telegram"

	"github.com/bcc-code/bcc-media-flows/activities"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	"github.com/samber/lo"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// maxAutoAdjustmentMs is the largest automatically calculated shift that is applied.
// A manual adjustment is applied as given.
const maxAutoAdjustmentMs = 1000

var (
	errSyncFixLanguagesWithoutAdjustment = errors.New("languages can only be selected with a manual adjustment")
	errSyncFixMissingAudio               = errors.New("no audio file for")
)

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

type IngestSyncFixParams struct {
	VXID       string
	Adjustment int

	// Languages limits a manual adjustment to these languages, keyed as in
	// GetRelatedAudioFiles. Empty means all of them.
	Languages []string
}

func IngestSyncFix(ctx workflow.Context, params IngestSyncFixParams) error {
	logger := workflow.GetLogger(ctx)
	logger.Info("Starting IngestSyncFix workflow")

	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())

	audioPaths, languages, err := syncFixAudio(ctx, params)
	if err != nil {
		wfutils.SendTelegramText(ctx, telegram.ChatVOD, fmt.Sprintf("🟥 `%s`\n\nAudio sync not adjusted, nothing was changed:\n```\n%s\n```", params.VXID, err.Error()))
		return err
	}

	outputFolder, err := wfutils.GetWorkflowTempFolder(ctx)
	if err != nil {
		return err
	}

	if params.Adjustment == 0 {
		params.Adjustment, err = calculateAudioAdjustment(ctx, params.VXID, audioPaths)
		if err != nil {
			return err
		}

		if params.Adjustment == 0 {
			logger.Info("Automatic adjustment is zero, nothing to apply", "vxid", params.VXID)
			return nil
		}

		// The audio is rewritten in place, so a bad measurement destroys the sync. Real
		// drift between the reaper and the video is well under a second; anything larger
		// is the diff matching the wrong part of the recording, not a real offset.
		if absInt(params.Adjustment) > maxAutoAdjustmentMs {
			logger.Warn("Automatic adjustment too large, skipping",
				"vxid", params.VXID, "adjustmentMs", params.Adjustment, "maxMs", maxAutoAdjustmentMs)
			wfutils.SendTelegramText(ctx, telegram.ChatVOD, fmt.Sprintf(
				"🟧 `%s`\n\nAutomatic adjustment of %dms exceeds %dms, skipping. Audio was NOT changed.\nCheck sync manually and use the ingest sync fix in the trigger UI if needed.",
				params.VXID, params.Adjustment, maxAutoAdjustmentMs))
			return nil
		}
	}

	wfutils.SendTelegramText(ctx, telegram.ChatVOD, fmt.Sprintf("🟦 `%s`\n\nApplying adjustments to audio files.\n%dms", params.VXID, params.Adjustment))

	var errs []error
	// A FutureGroup rather than a bare selector: the copy below can fail before a
	// future is ever registered, and the callback registers its follow-up future
	// only once the copy is confirmed. Draining a count derived from `languages`
	// overshot in both cases and blocked forever.
	group := wfutils.NewFutureGroup(ctx)
	for _, lang := range languages {
		path := audioPaths[lang]
		dest := outputFolder.Append(path.Base())
		jobID, err := wfutils.Execute(ctx, activities.Util.RcloneCopyFile, activities.RcloneFileInput{
			Source:      path,
			Destination: dest,
			Priority:    rclone.PriorityHigh,
		}).Result(ctx)
		if err != nil {
			errs = append(errs, err)
			continue
		}

		f := wfutils.Execute(ctx, activities.Util.RcloneWaitForJob, activities.RcloneWaitForJobInput{JobID: jobID}).Future
		group.Add(f, func(future workflow.Future) {
			copied, err := wfutils.FutureResult[bool](ctx, future)
			if err != nil {
				errs = append(errs, err)
				return
			}
			if !copied {
				errs = append(errs, fmt.Errorf("failed to copy file %s to %s", path, dest))
				return
			}
			var f workflow.Future
			samples := int(float64(params.Adjustment) / 1000.0 * 48000.0)
			if samples > 0 {
				f = wfutils.Execute(ctx, activities.Audio.PrependSilence, activities.PrependSilenceInput{
					FilePath:   dest,
					Output:     path,
					SampleRate: 48000,
					Samples:    samples,
				}).Future
			} else {
				f = wfutils.Execute(ctx, activities.Audio.TrimFile, activities.TrimInput{
					Input:  dest,
					Output: path,
					Start:  float64(-samples) / float64(48000),
				}).Future
			}
			group.Add(f, func(future workflow.Future) {
				err := future.Get(ctx, nil)
				if err != nil {
					errs = append(errs, err)
				}
			})
		})
	}

	group.Wait(ctx)

	// Every failure above was collected into errs and then discarded by a bare
	// `return nil`, so a run in which nothing worked still reported success and
	// still posted the green notification.
	if len(errs) > 0 {
		err := errors.Join(errs...)
		wfutils.SendTelegramText(ctx, telegram.ChatVOD, fmt.Sprintf("🟥 `%s`\n\nFailed to apply adjustments to audio files:\n```\n%s\n```", params.VXID, err.Error()))
		return err
	}

	wfutils.SendTelegramText(ctx, telegram.ChatVOD, fmt.Sprintf("🟩 `%s`\n\nAdjustments applied to audio files.", params.VXID))

	return nil
}

// syncFixAudio returns the audio files of the video and the languages to adjust.
//
// All languages were recorded together, so shifting only those that happen to be
// available would put them out of step with the rest. It is an error when a language
// that is linked to the video has no file.
func syncFixAudio(ctx workflow.Context, params IngestSyncFixParams) (map[string]paths.Path, []string, error) {
	if len(params.Languages) > 0 && params.Adjustment == 0 {
		return nil, nil, temporal.NewNonRetryableApplicationError(
			errSyncFixLanguagesWithoutAdjustment.Error(), "InvalidParams", errSyncFixLanguagesWithoutAdjustment)
	}

	audioItems, err := wfutils.Execute(ctx, activities.Vidispine.GetRelatedAudioVXIDs, params.VXID).Result(ctx)
	if err != nil {
		return nil, nil, err
	}

	audioPaths, err := wfutils.Execute(ctx, activities.Vidispine.GetRelatedAudioFiles, params.VXID).Result(ctx)
	if err != nil {
		return nil, nil, err
	}

	selected := params.Languages
	if len(selected) == 0 {
		selected, err = wfutils.GetMapKeysSafely(ctx, audioItems)
		if err != nil {
			return nil, nil, err
		}
	}

	var missing []string
	for _, lang := range selected {
		if _, ok := audioPaths[lang]; !ok {
			missing = append(missing, lang)
		}
	}
	if len(missing) > 0 {
		return nil, nil, fmt.Errorf("%w: %s", errSyncFixMissingAudio, strings.Join(missing, ", "))
	}

	// A language given twice would be shifted twice.
	return audioPaths, lo.Uniq(selected), nil
}

// calculateAudioAdjustment measures how far the reaper audio drifts from the audio in
// the original video, so the copies can be shifted by it. A video with no audio to
// compare against is not an error: the adjustment stays zero and the operator is told
// nothing was calculated.
func calculateAudioAdjustment(ctx workflow.Context, vxID string, audioPaths map[string]paths.Path) (int, error) {
	wfutils.SendTelegramText(ctx, telegram.ChatVOD, fmt.Sprintf("🟦 `%s`\n\nCalculating automatic adjustments to audio files.", vxID))

	shapes, err := wfutils.Execute(ctx, activities.Vidispine.GetShapes, vsactivity.VXOnlyParam{
		VXID: vxID,
	}).Result(ctx)
	if err != nil {
		return 0, err
	}

	originalShape := shapes.GetShape(vsapi.ShapeTagOriginal)
	if originalShape == nil {
		return 0, errors.New("original shape not found")
	}

	if len(originalShape.AudioComponent) == 0 {
		return 0, errors.New("original shape has no audio")
	}

	originalPath, err := paths.Parse(originalShape.GetPath())
	if err != nil {
		return 0, err
	}

	tempFolder, err := wfutils.GetWorkflowTempFolder(ctx)
	if err != nil {
		return 0, err
	}

	prepareResult, err := wfutils.Execute(ctx, activities.Audio.PrepareForTranscription, common.AudioInput{
		Path:            originalPath,
		DestinationPath: tempFolder,
	}).Result(ctx)
	if err != nil {
		return 0, err
	}

	if !prepareResult.HasAudio {
		return 0, nil
	}

	reaperAudio, ok := audioPaths["nor"]
	if !ok {
		return 0, errors.New("nor audio not found")
	}

	diff, err := wfutils.Execute(ctx, activities.Util.GetAudioDiff, activities.GetAudioDiffParams{
		ReferenceFile: prepareResult.OutputPath.Linux(),
		TargetFile:    reaperAudio.Linux(),
	}).Result(ctx)
	if err != nil {
		return 0, err
	}

	wfutils.SendTelegramText(ctx, telegram.ChatVOD, fmt.Sprintf("🟦 `%s`\n\nAutomatic adjustment calculated: %dms", vxID, diff.Difference))

	return diff.Difference, nil
}
