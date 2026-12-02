package miscworkflows

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/bcc-code/bcc-media-flows/activities"
	vsactivity "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/rclone"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"go.temporal.io/sdk/testsuite"
)

type TranscribeVXTestSuite struct {
	suite.Suite
	testsuite.WorkflowTestSuite
}

// The audio goes up to the run's S3 folder, and the transcripts come from there
// straight to aux, where Vidispine imports them
func (s *TranscribeVXTestSuite) Test_TranscribesViaS3AndImportsFromAux() {
	env := s.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(ImportSidecarSubtitle)

	audio := paths.MustParse("/mnt/temp/workflows/run/audio.wav")

	env.OnActivity(activities.Vidispine.GetFileFromVXActivity, mock.Anything, mock.Anything).
		Return(&vsactivity.GetFileFromVXResult{FilePath: paths.MustParse("/mnt/isilon/lowres.mp4")}, nil)
	env.OnActivity(activities.Util.CreateFolder, mock.Anything, mock.Anything).Return(nil, nil)
	env.OnActivity(activities.Audio.PrepareForTranscription, mock.Anything, mock.Anything).
		Return(&activities.PrepareTranscriptionResult{OutputPath: &audio, HasAudio: true}, nil)
	s3Copies := mockS3Copies(env)

	var transcribeInput activities.TranscribeParams
	env.OnActivity(activities.Transcriber.Transcribe, mock.Anything, mock.MatchedBy(func(input activities.TranscribeParams) bool {
		transcribeInput = input
		return true
	})).Return(func(_ context.Context, input activities.TranscribeParams) (*activities.TranscribeResponse, error) {
		out := input.DestinationPath
		return &activities.TranscribeResponse{
			JSONPath:     out + "/audio.json",
			SRTPath:      out + "/audio.srt",
			WordsSRTPath: out + "/audio.words.srt",
			TXTPath:      out + "/audio.txt",
		}, nil
	})

	var mu sync.Mutex
	var imported []paths.Path
	env.OnActivity(activities.Vidispine.ImportFileAsShapeActivity, mock.Anything, mock.Anything).
		Return(func(_ context.Context, input vsactivity.ImportFileAsShapeParams) (*vsactivity.ImportFileResult, error) {
			mu.Lock()
			defer mu.Unlock()
			imported = append(imported, input.FilePath)
			return &vsactivity.ImportFileResult{JobID: "VX-JOB-1"}, nil
		})
	env.OnActivity(activities.Vidispine.JobCompleteOrErr, mock.Anything, mock.Anything).Return(true, nil)

	var sidecar vsactivity.ImportSubtitleAsSidecarParams
	env.OnActivity(activities.Vidispine.ImportFileAsSidecarActivity, mock.Anything, mock.MatchedBy(
		func(input vsactivity.ImportSubtitleAsSidecarParams) bool {
			sidecar = input
			return true
		},
	)).Return(&vsactivity.ImportFileAsSidecarResult{}, nil)

	var readPath paths.Path
	env.OnActivity(activities.Util.ReadFile, mock.Anything, mock.MatchedBy(func(input activities.FileInput) bool {
		readPath = input.Path
		return true
	})).Return([]byte("transcript"), nil)
	env.OnActivity(activities.Vidispine.SetVXMetadataFieldActivity, mock.Anything, mock.Anything).
		Return(&vsactivity.SetVXMetadataFieldResult{}, nil)

	env.ExecuteWorkflow(TranscribeVX, TranscribeVXInput{Language: "no", VXID: "VX-1"})

	s.Require().True(env.IsWorkflowCompleted())
	s.Require().NoError(env.GetWorkflowError())

	s3Folder := transcribeInput.DestinationPath
	s.True(strings.HasPrefix(s3Folder, "s3://transcriber-temp/workflows/"), "transcribed to %s", s3Folder)
	s.Equal(s3Folder+"/audio.wav", transcribeInput.File)

	isAux := func(p paths.Path) bool {
		return p.Drive == paths.IsilonDrive && strings.HasPrefix(p.Path, "Production/aux/")
	}

	s.Require().Len(*s3Copies, 4)
	s.Equal(activities.S3CopyFileInput{Source: audio.Rclone(), Destination: s3Folder + "/audio.wav", Priority: rclone.PriorityNormal}, (*s3Copies)[0])
	var copiedNames []string
	for _, c := range (*s3Copies)[1:] {
		s.True(strings.HasPrefix(c.Source, s3Folder+"/"), "copied from %s", c.Source)
		dest := paths.MustParse(c.Destination)
		s.True(isAux(dest), "copied to %s", c.Destination)
		copiedNames = append(copiedNames, dest.Base())
	}
	s.Equal([]string{"audio.json", "audio.srt", "audio.txt"}, copiedNames)

	s.Require().Len(imported, 2)
	for _, p := range imported {
		s.True(isAux(p), "imported %s", p.Path)
	}
	s.True(isAux(sidecar.FilePath), "sidecar %s", sidecar.FilePath.Path)
	s.True(isAux(readPath), "read %s", readPath.Path)
	s.Equal("audio.txt", readPath.Base())
}

