package common

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
)

type inboxUploadSource struct{ closes atomic.Int32 }

func (s *inboxUploadSource) Open() (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("payload")), nil
}
func (s *inboxUploadSource) Close() error { s.closes.Add(1); return nil }
func inboxUpload(s *inboxUploadSource) agentkit.MessageEvent {
	return agentkit.MessageEvent{Uploads: []agentkit.InboundUpload{{Source: s}}}
}

func TestInboxCloseUnblocksWriterAndPreservesConsumerOwnership(t *testing.T) {
	q := NewInbox(1)
	consumed, queued, rejected := &inboxUploadSource{}, &inboxUploadSource{}, &inboxUploadSource{}
	q.Push(context.Background(), inboxUpload(consumed))
	event, _ := q.Receive(context.Background())
	q.Push(context.Background(), inboxUpload(queued))
	done := make(chan error, 1)
	go func() { done <- q.Push(context.Background(), inboxUpload(rejected)) }()
	q.Close()
	q.Close()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("push error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked writer outlived Close")
	}
	if consumed.closes.Load() != 0 || rejected.closes.Load() != 0 || queued.closes.Load() != 1 {
		t.Fatalf("ownership: consumed=%d queued=%d rejected=%d", consumed.closes.Load(), queued.closes.Load(), rejected.closes.Load())
	}
	if err := q.Push(context.Background(), inboxUpload(rejected)); !errors.Is(err, context.Canceled) {
		t.Fatalf("push after close=%v", err)
	}
	if _, err := q.Receive(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("receive after close=%v", err)
	}
	ReleaseInboundUploads(event)
	ReleaseInboundUploads(inboxUpload(rejected))
}

func TestInboxConcurrentClosePushReceiveReleasesEachUploadOnce(t *testing.T) {
	q := NewInbox(4)
	const count = 64
	sources := make([]*inboxUploadSource, count)
	var producers, consumer, closers sync.WaitGroup
	start := make(chan struct{})
	consumer.Add(1)
	go func() {
		defer consumer.Done()
		<-start
		for {
			event, err := q.Receive(context.Background())
			if err != nil {
				return
			}
			ReleaseInboundUploads(event)
		}
	}()
	for n := range sources {
		sources[n] = &inboxUploadSource{}
		source := sources[n]
		producers.Add(1)
		go func() {
			defer producers.Done()
			<-start
			event := inboxUpload(source)
			if q.Push(context.Background(), event) != nil {
				ReleaseInboundUploads(event)
			}
		}()
	}
	for range 4 {
		closers.Add(1)
		go func() { defer closers.Done(); <-start; q.Close() }()
	}
	close(start)
	producers.Wait()
	closers.Wait()
	consumer.Wait()
	for n, source := range sources {
		if got := source.closes.Load(); got != 1 {
			t.Fatalf("source %d closed %d times", n, got)
		}
	}
}
