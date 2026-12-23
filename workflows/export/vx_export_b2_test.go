package export

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/bcc-code/bcc-media-flows/activities"
	avidispine "github.com/bcc-code/bcc-media-flows/activities/vidispine"
	"github.com/bcc-code/bcc-media-flows/common"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/b2delivery"
	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
	"github.com/bcc-code/bcc-media-flows/services/vidispine"
	"github.com/bcc-code/bcc-media-flows/utils"
	"github.com/bcc-code/bcc-media-platform/backend/asset"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

type b2Recorder struct {
	steps   []string
	hls     activities.PackageHLSInput
	pkg     b2delivery.Package
	uploads []activities.RcloneCopyDirInput
	event   map[string]any
}

func setupB2Env(t *testing.T, packageErr error) (*testsuite.TestWorkflowEnvironment, *b2Recorder) {
	return setupB2EnvWithVideo(t, packageErr, &common.VideoResult{OutputPath: testPath("video.mp4")})
}

func setupB2EnvWithVideo(t *testing.T, packageErr error, video *common.VideoResult) (*testsuite.TestWorkflowEnvironment, *b2Recorder) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	rec := &b2Recorder{}

	env.OnActivity(activities.Video.TranscodeToVideoH264, mock.Anything, mock.Anything).Return(video, nil)
	env.OnActivity(activities.Util.CreateFolder, mock.Anything, mock.Anything).Return(nil, nil)
	env.OnActivity(activities.Util.CopyFile, mock.Anything, mock.Anything).Return(nil, nil)

	env.OnActivity(activities.Video.PackageHLS, mock.Anything, mock.Anything).Return(
		func(_ context.Context, in activities.PackageHLSInput) (*activities.PackageHLSResult, error) {
			rec.steps = append(rec.steps, "package")
			rec.hls = in
			if packageErr != nil {
				return nil, packageErr
			}
			return &activities.PackageHLSResult{
				Master:         "cmaf/index.m3u8",
				AudioLanguages: in.Renditions[0].AudioLanguages,
			}, nil
		})
	env.OnActivity(activities.Util.WriteFile, mock.Anything, mock.MatchedBy(func(in activities.WriteFileInput) bool {
		return in.Path.Base() == b2delivery.FileName
	})).Return(func(_ context.Context, in activities.WriteFileInput) (any, error) {
		rec.steps = append(rec.steps, "json")
		return nil, json.Unmarshal(in.Data, &rec.pkg)
	})
	env.OnActivity(activities.Util.RcloneCopyDir, mock.Anything, mock.Anything).Return(
		func(_ context.Context, in activities.RcloneCopyDirInput) (int, error) {
			rec.steps = append(rec.steps, "upload")
			rec.uploads = append(rec.uploads, in)
			return len(rec.uploads), nil
		})
	env.OnActivity(activities.Util.RcloneWaitForJob, mock.Anything, mock.Anything).Return(true, nil)
	env.OnActivity(activities.Util.PubsubPublish, mock.Anything, mock.Anything).Return(
		func(_ context.Context, data any) (any, error) {
			rec.steps = append(rec.steps, "event")
			b, err := json.Marshal(data)
			if err != nil {
				return nil, err
			}
			return nil, json.Unmarshal(b, &rec.event)
		})
	// Last: its catch-all WriteFile mock would otherwise win over the one above.
	(&VODExportTestSuite{}).mockSupportingActivities(env)
	return env, rec
}

