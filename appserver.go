package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os/exec"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type params map[string]any
type appAPI interface {
	call(context.Context, string, params, any) error
}

type rpcReply struct {
	ID     int
	Method string
	Result json.RawMessage
	Error  *struct {
		Code int
	}
}

// The bridge worker serializes calls. Drain unsolicited events even while idle.
// In particular, never turn a WhatsApp message into a server approval response.
type appServer struct {
	conn      *websocket.Conn
	replies   chan rpcReply
	next      int
	lastStart time.Time
}

func (a *appServer) close() {
	if a.conn != nil {
		a.conn.CloseNow()
		a.conn = nil
	}
}
func (a *appServer) connect(ctx context.Context) error {
	socket := controlSocket()
	dial := func() (*websocket.Conn, error) {
		tr := &http.Transport{DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(c, "unix", socket)
		}}
		c, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: &http.Client{Transport: tr}})
		return c, err
	}
	c, err := dial()
	if err != nil && time.Since(a.lastStart) > time.Minute {
		a.lastStart = time.Now()
		if cli, e := tool("codex"); e == nil && exec.CommandContext(ctx, cli, "app-server", "daemon", "start").Run() == nil {
			c, err = dial()
		}
	}
	if err != nil {
		return err
	}
	c.SetReadLimit(24 << 20)
	replies := make(chan rpcReply, 4)
	a.conn = c
	a.replies = replies
	go func() {
		defer close(replies)
		defer c.CloseNow()
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var r rpcReply
			if json.Unmarshal(data, &r) != nil || r.Method != "" || r.ID == 0 {
				continue
			}
			select {
			case replies <- r:
			default:
				return
			}
		}
	}()
	if err := a.request(ctx, "initialize", params{"clientInfo": params{"name": "whatsapp_private", "title": "Private WhatsApp bridge", "version": "1.0"}, "capabilities": params{"experimentalApi": true}}, nil); err != nil {
		a.close()
		return err
	}
	if err := wsjson.Write(ctx, c, params{"method": "initialized", "params": params{}}); err != nil {
		a.close()
		return err
	}
	return nil
}
func (a *appServer) call(ctx context.Context, method string, p params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if a.conn != nil {
		select {
		case <-a.replies:
			a.close()
		default:
		}
	}
	if a.conn == nil {
		if err := a.connect(ctx); err != nil {
			return err
		}
	}
	// Never automatically replay a potentially accepted prompt after a disconnect.
	return a.request(ctx, method, p, result)
}

type rpcError int

func (e rpcError) Error() string { return "Codex rejected the request" }
func (a *appServer) request(ctx context.Context, method string, p params, result any) error {
	a.next++
	if err := wsjson.Write(ctx, a.conn, params{"id": a.next, "method": method, "params": p}); err != nil {
		a.close()
		return err
	}
	select {
	case <-ctx.Done():
		a.close()
		return ctx.Err()
	case r, ok := <-a.replies:
		if !ok || r.ID != a.next {
			a.close()
			return errors.New("lost Codex connection")
		}
		if r.Error != nil {
			return rpcError(r.Error.Code)
		}
		if result != nil {
			return json.Unmarshal(r.Result, result)
		}
		return nil
	}
}
