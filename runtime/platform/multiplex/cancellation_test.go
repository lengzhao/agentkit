package multiplex

import (
	"context"
	"github.com/lengzhao/agentkit"
	"io"
	"strings"
	"testing"
	"time"
)

type cancelLeaf struct {
	called chan struct{}
	err    error
}

func (p cancelLeaf) Receive(context.Context) (agentkit.MessageEvent, error) {
	close(p.called)
	return agentkit.MessageEvent{}, p.err
}
func (p cancelLeaf) Send(context.Context, agentkit.OutboundEvent) error { return nil }
func (p cancelLeaf) PlatformID() string                                 { return "test" }
func TestReadPlatformCancellationUnblocksDelivery(t *testing.T) {
	for _, terminal := range []error{nil, io.EOF} {
		t.Run("error_"+fmtError(terminal), func(t *testing.T) {
			m := &Platform{inbox: make(chan incoming)}
			leaf := cancelLeaf{called: make(chan struct{}), err: terminal}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() { m.readPlatform(ctx, "test", leaf); close(done) }()
			<-leaf.called
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("multiplex delivery blocked after cancellation")
			}
		})
	}
}
func fmtError(err error) string {
	if err == nil {
		return "none"
	}
	return err.Error()
}

type sourceLeaf struct{ source *cancelSource }

func (s sourceLeaf) PlatformID() string { return "source" }
func (s sourceLeaf) Receive(context.Context) (agentkit.MessageEvent, error) {
	return agentkit.MessageEvent{Uploads: []agentkit.InboundUpload{{Source: s.source}}}, nil
}
func (s sourceLeaf) Send(context.Context, agentkit.OutboundEvent) error { return nil }

type cancelSource struct{ closed chan struct{} }

func (s *cancelSource) Open() (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("payload")), nil
}
func (s *cancelSource) Close() error { close(s.closed); return nil }
func TestCancelledDeliveryReleasesUploadSource(t *testing.T) {
	m := &Platform{inbox: make(chan incoming)}
	source := &cancelSource{closed: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.readPlatform(ctx, "source", sourceLeaf{source})
	select {
	case <-source.closed:
	default:
		t.Fatal("discarded event leaked upload source")
	}
}
