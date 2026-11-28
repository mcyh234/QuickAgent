package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"quickagent/pc/internal/desktop"
)

type desktopBridge struct {
	mu   sync.RWMutex
	ctrl *desktop.Controller
}

func (b *desktopBridge) set(ctrl *desktop.Controller) {
	b.mu.Lock()
	b.ctrl = ctrl
	b.mu.Unlock()
}

func (b *desktopBridge) get() *desktop.Controller {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.ctrl
}

// SetDesktopController attaches the native desktop window controller so the UI
// can synchronize Windows DWM titlebar colors and Always-on-Top state.
func (s *Server) SetDesktopController(ctrl *desktop.Controller) {
	s.desktop.set(ctrl)
}

func (s *Server) registerDesktopRoutes() {
	s.mux.HandleFunc("/api/desktop/state", s.handleDesktopState)
	s.mux.HandleFunc("/api/desktop/theme", s.handleDesktopTheme)
	s.mux.HandleFunc("/api/desktop/pin", s.handleDesktopPin)
}

func (s *Server) handleDesktopState(w http.ResponseWriter, r *http.Request) {
	ctrl := s.desktop.get()
	writeJSON(w, http.StatusOK, map[string]any{
		"native":        ctrl != nil,
		"topmost":       ctrl != nil && ctrl.IsTopmost(),
		"webview_ready": ctrl != nil && ctrl.WebViewReady(),
		"init_error":    func() string { if ctrl != nil { return ctrl.InitError() }; return "" }(),
	})
}

func (s *Server) handleDesktopTheme(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		Dark    bool   `json:"dark"`
		Caption string `json:"caption"` // optional "#RRGGBB"
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	var rgb uint32
	hexStr := strings.TrimPrefix(strings.TrimSpace(req.Caption), "#")
	if len(hexStr) == 6 {
		if v, err := strconv.ParseUint(hexStr, 16, 32); err == nil {
			rgb = uint32(v)
		}
	}
	if ctrl := s.desktop.get(); ctrl != nil {
		ctrl.SetTheme(req.Dark, rgb)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDesktopPin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		Topmost *bool `json:"topmost"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4*1024)).Decode(&req)
	ctrl := s.desktop.get()
	if ctrl == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "native": false, "topmost": false})
		return
	}
	next := !ctrl.IsTopmost()
	if req.Topmost != nil {
		next = *req.Topmost
	}
	applied := ctrl.SetTopmost(next)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "native": true, "topmost": applied})
}
