package wfutils

import (
	"fmt"

	"github.com/bcc-code/bcc-media-flows/activities"
	cloudevents "github.com/cloudevents/sdk-go/v2"
	"github.com/google/uuid"
	"go.temporal.io/sdk/workflow"
)

// eventID is unique to the run, the moment and the content, and the same on replay. It
// is derived rather than taken from a SideEffect, which would add a marker to the
// history and break the replay of workflows that were running before it.
func eventID(ctx workflow.Context, eventName string, data []byte) string {
	info := workflow.GetInfo(ctx)
	key := fmt.Sprintf("%s/%s/%s/%d/%s", info.WorkflowExecution.ID, info.WorkflowExecution.RunID,
		eventName, workflow.Now(ctx).UnixNano(), data)
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(key)).String()
}

func PublishEvent[T any](ctx workflow.Context, eventName string, data T) error {
	event := cloudevents.NewEvent()
	event.SetSpecVersion(cloudevents.VersionV1)
	event.SetSource("bcc-media-flows")
	event.SetType(eventName)
	err := event.SetData(
		cloudevents.ApplicationJSON,
		data,
	)
	if err != nil {
		return err
	}
	event.SetID(eventID(ctx, eventName, event.Data()))

	return Execute[any, any](ctx, activities.Util.PubsubPublish, event).Wait(ctx)
}
