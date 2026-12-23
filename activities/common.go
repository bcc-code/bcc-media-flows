package activities

import (
	"context"
	"sync"
	"time"

	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
	"go.temporal.io/sdk/activity"
)

func registerProgressCallback(ctx context.Context) (chan struct{}, func(ffmpeg.Progress)) {
	return newHeartBeater[ffmpeg.Progress](ctx)
}

func newHeartBeater[T any](ctx context.Context) (chan struct{}, func(T)) {
	// The callback runs on the activity's goroutine, the ticker on its own.
	var mu sync.Mutex
	var info T

	cb := func(i T) {
		mu.Lock()
		defer mu.Unlock()
		info = i
	}

	stopChan := make(chan struct{})

	go func() {
		timer := time.NewTicker(time.Second * 15)
		defer timer.Stop()

		for {
			select {
			case <-timer.C:
				mu.Lock()
				current := info
				mu.Unlock()
				activity.RecordHeartbeat(ctx, current)
				if ctx.Err() != nil {
					return
				}
			case <-stopChan:
				return
			}
		}
	}()

	return stopChan, cb
}

func simpleHeartBeater(ctx context.Context) chan struct{} {
	stopChan := make(chan struct{})

	go func() {
		timer := time.NewTicker(time.Second * 15)
		defer timer.Stop()

		for {
			select {
			case <-timer.C:
				activity.RecordHeartbeat(ctx)
				if ctx.Err() != nil {
					return
				}
			case <-stopChan:
				return
			}
		}
	}()

	return stopChan
}