// With Media Brain as destination the SRT and JSON come from S3 to temp for the
// import, and nothing goes to aux or into Mediabanken.
func (s *TranscribeVXTestSuite) Test_MediaBrainDestinationSkipsMediabanken() {
	env := s.NewTestWorkflowEnvironment()

	audio := paths.MustParse("/mnt/temp/workflows/run/audio.wav")

	env.OnActivity(activities.Vidispine.GetFileFromVXActivity, mock.Anything, mock.Anything).
		Return(&vsactivity.GetFileFromVXResult{FilePath: paths.MustParse("/mnt/isilon/lowres.mp4")}, nil)
	env.OnActivity(activities.Util.CreateFolder, mock.Anything, mock.Anything).Return(nil, nil)
	env.OnActivity(activities.Audio.PrepareForTranscription, mock.Anything, mock.Anything).
		Return(&activities.PrepareTranscriptionResult{OutputPath: &audio, HasAudio: true}, nil)
	s3Copies := mockS3Copies(env)
	var requestedModel string
	env.OnActivity(activities.Transcriber.Transcribe, mock.Anything, mock.Anything).
		Return(func(_ context.Context, input activities.TranscribeParams) (*activities.TranscribeResponse, error) {
			requestedModel = input.Model
			out := input.DestinationPath
			return &activities.TranscribeResponse{
				JSONPath:     out + "/audio.json",
				SRTPath:      out + "/audio.srt",
				WordsSRTPath: out + "/audio.words.srt",
				TXTPath:      out + "/audio.txt",
				Model:        "nb-whisper-large-v3",
			}, nil
		})

	var brainInput activities.ImportTranscriptToMediaBrainParams
	env.OnActivity(activities.MediaBrain.ImportTranscriptToMediaBrain, mock.Anything, mock.MatchedBy(
		func(input activities.ImportTranscriptToMediaBrainParams) bool {
			brainInput = input
			return true
		},
	)).Return(&activities.ImportTranscriptToMediaBrainResult{AssetID: "a1", TrackID: "t1", Revision: 1}, nil).Once()

	env.OnActivity(activities.Vidispine.ImportFileAsShapeActivity, mock.Anything, mock.Anything).Return(nil, nil).Never()
	env.OnActivity(activities.Vidispine.SetVXMetadataFieldActivity, mock.Anything, mock.Anything).Return(nil, nil).Never()

	env.ExecuteWorkflow(TranscribeVX, TranscribeVXInput{Language: "no", VXID: "VX-1", Destination: TranscriptionDestinationMediaBrain, Model: "nb-whisper-large"})

	s.Require().True(env.IsWorkflowCompleted())
	s.Require().NoError(env.GetWorkflowError())
	env.AssertExpectations(s.T())

	s.Equal("VX-1", brainInput.VXID)
	s.Equal("no", brainInput.Language)
	s.Equal(paths.TempDrive, brainInput.SRTPath.Drive)
	s.Equal("audio.srt", brainInput.SRTPath.Base())
	s.Require().NotNil(brainInput.JSONPath)
	s.Equal("audio.json", brainInput.JSONPath.Base())
	s.Equal("nb-whisper-large", requestedModel)
	// Upload, then the SRT and JSON to temp for the import to read
	s.Len(*s3Copies, 3)
	// Brain gets the model the transcriber reported, not the one asked for.
	s.Equal("nb-whisper-large-v3", brainInput.Model)
}

