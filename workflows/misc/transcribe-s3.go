package miscworkflows

import (
	"fmt"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/rclone"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"

	"go.temporal.io/sdk/workflow"
)

// transcribe uploads audio to the run's folder in the transcriber bucket and runs the
// transcriber on it. The transcripts stay in S3; callers copy them where they need them
func transcribe(ctx workflow.Context, audio paths.Path, language, model string) (*activities.TranscribeResponse, error) {
	info := workflow.GetInfo(ctx)
	runID := info.OriginalRunID
	if runID == "" {
		// Never share a folder with another run
		runID = info.WorkflowExecution.RunID
	}
	s3Folder := activities.TranscriberS3Folder(runID)
	s3Audio := s3Folder + "/" + audio.Base()

	if err := wfutils.S3CopyFile(ctx, audio.Rclone(), s3Audio, rclone.PriorityNormal); err != nil {
		return nil, fmt.Errorf("uploading audio for the transcriber: %w", err)
	}

	return wfutils.Execute(ctx, activities.Transcriber.Transcribe, activities.TranscribeParams{
		File:            s3Audio,
		DestinationPath: s3Folder,
		Language:        language,
		Model:           model,
	}).Result(ctx)
}

// copyFromS3 copies an s3:// file into folder under its own name
func copyFromS3(ctx workflow.Context, url string, folder paths.Path) (paths.Path, error) {
	destination := folder.Append(activities.S3Base(url))
	// Rclone, not Linux: every drive has its own rclone prefix, so paths.Parse
	// finds the same drive again
	if err := wfutils.S3CopyFile(ctx, url, destination.Rclone(), rclone.PriorityNormal); err != nil {
		return paths.Path{}, fmt.Errorf("copying %s to %s: %w", url, folder.Linux(), err)
	}
	return destination, nil
}
