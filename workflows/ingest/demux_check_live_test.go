package ingestworkflows

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/bcc-code/bcc-media-flows/environment"
	"github.com/bcc-code/bcc-media-flows/paths"
	miscworkflows "github.com/bcc-code/bcc-media-flows/workflows/misc"
)

func useLiveDemuxCheckEmails(t *testing.T, addresses string) {
	t.Setenv("LIVE_INGEST_DEMUX_CHECK_EMAILS", addresses)
	environment.Load()
	t.Cleanup(func() { environment.Load() })
}

func liveDemuxCheckWorkflow(ctx workflow.Context, file paths.Path) error {
	startLiveDemuxCheck(ctx, file, "VX-1")
	return nil
}

func runLiveDemuxCheck(t *testing.T, checkErr error) (*miscworkflows.DemuxCheckInput, []string) {
	t.Helper()
	suite := &testsuite.WorkflowTestSuite{}
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(liveDemuxCheckWorkflow)
	env.RegisterWorkflow(miscworkflows.DemuxCheck)

	var got *miscworkflows.DemuxCheckInput
	env.OnWorkflow(miscworkflows.DemuxCheck, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		in := args.Get(1).(miscworkflows.DemuxCheckInput)
		got = &in
	}).Return(&miscworkflows.DemuxCheckResult{Outcome: "PASSED", Mailed: true}, checkErr)
	sent := captureTelegram(env)

	env.ExecuteWorkflow(liveDemuxCheckWorkflow, paths.New(paths.IsilonDrive, "Production/raw/rec_MU1.mxf"))

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	return got, *sent
}

func TestLiveDemuxCheck_MailsTheConfiguredAddresses(t *testing.T) {
	useLiveDemuxCheckEmails(t, "a@bcc.no, b@bcc.no")

	got, sent := runLiveDemuxCheck(t, nil)

	require.NotNil(t, got)
	assert.Equal(t, []paths.Path{paths.New(paths.IsilonDrive, "Production/raw/rec_MU1.mxf")}, got.Files)
	assert.Equal(t, []string{"a@bcc.no", "b@bcc.no"}, got.Recipients)
	assert.Empty(t, sent)
}

// The check runs on its own: its outcome, even a failure, never reaches the ingest.
func TestLiveDemuxCheck_FailureDoesNotReachTheIngest(t *testing.T) {
	useLiveDemuxCheckEmails(t, "")

	got, sent := runLiveDemuxCheck(t, assert.AnError)

	require.NotNil(t, got)
	assert.Empty(t, got.Recipients, "unset means the report is written next to the file")
	assert.Empty(t, sent)
}
