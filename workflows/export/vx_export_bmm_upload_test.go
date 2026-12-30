package export

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/vidispine"
	"github.com/bcc-code/bcc-media-platform/backend/asset"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
)

type bmmUploads struct {
	destinations []string
	imports      []activities.TriggerBMMImportInput
}

// runBMMUpload runs an export without audio. The first b2Failures rclone jobs to B2 fail.
func runBMMUpload(t *testing.T, destination AssetExportDestination, b2Failures int) (*testsuite.TestWorkflowEnvironment, *bmmUploads) {
	t.Helper()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	rec := &bmmUploads{}

	env.OnActivity(activities.Util.SendTelegramMessage, mock.Anything, mock.Anything).Maybe().Return(nil, nil)
	env.OnActivity(activities.Util.CreateFolder, mock.Anything, mock.Anything).Return(nil, nil)
	env.OnActivity(activities.Platform.GetTimedMetadataChaptersActivity, mock.Anything, mock.Anything).
		Return([]asset.TimedMetadata{}, nil)
	env.OnActivity(activities.Util.WriteFile, mock.Anything, mock.Anything).Return(nil, nil)
	env.OnActivity(activities.Util.RcloneCopyDir, mock.Anything, mock.Anything).
		Return(func(_ context.Context, in activities.RcloneCopyDirInput) (int, error) {
			rec.destinations = append(rec.destinations, in.Destination)
			return len(rec.destinations), nil
		})
	env.OnActivity(activities.Util.RcloneWaitForJob, mock.Anything, mock.Anything).
		Return(func(_ context.Context, in activities.RcloneWaitForJobInput) (bool, error) {
			if strings.HasPrefix(rec.destinations[in.JobID-1], "bmm-b2:") && b2Failures > 0 {
				b2Failures--
				return false, activities.JobFailedErr(errors.New("b2 is down"))
			}
			return true, nil
		})
	env.OnActivity(activities.Util.TriggerBMMImport, mock.Anything, mock.Anything).Maybe().
		Return(func(_ context.Context, in activities.TriggerBMMImportInput) (any, error) {
			rec.imports = append(rec.imports, in)
			return nil, nil
		})

	env.ExecuteWorkflow(VXExportToBMM, VXExportChildWorkflowParams{
		ParentParams:      VXExportParams{VXID: "VX-1"},
		ExportData:        vidispine.ExportData{Title: "Title", SafeTitle: "Title"},
		ExportDestination: destination,
		TempDir:           paths.MustParse("/mnt/temp/workflows"),
		OutputDir:         paths.MustParse("/mnt/temp/workflows/output"),
	})
	require.True(t, env.IsWorkflowCompleted())

	return env, rec
}

func TestBMMUpload_GoesToS3AndB2(t *testing.T) {
	for _, tc := range []struct {
		destination AssetExportDestination
		buckets     []string
	}{
		{AssetExportDestinationBMM, []string{"bmms3:/prod-bmm-mediabanken/", "bmm-b2:bmm-delivery-prod/"}},
		{AssetExportDestinationBMMIntegration, []string{"bmms3:/int-bmm-mediabanken/", "bmm-b2:bmm-delivery-int/"}},
	} {
		t.Run(tc.destination.Value, func(t *testing.T) {
			env, rec := runBMMUpload(t, tc.destination, 0)
			require.NoError(t, env.GetWorkflowError())

			require.Len(t, rec.imports, 1)
			folder := rec.imports[0].IngestFolder
			require.True(t, strings.HasPrefix(folder, "Title_"), folder)
			require.Equal(t, []string{tc.buckets[0] + folder, tc.buckets[1] + folder}, rec.destinations)
		})
	}
}

func TestBMMUpload_RetriesOnlyTheFailedUpload(t *testing.T) {
	env, rec := runBMMUpload(t, AssetExportDestinationBMM, 1)
	require.NoError(t, env.GetWorkflowError())

	require.Len(t, rec.destinations, 3)
	require.True(t, strings.HasPrefix(rec.destinations[0], "bmms3:"))
	require.True(t, strings.HasPrefix(rec.destinations[1], "bmm-b2:"))
	require.Equal(t, rec.destinations[1], rec.destinations[2])
	require.Len(t, rec.imports, 1)
}

func TestBMMUpload_B2FailureFailsTheExport(t *testing.T) {
	env, rec := runBMMUpload(t, AssetExportDestinationBMM, bmmUploadAttempts)

	err := env.GetWorkflowError()
	require.ErrorContains(t, err, "bmm-b2:bmm-delivery-prod/")
	require.ErrorContains(t, err, "b2 is down")
	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.True(t, appErr.NonRetryable(), "a retry would encode everything again")

	require.Len(t, rec.destinations, 1+bmmUploadAttempts)
	require.Empty(t, rec.imports, "BMM must not import a partial delivery")
}
