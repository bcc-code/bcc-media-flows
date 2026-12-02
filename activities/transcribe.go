package activities

import (
	"context"
	"encoding/json"
	"fmt"
	"path"

	"github.com/bcc-code/bcc-media-flows/common"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/transcribe"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
)

// TranscribeParams and TranscribeResponse are the wire format of the Transcribe
// activity, which the transcriber (github.com/bcc-code/transcriber) serves itself
// on the transcribe queue. Every path is an s3:// URL. Changing a field name or type
// here breaks it.
type TranscribeParams struct {
	File            string
	DestinationPath string
	Language        string
	Model           string
}

type TranscribeResponse struct {
	JSONPath     string
	SRTPath      string
	WordsSRTPath string
	TXTPath      string
	// Model is the model the transcriber used
	Model string `json:",omitempty"`
	// NoSpeech is true when the audio held nothing to transcribe. The transcript files
	// still exist, but are empty, so there is nothing to deliver.
	NoSpeech bool `json:",omitempty"`
}

// TranscriberBucket is where flows and the transcriber hand files to each other
const TranscriberBucket = "transcriber-temp"

// TranscriberS3Folder is the S3 folder for one workflow run's transcriber files,
// named like the run's temp folder
func TranscriberS3Folder(runID string) string {
	return S3URL(TranscriberBucket, path.Join("workflows", runID))
}

// TranscriberJobTimeoutErrorType marks a Transcribe failure because the transcriber
// stopped the job at its time limit. It is not retried
const TranscriberJobTimeoutErrorType = "TRANSCRIBER_JOB_TIMEOUT"

// Transcribe only declares the activity for workflows to schedule: the transcriber
// registers it on the transcribe queue and runs it, and no flows worker registers it.
// Workflows record it by this name, so renaming it would break replay of running
// workflows
func (ta *TranscriberActivities) Transcribe(
	_ context.Context,
	_ TranscribeParams,
) (*TranscribeResponse, error) {
	return nil, temporal.NewNonRetryableApplicationError(
		"Transcribe runs in the transcriber, not in a flows worker", "transcribe_not_here", nil)
}

type MergeTranscriptJSONParams struct {
	MergeInput      common.MergeInput
	DestinationPath paths.Path
}

type MergeTranscriptResult struct {
	Path paths.Path
}

// MergeTranscriptJSON is the activity that merges a transcript JSON
func (ua UtilActivities) MergeTranscriptJSON(
	ctx context.Context,
	input MergeTranscriptJSONParams,
) (*MergeTranscriptResult, error) {
	log := activity.GetLogger(ctx)
	activity.RecordHeartbeat(ctx, "MergeTranscriptJSON")
	log.Info("Starting MergeTranscriptJSON")

	targetFile := input.DestinationPath.Append("merged_transcription.no.json")
	mergedTranscription, err := transcribe.MergeTranscripts(input.MergeInput)
	if err != nil {
		return nil, fmt.Errorf("merging transcripts failed: %w", err)
	}

	marshalled, err := json.Marshal(mergedTranscription)
	if err != nil {
		return nil, err
	}

	_, err = ua.WriteFile(ctx, WriteFileInput{
		Path: targetFile,
		Data: marshalled,
	})
	if err != nil {
		return nil, err
	}

	log.Info("Finished MergeTranscriptJSON")

	return &MergeTranscriptResult{
		Path: targetFile,
	}, nil
}
