package taskloom

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/gorilla/websocket"
)

func (p *Platform) listen(ctx context.Context) error {
	u, err := url.Parse(p.api.base + "/changes/ws")
	if err != nil {
		return err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.RawQuery = url.Values{"cursor": {p.cursor}}.Encode()
	dial := websocket.Dialer{Proxy: http.ProxyFromEnvironment, HandshakeTimeout: p.api.http.Timeout}
	auth, err := p.api.authHeader()
	if err != nil {
		return err
	}
	c, resp, err := dial.DialContext(ctx, u.String(), http.Header{"Authorization": {auth}})
	if resp != nil {
		resp.Body.Close()
	}
	if err != nil {
		return err
	}
	c.SetReadLimit(1 << 20)
	c.SetPongHandler(func(string) error { return c.SetReadDeadline(time.Now().Add(65 * time.Second)) })
	pages := make(chan changePage)
	done := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(done)
		defer close(pages)
		for {
			var page changePage
			c.SetReadDeadline(time.Now().Add(65 * time.Second))
			if c.ReadJSON(&page) != nil || page.Cursor == "" {
				return
			}
			select {
			case pages <- page:
			case <-stop:
				return
			}
		}
	}()
	defer func() { close(stop); c.Close(); <-done }()
	// Recovery checks must run even when no task changes arrive.
	tick := time.NewTicker(p.poll)
	defer tick.Stop()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for len(p.queue) == 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case page, ok := <-pages:
			if !ok {
				return errors.New("taskloom stream ended")
			}
			if err := p.applyPage(ctx, page); err != nil {
				return err
			}
		case <-tick.C:
			if err := p.checkpoint(ctx, p.cursor); err != nil {
				return err
			}
		case <-ping.C:
			if err := c.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				return err
			}
		}
	}
	return nil
}
