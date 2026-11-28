package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"quickagent/internal/protocol"
	"quickagent/pc/internal/clipboard"
	"quickagent/pc/internal/solver"
)

type pendingHosting struct {
	req        protocol.HostingRequest
	remoteIP   string
	decisionCh chan protocol.HostingDecision
	decided    bool
	decision   protocol.HostingDecision
}

type hostingManager struct {
	mu           sync.RWMutex
	state        protocol.HostingState
	pending      *pendingHosting
	latestFrame  []byte
	frameSeq     uint64
	frameTimes   []time.Time
	frameSubs    map[chan []byte]struct{}
	strokes      []protocol.BrushStroke
	phoneClient  *http.Client
}

func newHostingManager(initialCfg protocol.HostingConfig) *hostingManager {
	return &hostingManager{
		state: protocol.HostingState{
			Config: initialCfg.Normalized(),
		},
		frameSubs: map[chan []byte]struct{}{},
		phoneClient: &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        8,
				MaxIdleConnsPerHost: 8,
				IdleConnTimeout:     90 * time.Second,
			},
			Timeout: 6 * time.Second,
		},
	}
}

func (h *hostingManager) snapshotState() protocol.HostingState {
	h.mu.RLock()
	defer h.mu.RUnlock()
	cp := h.state
	if h.pending != nil && !h.pending.decided {
		reqCopy := h.pending.req
		cp.PendingRequest = &reqCopy
	}
	return cp
}

func (h *hostingManager) snapshotStrokes() []protocol.BrushStroke {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]protocol.BrushStroke, len(h.strokes))
	copy(out, h.strokes)
	return out
}

func (h *hostingManager) subscribeFrames() chan []byte {
	ch := make(chan []byte, 2)
	h.mu.Lock()
	h.frameSubs[ch] = struct{}{}
	latest := h.latestFrame
	h.mu.Unlock()
	if len(latest) > 0 {
		select {
		case ch <- latest:
		default:
		}
	}
	return ch
}

func (h *hostingManager) unsubscribeFrames(ch chan []byte) {
	h.mu.Lock()
	delete(h.frameSubs, ch)
	h.mu.Unlock()
}

func (h *hostingManager) ingestFrame(sessionID string, jpeg []byte, sw, sh, fw, fh int) bool {
	h.mu.Lock()
	if !h.state.Active || (h.state.SessionID != "" && sessionID != "" && h.state.SessionID != sessionID) {
		h.mu.Unlock()
		return false
	}
	now := time.Now()
	h.latestFrame = append([]byte(nil), jpeg...)
	h.frameSeq++
	h.state.FrameCount++
	if sw > 0 {
		h.state.ScreenWidth = sw
	}
	if sh > 0 {
		h.state.ScreenHeight = sh
	}
	if fw > 0 {
		h.state.FrameWidth = fw
	}
	if fh > 0 {
		h.state.FrameHeight = fh
	}
	h.frameTimes = append(h.frameTimes, now)
	cutoff := now.Add(-2 * time.Second)
	keep := 0
	for keep < len(h.frameTimes) && h.frameTimes[keep].Before(cutoff) {
		keep++
	}
	if keep > 0 {
		h.frameTimes = h.frameTimes[keep:]
	}
	if len(h.frameTimes) >= 2 {
		span := h.frameTimes[len(h.frameTimes)-1].Sub(h.frameTimes[0]).Seconds()
		if span > 0.1 {
			h.state.MeasuredFPS = float64(len(h.frameTimes)-1) / span
		}
	}
	subs := make([]chan []byte, 0, len(h.frameSubs))
	for ch := range h.frameSubs {
		subs = append(subs, ch)
	}
	frameCopy := h.latestFrame
	h.mu.Unlock()

	for _, ch := range subs {
		// Drop stale frame if subscriber is slow so browser always sees the newest frame
		select {
		case ch <- frameCopy:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- frameCopy:
			default:
			}
		}
	}
	return true
}