// Audio without speech is a finished transcription with nothing to deliver: the
// workflow succeeds and the empty files reach neither Mediabanken nor Media Brain.
func (s *TranscribeVXTestSuite) Test_NoSpeechSucceedsWithoutImporting() {
	for _, destination := range []TranscriptionDestination{{}, TranscriptionDestinationMediaBrain} {
		s.Run(destination.String(), func() {
			env := s.NewTestWorkflowEnvironment()

			audio := paths.MustParse("/mnt/temp/workflows/run/audio.wav")

			env.OnActivity(activities.Vidispine.GetFileFromVXActivity, mock.Anything, mock.Anything).
				Return(&vsactivity.GetFileFromVXResult{FilePath: paths.MustParse("/mnt/isilon/lowres.mp4")}, nil)
			env.OnActivity(activities.Util.CreateFolder, mock.Anything, mock.Anything).Return(nil, nil)
			env.OnActivity(activities.Audio.PrepareForTranscription, mock.Anything, mock.Anything).
				Return(&activities.PrepareTranscriptionResult{OutputPath: &audio, HasAudio: true}, nil)
			s3Copies := mockS3Copies(env)
			env.OnActivity(activities.Transcriber.Transcribe, mock.Anything, mock.Anything).
				Return(func(_ context.Context, input activities.TranscribeParams) (*activities.TranscribeResponse, error) {
					out := input.DestinationPath
					return &activities.TranscribeResponse{
						JSONPath:     out + "/audio.json",
						SRTPath:      out + "/audio.srt",
						WordsSRTPath: out + "/audio.words.srt",
						TXTPath:      out + "/audio.txt",
						NoSpeech:     true,
					}, nil
				})

			env.OnActivity(activities.MediaBrain.ImportTranscriptToMediaBrain, mock.Anything, mock.Anything).Return(nil, nil).Never()
			env.OnActivity(activities.Vidispine.ImportFileAsShapeActivity, mock.Anything, mock.Anything).Return(nil, nil).Never()
			env.OnActivity(activities.Vidispine.SetVXMetadataFieldActivity, mock.Anything, mock.Anything).Return(nil, nil).Never()

			env.ExecuteWorkflow(TranscribeVX, TranscribeVXInput{Language: "no", VXID: "VX-1", Destination: destination})

			s.Require().True(env.IsWorkflowCompleted())
			s.Require().NoError(env.GetWorkflowError())
			env.AssertExpectations(s.T())
			// Only the upload: empty transcripts aren't downloaded
			s.Len(*s3Copies, 1)
		})
	}
}

// mockS3Copies records every S3CopyFile and lets its rclone job succeed
func mockS3Copies(env *testsuite.TestWorkflowEnvironment) *[]activities.S3CopyFileInput {
	var mu sync.Mutex
	copies := &[]activities.S3CopyFileInput{}
	env.OnActivity(activities.Util.S3CopyFile, mock.Anything, mock.Anything).
		Return(func(_ context.Context, input activities.S3CopyFileInput) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			*copies = append(*copies, input)
			return len(*copies), nil
		})
	env.OnActivity(activities.Util.RcloneWaitForJob, mock.Anything, mock.Anything).Return(true, nil)
	return copies
}

func TestTranscribeVXTestSuite(t *testing.T) {
	suite.Run(t, new(TranscribeVXTestSuite))
}

// Destination is optional: inputs without it, with null or with "" must decode
// to the zero value, which delivers to Mediabanken as before.
func TestTranscribeVXInput_DestinationIsOptional(t *testing.T) {
	for _, raw := range []string{
		`{"Language":"no","VXID":"VX-1"}`,
		`{"Language":"no","VXID":"VX-1","Destination":null}`,
		`{"Language":"no","VXID":"VX-1","Destination":""}`,
	} {
		var input TranscribeVXInput
		require.NoError(t, json.Unmarshal([]byte(raw), &input), raw)
		assert.Equal(t, TranscriptionDestination{}, input.Destination, raw)
		assert.False(t, input.Destination.IsMediaBrain(), raw)
	}

	// The zero value is left out, so the input looks as it did before the field.
	b, err := json.Marshal(TranscribeVXInput{Language: "no", VXID: "VX-1"})
	require.NoError(t, err)
	assert.NotContains(t, string(b), "Destination")
	assert.NotContains(t, string(b), "Model")
}

func TestTranscribeVXInput_DestinationRoundTrip(t *testing.T) {
	b, err := json.Marshal(TranscribeVXInput{VXID: "VX-1", Destination: TranscriptionDestinationMediaBrain})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"Destination":"mediabrain"`)

	var input TranscribeVXInput
	require.NoError(t, json.Unmarshal(b, &input))
	assert.True(t, input.Destination.IsMediaBrain())

	err = json.Unmarshal([]byte(`{"Destination":"dropbox"}`), &input)
	assert.ErrorIs(t, err, ErrUnknownTranscriptionDestination)
}

func TestParseTranscriptionDestination(t *testing.T) {
	d, err := ParseTranscriptionDestination("")
	require.NoError(t, err)
	assert.Equal(t, TranscriptionDestination{}, d)

	d, err = ParseTranscriptionDestination("mediabrain")
	require.NoError(t, err)
	assert.Equal(t, TranscriptionDestinationMediaBrain, d)

	_, err = ParseTranscriptionDestination("bogus")
	assert.ErrorIs(t, err, ErrUnknownTranscriptionDestination)
}
