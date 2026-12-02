package miscworkflows

import (
	"github.com/bcc-code/bcc-media-flows/paths"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/common"

	"go.temporal.io/sdk/workflow"
)

// TranscribeFileInput is the input to the TranscribeFile
type TranscribeFileInput struct {
	Language        string
	File            string
	DestinationPath string
}

// TranscribeFile is the workflow that transcribes a video
func TranscribeFile(
	ctx workflow.Context,
	params TranscribeFileInput,
) error {
	logger := workflow.GetLogger(ctx)
	logger.Info("Starting TranscribeFile")

	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())

	tempFolder, err := wfutils.GetWorkflowTempFolder(ctx)
	if err != nil {
		return err
	}

	file := paths.MustParse(params.File)
	destination := paths.MustParse(params.DestinationPath)

	prepareResult, err := wfutils.Execute(ctx, activities.Audio.PrepareForTranscription, common.AudioInput{
		Path:            file,
		DestinationPath: tempFolder,
	}).Result(ctx)
	if err != nil {
		return err
	}

	if !prepareResult.HasAudio {
		return nil
	}

	transcribeOutput, err := transcribe(ctx, *prepareResult.OutputPath, params.Language, "")
	if err != nil {
		return err
	}
	if transcribeOutput.NoSpeech {
		logger.Info("No speech found, nothing to deliver")
		return nil
	}

	for _, url := range []string{transcribeOutput.JSONPath, transcribeOutput.SRTPath, transcribeOutput.TXTPath} {
		if _, err := copyFromS3(ctx, url, destination); err != nil {
			return err
		}
	}
	return nil
}
