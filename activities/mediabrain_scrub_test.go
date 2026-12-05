package activities

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"

	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/mediabrain"
)

const scrubPreviewAsset = `{"data":{"asset":{"id":"AS-1","versions":{"nodes":[
 {"id":"v2","number":2,"renditions":[{"id":"r2","kind":"ENCODE","purpose":"preview","files":[
  {"role":"VIDEO","file":{"durationMs":120000,"width":640,"height":360,"copies":[
   {"path":"Production/preview/AS-1.mp4","status":"PRESENT","location":{"baseUri":"file:///mnt/isilon/","online":true}}]}}]}]}
]}}}}`

// scrubBrain answers AssetPreview with preview, StorageLocations with locations (the
// scrub location SL-7 on the Isilon when empty) and SetScrubSheets with set, and records
// what SetScrubSheets was sent.
type scrubBrain struct {
	preview   string
	locations string
	set       string

	sent map[string]any
}

func (b *scrubBrain) client(t *testing.T) *mediabrain.Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"jwt","token_type":"Bearer","expires_in":300}`))
	})
	mux.HandleFunc("/query", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(body.Query, "AssetPreview"):
			_, _ = w.Write([]byte(b.preview))
		case strings.Contains(body.Query, "StorageLocations"):
			if b.locations == "" {
				b.locations = scrubLocations
			}
			_, _ = w.Write([]byte(b.locations))
		case strings.Contains(body.Query, "SetScrubSheets"):
			b.sent = body.Variables
			_, _ = w.Write([]byte(b.set))
		default:
			t.Fatalf("unexpected query %s", body.Query)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return mediabrain.NewClient(brainConfig{base: srv.URL})
}

const scrubLocations = `{"data":{"storageLocations":[
 {"id":"SL-1","baseUri":"file:///mnt/isilon/","online":true},
 {"id":"SL-7","baseUri":"file:///mnt/isilon/mediabrain/scrub/","online":true}]}}`

var scrubRoot = paths.New(paths.IsilonDrive, "mediabrain/scrub")

func scrubActivities(t *testing.T, brain *scrubBrain) *MediaBrainActivities {
	return &MediaBrainActivities{Client: brain.client(t), ScrubLocationID: "SL-7"}
}

func assertNonRetryable(t *testing.T, err error, errType string) {
	t.Helper()
	require.Error(t, err)
	var appErr *temporal.ApplicationError
	require.True(t, errors.As(err, &appErr), "%v", err)
	assert.True(t, appErr.NonRetryable(), "%v", err)
	assert.Equal(t, errType, appErr.Type())
}

func TestMediaBrainScrubSource(t *testing.T) {
	a := scrubActivities(t, &scrubBrain{preview: scrubPreviewAsset})
	env := activityEnv(t)
	env.RegisterActivity(a.MediaBrainScrubSource)

	val, err := env.ExecuteActivity(a.MediaBrainScrubSource, MediaBrainScrubSourceParams{AssetID: "AS-1"})
	require.NoError(t, err)
	var result MediaBrainScrubSourceResult
	require.NoError(t, val.Get(&result))

	assert.Equal(t, "v2", result.VersionID)
	assert.Equal(t, paths.New(paths.IsilonDrive, "Production/preview/AS-1.mp4"), result.PreviewPath)
	assert.Equal(t, scrubRoot.Drive, result.ScrubRoot.Drive)
	assert.Equal(t, "mediabrain/scrub", strings.TrimSuffix(result.ScrubRoot.Path, "/"))
	assert.Equal(t, paths.IsilonDrive, result.OutputDir.Drive)
	assert.True(t, strings.HasPrefix(result.OutputDir.Path, "mediabrain/scrub/-1/AS/AS-1/"), result.OutputDir.Path)
	assert.Greater(t, len(result.OutputDir.Path), len("mediabrain/scrub/-1/AS/AS-1/"), "a folder for the run")
}

func TestMediaBrainScrubSource_Refuses(t *testing.T) {
	cases := []struct {
		name    string
		a       func(t *testing.T) *MediaBrainActivities
		assetID string
		errType string
	}{
		{"not configured", func(t *testing.T) *MediaBrainActivities {
			return &MediaBrainActivities{Client: (&scrubBrain{}).client(t)}
		}, "AS-1", "mediabrain_not_configured"},
		{"asset id with a path in it", func(t *testing.T) *MediaBrainActivities {
			return scrubActivities(t, &scrubBrain{})
		}, "../AS-1", "invalid_input"},
		{"no preview", func(t *testing.T) *MediaBrainActivities {
			return scrubActivities(t, &scrubBrain{preview: `{"data":{"asset":{"id":"AS-1","versions":{"nodes":[]}}}}`})
		}, "AS-1", "mediabrain_refused"},
		{"preview on S3", func(t *testing.T) *MediaBrainActivities {
			return scrubActivities(t, &scrubBrain{preview: strings.ReplaceAll(scrubPreviewAsset, "file:///mnt/isilon/", "s3://bucket/")})
		}, "AS-1", "invalid_preview_location"},
		{"preview outside the drives", func(t *testing.T) *MediaBrainActivities {
			return scrubActivities(t, &scrubBrain{preview: strings.ReplaceAll(scrubPreviewAsset, "file:///mnt/isilon/", "file:///srv/other/")})
		}, "AS-1", "invalid_preview_location"},
		{"scrub location unknown", func(t *testing.T) *MediaBrainActivities {
			return scrubActivities(t, &scrubBrain{preview: scrubPreviewAsset, locations: `{"data":{"storageLocations":[]}}`})
		}, "AS-1", "mediabrain_refused"},
		{"scrub location offline", func(t *testing.T) *MediaBrainActivities {
			return scrubActivities(t, &scrubBrain{preview: scrubPreviewAsset, locations: strings.ReplaceAll(scrubLocations, `"online":true}]`, `"online":false}]`)})
		}, "AS-1", "invalid_scrub_location"},
		{"scrub location on S3", func(t *testing.T) *MediaBrainActivities {
			return scrubActivities(t, &scrubBrain{preview: scrubPreviewAsset, locations: strings.ReplaceAll(scrubLocations, "file:///mnt/isilon/mediabrain/scrub/", "s3://bucket/")})
		}, "AS-1", "invalid_scrub_location"},
		{"scrub locations refused", func(t *testing.T) *MediaBrainActivities {
			return scrubActivities(t, &scrubBrain{preview: scrubPreviewAsset, locations: `{"errors":[{"message":"forbidden","extensions":{"code":"FORBIDDEN"}}],"data":null}`})
		}, "AS-1", "mediabrain_forbidden"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := c.a(t)
			env := activityEnv(t)
			env.RegisterActivity(a.MediaBrainScrubSource)
			_, err := env.ExecuteActivity(a.MediaBrainScrubSource, MediaBrainScrubSourceParams{AssetID: c.assetID})
			assertNonRetryable(t, err, c.errType)
		})
	}
}

const scrubSheetsSet = `{"data":{"setScrubSheets":[{"id":"s1","startMs":0,"intervalMs":1200,"frames":100,"columns":10,"rows":10,"tileWidth":240,"tileHeight":136}]}}`

func runScrubImport(t *testing.T, brain *scrubBrain, sheets ...paths.Path) (*ImportScrubSheetsToMediaBrainResult, error) {
	t.Helper()
	a := scrubActivities(t, brain)
	env := activityEnv(t)
	env.RegisterActivity(a.ImportScrubSheetsToMediaBrain)
	val, err := env.ExecuteActivity(a.ImportScrubSheetsToMediaBrain, ImportScrubSheetsToMediaBrainParams{VersionID: "v2", ScrubRoot: scrubRoot, Sheets: sheets})
	if err != nil {
		return nil, err
	}
	var result ImportScrubSheetsToMediaBrainResult
	require.NoError(t, val.Get(&result))
	return &result, nil
}

func TestImportScrubSheetsToMediaBrain(t *testing.T) {
	brain := &scrubBrain{set: scrubSheetsSet}
	result, err := runScrubImport(t, brain,
		scrubRoot.Append("AS-1", "run", "coarse.jpg"),
		scrubRoot.Append("AS-1", "run", "fine-0000.jpg"))
	require.NoError(t, err)

	assert.Equal(t, map[string]any{
		"versionId": "v2",
		"sheets": []any{
			map[string]any{"locationId": "SL-7", "path": "AS-1/run/coarse.jpg"},
			map[string]any{"locationId": "SL-7", "path": "AS-1/run/fine-0000.jpg"},
		},
	}, brain.sent)
	require.Len(t, result.Sheets, 1)
	assert.Equal(t, 1200, result.Sheets[0].IntervalMs)
}

func TestImportScrubSheetsToMediaBrain_OutsideRoot(t *testing.T) {
	for _, p := range []paths.Path{
		paths.New(paths.TempDrive, "mediabrain/scrub/AS-1/run/coarse.jpg"),
		paths.New(paths.IsilonDrive, "mediabrain/other/coarse.jpg"),
		paths.New(paths.IsilonDrive, "mediabrain/scrubber/coarse.jpg"),
		scrubRoot,
	} {
		brain := &scrubBrain{set: scrubSheetsSet}
		_, err := runScrubImport(t, brain, p)
		assertNonRetryable(t, err, "invalid_input")
		assert.Nil(t, brain.sent, p.Local())
	}
}

func TestImportScrubSheetsToMediaBrain_InvalidInputIsNotRetried(t *testing.T) {
	brain := &scrubBrain{set: `{"errors":[{"message":"sheets overlap","extensions":{"code":"INVALID_INPUT"}}],"data":null}`}
	_, err := runScrubImport(t, brain, scrubRoot.Append("AS-1", "run", "coarse.jpg"))
	assertNonRetryable(t, err, "mediabrain_refused")
}

func TestImportScrubSheetsToMediaBrain_ForbiddenSaysAdmin(t *testing.T) {
	brain := &scrubBrain{set: `{"errors":[{"message":"forbidden","extensions":{"code":"FORBIDDEN"}}],"data":null}`}
	_, err := runScrubImport(t, brain, scrubRoot.Append("AS-1", "run", "coarse.jpg"))
	assertNonRetryable(t, err, "mediabrain_forbidden")
	assert.Contains(t, err.Error(), "must be a Media Brain administrator")
}

// A ULID ends in random characters: two levels of two of them spread assets evenly,
// at most 1024 entries a folder. A short id is padded, so it still gets two levels.
func TestScrubShard(t *testing.T) {
	assert.Equal(t, []string{"SH", "06"}, scrubShard("AS-01M91KSR11AC9RRNJV69Q006SH"))
	assert.Equal(t, []string{"SH", "06"}, scrubShard("as-01m91ksr11ac9rrnjv69q006sh"))
	assert.Equal(t, []string{"-1", "AS"}, scrubShard("AS-1"))
	assert.Equal(t, []string{"0X", "00"}, scrubShard("X"))
}

// A location at a drive's root is that drive, and an address on no drive says which it was.
func TestLocalPath(t *testing.T) {
	root, err := localPath("file:///mnt/isilon/", "")
	require.NoError(t, err)
	assert.Equal(t, paths.New(paths.IsilonDrive, ""), root)

	scrub, err := localPath("file:///mnt/isilon/mediabrain/scrub/", "")
	require.NoError(t, err)
	assert.Equal(t, paths.New(paths.IsilonDrive, "mediabrain/scrub/"), scrub)
	assert.Equal(t, "mediabrain/scrub/SH/06/AS-1", scrub.Append("SH", "06", "AS-1").Path)

	// Two slashes make "mnt" the host, and the path /isilon/...
	_, err = localPath("file://mnt/isilon/mediabrain/scrub/", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"file://mnt/isilon/mediabrain/scrub/" is /isilon/mediabrain/scrub/`)
}