func (h *hostingManager) applyBrush(ev protocol.BrushEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch ev.Type {
	case "clear":
		h.strokes = nil
	case "undo":
		if len(h.strokes) > 0 {
			h.strokes = h.strokes[:len(h.strokes)-1]
		}
	case "start":
		id := ev.StrokeID
		if id == "" {
			id = "st_" + protocol.RandomHex(4)
		}
		h.strokes = append(h.strokes, protocol.BrushStroke{
			ID:     id,
			Color:  ev.Color,
			Width:  ev.Width,
			Eraser: ev.Eraser,
			Points: append([]protocol.BrushPoint(nil), ev.Points...),
		})
	case "move", "end":
		for i := len(h.strokes) - 1; i >= 0; i-- {
			if h.strokes[i].ID == ev.StrokeID {
				h.strokes[i].Points = append(h.strokes[i].Points, ev.Points...)
				break
			}
		}
	case "sync_all":
		h.strokes = append([]protocol.BrushStroke(nil), ev.Strokes...)
	}
}

// --- Server Hosting, Clipboard & Bidirectional Sync Routes ---

func (s *Server) registerHostingAndSyncRoutes() {
	// Hosting lifecycle
	s.mux.HandleFunc("/api/hosting/request", s.handleHostingRequest)
	s.mux.HandleFunc("/api/hosting/wait/", s.handleHostingWait)
	s.mux.HandleFunc("/api/hosting/approve", s.handleHostingApprove)
	s.mux.HandleFunc("/api/hosting/reject", s.handleHostingReject)
	s.mux.HandleFunc("/api/hosting/start", s.handleHostingStartFromPC)
	s.mux.HandleFunc("/api/hosting/stop", s.handleHostingStop)
	s.mux.HandleFunc("/api/hosting/state", s.handleHostingState)
	s.mux.HandleFunc("/api/hosting/config", s.handleHostingConfig)

	// Screen frames, touch, keys, brush
	s.mux.HandleFunc("/api/hosting/frame", s.handleHostingFrameIngest)
	s.mux.HandleFunc("/api/hosting/mjpeg", s.handleHostingMJPEG)
	s.mux.HandleFunc("/api/hosting/snapshot", s.handleHostingSnapshot)
	s.mux.HandleFunc("/api/hosting/touch", s.handleHostingTouch)
	s.mux.HandleFunc("/api/hosting/key", s.handleHostingKey)
	s.mux.HandleFunc("/api/hosting/brush", s.handleHostingBrush)

	// Window-edge selection tools & native PC clipboard
	s.mux.HandleFunc("/api/clipboard/image", s.handleClipboardImage)
	s.mux.HandleFunc("/api/clipboard/text", s.handleClipboardText)
	s.mux.HandleFunc("/api/hosting/ocr", s.handleHostingOCR)
	s.mux.HandleFunc("/api/hosting/translate", s.handleHostingTranslate)
	s.mux.HandleFunc("/api/hosting/solve", s.handleHostingSolve)

	// Bidirectional provider/model config sync
	s.mux.HandleFunc("/api/sync/providers/pull", s.handleSyncPull)
	s.mux.HandleFunc("/api/sync/providers/push", s.handleSyncPush)
	s.mux.HandleFunc("/api/sync/providers/bidirectional", s.handleSyncBidirectional)
	s.mux.HandleFunc("/api/sync/providers/phone-merge", s.handleSyncPhoneMerge)
}

func (s *Server) publishHostingState(toastMsg string) {
	payload := map[string]any{
		"hosting": s.hosting.snapshotState(),
		"strokes": s.hosting.snapshotStrokes(),
	}
	if toastMsg != "" {
		payload["toast"] = toastMsg
	}
	s.hub.publish("hosting_updated", payload)
}

func (s *Server) handleHostingRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req protocol.HostingRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.DeviceID == "" {
		req.DeviceID = "android-" + protocol.RandomHex(5)
	}
	if req.DeviceName == "" {
		req.DeviceName = "Android 手机"
	}
	remoteIP := clientIP(r)
	if req.PhoneIP != "" && remoteIP == "127.0.0.1" {
		remoteIP = req.PhoneIP
	}
	req.PhoneIP = remoteIP
	req.RequestID = "hreq_" + protocol.RandomHex(6)
	req.CreatedAt = time.Now().Unix()

	pend := &pendingHosting{
		req:        req,
		remoteIP:   remoteIP,
		decisionCh: make(chan protocol.HostingDecision, 1),
	}

	s.hosting.mu.Lock()
	if s.hosting.pending != nil && !s.hosting.pending.decided {
		s.hosting.pending.decided = true
		select {
		case s.hosting.pending.decisionCh <- protocol.HostingDecision{
			RequestID: s.hosting.pending.req.RequestID,
			Status:    "rejected",
			Message:   "已有新的托管请求",
		}:
		default:
		}
	}
	s.hosting.pending = pend
	cfg := s.store.GetSettings().Hosting.Normalized()
	s.hosting.mu.Unlock()

	s.hub.publish("hosting_request", map[string]any{
		"request": req,
		"hosting": s.hosting.snapshotState(),
		"toast":   fmt.Sprintf("📱 %s 请求进入局域网托管模式，请在电脑端确认", req.DeviceName),
	})

	writeJSON(w, http.StatusOK, protocol.HostingDecision{
		RequestID: req.RequestID,
		Status:    "pending",
		Config:    cfg,
		Message:   "等待电脑端同意托管",
	})
}

