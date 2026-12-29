package ingestworkflows

import (
	"errors"
	"strings"
	"testing"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	"github.com/bcc-code/bcc-media-flows/services/vidispine/vsapi"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"
	"go.temporal.io/sdk/testsuite"
)

type SyncFixTestSuite struct {
	suite.Suite
	testsuite.WorkflowTestSuite
}

func syncFixAudioPaths() map[string]paths.Path {
	return map[string]paths.Path{
		"nor": paths.New(paths.TempDrive, "nor.wav"),
		"eng": paths.New(paths.TempDrive, "eng.wav"),
	}
}

func mockSyncFixItems(env *testsuite.TestWorkflowEnvironment) {
	env.OnActivity(activities.Vidispine.GetRelatedAudioVXIDs, mock.Anything, mock.Anything).Return(
		map[string]string{"nor": "VX-2", "eng": "VX-3"}, nil).Maybe()
}

// mockCommon covers everything up to the copy loop. Adjustment is non-zero in
// every test so the workflow skips the automatic-adjustment branch, which is a
// separate concern from the drain.
func (s *SyncFixTestSuite) mockCommon(env *testsuite.TestWorkflowEnvironment) {
	mockSyncFixItems(env)
	env.OnActivity(activities.Vidispine.GetRelatedAudioFiles, mock.Anything, mock.Anything).Return(
		syncFixAudioPaths(), nil).Maybe()

	env.OnActivity(activities.Util.CreateFolder, mock.Anything, mock.Anything).Return(nil, nil).Maybe()

	env.OnActivity(activities.Util.SendTelegramMessage, mock.Anything, mock.Anything).Return(
		&telegram.Message{}, nil).Maybe()

	// Adjustment is positive in these tests, so PrependSilence is the branch taken.
	env.OnActivity(activities.Audio.PrependSilence, mock.Anything, mock.Anything).Return(
		&activities.PrependSilenceOutput{}, nil).Maybe()
	env.OnActivity(activities.Audio.TrimFile, mock.Anything, mock.Anything).Return(
		&activities.TrimResult{}, nil).Maybe()
}

func (s *SyncFixTestSuite) execute(env *testsuite.TestWorkflowEnvironment) error {
	env.ExecuteWorkflow(IngestSyncFix, IngestSyncFixParams{VXID: "VX-1", Adjustment: 100})
	s.True(env.IsWorkflowCompleted(), "workflow hung instead of completing")
	return env.GetWorkflowError()
}

// The happy path: every copy is confirmed and every adjustment applied.
func (s *SyncFixTestSuite) Test_AllLanguagesSucceed() {
	env := s.NewTestWorkflowEnvironment()
	s.mockCommon(env)

	env.OnActivity(activities.Util.RcloneCopyFile, mock.Anything, mock.Anything).Return(1, nil)
	env.OnActivity(activities.Util.RcloneWaitForJob, mock.Anything, mock.Anything).Return(true, nil)

	s.NoError(s.execute(env))
}

// RcloneCopyFile failing means no future is ever registered for that language, so
// the old `2 * len(languages)` drain overshot by two and blocked forever.
func (s *SyncFixTestSuite) Test_CopyFileFails_ReportsErrorInsteadOfHanging() {
	env := s.NewTestWorkflowEnvironment()
	s.mockCommon(env)

	env.OnActivity(activities.Util.RcloneCopyFile, mock.Anything, mock.Anything).Return(
		0, errors.New("rclone refused the copy"))

	err := s.execute(env)
	s.Error(err, "a failed copy must not be reported as success")
	s.Contains(err.Error(), "rclone refused the copy")
}

// The job resolving as "not copied" is the subtler overshoot: the wait future was
// registered, but the callback returns before registering its follow-up, so the
// drain overshot by one.
func (s *SyncFixTestSuite) Test_CopyNotConfirmed_ReportsErrorInsteadOfHanging() {
	env := s.NewTestWorkflowEnvironment()
	s.mockCommon(env)

	env.OnActivity(activities.Util.RcloneCopyFile, mock.Anything, mock.Anything).Return(1, nil)
	env.OnActivity(activities.Util.RcloneWaitForJob, mock.Anything, mock.Anything).Return(false, nil)

	err := s.execute(env)
	s.Error(err)
	s.Contains(err.Error(), "failed to copy file")
}

