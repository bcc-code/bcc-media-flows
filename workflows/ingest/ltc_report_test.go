package ingestworkflows

import (
	"errors"
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/paths"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
)

const ltcReaperFile = `D:\ReaperMedia\47-261204_1915.wav`

func ltcReportWorkflow(ctx workflow.Context, files []string) error {
	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())
	return startLTCReport(ctx, files, paths.New(paths.IsilonDrive, "raw/TEST_MU1.mxf"), "VX-1").Get(ctx, nil)
}

// runLTCReport mocks only what the report may do, so anything that writes audio
// would fail as unmocked.
func runLTCReport(t *testing.T, files []string, result *activities.MeasureLTCOffsetResult, err error) ([]string, *testsuite.TestWorkflowEnvironment) {
	t.Helper()
	suite := &testsuite.WorkflowTestSuite{}
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(ltcReportWorkflow)
	env.OnActivity(activities.Util.WaitForFile, mock.Anything, mock.Anything).Return(true, nil).Maybe()
	env.OnActivity(activities.Util.CreateFolder, mock.Anything, mock.Anything).Return("", nil).Maybe()
	env.OnActivity(activities.Util.CopyFile, mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	env.OnActivity(activities.Util.RcloneCopyFile, mock.Anything, mock.Anything).Return(1, nil).Maybe()
	env.OnActivity(activities.Util.RcloneWaitForJob, mock.Anything, mock.Anything).Return(true, nil).Maybe()
	env.OnActivity(activities.Audio.MeasureLTCOffset, mock.Anything, mock.Anything).Return(result, err).Maybe()
	sent := captureTelegram(env)

	env.ExecuteWorkflow(ltcReportWorkflow, files)
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError(), "the report must never fail the ingest")
	return *sent, env
}

func TestLTCReport(t *testing.T) {
	sent, env := runLTCReport(t, []string{`D:\ReaperMedia\01-261204_1915.wav`, ltcReaperFile}, &activities.MeasureLTCOffsetResult{
		OffsetSamples:       12345,
		AudioStart:          "13:50:38:11",
		VideoStart:          "13:50:38:05",
		VideoLTCTrack:       16,
		EmbeddedTimecode:    "13:50:38:05",
		EmbeddedDifference:  lo.ToPtr(19),
		CurrentMethodOffset: lo.ToPtr(14700),
		DriftSamples:        lo.ToPtr(5),
		DriftSeconds:        5530,
	}, nil)

	require.Len(t, sent, 1)
	assert.Equal(t, strings.Join([]string{
		"🟦 LTC offset for VX-1 (report only, nothing changed)",
		"",
		"Offset: +12345 samples (+257.2 ms)",
		"Audio start: 13:50:38:11 (track 47)",
		"Video start: 13:50:38:05 (LTC, audio track 16)",
		"Embedded video timecode: 13:50:38:05, LTC differs by +0.4 ms",
		"Current method: +14700 samples, LTC differs by -49.1 ms",
		"Drift: +0.1 ms over 1h32m10s",
	}, "\n"), sent[0])

	env.AssertCalled(t, "MeasureLTCOffset", mock.Anything, mock.MatchedBy(func(in activities.MeasureLTCOffsetInput) bool {
		return in.AudioFile.Base() == "47-261204_1915.wav" && in.VideoFile.Base() == "TEST_MU1.mxf"
	}))
}

func TestLTCReport_FailuresAreWarnings(t *testing.T) {
	t.Run("no track 47", func(t *testing.T) {
		sent, env := runLTCReport(t, []string{`D:\ReaperMedia\01-261204_1915.wav`}, nil, nil)
		require.Len(t, sent, 1)
		assert.Contains(t, sent[0], "no track 47")
		env.AssertNotCalled(t, "MeasureLTCOffset", mock.Anything, mock.Anything)
	})

	t.Run("no timecode in it", func(t *testing.T) {
		sent, _ := runLTCReport(t, []string{ltcReaperFile}, nil,
			temporal.NewNonRetryableApplicationError("no LTC", "ltc_not_found", errors.New("no LTC")))
		require.Len(t, sent, 1)
		assert.Contains(t, sent[0], "🟧 LTC offset not measured for VX-1")
	})

	t.Run("no recording at all", func(t *testing.T) {
		sent, _ := runLTCReport(t, nil, nil, nil)
		assert.Empty(t, sent)
	})
}

func TestReaperFilesToImport_LeavesOutTheTimecodeTrackSilently(t *testing.T) {
	suite := &testsuite.WorkflowTestSuite{}
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(reaperFilesToImportWorkflow)
	sent := captureTelegram(env)

	env.ExecuteWorkflow(reaperFilesToImportWorkflow, []string{ltcReaperFile})

	require.NoError(t, env.GetWorkflowError())
	var result []string
	require.NoError(t, env.GetWorkflowResult(&result))
	assert.Empty(t, result)
	assert.Empty(t, *sent)
}