func (s *Server) handleHostingWait(w http.ResponseWriter, r *http.Request) {
	reqID := strings.TrimPrefix(r.URL.Path, "/api/hosting/wait/")
	s.hosting.mu.RLock()
	pend := s.hosting.pending
	s.hosting.mu.RUnlock()

	if pend == nil || pend.req.RequestID != reqID {
		writeJSON(w, http.StatusNotFound, protocol.HostingDecision{RequestID: reqID, Status: "expired", Message: "请求已过期"})
		return
	}
	s.hosting.mu.RLock()
	alreadyDecided := pend.decided
	prevDecision := pend.decision
	s.hosting.mu.RUnlock()
	if alreadyDecided {
		writeJSON(w, http.StatusOK, prevDecision)
		return
	}

	select {
	case dec := <-pend.decisionCh:
		writeJSON(w, http.StatusOK, dec)
	case <-time.After(35 * time.Second):
		s.hosting.mu.Lock()
		if s.hosting.pending == pend && !pend.decided {
			pend.decided = true
			pend.decision = protocol.HostingDecision{RequestID: reqID, Status: "expired", Message: "电脑端确认超时"}
		}
		s.hosting.mu.Unlock()
		s.publishHostingState("")
		writeJSON(w, http.StatusOK, protocol.HostingDecision{RequestID: reqID, Status: "expired", Message: "电脑端确认超时"})
	case <-r.Context().Done():
		return
	}
}

func (s *Server) handleHostingApprove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var body struct {
		RequestID string `json:"request_id"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&body)

	s.hosting.mu.Lock()
	pend := s.hosting.pending
	if pend == nil || pend.decided || (body.RequestID != "" && pend.req.RequestID != body.RequestID) {
		s.hosting.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "没有待确认的托管请求"})
		return
	}
	req := pend.req
	remoteIP := pend.remoteIP
	s.hosting.mu.Unlock()

	// Ensure device is paired & has a valid session token
	dev, err := s.store.EnsureDeviceApproved(protocol.PairRequest{
		DeviceID:       req.DeviceID,
		DeviceName:     req.DeviceName,
		AndroidVersion: req.AndroidVersion,
		PhoneIP:        remoteIP,
		CallbackPort:   req.CallbackPort,
	}, remoteIP)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	settings := s.store.GetSettings()
	cfg := settings.Hosting.Normalized()
	sessID := "hsess_" + protocol.RandomHex(6)

	dec := protocol.HostingDecision{
		RequestID:  req.RequestID,
		Status:     "approved",
		SessionID:  sessID,
		Token:      dev.Token,
		ServerID:   settings.ServerID,
		ServerName: settings.ServerName,
		Config:     cfg,
		Message:    "电脑端已同意托管",
	}

	s.hosting.mu.Lock()
	pend.decided = true
	pend.decision = dec
	s.hosting.state = protocol.HostingState{
		Active:       true,
		SessionID:    sessID,
		DeviceID:     dev.DeviceID,
		DeviceName:   dev.DeviceName,
		DeviceIP:     dev.LastIP,
		ScreenWidth:  req.ScreenWidth,
		ScreenHeight: req.ScreenHeight,
		Config:       cfg,
		StartedAt:    time.Now().Unix(),
	}
	s.hosting.latestFrame = nil
	s.hosting.frameTimes = nil
	s.hosting.strokes = nil
	s.hosting.mu.Unlock()

	select {
	case pend.decisionCh <- dec:
	default:
	}

	s.hub.publish("device_updated", map[string]any{"devices": s.store.ListDevices(), "stats": s.store.Stats()})
	s.publishHostingState(fmt.Sprintf("已同意 %s 进入局域网托管模式", dev.DeviceName))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "hosting": s.hosting.snapshotState()})
}

func (s *Server) handleHostingReject(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	s.hosting.mu.Lock()
	pend := s.hosting.pending
	if pend != nil && !pend.decided {
		pend.decided = true
		pend.decision = protocol.HostingDecision{
			RequestID: pend.req.RequestID,
			Status:    "rejected",
			Message:   "电脑端拒绝了托管请求",
		}
		select {
		case pend.decisionCh <- pend.decision:
		default:
		}
	}
	s.hosting.pending = nil
	s.hosting.mu.Unlock()

	s.publishHostingState("已拒绝手机托管请求")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleHostingStartFromPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var body struct {
		DeviceID string `json:"device_id"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&body)

	dev, ok := s.pickOnlineDevice(body.DeviceID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "没有在线的已配对手机"})
		return
	}
	if dev.LastIP == "" || dev.CallbackPort <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "手机未上报远程控制端口"})
		return
	}

	cfg := s.store.GetSettings().Hosting.Normalized()
	sessID := "hsess_" + protocol.RandomHex(6)
	raw, _ := json.Marshal(map[string]any{
		"session_id": sessID,
		"config":     cfg,
	})
	resp, err := s.callPhone(r.Context(), dev, http.MethodPost, "/remote/hosting/start", raw)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "通知手机启动托管失败：" + err.Error()})
		return
	}
	resp.Body.Close()

	s.hosting.mu.Lock()
	s.hosting.state = protocol.HostingState{
		Active:     true,
		SessionID:  sessID,
		DeviceID:   dev.DeviceID,
		DeviceName: dev.DeviceName,
		DeviceIP:   dev.LastIP,
		Config:     cfg,
		StartedAt:  time.Now().Unix(),
	}
	s.hosting.latestFrame = nil
	s.hosting.frameTimes = nil
	s.hosting.strokes = nil
	s.hosting.mu.Unlock()

	s.publishHostingState(fmt.Sprintf("已启动 %s 局域网托管", dev.DeviceName))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "hosting": s.hosting.snapshotState()})
}

