package vsactivity

import (
	"context"
	"fmt"
	"strings"

	"github.com/bcc-code/bcc-media-flows/languages"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/vidispine/vsapi"
	"github.com/bcc-code/bcc-media-flows/services/vidispine/vscommon"
	"github.com/samber/lo"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
)

type VXOnlyParam struct {
	VXID string
}

type GetFileFromVXParams struct {
	VXID string
	Tags []vsapi.ShapeTag
}

type GetFileFromVXResult struct {
	FilePath paths.Path
	ShapeTag vsapi.ShapeTag
}

func (a Activities) GetFileFromVXActivity(ctx context.Context, params GetFileFromVXParams) (*GetFileFromVXResult, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting GetFileFromVXActivity")

	shapes, err := a.Client.GetShapes(params.VXID)
	if err != nil {
		return nil, err
	}

	for _, tag := range params.Tags {
		shape := shapes.GetShape(tag)
		if shape == nil {
			log.Debug("No shape found for tag", "tag", tag)
			continue
		}

		rawPath := shape.GetPath()
		filePath, err := paths.Parse(rawPath)
		if err != nil {
			return nil, temporal.NewNonRetryableApplicationError(
				fmt.Sprintf("shape %s of %s has a path on no known storage: %q", tag, params.VXID, rawPath),
				"invalid_path",
				err,
			)
		}

		return &GetFileFromVXResult{
			FilePath: filePath,
			ShapeTag: tag,
		}, nil
	}

	return nil, fmt.Errorf("no shape found for tags: %v", params.Tags)
}

func (a Activities) GetVXMetadata(_ context.Context, params VXOnlyParam) (*vsapi.MetadataResult, error) {
	data, err := a.Client.GetMetadata(params.VXID)
	return data, err
}

type GetVXMetadataFieldsParams struct {
	VXID   string
	Fields []vscommon.FieldType
}

func (a Activities) GetVXMetadataFields(_ context.Context, params GetVXMetadataFieldsParams) (*vsapi.MetadataResult, error) {
	fields := make([]string, len(params.Fields))
	for i, f := range params.Fields {
		fields[i] = f.Value
	}
	return a.Client.GetMetadataFields(params.VXID, fields)
}

type VXMetadataFieldParams = vsapi.ItemMetadataFieldParams

type SetVXMetadataFieldResult struct {
}

func (a Activities) SetVXMetadataFieldActivity(ctx context.Context, params vsapi.ItemMetadataFieldParams) (*SetVXMetadataFieldResult, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting SetVXMetadataFieldActivity")

	err := a.Client.SetItemMetadataField(params)
	return nil, err
}

func (a Activities) AddToVXMetadataFieldActivity(ctx context.Context, params vsapi.ItemMetadataFieldParams) (*SetVXMetadataFieldResult, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting SetVXMetadataFieldActivity")

	err := a.Client.AddToItemMetadataField(params)
	return nil, err
}

type GetResolutionsParams struct {
	VXID string
}

func (a Activities) GetResolutions(ctx context.Context, params GetResolutionsParams) ([]vsapi.Resolution, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting GetResolutions")

	return a.Client.GetResolutions(params.VXID)
}

func (a Activities) GetRelations(ctx context.Context, assetID string) ([]vsapi.Relation, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting GetRelations")

	return a.Client.GetRelations(assetID)
}

func (a Activities) GetTrashedItems(ctx context.Context, _ any) ([]string, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting GetTrashedItems")

	return a.Client.GetTrash()
}

type SearchByMetadataFieldParams struct {
	Name  string
	Value string
}

func (a Activities) SearchItemsByMetadataField(ctx context.Context, params SearchByMetadataFieldParams) ([]string, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting SearchItemsByMetadataField", "name", params.Name, "value", params.Value)

	return a.Client.SearchByMetadataField(params.Name, params.Value)
}

type SearchItemIDsParams struct {
	// MediaTypes restricts the search, e.g. "video". Empty means every type.
	MediaTypes []string
	// First is the 1-based position of the first item
	First int
	// Number is the page size, at most 1000
	Number int
	// NewestFirst sorts by creation time, newest first. Items created during a
	// paged run land in front and push the pages back, so a page may repeat
	// items but never misses one
	NewestFirst bool
}

