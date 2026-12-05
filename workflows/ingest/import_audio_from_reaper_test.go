package ingestworkflows

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
)

// noLanguageTrack is a Reaper track number that no language is recorded on.
const noLanguageTrack = "99-261204_1915.wav"

func TestReaperTrackLanguage(t *testing.T) {
	track, lang, ok, err := reaperTrackLanguage("01-261204_1915.wav")
	require.NoError(t, err)
	assert.Equal(t, 1, track)
	assert.True(t, ok)
	assert.NotEmpty(t, lang.ISO6391)

	track, _, ok, err = reaperTrackLanguage(noLanguageTrack)
	require.NoError(t, err)
	assert.Equal(t, 99, track)
	assert.False(t, ok, "a track with no language must not be imported")

	_, _, _, err = reaperTrackLanguage("mix.wav")
	assert.Error(t, err)
}

// captureTelegram mocks the Telegram activity and records every text sent.
func captureTelegram(env *testsuite.TestWorkflowEnvironment) *[]string {
	var sent []string
	env.OnActivity(activities.Util.SendTelegramMessage, mock.Anything, mock.Anything).Run(
		func(args mock.Arguments) {
			sent = append(sent, args.Get(1).(*telegram.Message).Markdown)
		}).Return(&telegram.Message{}, nil).Maybe()
	return &sent
}

// A track with no language is skipped before anything is copied or imported.
// Any other activity would fail the test env as unmocked.
func TestImportAudioFileFromReaper_SkipsTrackWithNoLanguage(t *testing.T) {
	suite := &testsuite.WorkflowTestSuite{}
	env := suite.NewTestWorkflowEnvironment()
	env.OnActivity(activities.Util.WaitForFile, mock.Anything, mock.Anything).Return(true, nil)
	sent := captureTelegram(env)

	env.ExecuteWorkflow(ImportAudioFileFromReaper, ImportAudioFileFromReaperParams{
		Path:       "/mnt/filecatalyst/wavetemp/" + noLanguageTrack,
		VideoVXID:  "VX-1",
		BaseName:   "BASE",
		OutputPath: paths.New(paths.IsilonDrive, "out"),
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	assert.Empty(t, *sent, "doIncremental reports these once; the child only logs")
}

func reaperFilesToImportWorkflow(ctx workflow.Context, files []string) ([]string, error) {
	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())
	return reaperFilesToImport(ctx, files), nil
}

func TestReaperFilesToImport_LeavesOutTracksWithNoLanguage(t *testing.T) {
	suite := &testsuite.WorkflowTestSuite{}
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(reaperFilesToImportWorkflow)
	sent := captureTelegram(env)

	env.ExecuteWorkflow(reaperFilesToImportWorkflow, []string{
		`D:\ReaperMedia\01-261204_1915.wav`,
		`D:\ReaperMedia\98-261204_1915.wav`,
		`D:\ReaperMedia\` + noLanguageTrack,
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result []string
	require.NoError(t, env.GetWorkflowResult(&result))
	assert.Equal(t, []string{"/mnt/filecatalyst/wavetemp/01-261204_1915.wav"}, result)
	require.Len(t, *sent, 1, "skipped tracks are reported in one message")
	assert.Contains(t, (*sent)[0], "98, 99")
}

// fakeAudioImport stands in for ImportAudioFileFromReaper: it fails for paths
// starting with "fail", with an error longer than Telegram allows.
func fakeAudioImport(_ workflow.Context, path string) error {
	if len(path) >= 4 && path[:4] == "fail" {
		long := make([]byte, 10000)
		for i := range long {
			long[i] = 'x'
		}
		return errors.New(string(long))
	}
	return nil
}

func awaitAudioImportsWorkflow(ctx workflow.Context, paths []string) error {
	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())
	var futures []workflow.ChildWorkflowFuture
	for _, p := range paths {
		futures = append(futures, workflow.ExecuteChildWorkflow(ctx, fakeAudioImport, p))
	}
	awaitAudioImports(ctx, "VX-1", futures)
	return nil
}

func runAwaitAudioImports(t *testing.T, paths []string) []string {
	t.Helper()
	suite := &testsuite.WorkflowTestSuite{}
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(awaitAudioImportsWorkflow)
	env.RegisterWorkflow(fakeAudioImport)
	sent := captureTelegram(env)

	env.ExecuteWorkflow(awaitAudioImportsWorkflow, paths)

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError(), "a failed audio track must not fail the ingest")
	return *sent
}

func TestAwaitAudioImports_FailuresAreOneShortWarning(t *testing.T) {
	sent := runAwaitAudioImports(t, []string{"ok-1", "fail-1", "ok-2", "fail-2"})

	require.Len(t, sent, 1)
	assert.Contains(t, sent[0], "2 of 4 tracks failed")
	assert.Less(t, len([]rune(sent[0])), 4096, "Telegram refuses longer messages")
}

func TestAwaitAudioImports_AllOK(t *testing.T) {
	sent := runAwaitAudioImports(t, []string{"ok-1", "ok-2"})

	require.Len(t, sent, 1)
	assert.Contains(t, sent[0], "🟩 Audio import finished")
}
