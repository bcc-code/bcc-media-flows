package miscworkflows

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
)

// testdata/replay holds histories of the transcribe workflows. The ones recorded before
// Transcribe moved to S3 were removed: those runs can't replay or finish against the
// new contract. Export one from production
// (`temporal workflow show -w <id> --output json`) and drop it in to guard changes.
const replayDir = "testdata/replay"

func replayHistories(t *testing.T) map[string]*historypb.History {
	t.Helper()

	files, err := filepath.Glob(filepath.Join(replayDir, "*.json"))
	require.NoError(t, err)
	if len(files) == 0 {
		t.Skipf("no histories in %s", replayDir)
	}

	histories := map[string]*historypb.History{}
	for _, file := range files {
		f, err := os.Open(file)
		require.NoError(t, err)
		history, err := client.HistoryFromJSON(f, client.HistoryJSONOptions{})
		_ = f.Close()
		require.NoError(t, err, file)
		histories[filepath.Base(file)] = history
	}

	return histories
}

func replay(t *testing.T, history *historypb.History) error {
	t.Helper()

	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflow(TranscribeFile)
	replayer.RegisterWorkflow(TranscribeVX)

	return replayer.ReplayWorkflowHistory(nil, history)
}

// Running workflows must replay against the new code.
func TestTranscribeWorkflowsReplay(t *testing.T) {
	for name, history := range replayHistories(t) {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, replay(t, history))
		})
	}
}

// Guards the test above against passing vacuously: a history whose Transcribe was
// recorded under another name has to fail to replay.
func TestTranscribeWorkflowsReplay_CatchesARenamedActivity(t *testing.T) {
	for name, history := range replayHistories(t) {
		t.Run(name, func(t *testing.T) {
			renamed := 0
			for _, event := range history.GetEvents() {
				scheduled := event.GetActivityTaskScheduledEventAttributes()
				if scheduled.GetActivityType().GetName() == "Transcribe" {
					scheduled.ActivityType.Name = "TranscribeRenamed"
					renamed++
				}
			}
			require.Equal(t, 1, renamed, "the history should schedule Transcribe once")

			require.Error(t, replay(t, history))
		})
	}
}