func (s *Server) handleHostingStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	s.hosting.mu.Lock()
	devID := s.hosting.state.DeviceID
	wasActive := s.hosting.state.Active
	cfg := s.hosting.state.Config
	s.hosting.state = protocol.HostingState{Config: cfg}
	s.hosting.latestFrame = nil
	s.hosting.frameTimes = nil
	s.hosting.strokes = nil
	s.hosting.mu.Unlock()

	// Notify phone if stopped from PC side (no phone token header)
	if wasActive && devID != "" && r.Header.Get("X-QA-Token") == "" {
		if dev, ok := s.store.GetDevice(devID); ok {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if resp, err := s.callPhone(ctx, dev, http.MethodPost, "/remote/hosting/stop", []byte(`{}`)); err == nil {
					resp.Body.Close()
				}
			}()
		}
	}

	s.publishHostingState("局域网托管已结束")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "hosting": s.hosting.snapshotState()})
}

func (s *Server) handleHostingState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"hosting": s.hosting.snapshotState(),
		"strokes": s.hosting.snapshotStrokes(),
	})
}

func (s *Server) handleHostingConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var cfg protocol.HostingConfig
	if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	cfg = cfg.Normalized()

	// Persist in PC settings
	settings := s.store.GetSettings()
	settings.Hosting = cfg
	_, _ = s.store.UpdateSettings(settings)

	s.hosting.mu.Lock()
	s.hosting.state.Config = cfg
	active := s.hosting.state.Active
	devID := s.hosting.state.DeviceID
	s.hosting.mu.Unlock()

	if active && devID != "" {
		if dev, ok := s.store.GetDevice(devID); ok {
			raw, _ := json.Marshal(cfg)
			if resp, err := s.callPhone(r.Context(), dev, http.MethodPost, "/remote/hosting/config", raw); err == nil {
				resp.Body.Close()
			}
		}
	}

	s.publishHostingState("")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "config": cfg})
}