func TestVXExportToB2(t *testing.T) {
	env, rec := setupB2Env(t, nil)
	params := vodTestParams()
	params.Upload = true
	params.ExportDestination = AssetExportDestinationB2

	env.ExecuteWorkflow(VXExportToVOD, params)
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())

	// Media first, the package JSON second, then the event. An S3 ingest copy would
	// call RcloneCopyFile, which is not mocked and would fail the workflow.
	require.Equal(t, []string{"package", "json", "upload", "upload", "event"}, rec.steps)
	require.True(t, strings.HasSuffix(rec.uploads[0].Source, "/package"), rec.uploads[0].Source)
	require.True(t, strings.HasSuffix(rec.uploads[1].Source, "/package-meta"), rec.uploads[1].Source)
	require.Equal(t, rec.uploads[0].Destination, rec.uploads[1].Destination)

	folder, ok := strings.CutPrefix(rec.uploads[0].Destination, b2delivery.Remote+"/")
	require.True(t, ok)
	require.NoError(t, b2delivery.CheckPath(folder))
	require.Equal(t, "TEST_EXPORT-test-run", folder, "the folder must not change when the workflow is retried")

	require.Equal(t, b2delivery.EventType, rec.event["type"])
	require.Equal(t, map[string]any{"jsonMetaPath": folder + "/package.json"}, rec.event["data"])

	require.Equal(t, "VX-1", rec.pkg.ID)
	require.Equal(t, "00:01:00:00", rec.pkg.Duration)
	require.Len(t, rec.pkg.Streams, 1)
	require.Equal(t, "cmaf/index.m3u8", rec.pkg.Streams[0].Path)
	require.Len(t, rec.pkg.Files, 1)
	require.Equal(t, "mux/muxed.mp4", rec.pkg.Files[0].Path)
	require.Equal(t, "no", rec.pkg.Files[0].AudioLanguage)
}

func TestVXExportToB2_PackagingFails_NothingDelivered(t *testing.T) {
	env, rec := setupB2Env(t, errors.New("packager exited with code 1"))
	params := vodTestParams()
	params.Upload = true
	params.ExportDestination = AssetExportDestinationB2

	env.ExecuteWorkflow(VXExportToVOD, params)
	require.True(t, env.IsWorkflowCompleted())
	require.ErrorContains(t, env.GetWorkflowError(), "packager exited with code 1")
	require.Empty(t, rec.uploads)
	require.Nil(t, rec.event)
}

func b2TestParams() VXExportChildWorkflowParams {
	params := vodTestParams()
	params.Upload = true
	params.ExportDestination = AssetExportDestinationB2
	return params
}

func TestVXExportToB2_Chapters(t *testing.T) {
	for name, tc := range map[string]struct {
		chapters []asset.TimedMetadata
		file     string
		fails    bool
	}{
		"none":          {nil, "", false},
		"in range":      {[]asset.TimedMetadata{{ContentType: "song", Timestamp: 10}}, "chapters.json", false},
		"after the end": {[]asset.TimedMetadata{{ContentType: "song", Timestamp: 3600}}, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			env, rec := setupB2Env(t, nil)
			env.OnActivity(activities.Platform.GetTimedMetadataChaptersActivity, mock.Anything, mock.Anything).Return(tc.chapters, nil)
			params := b2TestParams()
			params.ParentParams.WithChapters = true
			env.ExecuteWorkflow(VXExportToVOD, params)
			if tc.fails {
				requireNonRetryable(t, env.GetWorkflowError())
				require.Empty(t, rec.steps)
				return
			}
			require.NoError(t, env.GetWorkflowError())
			require.Equal(t, tc.file, rec.pkg.ChaptersFile)
		})
	}
}

func requireNonRetryable(t *testing.T, err error) {
	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.True(t, appErr.NonRetryable(), err.Error())
}

func TestVXExportToB2_AISubtitles(t *testing.T) {
	for name, tc := range map[string]struct {
		subs map[string]paths.Path
		want map[string]paths.Path
	}{
		"only AI":        {map[string]paths.Path{"und": testPath("ai.srt")}, map[string]paths.Path{"no": testPath("ai.srt")}},
		"proper one too": {map[string]paths.Path{"und": testPath("ai.srt"), "nor": testPath("nor.srt")}, map[string]paths.Path{"no": testPath("nor.srt")}},
	} {
		t.Run(name, func(t *testing.T) {
			env, rec := setupB2Env(t, nil)
			params := b2TestParams()
			params.ParentParams.SubsAllowAI = true
			params.ExportData.TranscribedLanguage = "nor"
			params.MergeResult.SubtitleFiles = tc.subs
			env.ExecuteWorkflow(VXExportToVOD, params)
			require.NoError(t, env.GetWorkflowError())
			require.Equal(t, tc.want, rec.hls.Subtitles)
		})
	}
}

