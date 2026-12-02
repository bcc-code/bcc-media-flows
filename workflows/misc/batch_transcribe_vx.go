package miscworkflows

import (
	"errors"
	"fmt"

	"github.com/bcc-code/bcc-media-flows/activities"
	vsactivity "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	"github.com/samber/lo"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

const (
	batchTranscribePageSize           = 100
	batchTranscribeDefaultConcurrency = 16
	// batchTranscribeMaxFailed caps the failed VX IDs kept in the progress
	batchTranscribeMaxFailed = 200
)

type BatchTranscribeVXParams struct {
	// Language, Destination and Model are passed to every TranscribeVX as they are
	Language    string
	Destination TranscriptionDestination `json:",omitzero"`
	Model       string                   `json:",omitempty"`

	// Concurrency is how many TranscribeVX run at once. 0 means 16
	Concurrency int
	// Limit stops after this many items. 0 means every video item
	Limit int
	// ChildIDPrefix names each TranscribeVX <prefix><VXID>. An item whose
	// workflow already ran (and didn't fail) is skipped, so a rerun picks up
	// where the last one stopped. Empty means "transcribe-<destination>-<model>-"
	ChildIDPrefix string

	// Carried across continue-as-new; zero on the first run
	Offset   int
	Progress BatchTranscribeVXProgress
}

type BatchTranscribeVXProgress struct {
	Started int
	// Skipped is how many already had a TranscribeVX with the same workflow ID
	Skipped int
	// InBrain is how many were skipped because Brain already has a track from
	// the model
	InBrain   int
	Completed int
	Failed    int
	// FailedVXIDs holds the first batchTranscribeMaxFailed failures
	FailedVXIDs []string
}

func (p BatchTranscribeVXParams) childIDPrefix() string {
	if p.ChildIDPrefix != "" {
		return p.ChildIDPrefix
	}
	destination := p.Destination.Value
	if destination == "" {
		destination = "mediabanken"
	}
	model := p.Model
	if model == "" {
		model = "default"
	}
	return fmt.Sprintf("transcribe-%s-%s-", destination, model)
}

// BatchTranscribeVX runs TranscribeVX on every video item in Vidispine, newest
// first, a few at a time. Terminating it terminates the running TranscribeVX.
//
// With Media Brain as destination and a model set, an item whose Brain asset
// already has a track from that model is skipped.
//
// Pages are read by offset. Items created meanwhile push the pages back, and the
// items seen again are skipped by their workflow ID. An item deleted meanwhile
// pulls them forward, so one item per deletion can be missed.
func BatchTranscribeVX(ctx workflow.Context, params BatchTranscribeVXParams) (*BatchTranscribeVXProgress, error) {
	logger := workflow.GetLogger(ctx)

	if params.Language == "" {
		return nil, temporal.NewNonRetryableApplicationError("Language is required", "invalid_input", nil)
	}
	concurrency := params.Concurrency
	if concurrency <= 0 {
		concurrency = batchTranscribeDefaultConcurrency
	}
	prefix := params.childIDPrefix()

	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())

	progress := params.Progress
	offset := params.Offset

	for params.Limit == 0 || offset < params.Limit {
		// Only between pages, when no TranscribeVX is running: continue-as-new
		// would terminate them
		if workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
			logger.Info("History is long, continuing as new", "offset", offset)
			next := params
			next.Offset = offset
			next.Progress = progress
			return nil, workflow.NewContinueAsNewError(ctx, BatchTranscribeVX, next)
		}

		number := batchTranscribePageSize
		if params.Limit > 0 {
			number = min(number, params.Limit-offset)
		}
		page, err := wfutils.Execute(ctx, vsactivity.Vidispine.SearchItemIDs, vsactivity.SearchItemIDsParams{
			MediaTypes:  []string{"video"},
			First:       offset + 1,
			Number:      number,
			NewestFirst: true,
		}).Result(ctx)
		if err != nil {
			return nil, err
		}
		if len(page.IDs) == 0 {
			break
		}

		todo := page.IDs
		if params.Destination.IsMediaBrain() && params.Model != "" {
			transcribed, err := wfutils.Execute(ctx, activities.MediaBrain.MediaBrainTranscribedVXIDs, activities.MediaBrainTranscribedVXIDsParams{
				VXIDs: page.IDs,
				Model: params.Model,
			}).Result(ctx)
			if err != nil {
				return nil, err
			}
			todo = lo.Without(page.IDs, transcribed...)
			progress.InBrain += len(page.IDs) - len(todo)
		}

		transcribePage(ctx, params, prefix, concurrency, todo, &progress)
		offset += len(page.IDs)

		logger.Info("Page done", "offset", offset, "hits", page.Hits,
			"started", progress.Started, "skipped", progress.Skipped, "inBrain", progress.InBrain,
			"completed", progress.Completed, "failed", progress.Failed)
	}

	logger.Info("BatchTranscribeVX done", "items", offset, "completed", progress.Completed, "failed", progress.Failed,
		"skipped", progress.Skipped, "inBrain", progress.InBrain)
	return &progress, nil
}

// transcribePage runs TranscribeVX on each VX ID, at most concurrency at once,
// and returns when all of them are done. A failure is counted, not returned
func transcribePage(ctx workflow.Context, params BatchTranscribeVXParams, prefix string, concurrency int, vxIDs []string, progress *BatchTranscribeVXProgress) {
	logger := workflow.GetLogger(ctx)

	fail := func(vxID string) {
		progress.Failed++
		if len(progress.FailedVXIDs) < batchTranscribeMaxFailed {
			progress.FailedVXIDs = append(progress.FailedVXIDs, vxID)
		}
	}

	selector := workflow.NewSelector(ctx)
	running := 0

	for _, vxID := range vxIDs {
		for running >= concurrency {
			selector.Select(ctx)
		}

		childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
			WorkflowID: prefix + vxID,
			// A failed item runs again on a rerun, one that finished doesn't
			WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE_FAILED_ONLY,
		})
		future := workflow.ExecuteChildWorkflow(childCtx, TranscribeVX, TranscribeVXInput{
			Language:    params.Language,
			VXID:        vxID,
			Destination: params.Destination,
			Model:       params.Model,
		})

		if err := future.GetChildWorkflowExecution().Get(ctx, nil); err != nil {
			var alreadyStarted *temporal.ChildWorkflowExecutionAlreadyStartedError
			if errors.As(err, &alreadyStarted) {
				progress.Skipped++
				continue
			}
			logger.Error("Could not start TranscribeVX", "vxid", vxID, "error", err)
			fail(vxID)
			continue
		}

		progress.Started++
		running++
		selector.AddFuture(future, func(f workflow.Future) {
			running--
			if err := f.Get(ctx, nil); err != nil {
				logger.Warn("TranscribeVX failed", "vxid", vxID, "error", err)
				fail(vxID)
				return
			}
			progress.Completed++
		})
	}

	for running > 0 {
		selector.Select(ctx)
	}
}
