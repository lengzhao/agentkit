package common

import (
	"context"
	"sync"

	"github.com/lengzhao/agentkit"
)

// Inbox bridges async platform events into blocking Receive.
type Inbox struct {
	ch        chan agentkit.MessageEvent
	done      chan struct{}
	pushMu    sync.RWMutex
	closeOnce sync.Once
}

func NewInbox(buffer int) *Inbox {
	if buffer <= 0 {
		buffer = 32
	}
	return &Inbox{ch: make(chan agentkit.MessageEvent, buffer), done: make(chan struct{})}
}

func (i *Inbox) Push(ctx context.Context, event agentkit.MessageEvent) error {
	i.pushMu.RLock()
	defer i.pushMu.RUnlock()
	select {
	case <-i.done:
		return context.Canceled
	default:
	}
	select {
	case <-i.done:
		return context.Canceled
	case <-ctx.Done():
		return ctx.Err()
	case i.ch <- event:
		return nil
	}
}

func (i *Inbox) Receive(ctx context.Context) (agentkit.MessageEvent, error) {
	select {
	case <-i.done:
		return agentkit.MessageEvent{}, context.Canceled
	case <-ctx.Done():
		return agentkit.MessageEvent{}, ctx.Err()
	case event := <-i.ch:
		return event, nil
	}
}

// Close rejects new input, unblocks pending writers and releases uploads still
// owned by the queue. Events already received remain owned by their consumer.
func (i *Inbox) Close() {
	i.closeOnce.Do(func() {
		close(i.done)
		// Writers that raced cancellation may have enqueued one last event.
		// Wait for them before draining; never close ch underneath a writer.
		i.pushMu.Lock()
		defer i.pushMu.Unlock()
		for {
			select {
			case event := <-i.ch:
				ReleaseInboundUploads(event)
			default:
				return
			}
		}
	})
}