// Nine languages do not fit in one rendition, and the ninth must not just go missing.
func TestVXExportToB2_NoRoomForAudio(t *testing.T) {
	env, rec := setupB2Env(t, nil)
	params := b2TestParams()
	params.ParentParams.Resolutions = params.ParentParams.Resolutions[:1]
	params.MergeResult.AudioFiles = map[string]paths.Path{}
	for _, l := range []string{"nor", "deu", "nld", "eng", "fra", "spa", "fin", "rus", "por"} {
		params.MergeResult.AudioFiles[l] = testPath(l + ".wav")
	}
	env.ExecuteWorkflow(VXExportToVOD, params)
	requireNonRetryable(t, env.GetWorkflowError())
	require.Empty(t, rec.steps)
}

// Exports that run next to each other must not share a temp folder.
func TestVXExport_DestinationFolders(t *testing.T) {
	for _, destinations := range [][]string{{"isilon"}, {"isilon", "b2"}, {"vod", "b2"}, {"vod", "isilon", "b2"}} {
		t.Run(strings.Join(destinations, "+"), func(t *testing.T) {
			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			env.RegisterWorkflow(MergeExportData)
			env.RegisterWorkflow(VXExportToVOD)
			(&VODExportTestSuite{}).mockSupportingActivities(env)
			env.OnActivity(activities.Util.CreateFolder, mock.Anything, mock.Anything).Return(nil, nil)
			env.OnActivity(avidispine.Vidispine.GetExportDataActivity, mock.Anything, mock.Anything).Return(&vidispine.ExportData{
				SafeTitle: "test", Clips: []*vidispine.Clip{{VideoFile: "/mnt/isilon/a.mxf"}},
			}, nil)
			env.OnActivity(activities.Audio.AnalyzeFile, mock.Anything, mock.Anything).Return(&ffmpeg.StreamInfo{HasVideo: true}, nil)
			env.OnWorkflow(MergeExportData, mock.Anything, mock.Anything).Return(&MergeExportDataResult{}, nil)

			temp := map[string]string{}
			env.OnWorkflow(VXExportToVOD, mock.Anything, mock.Anything).Return(
				func(_ workflow.Context, p VXExportChildWorkflowParams) (*VXExportResult, error) {
					temp[p.ExportDestination.Value] = p.TempDir.Path
					return &VXExportResult{}, nil
				})
			env.ExecuteWorkflow(VXExport, VXExportParams{VXID: "VX-1", Destinations: destinations, Resolutions: []utils.Resolution{{Width: 960, Height: 540}}})
			require.NoError(t, env.GetWorkflowError())

			seen := map[string]bool{}
			for dest, dir := range temp {
				require.False(t, seen[dir], "%s shares %s", dest, dir)
				seen[dir] = true
				require.Equal(t, dest == "b2", strings.HasSuffix(dir, "/b2"), "%s: %s", dest, dir)
			}
			if destinations[0] == "vod" {
				require.NotContains(t, temp, "isilon")
			} else {
				require.Contains(t, temp, "isilon")
			}
		})
	}
}

// A 4:3 source does not fill the requested 16:9.
func TestVXExportToB2_AnnouncesTheEncodedResolution(t *testing.T) {
	for name, tc := range map[string]struct {
		encoded utils.Resolution
		want    string
	}{
		"encoded":    {utils.Resolution{Width: 720, Height: 540}, "720x540"},
		"old worker": {utils.Resolution{}, "960x540"},
	} {
		t.Run(name, func(t *testing.T) {
			env, rec := setupB2EnvWithVideo(t, nil, &common.VideoResult{OutputPath: testPath("video.mp4"), Resolution: tc.encoded})
			env.ExecuteWorkflow(VXExportToVOD, b2TestParams())
			require.NoError(t, env.GetWorkflowError())
			require.Len(t, rec.pkg.Files, 1)
			require.Equal(t, tc.want, rec.pkg.Files[0].Resolution)
		})
	}
}
