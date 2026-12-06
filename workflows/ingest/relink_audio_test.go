package ingestworkflows

import (
	"errors"
	"testing"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/activities/cantemo"
	vsactivity "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

type RelinkAudioTestSuite struct {
	suite.Suite
	testsuite.WorkflowTestSuite

	env *testsuite.TestWorkflowEnvironment
}

func TestRelinkAudio(t *testing.T) {
	suite.Run(t, new(RelinkAudioTestSuite))
}

func (s *RelinkAudioTestSuite) SetupTest() {
	s.env = s.NewTestWorkflowEnvironment()
	s.env.RegisterWorkflow(IngestSyncFix)
	s.env.OnActivity(activities.Util.SendTelegramMessage, mock.Anything, mock.Anything).Maybe().Return(&telegram.Message{}, nil)
}

func (s *RelinkAudioTestSuite) AfterTest(_, _ string) {
	s.env.AssertExpectations(s.T())
}

func (s *RelinkAudioTestSuite) expectAudio(from string, audio map[string]string) {
	s.env.OnActivity(activities.Vidispine.GetRelatedAudioVXIDs, mock.Anything, from).Once().Return(audio, nil)
}

func (s *RelinkAudioTestSuite) expectMove(from, to, lang, audio string) {
	field := relinkField(lang)
	s.env.OnActivity(activities.Cantemo.AddRelation, mock.Anything, cantemo.AddRelationParams{Parent: to, Child: audio}).Once().Return(nil, nil)
	s.env.OnActivity(activities.Vidispine.SetVXMetadataFieldActivity, mock.Anything, vsactivity.VXMetadataFieldParams{
		ItemID: to, GroupID: "System", Key: field, Value: audio,
	}).Once().Return(nil, nil)
	s.env.OnActivity(activities.Vidispine.RemoveRelation, mock.Anything, vsactivity.RemoveRelationParams{VXID: from, OtherVXID: audio}).Once().Return(1, nil)
	s.env.OnActivity(activities.Vidispine.SetVXMetadataFieldActivity, mock.Anything, vsactivity.VXMetadataFieldParams{
		ItemID: from, GroupID: "System", Key: field, Value: "",
	}).Once().Return(nil, nil)
}

func relinkField(lang string) string {
	switch lang {
	case "nor":
		return "portal_mf184670"
	case "deu":
		return "portal_mf31408"
	}
	panic("unknown test language " + lang)
}

func (s *RelinkAudioTestSuite) Test_MovesEveryLanguageThenRunsTheSyncFix() {
	s.expectAudio("VX-OLD", map[string]string{"nor": "VX-A1", "deu": "VX-A2"})
	s.expectMove("VX-OLD", "VX-NEW", "nor", "VX-A1")
	s.expectMove("VX-OLD", "VX-NEW", "deu", "VX-A2")

	var syncFix *IngestSyncFixParams
	s.env.OnWorkflow(IngestSyncFix, mock.Anything, mock.Anything).Once().Return(func(_ workflow.Context, p IngestSyncFixParams) error {
		syncFix = &p
		return nil
	})

	s.env.ExecuteWorkflow(RelinkAudio, RelinkAudioParams{FromVXID: "VX-OLD", ToVXID: "VX-NEW"})

	s.True(s.env.IsWorkflowCompleted())
	s.Require().NoError(s.env.GetWorkflowError())
	s.Require().NotNil(syncFix)
	s.Equal(IngestSyncFixParams{VXID: "VX-NEW", Adjustment: 0}, *syncFix)
}

func (s *RelinkAudioTestSuite) Test_SkipSyncFix() {
	s.expectAudio("VX-OLD", map[string]string{"nor": "VX-A1"})
	s.expectMove("VX-OLD", "VX-NEW", "nor", "VX-A1")

	s.env.ExecuteWorkflow(RelinkAudio, RelinkAudioParams{FromVXID: "VX-OLD", ToVXID: "VX-NEW", SkipSyncFix: true})

	s.True(s.env.IsWorkflowCompleted())
	s.NoError(s.env.GetWorkflowError())
}

func (s *RelinkAudioTestSuite) Test_NoAudioIsAnError() {
	s.expectAudio("VX-OLD", map[string]string{})

	s.env.ExecuteWorkflow(RelinkAudio, RelinkAudioParams{FromVXID: "VX-OLD", ToVXID: "VX-NEW"})

	s.True(s.env.IsWorkflowCompleted())
	s.ErrorContains(s.env.GetWorkflowError(), errRelinkAudioNoAudio.Error())
}

func (s *RelinkAudioTestSuite) Test_SameVXIDIsRejected() {
	s.env.ExecuteWorkflow(RelinkAudio, RelinkAudioParams{FromVXID: "VX-1", ToVXID: "VX-1"})

	s.True(s.env.IsWorkflowCompleted())
	s.ErrorContains(s.env.GetWorkflowError(), errRelinkAudioSameVXID.Error())
}

// A failed link to the new video must leave the old link alone, and must not shift
// the audio of a half-moved set.
func (s *RelinkAudioTestSuite) Test_FailedAddLeavesTheOldLinkAndSkipsTheSyncFix() {
	s.expectAudio("VX-OLD", map[string]string{"nor": "VX-A1"})
	s.env.OnActivity(activities.Cantemo.AddRelation, mock.Anything, mock.Anything).Return(nil, errors.New("cantemo down"))

	s.env.ExecuteWorkflow(RelinkAudio, RelinkAudioParams{FromVXID: "VX-OLD", ToVXID: "VX-NEW"})

	s.True(s.env.IsWorkflowCompleted())
	s.ErrorContains(s.env.GetWorkflowError(), "cantemo down")
	s.env.AssertActivityNotCalled(s.T(), "RemoveRelation", mock.Anything, mock.Anything)
	s.env.AssertWorkflowNotCalled(s.T(), "IngestSyncFix", mock.Anything, mock.Anything)
}
