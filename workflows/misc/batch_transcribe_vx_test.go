package miscworkflows

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/bcc-code/bcc-media-flows/activities"
	vsactivity "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

// fakeVideoItems serves a newest-first list of n video items, page by page
func fakeVideoItems(env *testsuite.TestWorkflowEnvironment, n int, searches *[]vsactivity.SearchItemIDsParams) {
	env.OnActivity(vsactivity.Vidispine.SearchItemIDs, mock.Anything, mock.Anything).
		Return(func(_ context.Context, p vsactivity.SearchItemIDsParams) (*vsactivity.SearchItemIDsResult, error) {
			*searches = append(*searches, p)
			var ids []string
			for i := p.First; i < p.First+p.Number && i <= n; i++ {
				ids = append(ids, fmt.Sprintf("VX-%d", n-i+1))
			}
			return &vsactivity.SearchItemIDsResult{Hits: n, IDs: ids}, nil
		})
}

func TestBatchTranscribeVX_RunsEveryItemAndCountsFailures(t *testing.T) {
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()

	var searches []vsactivity.SearchItemIDsParams
	fakeVideoItems(env, 250, &searches)

	var brainChecks []activities.MediaBrainTranscribedVXIDsParams
	env.OnActivity(activities.MediaBrain.MediaBrainTranscribedVXIDs, mock.Anything, mock.Anything).
		Return(func(_ context.Context, p activities.MediaBrainTranscribedVXIDsParams) ([]string, error) {
			brainChecks = append(brainChecks, p)
			return lo.Intersect(p.VXIDs, []string{"VX-250", "VX-3"}), nil
		})

	var mu sync.Mutex
	var inputs []TranscribeVXInput
	var ids []string
	env.RegisterWorkflow(TranscribeVX)
	env.OnWorkflow(TranscribeVX, mock.Anything, mock.Anything).
		Return(func(ctx workflow.Context, input TranscribeVXInput) error {
			mu.Lock()
			inputs = append(inputs, input)
			ids = append(ids, workflow.GetInfo(ctx).WorkflowExecution.ID)
			mu.Unlock()
			if input.VXID == "VX-7" {
				return errors.New("ffmpeg says no")
			}
			return nil
		})

	env.ExecuteWorkflow(BatchTranscribeVX, BatchTranscribeVXParams{
		Language: "no", Destination: TranscriptionDestinationMediaBrain, Model: "nb-whisper-large", Concurrency: 4,
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var progress BatchTranscribeVXProgress
	require.NoError(t, env.GetWorkflowResult(&progress))

	// Brain already has VX-250 and VX-3 from the model
	assert.Equal(t, 2, progress.InBrain)
	assert.Equal(t, 248, progress.Started)
	assert.Equal(t, 247, progress.Completed)
	assert.Equal(t, 1, progress.Failed)
	assert.Equal(t, []string{"VX-7"}, progress.FailedVXIDs)

	// Pages of 100, newest first, video only, until an empty page
	require.Len(t, searches, 4)
	for i, s := range searches {
		assert.Equal(t, []int{1, 101, 201, 251}[i], s.First)
		assert.Equal(t, []string{"video"}, s.MediaTypes)
		assert.True(t, s.NewestFirst)
	}

	require.Len(t, brainChecks, 3, "one check per page")
	assert.Equal(t, "nb-whisper-large", brainChecks[0].Model)
	assert.Len(t, brainChecks[0].VXIDs, 100)

	require.Len(t, inputs, 248)
	assert.Contains(t, inputs, TranscribeVXInput{Language: "no", VXID: "VX-249", Destination: TranscriptionDestinationMediaBrain, Model: "nb-whisper-large"})
	assert.Contains(t, ids, "transcribe-mediabrain-nb-whisper-large-VX-249")
	assert.NotContains(t, ids, "transcribe-mediabrain-nb-whisper-large-VX-250")
	assert.NotContains(t, ids, "transcribe-mediabrain-nb-whisper-large-VX-3")
}

func TestBatchTranscribeVX_StopsAtLimitWithCustomPrefix(t *testing.T) {
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()

	var searches []vsactivity.SearchItemIDsParams
	fakeVideoItems(env, 1000, &searches)

	var mu sync.Mutex
	var ids []string
	env.RegisterWorkflow(TranscribeVX)
	env.OnWorkflow(TranscribeVX, mock.Anything, mock.Anything).
		Return(func(ctx workflow.Context, _ TranscribeVXInput) error {
			mu.Lock()
			ids = append(ids, workflow.GetInfo(ctx).WorkflowExecution.ID)
			mu.Unlock()
			return nil
		})

	env.ExecuteWorkflow(BatchTranscribeVX, BatchTranscribeVXParams{
		Language: "no", Limit: 150, ChildIDPrefix: "transcribe-brain-nb-",
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var progress BatchTranscribeVXProgress
	require.NoError(t, env.GetWorkflowResult(&progress))

	assert.Equal(t, 150, progress.Completed)
	require.Len(t, searches, 2)
	assert.Equal(t, 50, searches[1].Number, "the last page only asks for what the limit leaves")
	assert.Contains(t, ids, "transcribe-brain-nb-VX-1000")
	assert.Contains(t, ids, "transcribe-brain-nb-VX-851")
	assert.NotContains(t, ids, "transcribe-brain-nb-VX-850")
}

func TestBatchTranscribeVX_NeedsALanguage(t *testing.T) {
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()
	env.ExecuteWorkflow(BatchTranscribeVX, BatchTranscribeVXParams{})
	require.Error(t, env.GetWorkflowError())
}

func TestBatchTranscribeVXParams_DefaultChildIDPrefix(t *testing.T) {
	assert.Equal(t, "transcribe-mediabanken-default-", BatchTranscribeVXParams{}.childIDPrefix())
	assert.Equal(t, "transcribe-mediabrain-nb-whisper-large-",
		BatchTranscribeVXParams{Destination: TranscriptionDestinationMediaBrain, Model: "nb-whisper-large"}.childIDPrefix())
	assert.Equal(t, "x-", BatchTranscribeVXParams{ChildIDPrefix: "x-"}.childIDPrefix())
}
