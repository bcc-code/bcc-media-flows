package wfutils

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

func publishTwice(ctx workflow.Context) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute})
	for _, v := range []string{"a", "b"} {
		if err := PublishEvent(ctx, "test.event", map[string]string{"v": v}); err != nil {
			return err
		}
	}
	return nil
}

// The test environment has a fixed run ID, and its clock is set here, so running the
// workflow again stands in for a replay.
func TestPublishEvent_IDIsTheSameOnReplay(t *testing.T) {
	run := func() []string {
		var suite testsuite.WorkflowTestSuite
		env := suite.NewTestWorkflowEnvironment()
		env.SetStartTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		var ids []string
		env.OnActivity(activities.Util.PubsubPublish, mock.Anything, mock.Anything).Return(
			func(_ context.Context, data any) (any, error) {
				b, err := json.Marshal(data)
				if err != nil {
					return nil, err
				}
				var event struct{ ID string }
				err = json.Unmarshal(b, &event)
				ids = append(ids, event.ID)
				return nil, err
			})
		env.ExecuteWorkflow(publishTwice)
		require.NoError(t, env.GetWorkflowError())
		return ids
	}

	first := run()
	require.Len(t, first, 2)
	require.NotEqual(t, first[0], first[1])
	require.NoError(t, uuid.Validate(first[0]))
	require.Equal(t, first[0], run()[0])
}