type SearchItemIDsResult struct {
	Hits int
	IDs  []string
}

// SearchItemIDs returns one page of item IDs from an item search
func (a Activities) SearchItemIDs(ctx context.Context, params SearchItemIDsParams) (*SearchItemIDsResult, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting SearchItemIDs", "mediaTypes", params.MediaTypes, "first", params.First, "number", params.Number)

	search := vsapi.ItemSearchParams{
		MediaTypes: params.MediaTypes,
		First:      params.First,
		Number:     params.Number,
	}
	if params.NewestFirst {
		search.SortField = "created"
		search.SortDescending = true
	}

	result, err := a.Client.SearchItems(search)
	if err != nil {
		return nil, fmt.Errorf("searching items: %w", err)
	}

	ids := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		ids = append(ids, item.ID)
	}
	return &SearchItemIDsResult{Hits: result.Hits, IDs: ids}, nil
}

// UpdateAssetRelations attempts to find languages of related audio files and update the metadata
// of this asset with the link
func (a Activities) UpdateAssetRelations(ctx context.Context, params VXOnlyParam) ([]string, error) {
	vxID := params.VXID
	log := activity.GetLogger(ctx)
	log.Info("Starting UpdateAssetRelations")

	relations, err := a.Client.GetRelations(vxID)
	if err != nil {
		return nil, err
	}

	updatedLanguages := []string{}
	for _, relation := range relations {
		other := relation.Direction.Source
		if other == vxID {
			other = relation.Direction.Target
		}

		meta, err := a.Client.GetMetadata(other)
		if err != nil {
			return nil, err
		}

		if meta.Get(vscommon.FieldOriginalAudioCodec, "None") == "None" {
			continue
		}

		// Drop the extension, if it exists
		title := meta.Get(vscommon.FieldTitle, "No title found")
		titleSplit := strings.Split(title, ".")
		if len(titleSplit) > 1 {
			titleSplit = titleSplit[:len(titleSplit)-1]
		}
		title = strings.Join(titleSplit, ".")

		if title[len(title)-4] != '_' && title[len(title)-4] != '-' {
			// If the foruth to last character is not an underscore or dash, it is not a language code
			continue
		}

		// Get the last three characters of the title, as it should be a language code
		title = title[len(title)-3:]

		if l, ok := languages.LanguagesByISO[strings.ToLower(title)]; ok {
			err := a.Client.SetItemMetadataField(
				vsapi.ItemMetadataFieldParams{
					ItemID:  vxID,
					GroupID: "System",
					Key:     l.RelatedMBFieldID,
					Value:   other,
				})
			if err != nil {
				return nil, err
			}
			updatedLanguages = append(updatedLanguages, l.ISO6391)
		}
	}

	return updatedLanguages, nil
}

func (a Activities) GetShapes(ctx context.Context, params VXOnlyParam) (*vsapi.ShapeResult, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting GetShapes")

	return a.Client.GetShapes(params.VXID)
}

type RemoveRelationParams struct {
	VXID      string
	OtherVXID string
}

// RemoveRelation deletes every relation between VXID and OtherVXID, in either direction.
// It returns how many it deleted; none is not an error, so a retry after a partial
// success finishes cleanly.
func (a Activities) RemoveRelation(ctx context.Context, params RemoveRelationParams) (int, error) {
	log := activity.GetLogger(ctx)
	log.Info("Starting RemoveRelation", "vxid", params.VXID, "other", params.OtherVXID)

	relations, err := a.Client.GetRelations(params.VXID)
	if err != nil {
		return 0, fmt.Errorf("getting relations of %s: %w", params.VXID, err)
	}

	removed := 0
	for _, r := range relations {
		ends := []string{r.Direction.Source, r.Direction.Target}
		if !lo.Contains(ends, params.OtherVXID) || !lo.Contains(ends, params.VXID) {
			continue
		}
		if r.ID == "" {
			return removed, temporal.NewNonRetryableApplicationError(
				fmt.Sprintf("relation between %s and %s has no id", params.VXID, params.OtherVXID), "RelationWithoutID", nil)
		}
		if err := a.Client.DeleteRelation(r.ID); err != nil {
			return removed, fmt.Errorf("deleting relation %s: %w", r.ID, err)
		}
		removed++
	}

	return removed, nil
}