func (s *Server) handleHostingFrameIngest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.requirePhoneAuth(r); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	jpegBytes, err := io.ReadAll(io.LimitReader(r.Body, 12*1024*1024))
	if err != nil || len(jpegBytes) == 0 {
		http.Error(w, "empty frame", http.StatusBadRequest)
		return
	}
	sessID := r.Header.Get("X-QA-Session-ID")
	sw, _ := strconv.Atoi(r.Header.Get("X-QA-Screen-W"))
	sh, _ := strconv.Atoi(r.Header.Get("X-QA-Screen-H"))
	fw, _ := strconv.Atoi(r.Header.Get("X-QA-Frame-W"))
	fh, _ := strconv.Atoi(r.Header.Get("X-QA-Frame-H"))

	if !s.hosting.ingestFrame(sessID, jpegBytes, sw, sh, fw, fh) {
		http.Error(w, "session inactive", http.StatusGone)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleHostingMJPEG(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=qaframe")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")

	ch := s.hosting.subscribeFrames()
	defer s.hosting.unsubscribeFrames(ch)

	for {
		select {
		case <-r.Context().Done():
			return
		case frame := <-ch:
			if len(frame) == 0 {
				continue
			}
			_, err := fmt.Fprintf(w, "--qaframe\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame))
			if err != nil {
				return
			}
			if _, err := w.Write(frame); err != nil {
				return
			}
			if _, err := io.WriteString(w, "\r\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleHostingSnapshot(w http.ResponseWriter, r *http.Request) {
	s.hosting.mu.RLock()
	frame := s.hosting.latestFrame
	s.hosting.mu.RUnlock()
	if len(frame) == 0 {
		http.Error(w, "no frame available", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(frame)
}

func (s *Server) activeHostedDevice() (*protocol.DeviceInfo, bool) {
	s.hosting.mu.RLock()
	active := s.hosting.state.Active
	devID := s.hosting.state.DeviceID
	s.hosting.mu.RUnlock()
	if !active || devID == "" {
		return nil, false
	}
	return s.store.GetDevice(devID)
}

func (s *Server) handleHostingTouch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	dev, ok := s.activeHostedDevice()
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前未处于托管会话"})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	resp, err := s.callPhone(r.Context(), dev, http.MethodPost, "/remote/touch", raw)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	resp.Body.Close()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleHostingKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	dev, ok := s.activeHostedDevice()
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前未处于托管会话"})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	resp, err := s.callPhone(r.Context(), dev, http.MethodPost, "/remote/key", raw)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	resp.Body.Close()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleHostingBrush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 512*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	var ev protocol.BrushEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.hosting.applyBrush(ev)

	if dev, ok := s.activeHostedDevice(); ok {
		if resp, err := s.callPhone(r.Context(), dev, http.MethodPost, "/remote/brush", raw); err == nil {
			resp.Body.Close()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- Clipboard & Hosting Selection Tools ---

func (s *Server) handleClipboardImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		ImageBase64 string `json:"image_base64"`
		SaveRecord  bool   `json:"save_record"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 24*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	imgBytes, mime, err := protocol.DecodeImageDataURI(req.ImageBase64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	clipErr := clipboard.SetImage(imgBytes)
	var rec *protocol.Record
	if req.SaveRecord {
		hs := s.hosting.snapshotState()
		rec, _ = s.store.CreateRecord(imgBytes, mime, protocol.Record{
			DeviceID:   hs.DeviceID,
			DeviceName: hs.DeviceName,
			Source:     "hosting-crop",
			Mode:       "upload_only",
			Status:     "uploaded",
			Tags:       []string{"快速截图"},
		})
		if rec != nil {
			s.hub.publish("record_created", map[string]any{"record": rec, "stats": s.store.Stats()})
		}
	}
	if clipErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "clipboard_native": false, "warning": clipErr.Error(), "record": rec})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "clipboard_native": true, "record": rec})
}

func (s *Server) handleClipboardText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if err := clipboard.SetText(req.Text); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "clipboard_native": false, "warning": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "clipboard_native": true})
}

func (s *Server) handleHostingOCR(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		ImageBase64 string `json:"image_base64"`
		ProviderID  string `json:"provider_id"`
		Model       string `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 24*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	imgBytes, mime, err := protocol.DecodeImageDataURI(req.ImageBase64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	provider, ok := s.store.ActiveProvider(req.ProviderID, req.Model)
	if !ok || strings.TrimSpace(provider.APIKey) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请先在「接口设置」中配置视觉模型 API Key"})
		return
	}

	res, err := solver.Solve(r.Context(), solver.SolveOptions{
		Mode:       "ocr",
		ImageBytes: imgBytes,
		ImageMime:  mime,
		Provider:   provider,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	extracted := strings.TrimSpace(res.Answer)
	clipOK := clipboard.SetText(extracted) == nil
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"text":             extracted,
		"clipboard_native": clipOK,
		"elapsed_ms":       res.ElapsedMs,
		"model":            provider.Model,
	})
}

func (s *Server) handleHostingTranslate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		ImageBase64 string `json:"image_base64"`
		TargetLang  string `json:"target_lang"`
		ProviderID  string `json:"provider_id"`
		Model       string `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 24*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	imgBytes, mime, err := protocol.DecodeImageDataURI(req.ImageBase64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	provider, ok := s.store.ActiveProvider(req.ProviderID, req.Model)
	if !ok || strings.TrimSpace(provider.APIKey) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请先在「接口设置」中配置视觉模型 API Key"})
		return
	}

	customPrompt := ""
	switch req.TargetLang {
	case "zh":
		customPrompt = "请将图片中的所有主要文字精准翻译为自然流畅的简体中文，保留段落结构。"
	case "en":
		customPrompt = "请将图片中的所有主要文字精准翻译为自然地道的英文，保留段落结构。"
	case "ja":
		customPrompt = "请将图片中的所有主要文字精准翻译为自然流畅的日文，保留段落结构。"
	}

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}

	res, solveErr := solver.Solve(r.Context(), solver.SolveOptions{
		Mode:         "translate",
		CustomPrompt: customPrompt,
		ImageBytes:   imgBytes,
		ImageMime:    mime,
		Provider:     provider,
		Callbacks: solver.StreamCallbacks{
			OnDelta: func(dc, dr string) {
				b, _ := json.Marshal(map[string]any{"content": dc, "reasoning": dr})
				fmt.Fprintf(w, "event: delta\ndata: %s\n\n", b)
				if flusher != nil {
					flusher.Flush()
				}
			},
		},
	})
	if solveErr != nil {
		b, _ := json.Marshal(map[string]any{"error": solveErr.Error()})
		fmt.Fprintf(w, "event: error\ndata: %s\n\n", b)
	} else {
		b, _ := json.Marshal(map[string]any{
			"text":       res.Answer,
			"elapsed_ms": res.ElapsedMs,
			"model":      provider.Model,
		})
		fmt.Fprintf(w, "event: done\ndata: %s\n\n", b)
	}
	if flusher != nil {
		flusher.Flush()
	}
}

func (s *Server) handleHostingSolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		ImageBase64 string `json:"image_base64"`
		Mode        string `json:"mode"`
		Prompt      string `json:"prompt"`
		ProviderID  string `json:"provider_id"`
		Model       string `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 24*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	imgBytes, mime, err := protocol.DecodeImageDataURI(req.ImageBase64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	mode := req.Mode
	if mode == "" {
		mode = "solve"
	}
	hs := s.hosting.snapshotState()
	rec, err := s.store.CreateRecord(imgBytes, mime, protocol.Record{
		DeviceID:   hs.DeviceID,
		DeviceName: hs.DeviceName,
		Source:     "hosting-crop",
		Mode:       mode,
		Status:     "uploaded",
		Prompt:     req.Prompt,
		Tags:       []string{"托管解题"},
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.hub.publish("record_created", map[string]any{"record": rec, "stats": s.store.Stats()})
	s.launchAsyncSolve(rec.ID, mode, req.Prompt, req.ProviderID, req.Model)
	writeJSON(w, http.StatusOK, map[string]any{"record": rec})
}

// --- Bidirectional Provider & Model Config Sync ---

func (s *Server) pickOnlineDevice(preferredID string) (*protocol.DeviceInfo, bool) {
	if preferredID != "" {
		if d, ok := s.store.GetDevice(preferredID); ok && d.LastIP != "" && d.CallbackPort > 0 {
			return d, true
		}
	}
	if d, ok := s.activeHostedDevice(); ok && d.LastIP != "" && d.CallbackPort > 0 {
		return d, true
	}
	devs := s.store.ListDevices()
	for i := range devs {
		if devs[i].Online && devs[i].LastIP != "" && devs[i].CallbackPort > 0 {
			d, _ := s.store.GetDevice(devs[i].DeviceID)
			return d, true
		}
	}
	for i := range devs {
		if devs[i].LastIP != "" && devs[i].CallbackPort > 0 {
			d, _ := s.store.GetDevice(devs[i].DeviceID)
			return d, true
		}
	}
	return nil, false
}

func (s *Server) callPhone(ctx context.Context, dev *protocol.DeviceInfo, method, path string, body []byte) (*http.Response, error) {
	if dev == nil || dev.LastIP == "" || dev.CallbackPort <= 0 {
		return nil, fmt.Errorf("手机未在线或未上报控制端口")
	}
	urlStr := fmt.Sprintf("http://%s:%d%s", dev.LastIP, dev.CallbackPort, path)
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, urlStr, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-QA-Token", dev.Token)
	resp, err := s.hosting.phoneClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, fmt.Errorf("手机返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

func (s *Server) pushProvidersToDevice(ctx context.Context, dev *protocol.DeviceInfo, merge bool) error {
	payload := s.store.ExportSyncProviders()
	raw, _ := json.Marshal(map[string]any{
		"active_index": payload.ActiveIndex,
		"providers":    payload.Providers,
		"updated_at":   payload.UpdatedAt,
		"merge":        merge,
	})
	resp, err := s.callPhone(ctx, dev, http.MethodPost, "/remote/providers", raw)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func (s *Server) handleSyncPull(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		DeviceID string `json:"device_id"`
		Replace  bool   `json:"replace"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req)
	dev, ok := s.pickOnlineDevice(req.DeviceID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "未找到可连接的已配对手机"})
		return
	}
	resp, err := s.callPhone(r.Context(), dev, http.MethodGet, "/remote/providers", nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "从手机拉取配置失败：" + err.Error()})
		return
	}
	var phonePayload protocol.ProviderSyncPayload
	err = json.NewDecoder(resp.Body).Decode(&phonePayload)
	resp.Body.Close()
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "解析手机配置失败：" + err.Error()})
		return
	}
	updated, err := s.store.ApplySyncProviders(phonePayload, !req.Replace)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.hub.publish("settings_updated", map[string]any{
		"settings": updated,
		"toast":    fmt.Sprintf("已从 %s 同步 %d 个模型供应商配置", dev.DeviceName, len(updated.Providers)),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": updated, "device_name": dev.DeviceName})
}

func (s *Server) handleSyncPush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		DeviceID string `json:"device_id"`
		Merge    bool   `json:"merge"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req)
	dev, ok := s.pickOnlineDevice(req.DeviceID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "未找到可连接的已配对手机"})
		return
	}
	if err := s.pushProvidersToDevice(r.Context(), dev, req.Merge); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "推送配置到手机失败：" + err.Error()})
		return
	}
	s.hub.publish("toast", map[string]any{"message": fmt.Sprintf("已将电脑端供应商配置同步到 %s", dev.DeviceName)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "device_name": dev.DeviceName})
}

func (s *Server) handleSyncBidirectional(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		DeviceID string `json:"device_id"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req)
	dev, ok := s.pickOnlineDevice(req.DeviceID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "未找到可连接的已配对手机"})
		return
	}

	// 1. Pull phone providers
	resp, err := s.callPhone(r.Context(), dev, http.MethodGet, "/remote/providers", nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "读取手机配置失败：" + err.Error()})
		return
	}
	var phonePayload protocol.ProviderSyncPayload
	_ = json.NewDecoder(resp.Body).Decode(&phonePayload)
	resp.Body.Close()

	// 2. Merge into PC settings (PC primary, Phone secondary)
	updated, err := s.store.ApplySyncProviders(phonePayload, true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	// 3. Push merged providers back to phone so both sides match 100%
	if err := s.pushProvidersToDevice(r.Context(), dev, false); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "写回手机配置失败：" + err.Error()})
		return
	}
	s.hub.publish("settings_updated", map[string]any{
		"settings": updated,
		"toast":    fmt.Sprintf("已与 %s 完成模型配置双向同步（共 %d 个供应商）", dev.DeviceName, len(updated.Providers)),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": updated, "device_name": dev.DeviceName})
}

func (s *Server) handleSyncPhoneMerge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	dev, ok := s.requirePhoneAuth(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	var req struct {
		Phone protocol.ProviderSyncPayload `json:"phone"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	updated, err := s.store.ApplySyncProviders(req.Phone, true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.hub.publish("settings_updated", map[string]any{
		"settings": updated,
		"toast":    fmt.Sprintf("手机 %s 触发了模型配置双向同步", dev.DeviceName),
	})
	writeJSON(w, http.StatusOK, s.store.ExportSyncProviders())
}

// Keep unused import check satisfied cleanly
var _ = net.ParseIP
