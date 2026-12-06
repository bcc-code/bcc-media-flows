package ingestworkflows

import (
	"errors"
	"fmt"
	"strings"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/activities/cantemo"
	vsactivity "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/languages"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

type RelinkAudioParams struct {
	FromVXID string
	ToVXID   string
	// SkipSyncFix leaves the audio files as they are after the move.
	SkipSyncFix bool
}

var (
	errRelinkAudioMissingVXID = errors.New("FromVXID and ToVXID are required")
	errRelinkAudioSameVXID    = errors.New("FromVXID and ToVXID must differ")
	errRelinkAudioNoAudio     = errors.New("source item has no related audio")
)

// RelinkAudio moves the related audio items of one video to another, then measures and
// applies the audio offset against the new video with IngestSyncFix.
//
// The audio is unlinked from the old video because the sync fix rewrites the shared
// files in place: left linked, the old video would be out of sync. Each item is linked
// to the new video before it is unlinked from the old one, so a failure partway leaves
// it linked twice rather than to nothing.
func RelinkAudio(ctx workflow.Context, params RelinkAudioParams) error {
	logger := workflow.GetLogger(ctx)
	logger.Info("Starting RelinkAudio", "from", params.FromVXID, "to", params.ToVXID)

	if params.FromVXID == "" || params.ToVXID == "" {
		return temporal.NewNonRetryableApplicationError(errRelinkAudioMissingVXID.Error(), "InvalidParams", errRelinkAudioMissingVXID)
	}
	if params.FromVXID == params.ToVXID {
		return temporal.NewNonRetryableApplicationError(errRelinkAudioSameVXID.Error(), "InvalidParams", errRelinkAudioSameVXID)
	}

	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())

	moved, err := relinkAudio(ctx, params.FromVXID, params.ToVXID)
	if err != nil {
		logger.Error("Relinking audio failed", "from", params.FromVXID, "to", params.ToVXID, "error", err)
		wfutils.SendTelegramText(ctx, telegram.ChatVOD, fmt.Sprintf(
			"🟥 Relinking audio from `%s` to `%s` failed:\n```\n%s\n```", params.FromVXID, params.ToVXID, err.Error()))
		return err
	}

	wfutils.SendTelegramText(ctx, telegram.ChatVOD, fmt.Sprintf(
		"🟩 Relinked audio from `%s` to `%s`: %s", params.FromVXID, params.ToVXID, strings.Join(moved, ", ")))

	if params.SkipSyncFix {
		return nil
	}

	// The sync fix rewrites files in place: a retry after a partial run would shift
	// some of them twice. It reports its own failures to Telegram.
	childOpts := wfutils.GetVXDefaultWorkflowOptions(ctx, params.ToVXID)
	childOpts.RetryPolicy = &temporal.RetryPolicy{MaximumAttempts: 1}
	childCtx := workflow.WithChildOptions(ctx, childOpts)
	err = workflow.ExecuteChildWorkflow(childCtx, IngestSyncFix, IngestSyncFixParams{
		VXID:       params.ToVXID,
		Adjustment: 0,
	}).Get(ctx, nil)
	if err != nil {
		return fmt.Errorf("sync fix of %s: %w", params.ToVXID, err)
	}

	return nil
}

// relinkAudio moves every related audio item from fromVXID to toVXID and returns the
// languages it moved.
func relinkAudio(ctx workflow.Context, fromVXID, toVXID string) ([]string, error) {
	audioVXIDs, err := wfutils.Execute(ctx, activities.Vidispine.GetRelatedAudioVXIDs, fromVXID).Result(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting related audio of %s: %w", fromVXID, err)
	}
	if len(audioVXIDs) == 0 {
		return nil, fmt.Errorf("%s: %w", fromVXID, errRelinkAudioNoAudio)
	}

	langs, err := wfutils.GetMapKeysSafely(ctx, audioVXIDs)
	if err != nil {
		return nil, err
	}

	var moved []string
	var errs []error
	for _, lang := range langs {
		if err := relinkAudioItem(ctx, fromVXID, toVXID, lang, audioVXIDs[lang]); err != nil {
			errs = append(errs, fmt.Errorf("%s (%s): %w", lang, audioVXIDs[lang], err))
			continue
		}
		moved = append(moved, lang)
	}

	return moved, errors.Join(errs...)
}

func relinkAudioItem(ctx workflow.Context, fromVXID, toVXID, lang, audioVXID string) error {
	l, ok := languages.LanguagesByISO[lang]
	if !ok || l.RelatedMBFieldID == "" {
		return fmt.Errorf("no related-audio field for language %q", lang)
	}

	err := wfutils.Execute(ctx, activities.Cantemo.AddRelation, cantemo.AddRelationParams{
		Parent: toVXID,
		Child:  audioVXID,
	}).Wait(ctx)
	if err != nil {
		return fmt.Errorf("relating to %s: %w", toVXID, err)
	}

	err = wfutils.Execute(ctx, activities.Vidispine.SetVXMetadataFieldActivity, vsactivity.VXMetadataFieldParams{
		ItemID:  toVXID,
		GroupID: "System",
		Key:     l.RelatedMBFieldID,
		Value:   audioVXID,
	}).Wait(ctx)
	if err != nil {
		return fmt.Errorf("setting %s on %s: %w", l.RelatedMBFieldID, toVXID, err)
	}

	_, err = wfutils.Execute(ctx, activities.Vidispine.RemoveRelation, vsactivity.RemoveRelationParams{
		VXID:      fromVXID,
		OtherVXID: audioVXID,
	}).Result(ctx)
	if err != nil {
		return fmt.Errorf("unrelating from %s: %w", fromVXID, err)
	}

	err = wfutils.Execute(ctx, activities.Vidispine.SetVXMetadataFieldActivity, vsactivity.VXMetadataFieldParams{
		ItemID:  fromVXID,
		GroupID: "System",
		Key:     l.RelatedMBFieldID,
		Value:   "",
	}).Wait(ctx)
	if err != nil {
		return fmt.Errorf("clearing %s on %s: %w", l.RelatedMBFieldID, fromVXID, err)
	}

	return nil
}
