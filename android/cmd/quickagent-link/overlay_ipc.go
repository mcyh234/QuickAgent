package main

import (
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"

	"quickagent/internal/protocol"
)

// OverlayIPC streams real-time brush strokes and UI directives directly to the native
// ARM64 Dear ImGui binary over local loopback TCP (127.0.0.1:18923) — zero APK needed!
type OverlayIPC struct {
	mu   sync.Mutex
	conn net.Conn
}

func NewOverlayIPC() *OverlayIPC {
	return &OverlayIPC{}
}

func (o *OverlayIPC) sendLine(payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	o.mu.Lock()
	defer o.mu.Unlock()

	for attempt := 0; attempt < 2; attempt++ {
		if o.conn == nil {
			c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", protocol.OverlayBrushPort), 400*time.Millisecond)
			if err != nil {
				return err
			}
			o.conn = c
		}
		_ = o.conn.SetWriteDeadline(time.Now().Add(400 * time.Millisecond))
		if _, err := o.conn.Write(raw); err == nil {
			return nil
		}
		_ = o.conn.Close()
		o.conn = nil
	}
	return fmt.Errorf("imgui IPC write failed")
}

func (o *OverlayIPC) SendBrush(ev protocol.BrushEvent) error {
	return o.sendLine(map[string]any{
		"kind":  "brush",
		"event": ev,
	})
}

func (o *OverlayIPC) SendUI(action, payload string) {
	_ = o.sendLine(map[string]any{
		"kind":    "ui",
		"action":  action,
		"payload": payload,
	})
}

func (o *OverlayIPC) Close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.conn != nil {
		_ = o.conn.Close()
		o.conn = nil
	}
}
