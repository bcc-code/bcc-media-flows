package mediabrain

import (
	"context"
	"errors"
	"fmt"
)

var (
	ErrNoPreview     = errors.New("media brain: asset has no preview")
	ErrNoPreviewCopy = errors.New("media brain: preview has no present copy on an online location")
)

// Names Brain uses for a preview: an ENCODE rendition with purpose "preview", whose
// VIDEO file is the video.
const (
	renditionKindEncode = "ENCODE"
	purposePreview      = "preview"
	fileRoleVideo       = "VIDEO"
	copyStatusPresent   = "PRESENT"
)

// Preview is the preview video of an asset: the version it belongs to and where a copy
// of its file lies.
type Preview struct {
	VersionID string
	// BaseURI is the storage location's, such as file:///mnt/isilon/.
	BaseURI string
	// Path is relative to BaseURI.
	Path       string
	DurationMs int64
	Width      int
	Height     int
}

type previewCopy struct {
	Path     string `json:"path"`
	Status   string `json:"status"`
	Location struct {
		BaseURI string `json:"baseUri"`
		Online  bool   `json:"online"`
	} `json:"location"`
}

type previewVersion struct {
	ID         string `json:"id"`
	Number     int    `json:"number"`
	Renditions []struct {
		ID      string  `json:"id"`
		Kind    string  `json:"kind"`
		Purpose *string `json:"purpose"`
		Files   []struct {
			Role string `json:"role"`
			File struct {
				DurationMs *int64        `json:"durationMs"`
				Width      *int          `json:"width"`
				Height     *int          `json:"height"`
				Copies     []previewCopy `json:"copies"`
			} `json:"file"`
		} `json:"files"`
	} `json:"renditions"`
}

const assetPreviewQuery = `query AssetPreview($id: ID!) {
  asset(id: $id) {
    id
    versions(first: 500) {
      nodes {
        id
        number
        renditions {
          id
          kind
          purpose
          files {
            role
            file {
              durationMs
              width
              height
              copies { path status location { baseUri online } }
            }
          }
        }
      }
    }
  }
}`

// AssetPreview returns the preview of the latest version of the asset that has one.
func (c *Client) AssetPreview(ctx context.Context, assetID string) (*Preview, error) {
	var out struct {
		Asset *struct {
			ID       string `json:"id"`
			Versions struct {
				Nodes []previewVersion `json:"nodes"`
			} `json:"versions"`
		} `json:"asset"`
	}
	if err := c.do(ctx, assetPreviewQuery, map[string]any{"id": assetID}, &out); err != nil {
		return nil, fmt.Errorf("finding preview of asset %s: %w", assetID, err)
	}
	if out.Asset == nil {
		return nil, fmt.Errorf("%w: asset %s", ErrNotFound, assetID)
	}
	return latestPreview(assetID, out.Asset.Versions.Nodes)
}

// latestPreview looks through the versions from the highest number down, and takes
// the first that has a preview file. A preview without a usable copy is reported
// rather than passed over for an older version's: the older one would be the wrong
// edit.
func latestPreview(assetID string, versions []previewVersion) (*Preview, error) {
	var latest *previewVersion
	for i := range versions {
		v := &versions[i]
		if hasPreviewFile(v) && (latest == nil || v.Number > latest.Number) {
			latest = v
		}
	}
	if latest == nil {
		return nil, fmt.Errorf("%w: asset %s", ErrNoPreview, assetID)
	}

	for _, r := range latest.Renditions {
		if !isPreview(r.Kind, r.Purpose) {
			continue
		}
		for _, f := range r.Files {
			if f.Role != fileRoleVideo {
				continue
			}
			for _, cp := range f.File.Copies {
				if cp.Status != copyStatusPresent || !cp.Location.Online {
					continue
				}
				return &Preview{
					VersionID:  latest.ID,
					BaseURI:    cp.Location.BaseURI,
					Path:       cp.Path,
					DurationMs: deref(f.File.DurationMs),
					Width:      deref(f.File.Width),
					Height:     deref(f.File.Height),
				}, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: asset %s, version %d", ErrNoPreviewCopy, assetID, latest.Number)
}

func hasPreviewFile(v *previewVersion) bool {
	for _, r := range v.Renditions {
		if !isPreview(r.Kind, r.Purpose) {
			continue
		}
		for _, f := range r.Files {
			if f.Role == fileRoleVideo {
				return true
			}
		}
	}
	return false
}

func isPreview(kind string, purpose *string) bool {
	return kind == renditionKindEncode && purpose != nil && *purpose == purposePreview
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// ScrubSheetInput names a sheet file Brain reads: a storage location and a path
// relative to its base URI.
type ScrubSheetInput struct {
	LocationID string `json:"locationId"`
	Path       string `json:"path"`
}

// ScrubSheet is a sheet as Brain registered it, with the layout it read from the file.
type ScrubSheet struct {
	ID         string `json:"id"`
	StartMs    int    `json:"startMs"`
	IntervalMs int    `json:"intervalMs"`
	Frames     int    `json:"frames"`
	Columns    int    `json:"columns"`
	Rows       int    `json:"rows"`
	TileWidth  int    `json:"tileWidth"`
	TileHeight int    `json:"tileHeight"`
}

const setScrubSheetsMutation = `mutation SetScrubSheets($versionId: ID!, $sheets: [ScrubSheetInput!]!) {
  setScrubSheets(versionId: $versionId, sheets: $sheets) {
    id startMs intervalMs frames columns rows tileWidth tileHeight
  }
}`

// SetScrubSheets replaces the version's scrub sheets with these, in one transaction.
// Brain allows it to administrators only, and answers ErrInvalidInput for a file it
// cannot read or whose layout is wrong.
func (c *Client) SetScrubSheets(ctx context.Context, versionID string, sheets []ScrubSheetInput) ([]ScrubSheet, error) {
	var out struct {
		SetScrubSheets []ScrubSheet `json:"setScrubSheets"`
	}
	vars := map[string]any{"versionId": versionID, "sheets": sheets}
	if err := c.do(ctx, setScrubSheetsMutation, vars, &out); err != nil {
		return nil, fmt.Errorf("setting scrub sheets of version %s: %w", versionID, err)
	}
	return out.SetScrubSheets, nil
}

var ErrNoStorageLocation = errors.New("media brain: no such storage location")

// StorageLocation is a Brain storage location: where copies of files lie.
type StorageLocation struct {
	ID string `json:"id"`
	// BaseURI is where its files are, such as file:///mnt/isilon/mediabrain/scrub/.
	BaseURI string `json:"baseUri"`
	Online  bool   `json:"online"`
}

const storageLocationsQuery = `query StorageLocations { storageLocations { id baseUri online } }`

// StorageLocation looks up one storage location by id. Brain lists them to
// administrators only, as it registers files for them only.
func (c *Client) StorageLocation(ctx context.Context, id string) (*StorageLocation, error) {
	var out struct {
		StorageLocations []StorageLocation `json:"storageLocations"`
	}
	if err := c.do(ctx, storageLocationsQuery, map[string]any{}, &out); err != nil {
		return nil, fmt.Errorf("finding storage location %s: %w", id, err)
	}
	for _, l := range out.StorageLocations {
		if l.ID == id {
			return &l, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrNoStorageLocation, id)
}
