package export

import (
	"testing"

	"github.com/bcc-code/bcc-media-flows/activities"
	avidispine "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	"github.com/bcc-code/bcc-media-flows/services/vidispine"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
)

// Indexing the first clip of an export without clips panicked the workflow task, which
// Temporal then retried forever.
func TestVXExport_NoClips(t *testing.T) {
	for _, destination := range []string{"vod", "bmm", "b2"} {
		t.Run(destination, func(t *testing.T) {
			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			env.OnActivity(avidispine.Vidispine.GetExportDataActivity, mock.Anything, mock.Anything).Return(
				&vidispine.ExportData{SafeTitle: "test"}, nil)
			env.OnActivity(activities.Util.SendTelegramMessage, mock.Anything, mock.Anything).Return(&telegram.Message{}, nil).Once()

			env.ExecuteWorkflow(VXExport, VXExportParams{VXID: "VX-1", Destinations: []string{destination}})

			require.True(t, env.IsWorkflowCompleted())
			require.ErrorContains(t, env.GetWorkflowError(), "no clips found for VX-1")
			requireNonRetryable(t, env.GetWorkflowError())
			env.AssertExpectations(t)
		})
	}
}
