package vsactivity

import (
	"testing"

	"github.com/bcc-code/bcc-media-flows/services/vidispine/vsapi"
	"github.com/bcc-code/bcc-media-flows/services/vidispine/vsmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
	"go.uber.org/mock/gomock"
)

func rel(id, source, target string) vsapi.Relation {
	return vsapi.Relation{ID: id, Direction: vsapi.Direction{Source: source, Target: target}}
}

func runRemoveRelation(t *testing.T, client *vsmock.MockClient, params RemoveRelationParams) (int, error) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestActivityEnvironment()
	a := Activities{Client: client}
	env.RegisterActivity(a.RemoveRelation)

	val, err := env.ExecuteActivity(a.RemoveRelation, params)
	if err != nil {
		return 0, err
	}
	var n int
	require.NoError(t, val.Get(&n))
	return n, nil
}

// Only relations between the two items go, whichever way they point.
func TestRemoveRelationDeletesOnlyTheMatchingRelations(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := vsmock.NewMockClient(ctrl)
	client.EXPECT().GetRelations("VX-OLD").Return([]vsapi.Relation{
		rel("R1", "VX-OLD", "VX-A1"),
		rel("R2", "VX-OLD", "VX-A2"),
		rel("R3", "VX-A1", "VX-OLD"),
	}, nil)
	client.EXPECT().DeleteRelation("R1").Return(nil)
	client.EXPECT().DeleteRelation("R3").Return(nil)

	n, err := runRemoveRelation(t, client, RemoveRelationParams{VXID: "VX-OLD", OtherVXID: "VX-A1"})
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

// A retry after the delete already happened finds nothing and succeeds.
func TestRemoveRelationWithNothingToRemove(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := vsmock.NewMockClient(ctrl)
	client.EXPECT().GetRelations("VX-OLD").Return(nil, nil)

	n, err := runRemoveRelation(t, client, RemoveRelationParams{VXID: "VX-OLD", OtherVXID: "VX-A1"})
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}