// A failure in the adjustment itself was also collected and then dropped.
func (s *SyncFixTestSuite) Test_AdjustmentFails_ReportsError() {
	env := s.NewTestWorkflowEnvironment()
	mockSyncFixItems(env)

	env.OnActivity(activities.Vidispine.GetRelatedAudioFiles, mock.Anything, mock.Anything).Return(
		syncFixAudioPaths(), nil).Maybe()
	env.OnActivity(activities.Util.CreateFolder, mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	env.OnActivity(activities.Util.SendTelegramMessage, mock.Anything, mock.Anything).Return(
		&telegram.Message{}, nil).Maybe()
	env.OnActivity(activities.Util.RcloneCopyFile, mock.Anything, mock.Anything).Return(1, nil)
	env.OnActivity(activities.Util.RcloneWaitForJob, mock.Anything, mock.Anything).Return(true, nil)
	env.OnActivity(activities.Audio.PrependSilence, mock.Anything, mock.Anything).Return(
		nil, errors.New("ffmpeg could not prepend silence"))

	err := s.execute(env)
	s.Error(err)
	s.Contains(err.Error(), "ffmpeg could not prepend silence")
}

// Both languages failing must still report both causes, not just the first, and
// must not hang despite the drain overshooting by four.
func (s *SyncFixTestSuite) Test_AllLanguagesFail_ReportsEveryCause() {
	env := s.NewTestWorkflowEnvironment()
	s.mockCommon(env)

	env.OnActivity(activities.Util.RcloneCopyFile, mock.Anything, mock.MatchedBy(
		func(input activities.RcloneFileInput) bool { return input.Source.Base() == "nor.wav" },
	)).Return(0, errors.New("nor copy failed"))

	env.OnActivity(activities.Util.RcloneCopyFile, mock.Anything, mock.MatchedBy(
		func(input activities.RcloneFileInput) bool { return input.Source.Base() != "nor.wav" },
	)).Return(0, errors.New("eng copy failed"))

	err := s.execute(env)
	s.Error(err)
	// errors.Join, not just the first failure.
	s.Contains(err.Error(), "nor copy failed")
	s.Contains(err.Error(), "eng copy failed")
}

// mockAutoAdjustment makes the automatic calculation return diffMs.
func (s *SyncFixTestSuite) mockAutoAdjustment(env *testsuite.TestWorkflowEnvironment, diffMs int) {
	videoPath := paths.New(paths.TempDrive, "video.mxf")
	env.OnActivity(activities.Vidispine.GetShapes, mock.Anything, mock.Anything).Return(&vsapi.ShapeResult{
		Shape: []vsapi.Shape{{
			Tag: []string{"original"},
			ContainerComponent: vsapi.ContainerComponent{
				File: []vsapi.File{{URI: []string{"file://" + videoPath.Local()}}},
			},
			AudioComponent: []vsapi.AudioComponent{{ChannelCount: 2}},
		}},
	}, nil)

	prepared := paths.New(paths.TempDrive, "prepared.wav")
	env.OnActivity(activities.Audio.PrepareForTranscription, mock.Anything, mock.Anything).Return(
		&activities.PrepareTranscriptionResult{OutputPath: &prepared, HasAudio: true}, nil)
	env.OnActivity(activities.Util.GetAudioDiff, mock.Anything, mock.Anything).Return(
		&activities.GetAudioDiffResult{Difference: diffMs}, nil)
}

// A calculated shift above a second is a bad measurement: the audio must be left alone
// and the workflow must not fail.
func (s *SyncFixTestSuite) Test_AutoAdjustmentTooLarge_SkipsWithoutTouchingAudio() {
	for _, diff := range []int{1500, -1500} {
		env := s.NewTestWorkflowEnvironment()
		s.mockAutoAdjustment(env, diff)

		// Registered before mockCommon, whose catch-all telegram mock would otherwise match first.
		var warned bool
		env.OnActivity(activities.Util.SendTelegramMessage, mock.Anything, mock.MatchedBy(func(m *telegram.Message) bool {
			if m != nil && strings.Contains(m.Markdown, "exceeds") {
				warned = true
			}
			return true
		})).Return(&telegram.Message{}, nil).Maybe()
		s.mockCommon(env)

		env.ExecuteWorkflow(IngestSyncFix, IngestSyncFixParams{VXID: "VX-1"})
		s.True(env.IsWorkflowCompleted())
		s.NoError(env.GetWorkflowError())
		s.True(warned, "a skip must be reported (diff %d)", diff)
		env.AssertNotCalled(s.T(), "RcloneCopyFile", mock.Anything, mock.Anything)
		env.AssertNotCalled(s.T(), "PrependSilence", mock.Anything, mock.Anything)
		env.AssertNotCalled(s.T(), "TrimFile", mock.Anything, mock.Anything)
	}
}

// A calculated shift within the limit is applied as before.
func (s *SyncFixTestSuite) Test_AutoAdjustmentWithinLimit_IsApplied() {
	env := s.NewTestWorkflowEnvironment()
	s.mockCommon(env)
	s.mockAutoAdjustment(env, 500)

	env.OnActivity(activities.Util.RcloneCopyFile, mock.Anything, mock.Anything).Return(1, nil)
	env.OnActivity(activities.Util.RcloneWaitForJob, mock.Anything, mock.Anything).Return(true, nil)

	env.ExecuteWorkflow(IngestSyncFix, IngestSyncFixParams{VXID: "VX-1"})
	s.True(env.IsWorkflowCompleted())
	s.NoError(env.GetWorkflowError())
	env.AssertNumberOfCalls(s.T(), "PrependSilence", 2)
}

// The limit only guards the automatic measurement; an operator's value is trusted.
func (s *SyncFixTestSuite) Test_ManualAdjustmentAboveLimit_IsApplied() {
	env := s.NewTestWorkflowEnvironment()
	s.mockCommon(env)

	env.OnActivity(activities.Util.RcloneCopyFile, mock.Anything, mock.Anything).Return(1, nil)
	env.OnActivity(activities.Util.RcloneWaitForJob, mock.Anything, mock.Anything).Return(true, nil)

	env.ExecuteWorkflow(IngestSyncFix, IngestSyncFixParams{VXID: "VX-1", Adjustment: 2000})
	s.True(env.IsWorkflowCompleted())
	s.NoError(env.GetWorkflowError())
	env.AssertNumberOfCalls(s.T(), "PrependSilence", 2)
}

// A linked language whose import has not finished has no file yet. Adjusting the others
// would leave it out of step with them, so nothing may be touched.
func (s *SyncFixTestSuite) Test_LanguageWithoutFile_ChangesNothing() {
	env := s.NewTestWorkflowEnvironment()
	env.OnActivity(activities.Vidispine.GetRelatedAudioVXIDs, mock.Anything, mock.Anything).Return(
		map[string]string{"nor": "VX-2", "eng": "VX-3", "slv": "VX-4", "ron": "VX-5"}, nil)
	var sent []string
	env.OnActivity(activities.Util.SendTelegramMessage, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		sent = append(sent, args.Get(1).(*telegram.Message).Markdown)
	}).Return(&telegram.Message{}, nil)
	s.mockCommon(env)

	err := s.execute(env)
	s.ErrorContains(err, "no audio file for: ron, slv")
	s.Require().Len(sent, 1)
	s.Contains(sent[0], "nothing was changed")
	s.Contains(sent[0], "ron, slv")
	env.AssertNotCalled(s.T(), "RcloneCopyFile", mock.Anything, mock.Anything)
	env.AssertNotCalled(s.T(), "PrependSilence", mock.Anything, mock.Anything)
}

