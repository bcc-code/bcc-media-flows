package ingestworkflows

import (
	"errors"
	"fmt"
	"github.com/bcc-code/bcc-media-flows/services/vidispine/vsapi"
	"strings"
	"time"

	"github.com/bcc-code/bcc-media-flows/activities"
	vsactivity "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/languages"
	"github.com/bcc-code/bcc-media-flows/paths"
	wfutils "github.com/bcc-code/bcc-media-flows/utils/workflows"
	"go.temporal.io/sdk/workflow"
)

type ExtractAudioFromMU1MU2Input struct {
	MU1ID string
	MU2ID string
}

func ExtractAudioFromMU1MU2(ctx workflow.Context, input ExtractAudioFromMU1MU2Input) error {
	logger := workflow.GetLogger(ctx)
	logger.Info("Starting ExtractAudioFromMU1MU2 workflow")

	ctx = workflow.WithActivityOptions(ctx, wfutils.GetDefaultActivityOptions())

	// Get paths to the original files
	MU1FileFuture := wfutils.Execute(ctx, activities.Vidispine.GetFileFromVXActivity, vsactivity.GetFileFromVXParams{
		VXID: input.MU1ID,
		Tags: []vsapi.ShapeTag{vsapi.ShapeTagOriginal},
	})

	MU2FileFuture := wfutils.Execute(ctx, activities.Vidispine.GetFileFromVXActivity, vsactivity.GetFileFromVXParams{
		VXID: input.MU2ID,
		Tags: []vsapi.ShapeTag{vsapi.ShapeTagOriginal},
	})

	Mu1Result, err := MU1FileFuture.Result(ctx)
	if err != nil {
		return err
	}
	Mu2Result, err := MU2FileFuture.Result(ctx)
	if err != nil {
		return err
	}

	// Calculte TC difference between MU1 and MU2
	sampleOffset, err := wfutils.Execute(ctx, activities.Video.GetVideoOffset, activities.GetVideoOffsetInput{
		VideoPath1:      Mu1Result.FilePath,
		VideoPath2:      Mu2Result.FilePath,
		VideoFPS:        25,
		AudioSampleRate: 48000,
	}).Result(ctx)
	if err != nil {
		return err
	}

	outputPath, err := wfutils.GetWorkflowTempFolder(ctx)
	if err != nil {
		return err
	}

	baseFileName := strings.TrimSuffix(Mu1Result.FilePath.Base(), "_MU1.mxf")

	// Extract audio from MU1
	extract1Future := wfutils.Execute(ctx, activities.Audio.ExtractAudio, activities.ExtractAudioInput{
		VideoPath:       Mu1Result.FilePath,
		OutputFolder:    outputPath,
		FileNamePattern: baseFileName + "_MU1CH_%d.wav",
	})

	// Extract audio from MU2
	extract2Future := wfutils.Execute(ctx, activities.Audio.ExtractAudio, activities.ExtractAudioInput{
		VideoPath:       Mu2Result.FilePath,
		OutputFolder:    outputPath,
		FileNamePattern: baseFileName + "_MU2CH_%d.wav",
	})

	// Wait for both audio extractions to finish
	mu1Files, err := extract1Future.Result(ctx)
	if err != nil {
		return err
	}

	mu2Files, err := extract2Future.Result(ctx)
	if err != nil {
		return err
	}

	destinationPath, err := wfutils.GetWorkflowRawOutputFolder(ctx)
	if err != nil {
		return err
	}

	filesToImport := map[string]paths.Path{}
	var tasks []wfutils.Waiter

	if sampleOffset == 0 {
		return errors.New("no offset - this is extremely unlikely to happen, please check the input files - STOPPING WORKFLOW")
	}

	// Align audio from MU1 and MU2.
	//
	// Channels with no language mapping are skipped before any work is scheduled:
	// they would all land under an empty language key and get imported as one
	// nameless audio item related to the video.

	keys, err := wfutils.GetMapKeysSafely(ctx, mu2Files.AudioFiles)
	if err != nil {
		return err
	}

	for _, key := range keys {
		file := mu2Files.AudioFiles[key]
		lang, ok := languages.LanguagesByMU2[key]
		if !ok {
			logger.Info("Skipping unmapped MU2 audio channel", "channel", key, "file", file)
			continue
		}

		outputFile := destinationPath.Append(file.Base())
		var f wfutils.Waiter
		if sampleOffset < 0 {
			f = wfutils.Execute(ctx, activities.Audio.TrimFile, activities.TrimInput{
				Input:  file,
				Output: outputFile,
				Start:  float64(-sampleOffset) / float64(48000),
			})
		} else {
			f = wfutils.Execute(ctx, activities.Audio.PrependSilence, activities.PrependSilenceInput{
				FilePath:   file,
				Output:     outputFile,
				SampleRate: 48000,
				Samples:    sampleOffset,
			})
		}

		tasks = append(tasks, f)
		filesToImport[lang.ISO6391] = outputFile
	}

	audioKeys, err := wfutils.GetMapKeysSafely(ctx, mu1Files.AudioFiles)
	if err != nil {
		return err
	}

	// We do not touch MU1 audio files
	for _, i := range audioKeys {
		file := mu1Files.AudioFiles[i]
		lang, ok := languages.LanguagesByMU1[i]
		if !ok {
			logger.Info("Skipping unmapped MU1 audio channel", "channel", i, "file", file)
			continue
		}

		destinationFile := destinationPath.Append(file.Base())
		f := wfutils.Execute(ctx, activities.Util.CopyFile, activities.MoveFileInput{
			Source:      file,
			Destination: destinationFile,
		})
		tasks = append(tasks, f)
		filesToImport[lang.ISO6391] = destinationFile
	}

	var errs []error
	for _, t := range tasks {
		err = t.Wait(ctx)
		if err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors while aligning audio: %w", errors.Join(errs...))
	}

	// Import to MB
	err = RelateAudioToVideo(ctx, RelateAudioToVideoParams{
		VideoVXID:    input.MU1ID,
		AudioList:    filesToImport,
		PreviewDelay: 1 * time.Second,
	})

	return err
}
