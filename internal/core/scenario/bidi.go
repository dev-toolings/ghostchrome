package scenario

import (
	"context"
	"encoding/json"
	"net"
	"time"

	"github.com/go-rod/rod/lib/cdp"
)

// Reuse Rod's WebSocket transport for the BiDi event channel. Track the
// socket through setup too, including a rejected or incomplete handshake.
type bidiDialer struct{ conn net.Conn }

func (d *bidiDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err == nil {
		d.conn = c
		if t, ok := ctx.Deadline(); ok {
			_ = c.SetDeadline(t)
		}
	}
	return c, err
}

func subscribeBiDi(ctx context.Context, endpoint string, e *Events) (func(), error) {
	if _, err := loopback(endpoint, "ws"); err != nil {
		return nil, Unsupported
	}
	d := &bidiDialer{}
	ws := &cdp.WebSocket{Dialer: d}
	setup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ws.Connect(setup, endpoint, nil); err != nil {
		if d.conn != nil {
			_ = d.conn.Close()
		}
		return nil, err
	}
	var names []string
	if e.Network {
		names = append(names, "network.beforeRequestSent", "network.responseStarted", "network.fetchError")
	}
	if e.Console {
		names = append(names, "log.entryAdded")
	}
	sub, _ := json.Marshal(map[string]any{"id": 1, "method": "session.subscribe", "params": map[string]any{"events": names}})
	if err := ws.Send(sub); err != nil {
		_ = ws.Close()
		return nil, err
	}
	for {
		raw, err := ws.Read()
		if err != nil {
			_ = ws.Close()
			return nil, err
		}
		var ack struct {
			ID   int
			Type string
		}
		if err = json.Unmarshal(raw, &ack); err != nil {
			_ = ws.Close()
			return nil, err
		}
		if ack.ID != 1 {
			continue
		}
		if ack.Type != "success" {
			_ = ws.Close()
			return nil, Unsupported
		}
		break
	}
	if err := d.conn.SetDeadline(time.Time{}); err != nil {
		_ = ws.Close()
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			raw, err := ws.Read()
			if err != nil || !e.bidi(raw) {
				e.mu.Lock()
				e.disconnected = true
				e.mu.Unlock()
				return
			}
		}
	}()
	return func() { _ = ws.Close(); <-done }, nil
}

func (e *Events) bidi(raw []byte) bool {
	var message struct {
		Method string
		Params struct {
			Request  struct{ Request, Method, URL string }
			Response struct{ Status int }
			Level    string
		}
	}
	if json.Unmarshal(raw, &message) != nil {
		return false
	}
	req := message.Params.Request
	switch message.Method {
	case "network.beforeRequestSent":
		e.Request(req.Request, req.Method, req.URL)
	case "network.responseStarted":
		e.Response(req.Request, message.Params.Response.Status)
	case "network.fetchError":
		e.Response(req.Request, -1)
	case "log.entryAdded":
		if message.Params.Level == "error" {
			e.ConsoleError()
		}
	}
	return true
}
