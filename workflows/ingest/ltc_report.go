package ingestworkflows

import (
	"fmt"
	"strings"
	"time"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

const (
	// reaperLTCTrack is the Reaper track that records linear timecode.
	reaperLTCTrack = 47

	// reaperTransferFolder is where the Reaper recordings arrive.
	reaperTransferFolder = "/mnt/filecatalyst/wavetemp/"
)

// reaperFileName returns the file name in a Windows path reported by Reaper.
func reaperFileName(file string) string {
	return file[strings.LastIndex(file, `\`)+1:]
}

// startLTCReport measures the offset between the Reaper recording and the video from
// the timecode recorded in both, and sends it to Telegram. It only reports: no audio
// is changed, and a failure is a warning. The returned future is ready when it is done.
func startLTCReport(ctx workflow.Context, reaperFiles []string, videoFile paths.Path, videoVXID string) workflow.Future {
	future, done := workflow.NewFuture(ctx)
	if len(reaperFiles) == 0 {
		// There is no recording, which has been reported already.
		done.SetValue(nil)
		return future
	}

	workflow.Go(ctx, func(ctx workflow.Context) {
		defer done.SetValue(nil)

		// The ingest waits for this in the end, so it gets a tighter limit than usual.
		options := wfutils.GetDefaultActivityOptions()
		options.StartToCloseTimeout = 45 * time.Minute
		options.ScheduleToCloseTimeout = time.Hour
		options.RetryPolicy = &temporal.RetryPolicy{
			InitialInterval: 30 * time.Second,
			MaximumAttempts: 2,
		}

		result, err := measureReaperLTC(workflow.WithActivityOptions(ctx, options), reaperFiles, videoFile)
		if err != nil {
			workflow.GetLogger(ctx).Warn("LTC offset not measured", "vxid", videoVXID, "error", err)
			wfutils.SendTelegramText(ctx, telegram.ChatOther,
				fmt.Sprintf("🟧 LTC offset not measured for %s (report only, the ingest is unaffected)\n\n```%s```",
					videoVXID, truncateForTelegram(err.Error())))
			return
		}
		wfutils.SendTelegramText(ctx, telegram.ChatOther, formatLTCReport(videoVXID, result))
	})
	return future
}

func measureReaperLTC(ctx workflow.Context, reaperFiles []string, videoFile paths.Path) (*activities.MeasureLTCOffsetResult, error) {
	name := ""
	for _, file := range reaperFiles {
		track, _, _, err := reaperTrackLanguage(reaperFileName(file))
		if err == nil && track == reaperLTCTrack {
			name = reaperFileName(file)
			break
		}
	}
	if name == "" {
		return nil, fmt.Errorf("the Reaper session has no track %d", reaperLTCTrack)
	}

	source, err := paths.Parse(reaperTransferFolder + name)
	if err != nil {
		return nil, err
	}

	fileOK, err := wfutils.Execute(ctx, activities.Util.WaitForFile, activities.FileInput{Path: source}).Result(ctx)
	if err != nil {
		return nil, err
	}
	if !fileOK {
		return nil, fmt.Errorf("file %s is reported not OK by the system", source)
	}

	tempFolder, err := wfutils.GetWorkflowTempFolder(ctx)
	if err != nil {
		return nil, err
	}
	audioFile := tempFolder.Append(name)
	if err := wfutils.CopyFile(ctx, source, audioFile); err != nil {
		return nil, err
	}

	return wfutils.Execute(ctx, activities.Audio.MeasureLTCOffset, activities.MeasureLTCOffsetInput{
		VideoFile: videoFile,
		AudioFile: audioFile,
	}).Result(ctx)
}

func formatLTCReport(videoVXID string, r *activities.MeasureLTCOffsetResult) string {
	ms := func(samples int) float64 { return float64(samples) / 48 }

	videoSource := fmt.Sprintf("LTC, audio track %d", r.VideoLTCTrack)
	if r.VideoLTCTrack == 0 {
		videoSource = "embedded timecode, no LTC found"
	}

	lines := []string{
		fmt.Sprintf("🟦 LTC offset for %s (report only, nothing changed)\n", videoVXID),
		fmt.Sprintf("Offset: %+d samples (%+.1f ms)", r.OffsetSamples, ms(r.OffsetSamples)),
		fmt.Sprintf("Audio start: %s (track %d)", r.AudioStart, reaperLTCTrack),
		fmt.Sprintf("Video start: %s (%s)", r.VideoStart, videoSource),
	}
	if r.EmbeddedDifference != nil {
		lines = append(lines, fmt.Sprintf("Embedded video timecode: %s, LTC differs by %+.1f ms",
			r.EmbeddedTimecode, ms(*r.EmbeddedDifference)))
	}
	if r.CurrentMethodOffset != nil {
		lines = append(lines, fmt.Sprintf("Current method: %+d samples, LTC differs by %+.1f ms",
			*r.CurrentMethodOffset, ms(r.OffsetSamples-*r.CurrentMethodOffset)))
	}
	if r.DriftSamples != nil {
		lines = append(lines, fmt.Sprintf("Drift: %+.1f ms over %s",
			ms(*r.DriftSamples), time.Duration(r.DriftSeconds)*time.Second))
	}
	return strings.Join(lines, "\n")
}
