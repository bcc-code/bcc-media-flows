package mediabrain

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// previewAsset has three versions, listed out of order: 1 and 3 have previews, 2 only
// a master. Version 3's preview has a missing copy, then an offline one, then a good one.
const previewAsset = `{"data":{"asset":{"id":"AS-1","versions":{"nodes":[
 {"id":"v3","number":3,"renditions":[
   {"id":"r3m","kind":"MASTER","purpose":null,"files":[{"role":"VIDEO","file":{"durationMs":9,"width":1920,"height":1080,"copies":[{"path":"master.mxf","status":"PRESENT","location":{"baseUri":"file:///mnt/isilon/","online":true}}]}}]},
   {"id":"r3p","kind":"ENCODE","purpose":"preview","files":[
     {"role":"AUDIO","file":{"durationMs":120000,"width":null,"height":null,"copies":[{"path":"a.mp3","status":"PRESENT","location":{"baseUri":"file:///mnt/isilon/","online":true}}]}},
     {"role":"VIDEO","file":{"durationMs":120000,"width":640,"height":360,"copies":[
       {"path":"gone.mp4","status":"MISSING","location":{"baseUri":"file:///mnt/isilon/","online":true}},
       {"path":"lto.mp4","status":"PRESENT","location":{"baseUri":"file:///mnt/lto/","online":false}},
       {"path":"Production/lowres/v3.mp4","status":"PRESENT","location":{"baseUri":"file:///mnt/isilon/","online":true}}
     ]}}]}]},
 {"id":"v1","number":1,"renditions":[
   {"id":"r1p","kind":"ENCODE","purpose":"preview","files":[{"role":"VIDEO","file":{"durationMs":60000,"width":640,"height":360,"copies":[{"path":"v1.mp4","status":"PRESENT","location":{"baseUri":"file:///mnt/isilon/","online":true}}]}}]}]},
 {"id":"v2","number":2,"renditions":[
   {"id":"r2m","kind":"MASTER","purpose":null,"files":[]}]}
]}}}}`

func TestAssetPreview_LatestVersionWithAPreview(t *testing.T) {
	c, rec := server(t, func(w http.ResponseWriter) { _, _ = w.Write([]byte(previewAsset)) })

	preview, err := c.AssetPreview(context.Background(), "AS-1")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"id": "AS-1"}, rec.variables)
	assert.Contains(t, rec.query, "AssetPreview")
	assert.Equal(t, &Preview{
		VersionID:  "v3",
		BaseURI:    "file:///mnt/isilon/",
		Path:       "Production/lowres/v3.mp4",
		DurationMs: 120000,
		Width:      640,
		Height:     360,
	}, preview)
}

func TestAssetPreview_SkipsVersionsWithoutPreview(t *testing.T) {
	c, _ := server(t, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"data":{"asset":{"id":"AS-1","versions":{"nodes":[
		 {"id":"v1","number":1,"renditions":[{"id":"r1","kind":"ENCODE","purpose":"preview","files":[{"role":"VIDEO","file":{"durationMs":1,"width":2,"height":2,"copies":[{"path":"v1.mp4","status":"PRESENT","location":{"baseUri":"file:///b/","online":true}}]}}]}]},
		 {"id":"v2","number":2,"renditions":[{"id":"r2","kind":"ENCODE","purpose":"web","files":[{"role":"VIDEO","file":{"durationMs":1,"width":2,"height":2,"copies":[]}}]}]}
		]}}}}`))
	})
	preview, err := c.AssetPreview(context.Background(), "AS-1")
	require.NoError(t, err)
	assert.Equal(t, "v1", preview.VersionID)
}

func TestAssetPreview_Errors(t *testing.T) {
	c, _ := server(t, func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"data":{"asset":null}}`)) })
	_, err := c.AssetPreview(context.Background(), "AS-404")
	assert.ErrorIs(t, err, ErrNotFound)

	c, _ = server(t, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"data":{"asset":{"id":"AS-1","versions":{"nodes":[{"id":"v1","number":1,"renditions":[]}]}}}}`))
	})
	_, err = c.AssetPreview(context.Background(), "AS-1")
	assert.ErrorIs(t, err, ErrNoPreview)

	c, _ = server(t, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"data":{"asset":{"id":"AS-1","versions":{"nodes":[{"id":"v1","number":1,"renditions":[
		 {"id":"r1","kind":"ENCODE","purpose":"preview","files":[{"role":"VIDEO","file":{"durationMs":1,"width":2,"height":2,"copies":[
		  {"path":"x.mp4","status":"MISMATCH","location":{"baseUri":"file:///b/","online":true}}]}}]}]}]}}}}`))
	})
	_, err = c.AssetPreview(context.Background(), "AS-1")
	assert.ErrorIs(t, err, ErrNoPreviewCopy)
}