func (s *SyncFixTestSuite) Test_Languages_LimitsWhatIsAdjusted() {
	env := s.NewTestWorkflowEnvironment()
	s.mockCommon(env)
	env.OnActivity(activities.Util.RcloneCopyFile, mock.Anything, mock.Anything).Return(1, nil)
	env.OnActivity(activities.Util.RcloneWaitForJob, mock.Anything, mock.Anything).Return(true, nil)

	env.ExecuteWorkflow(IngestSyncFix, IngestSyncFixParams{VXID: "VX-1", Adjustment: -86, Languages: []string{"eng", "eng"}})
	s.True(env.IsWorkflowCompleted())
	s.NoError(env.GetWorkflowError())
	env.AssertNumberOfCalls(s.T(), "TrimFile", 1)
	env.AssertCalled(s.T(), "TrimFile", mock.Anything, mock.MatchedBy(func(in activities.TrimInput) bool {
		return in.Output.Base() == "eng.wav"
	}))
}

func (s *SyncFixTestSuite) Test_Languages_InvalidIsRefused() {
	for _, params := range []IngestSyncFixParams{
		{VXID: "VX-1", Adjustment: -86, Languages: []string{"eng", "xyz"}},
		{VXID: "VX-1", Languages: []string{"eng"}},
	} {
		env := s.NewTestWorkflowEnvironment()
		s.mockCommon(env)
		env.ExecuteWorkflow(IngestSyncFix, params)
		s.True(env.IsWorkflowCompleted())
		s.Error(env.GetWorkflowError())
		env.AssertNotCalled(s.T(), "RcloneCopyFile", mock.Anything, mock.Anything)
	}
}

func TestSyncFixTestSuite(t *testing.T) {
	suite.Run(t, new(SyncFixTestSuite))
}
