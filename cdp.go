package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type event struct {
	Session string          `json:"sessionId"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	at      time.Time
}

// cdp 是到浏览器调试接口的连接。
type cdp struct {
	ws     *websocket.Conn
	mu     sync.Mutex
	id     int
	wait   map[int]chan json.RawMessage
	events []event
}

func (c *cdp) read(ctx context.Context) {
	for {
		_, b, err := c.ws.Read(ctx)
		if err != nil {
			c.mu.Lock()
			for _, w := range c.wait {
				close(w)
			}
			c.wait = nil
			c.mu.Unlock()
			return
		}
		var m struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			event
		}
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		c.mu.Lock()
		if m.ID != 0 {
			if w := c.wait[m.ID]; w != nil {
				w <- m.Result
				delete(c.wait, m.ID)
			}
		} else {
			m.at = time.Now()
			c.events = append(c.events, m.event)
		}
		c.mu.Unlock()
	}
}

func (c *cdp) call(ctx context.Context, session, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	c.mu.Lock()
	if c.wait == nil {
		c.mu.Unlock()
		return errors.New("浏览器断开了")
	}
	c.id++
	id, w := c.id, make(chan json.RawMessage, 1)
	c.wait[id] = w
	c.mu.Unlock()
	m := object{"id": id, "method": method}
	if params != nil {
		m["params"] = params
	}
	if session != "" {
		m["sessionId"] = session
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := c.ws.Write(ctx, websocket.MessageText, b); err != nil {
		return err
	}
	select {
	case r, ok := <-w:
		if !ok {
			return errors.New("浏览器断开了")
		}
		if result != nil {
			return json.Unmarshal(r, result)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// seen 是一个标签页到目前为止的事件。
func (c *cdp) seen(session string) []event {
	c.mu.Lock()
	defer c.mu.Unlock()
	var l []event
	for _, e := range c.events {
		if e.Session == session {
			l = append(l, e)
		}
	}
	return l
}