func TestSetScrubSheets(t *testing.T) {
	c, rec := server(t, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"data":{"setScrubSheets":[
		 {"id":"s1","startMs":0,"intervalMs":1200,"frames":100,"columns":10,"rows":10,"tileWidth":240,"tileHeight":136},
		 {"id":"s2","startMs":0,"intervalMs":1000,"frames":100,"columns":10,"rows":10,"tileWidth":240,"tileHeight":136}]}}`))
	})

	sheets, err := c.SetScrubSheets(context.Background(), "v3", []ScrubSheetInput{
		{LocationID: "7", Path: "AS-1/run/coarse.jpg"},
		{LocationID: "7", Path: "AS-1/run/fine-0000.jpg"},
	})
	require.NoError(t, err)
	assert.Contains(t, rec.query, "setScrubSheets(versionId: $versionId, sheets: $sheets)")
	assert.Equal(t, map[string]any{
		"versionId": "v3",
		"sheets": []any{
			map[string]any{"locationId": "7", "path": "AS-1/run/coarse.jpg"},
			map[string]any{"locationId": "7", "path": "AS-1/run/fine-0000.jpg"},
		},
	}, rec.variables)
	require.Len(t, sheets, 2)
	assert.Equal(t, ScrubSheet{ID: "s1", StartMs: 0, IntervalMs: 1200, Frames: 100, Columns: 10, Rows: 10, TileWidth: 240, TileHeight: 136}, sheets[0])
}

func TestSetScrubSheets_Refused(t *testing.T) {
	c, _ := server(t, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"errors":[{"message":"sheets overlap","extensions":{"code":"INVALID_INPUT"}}],"data":null}`))
	})
	_, err := c.SetScrubSheets(context.Background(), "v3", []ScrubSheetInput{{LocationID: "7", Path: "a.jpg"}})
	assert.ErrorIs(t, err, ErrInvalidInput)

	c, _ = server(t, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"errors":[{"message":"administrators only","extensions":{"code":"FORBIDDEN"}}],"data":null}`))
	})
	_, err = c.SetScrubSheets(context.Background(), "v3", []ScrubSheetInput{{LocationID: "7", Path: "a.jpg"}})
	assert.ErrorIs(t, err, ErrForbidden)
}

func TestStorageLocation(t *testing.T) {
	c, rec := server(t, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"data":{"storageLocations":[
		 {"id":"SL-1","baseUri":"file:///mnt/isilon/","online":true},
		 {"id":"SL-2","baseUri":"file:///mnt/isilon/mediabrain/scrub/","online":false}]}}`))
	})

	loc, err := c.StorageLocation(context.Background(), "SL-2")
	require.NoError(t, err)
	assert.Contains(t, rec.query, "StorageLocations")
	assert.Equal(t, &StorageLocation{ID: "SL-2", BaseURI: "file:///mnt/isilon/mediabrain/scrub/", Online: false}, loc)

	_, err = c.StorageLocation(context.Background(), "SL-9")
	assert.ErrorIs(t, err, ErrNoStorageLocation)
}

func TestStorageLocation_Refused(t *testing.T) {
	c, _ := server(t, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"errors":[{"message":"forbidden","extensions":{"code":"FORBIDDEN"}}],"data":null}`))
	})
	_, err := c.StorageLocation(context.Background(), "SL-1")
	assert.ErrorIs(t, err, ErrForbidden)
}
