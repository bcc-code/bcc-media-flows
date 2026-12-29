package ingestworkflows

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/bcc-code/bcc-media-flows/activities"
	vsactivity "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/paths"
	miscworkflows "github.com/bcc-code/bcc-media-flows/workflows/misc"
)

// The sync fix looks for the imported files as soon as this workflow is done, and only
// finds those whose Vidispine job has finished.
func TestRelateAudioToVideo_WaitsForTheImportJob(t *testing.T) {
	for name, jobErr := range map[string]error{
		"finished": nil,
		"failed":   temporal.NewNonRetryableApplicationError("job failed", vsactivity.JobFailedErrorType, nil),
	} {
		t.Run(name, func(t *testing.T) {
			suite := &testsuite.WorkflowTestSuite{}
			env := suite.NewTestWorkflowEnvironment()
			env.OnActivity(activities.Util.WaitForFile, mock.Anything, mock.Anything).Return(true, nil)
			env.OnWorkflow(miscworkflows.DemuxCheck, mock.Anything, mock.Anything).
				Return(&miscworkflows.DemuxCheckResult{Outcome: "PASSED"}, nil).Maybe()
			env.OnActivity(activities.Util.SendTelegramMessage, mock.Anything, mock.Anything).Return(nil, nil).Maybe()
			env.OnActivity(activities.Vidispine.CreatePlaceholderActivity, mock.Anything, mock.Anything).
				Return(&vsactivity.CreatePlaceholderResult{AssetID: "VX-2"}, nil)
			env.OnActivity(activities.Vidispine.AddFileToPlaceholder, mock.Anything, mock.Anything).
				Return(&vsactivity.FileJobResult{JobID: "JOB-1", FileID: "FILE-1"}, nil)
			env.OnActivity(activities.Cantemo.AddRelation, mock.Anything, mock.Anything).Return(nil, nil)
			env.OnActivity(activities.Vidispine.SetVXMetadataFieldActivity, mock.Anything, mock.Anything).Return(nil, nil)
			env.OnActivity(activities.Vidispine.JobCompleteOrErr, mock.Anything,
				vsactivity.WaitForJobCompletionParams{JobID: "JOB-1"}).Return(jobErr == nil, jobErr).Once()

			env.ExecuteWorkflow(RelateAudioToVideo, RelateAudioToVideoParams{
				VideoVXID:   "VX-1",
				AudioList:   map[string]paths.Path{"slv": paths.New(paths.IsilonDrive, "raw/TEST-SLV.wav")},
				SkipPreview: true,
			})

			require.True(t, env.IsWorkflowCompleted())
			if jobErr == nil {
				require.NoError(t, env.GetWorkflowError())
			} else {
				assert.ErrorContains(t, env.GetWorkflowError(), "TEST-SLV.wav")
			}
			env.AssertExpectations(t)
		})
	}
}
