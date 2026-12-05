package ingestworkflows

import (
	"fmt"

	"github.com/bcc-code/bcc-media-flows/environment"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	miscworkflows "github.com/bcc-code/bcc-media-flows/workflows/misc"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/workflow"
)

// demuxCheckBeforeImport reads the files through ffmpeg before they are handed
// to Mediabanken and reports what it found: by mail to the recipients, or as an
// HTML report next to each file when nobody is known.
//
// It waits for the check, so the report exists before the import starts, but
// it never stops the import: a broken file is still imported and the report
// says what is wrong with it. A check that could not run is logged and
// reported to Telegram, and the import goes on.
func demuxCheckBeforeImport(ctx workflow.Context, files []paths.Path, recipients []string) {
	if len(files) == 0 {
		return
	}
	logger := workflow.GetLogger(ctx)

	// No asset exists yet, so there is no VXID to tag the child with.
	childCtx := wfutils.WithChildSearchAttributes(ctx, "")

	var result miscworkflows.DemuxCheckResult
	err := workflow.ExecuteChildWorkflow(childCtx, miscworkflows.DemuxCheck, miscworkflows.DemuxCheckInput{
		Files:      files,
		Recipients: recipients,
	}).Get(ctx, &result)
	if err != nil {
		logger.Error("Demux check before import failed", "files", len(files), "error", err)
		wfutils.SendTelegramError(ctx, telegram.ChatOther, "", err)
		return
	}

	logger.Info("Demux check before import finished", "outcome", result.Outcome, "files", len(files), "mailed", result.Mailed)
}

// liveDemuxCheckRecipients reads LIVE_INGEST_DEMUX_CHECK_EMAILS through a side
// effect, so a config change does not break replay.
func liveDemuxCheckRecipients(ctx workflow.Context) ([]string, error) {
	var recipients []string
	err := workflow.SideEffect(ctx, func(workflow.Context) any {
		return environment.Get().LiveIngest.DemuxCheckEmails()
	}).Get(&recipients)
	return recipients, err
}

// startLiveDemuxCheck starts a check of the finished live recording as an
// independent workflow and mails its report to LIVE_INGEST_DEMUX_CHECK_EMAILS.
// The ingest waits only for the check to start: the read takes a pass over the
// whole file, and nothing in the ingest depends on it. The check is abandoned
// rather than cancelled when the ingest ends, so it finishes on its own.
func startLiveDemuxCheck(ctx workflow.Context, file paths.Path, videoVXID string) {
	logger := workflow.GetLogger(ctx)

	recipients, err := liveDemuxCheckRecipients(ctx)
	if err != nil {
		logger.Error("Failed to read the demux check recipients", "error", err)
	}

	childCtx := wfutils.WithChildSearchAttributes(ctx, videoVXID)
	options := workflow.GetChildWorkflowOptions(childCtx)
	options.ParentClosePolicy = enumspb.PARENT_CLOSE_POLICY_ABANDON
	childCtx = workflow.WithChildOptions(childCtx, options)

	err = workflow.ExecuteChildWorkflow(childCtx, miscworkflows.DemuxCheck, miscworkflows.DemuxCheckInput{
		Files:      []paths.Path{file},
		Recipients: recipients,
	}).GetChildWorkflowExecution().Get(ctx, nil)
	if err != nil {
		logger.Error("Live ingest demux check did not start", "file", file.Base(), "error", err)
		wfutils.SendTelegramText(ctx, telegram.ChatOther,
			fmt.Sprintf("🟧 Demux check of %s could not start\n\n```%s```", file.Base(), truncateForTelegram(err.Error())))
	}
}
