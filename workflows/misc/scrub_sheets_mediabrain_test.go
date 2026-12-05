package miscworkflows

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/mediabrain"
	"github.com/bcc-code/bcc-media-flows/services/scrub"
)

var (
	scrubTestPreview = paths.MustParse("/mnt/isilon/Production/preview/AS-1.mp4")
	scrubTestRoot    = paths.MustParse("/mnt/isilon/mediabrain/scrub")
	scrubTestOutput  = scrubTestRoot.Append("AS-1", "run")
)

func mockScrubSource(env *testsuite.TestWorkflowEnvironment) {
	env.OnActivity(activities.MediaBrain.MediaBrainScrubSource, mock.Anything,
		activities.MediaBrainScrubSourceParams{AssetID: "AS-1"}).
		Return(&activities.MediaBrainScrubSourceResult{VersionID: "v2", PreviewPath: scrubTestPreview, ScrubRoot: scrubTestRoot, OutputDir: scrubTestOutput}, nil)
	env.OnActivity(activities.Video.CreateScrubSheets, mock.Anything,
		activities.CreateScrubSheetsParams{Input: scrubTestPreview, OutputDir: scrubTestOutput}).
		Return(&activities.CreateScrubSheetsResult{Sheets: []activities.ScrubSheetFile{
			{Path: scrubTestOutput.Append("coarse.jpg"), Sheet: scrub.Coarse(150_000, 40, 136)},
			{Path: scrubTestOutput.Append("fine-0000.jpg"), Sheet: scrub.Fine(150_000, 136)[0]},
			{Path: scrubTestOutput.Append("fine-0001.jpg"), Sheet: scrub.Fine(150_000, 136)[1]},
		}}, nil)
}

func TestScrubSheetsMediaBrain_ImportsEverySheetInOneCall(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	mockScrubSource(env)

	env.OnActivity(activities.MediaBrain.ImportScrubSheetsToMediaBrain, mock.Anything,
		activities.ImportScrubSheetsToMediaBrainParams{VersionID: "v2", ScrubRoot: scrubTestRoot, Sheets: []paths.Path{
			scrubTestOutput.Append("coarse.jpg"),
			scrubTestOutput.Append("fine-0000.jpg"),
			scrubTestOutput.Append("fine-0001.jpg"),
		}}).
		Return(&activities.ImportScrubSheetsToMediaBrainResult{Sheets: make([]mediabrain.ScrubSheet, 3)}, nil).Once()

	env.ExecuteWorkflow(ScrubSheetsMediaBrain, ScrubSheetsMediaBrainInput{AssetID: "AS-1"})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result ScrubSheetsMediaBrainResult
	require.NoError(t, env.GetWorkflowResult(&result))
	assert.Equal(t, ScrubSheetsMediaBrainResult{VersionID: "v2", Sheets: 3}, result)
	env.AssertExpectations(t)
}

func TestScrubSheetsMediaBrain_ImportRefused(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	mockScrubSource(env)

	env.OnActivity(activities.MediaBrain.ImportScrubSheetsToMediaBrain, mock.Anything, mock.Anything).
		Return(nil, temporal.NewNonRetryableApplicationError("sheets overlap", "mediabrain_refused", nil)).Once()

	env.ExecuteWorkflow(ScrubSheetsMediaBrain, ScrubSheetsMediaBrainInput{AssetID: "AS-1"})

	require.True(t, env.IsWorkflowCompleted())
	assert.ErrorContains(t, env.GetWorkflowError(), "sheets overlap")
	// Once: a refusal is not retried
	env.AssertExpectations(t)
}

func TestScrubSheetsMediaBrain_NoPreviewStopsBeforeFFmpeg(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.RegisterActivity(activities.Video.CreateScrubSheets)
	env.RegisterActivity(activities.MediaBrain.ImportScrubSheetsToMediaBrain)

	env.OnActivity(activities.MediaBrain.MediaBrainScrubSource, mock.Anything, mock.Anything).
		Return(nil, temporal.NewNonRetryableApplicationError("no preview", "mediabrain_refused", nil)).Once()

	env.ExecuteWorkflow(ScrubSheetsMediaBrain, ScrubSheetsMediaBrainInput{AssetID: "AS-1"})

	require.True(t, env.IsWorkflowCompleted())
	assert.ErrorContains(t, env.GetWorkflowError(), "no preview")
	env.AssertExpectations(t)
}

func TestScrubSheetsMediaBrain_NeedsAssetID(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.RegisterActivity(activities.MediaBrain.MediaBrainScrubSource)

	env.ExecuteWorkflow(ScrubSheetsMediaBrain, ScrubSheetsMediaBrainInput{})

	require.True(t, env.IsWorkflowCompleted())
	assert.ErrorContains(t, env.GetWorkflowError(), "AssetID is required")
}
