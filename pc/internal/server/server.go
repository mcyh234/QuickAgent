package server

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"quickagent/internal/protocol"
	"quickagent/pc/internal/solver"
	"quickagent/pc/internal/store"
)

//go:embed web/*
var webFS embed.FS

type sseHub struct {
	mu      sync.Mutex
	clients map[chan []byte]struct{}
}

func newSSEHub() *sseHub {
	return &sseHub{clients: map[chan []byte]struct{}{}}
}

func (h *sseHub) subscribe() chan []byte {
	ch := make(chan []byte, 128)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *sseHub) unsubscribe(ch chan []byte) {
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
}

func (h *sseHub) publish(eventType string, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	msg := []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", eventType, b))
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients {
		select {
		case ch <- msg:
		default:
		}
	}
}

type Server struct {
	store    *store.Store
	httpPort int
	udpPort  int
	hub      *sseHub
	mux      *http.ServeMux
	hosting  *hostingManager
	desktop  desktopBridge

	taskMu  sync.Mutex
	cancels map[string]context.CancelFunc
}

func New(st *store.Store, httpPort, udpPort int) *Server {
	s := &Server{
		store:    st,
		httpPort: httpPort,
		udpPort:  udpPort,
		hub:      newSSEHub(),
		mux:      http.NewServeMux(),
		hosting:  newHostingManager(st.GetSettings().Hosting),
		cancels:  map[string]context.CancelFunc{},
	}
	s.registerRoutes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) registerRoutes() {
	// Health & LAN pairing
	s.mux.HandleFunc("/api/ping", s.handlePing)
	s.mux.HandleFunc("/api/pair", s.handlePair)
	s.mux.HandleFunc("/api/devices/heartbeat", s.handleHeartbeat)

	// Phone bridge endpoints
	s.mux.HandleFunc("/api/phone/models", s.handlePhoneModels)
	s.mux.HandleFunc("/api/phone/analyze", s.handlePhoneAnalyze)
	s.mux.HandleFunc("/api/phone/mirror", s.handlePhoneMirror)

	// PC Web Workbench endpoints
	s.mux.HandleFunc("/api/events", s.handleEvents)
	s.mux.HandleFunc("/api/bootstrap", s.handleBootstrap)
	s.mux.HandleFunc("/api/settings", s.handleSettings)
	s.mux.HandleFunc("/api/settings/rotate-pin", s.handleRotatePIN)
	s.mux.HandleFunc("/api/providers/models", s.handleProviderModels)
	s.mux.HandleFunc("/api/devices", s.handleDevices)
	s.mux.HandleFunc("/api/devices/", s.handleDeviceAction)
	s.mux.HandleFunc("/api/records", s.handleRecords)
	s.mux.HandleFunc("/api/records/upload", s.handleRecordUpload)
	s.mux.HandleFunc("/api/records/batch-delete", s.handleBatchDelete)
	s.mux.HandleFunc("/api/records/export", s.handleExportMarkdown)
	s.mux.HandleFunc("/api/records/", s.handleRecordAction)
	s.mux.HandleFunc("/api/images/", s.handleImageServe)

	s.registerHostingAndSyncRoutes()
	s.registerDesktopRoutes()

	// Embedded Web UI
	sub, err := fs.Sub(webFS, "web")
	if err == nil {
		fileServer := http.FileServer(http.FS(sub))
		s.mux.Handle("/", fileServer)
	}
}

func (s *Server) registerCancel(recordID string, cancel context.CancelFunc) {
	s.taskMu.Lock()
	if old, ok := s.cancels[recordID]; ok {
		old()
	}
	s.cancels[recordID] = cancel
	s.taskMu.Unlock()
}

func (s *Server) clearCancel(recordID string) {
	s.taskMu.Lock()
	delete(s.cancels, recordID)
	s.taskMu.Unlock()
}

func (s *Server) stopTask(recordID string) bool {
	s.taskMu.Lock()
	cancel, ok := s.cancels[recordID]
	if ok {
		delete(s.cancels, recordID)
	}
	s.taskMu.Unlock()
	if ok && cancel != nil {
		cancel()
		return true
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.GetSettings()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"server_id":   cfg.ServerID,
		"server_name": cfg.ServerName,
		"version":     protocol.Version,
	})
}

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req protocol.PairRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.PairResponse{Paired: false, Message: "无效的配对请求"})
		return
	}
	remoteIP := clientIP(r)
	if req.PhoneIP != "" && remoteIP == "127.0.0.1" {
		remoteIP = req.PhoneIP
	}
	dev, needPIN, err := s.store.PairDevice(req, remoteIP)
	if err != nil {
		code := http.StatusUnauthorized
		if needPIN {
			code = http.StatusForbidden
		}
		writeJSON(w, code, protocol.PairResponse{
			Paired:     false,
			RequirePIN: needPIN,
			Message:    err.Error(),
		})
		return
	}
	cfg := s.store.GetSettings()
	s.hub.publish("device_updated", map[string]any{
		"devices": s.store.ListDevices(),
		"stats":   s.store.Stats(),
		"toast":   fmt.Sprintf("已自动配对手机：%s (%s)", dev.DeviceName, dev.LastIP),
	})
	writeJSON(w, http.StatusOK, protocol.PairResponse{
		Paired:     true,
		Token:      dev.Token,
		ServerID:   cfg.ServerID,
		ServerName: cfg.ServerName,
		Host:       protocol.PickBestLocalIPForPeer(net.ParseIP(remoteIP)),
		HTTPPort:   s.httpPort,
		Version:    protocol.Version,
	})
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	token := r.Header.Get("X-QA-Token")
	var hb protocol.HeartbeatRequest
	_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&hb)
	dev, ok := s.store.TouchDevice(token, hb, clientIP(r))
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "未配对或凭证已失效"})
		return
	}
	cfg := s.store.GetSettings()
	s.hub.publish("device_updated", map[string]any{
		"devices": s.store.ListDevices(),
		"stats":   s.store.Stats(),
	})
	_ = dev
	writeJSON(w, http.StatusOK, protocol.HeartbeatResponse{
		OK:               true,
		ServerID:         cfg.ServerID,
		ServerName:       cfg.ServerName,
		MirrorDirectToPC: cfg.MirrorDirectToPC,
		DefaultMode:      cfg.DefaultMode,
	})
}

func (s *Server) requirePhoneAuth(r *http.Request) (*protocol.DeviceInfo, bool) {
	return s.store.AuthenticateToken(r.Header.Get("X-QA-Token"))
}

func (s *Server) handlePhoneModels(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requirePhoneAuth(r); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"message": "未配对设备，请重新配对"}})
		return
	}
	cfg := s.store.GetSettings()
	models := []map[string]any{
		{"id": "pc-quick-solve", "object": "model", "owned_by": "quickagent-pc"},
		{"id": "pc-fast-answer", "object": "model", "owned_by": "quickagent-pc"},
		{"id": "pc-deep-solve", "object": "model", "owned_by": "quickagent-pc"},
		{"id": "pc-upload-only", "object": "model", "owned_by": "quickagent-pc"},
		{"id": "pc-translate", "object": "model", "owned_by": "quickagent-pc"},
		{"id": "pc-auto", "object": "model", "owned_by": "quickagent-pc"},
	}
	seen := map[string]bool{}
	for _, p := range cfg.Providers {
		if p.Model != "" && !seen[p.Model] {
			seen[p.Model] = true
			models = append(models, map[string]any{"id": "pc:" + p.Model, "object": "model", "owned_by": p.Name})
		}
		for _, m := range p.Models {
			if m != "" && !seen[m] {
				seen[m] = true
				models = append(models, map[string]any{"id": "pc:" + m, "object": "model", "owned_by": p.Name})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   models,
	})
}

func (s *Server) handlePhoneAnalyze(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]any{"message": "POST required"}})
		return
	}
	dev, ok := s.requirePhoneAuth(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"message": "设备未配对或凭证已过期"}})
		return
	}

	var req protocol.PhoneUploadRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 24*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"message": "请求 JSON 解析失败"}})
		return
	}
	imgBytes, mime, err := protocol.DecodeImageDataURI(req.ImageBase64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"message": "截图解码失败: " + err.Error()}})
		return
	}

	mode := req.Action
	if mode == "" {
		mode = s.store.GetSettings().DefaultMode
	}
	source := req.Source
	if source == "" {
		source = "phone-crop"
	}
	devName := dev.DeviceName
	if req.DeviceName != "" {
		devName = req.DeviceName
	}

	initialStatus := "solving"
	if mode == "upload_only" {
		initialStatus = "uploaded"
	}
	rec, err := s.store.CreateRecord(imgBytes, mime, protocol.Record{
		DeviceID:   dev.DeviceID,
		DeviceName: devName,
		Source:     source,
		Mode:       mode,
		Status:     initialStatus,
		Prompt:     req.Prompt,
		Tags:       defaultTagsForMode(mode),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]any{"message": "保存截图失败: " + err.Error()}})
		return
	}

	// Notify PC workbench immediately so the screenshot pops up live
	s.hub.publish("record_created", map[string]any{
		"record": rec,
		"stats":  s.store.Stats(),
		"toast":  fmt.Sprintf("收到来自 %s 的新截图", devName),
	})

	flusher, _ := w.(http.Flusher)
	sendPhoneSSE := func(text string) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		chunk, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"delta": map[string]any{"content": text}}},
		})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		if flusher != nil {
			flusher.Flush()
		}
	}

	cfg := s.store.GetSettings()
	if mode == "upload_only" {
		msg := fmt.Sprintf("截图已上传至电脑端 **%s**（编号 `%s`）。\n\n可在电脑端工作台查看截图、管理记录或点击「⚡ 快速解题」。", cfg.ServerName, rec.ID)
		sendPhoneSSE(msg)
		return
	}

	provider, ok := s.store.ActiveProvider("", req.Model)
	if !ok || strings.TrimSpace(provider.APIKey) == "" {
		updated, _ := s.store.MutateRecord(rec.ID, func(r *protocol.Record) {
			r.Status = "uploaded"
			r.Error = "电脑端尚未配置 AI 接口 API Key"
		})
		s.hub.publish("record_updated", map[string]any{"record": updated, "stats": s.store.Stats()})
		msg := fmt.Sprintf("截图已保存到电脑端 **%s**（编号 `%s`）。\n\n电脑端尚未配置 AI 接口密钥，请先在电脑端「接口设置」填写 API Key，然后点击「⚡ 快速解题」。", cfg.ServerName, rec.ID)
		sendPhoneSSE(msg)
		return
	}

	// Stream live to BOTH the Android phone overlay AND the PC Web UI simultaneously!
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}

	solveCtx, cancel := context.WithTimeout(r.Context(), 160*time.Second)
	s.registerCancel(rec.ID, cancel)
	defer func() {
		cancel()
		s.clearCancel(rec.ID)
	}()

	res, solveErr := solver.Solve(solveCtx, solver.SolveOptions{
		Mode:         mode,
		CustomPrompt: req.Prompt,
		ImageBytes:   imgBytes,
		ImageMime:    mime,
		Provider:     provider,
		WithTools:    req.WithTools,
		Callbacks: solver.StreamCallbacks{
			OnDelta: func(dc, dr string) {
				s.hub.publish("record_delta", map[string]any{
					"id":        rec.ID,
					"content":   dc,
					"reasoning": dr,
				})
			},
			OnRawSSE: func(rawLine string) {
				_, _ = io.WriteString(w, rawLine)
				if flusher != nil {
					flusher.Flush()
				}
			},
		},
	})

	finalRec, _ := s.store.MutateRecord(rec.ID, func(r *protocol.Record) {
		r.Model = provider.Model
		r.ProviderName = provider.Name
		if res != nil {
			r.Answer = res.Answer
			r.ShortAnswer = res.ShortAnswer
			r.Reasoning = res.Reasoning
			r.PromptTokens = res.PromptTokens
			r.CompletionTokens = res.CompletionTokens
			r.FirstTokenMs = res.FirstTokenMs
			r.ElapsedMs = res.ElapsedMs
		}
		if solveErr != nil {
			if errors.Is(solveErr, context.Canceled) {
				r.Status = "stopped"
			} else {
				r.Status = "error"
				r.Error = solveErr.Error()
			}
		} else {
			r.Status = "done"
			r.Error = ""
			r.Title = refineTitleFromAnswer(r.Title, r.ShortAnswer, r.Answer)
		}
	})
	s.hub.publish("record_updated", map[string]any{"record": finalRec, "stats": s.store.Stats()})

	if solveErr != nil && (res == nil || res.Answer == "") {
		errChunk, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"delta": map[string]any{"content": "\n\n> 电脑端分析出错：" + solveErr.Error()}}},
		})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", errChunk)
		if flusher != nil {
			flusher.Flush()
		}
	}
}

func (s *Server) handlePhoneMirror(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	dev, ok := s.requirePhoneAuth(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	var req protocol.PhoneUploadRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 24*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	imgBytes, mime, err := protocol.DecodeImageDataURI(req.ImageBase64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	short := solver.ExtractShortAnswer(req.ExistingAnswer)
	rec, err := s.store.CreateRecord(imgBytes, mime, protocol.Record{
		DeviceID:         dev.DeviceID,
		DeviceName:       dev.DeviceName,
		Source:           "phone-mirror",
		Mode:             req.Action,
		Status:           "done",
		Prompt:           req.Prompt,
		Answer:           req.ExistingAnswer,
		ShortAnswer:      short,
		Reasoning:        req.ExistingReasoning,
		Model:            req.Model,
		PromptTokens:     req.PromptTokens,
		CompletionTokens: req.CompletionTokens,
		ElapsedMs:        req.ElapsedMs,
		Tags:             defaultTagsForMode(req.Action),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.hub.publish("record_created", map[string]any{"record": rec, "stats": s.store.Stats()})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": rec.ID})
}

// --- PC Web Workbench API ---

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := s.hub.subscribe()
	defer s.hub.unsubscribe(ch)

	_, _ = io.WriteString(w, "event: connected\ndata: {\"ok\":true}\n\n")
	flusher.Flush()

	pingTicker := time.NewTicker(20 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-pingTicker.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		case msg := <-ch:
			if _, err := w.Write(msg); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	ifaces := protocol.LocalIPv4Interfaces()
	lanIPs := make([]string, 0, len(ifaces))
	for _, it := range ifaces {
		lanIPs = append(lanIPs, it.IP.String())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":   protocol.Version,
		"http_port": s.httpPort,
		"udp_port":  s.udpPort,
		"lan_ips":   lanIPs,
		"settings":  s.store.GetSettings(),
		"devices":   s.store.ListDevices(),
		"stats":     s.store.Stats(),
		"records":   s.store.ListRecords(store.RecordFilter{}),
		"hosting":   s.hosting.snapshotState(),
		"strokes":   s.hosting.snapshotStrokes(),
	})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.store.GetSettings())
	case http.MethodPut, http.MethodPost:
		var in protocol.PCSettings
		if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		updated, err := s.store.UpdateSettings(in)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		s.hub.publish("settings_updated", map[string]any{"settings": updated})
		if updated.AutoSyncConfig {
			if dev, ok := s.pickOnlineDevice(""); ok {
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
					defer cancel()
					if err := s.pushProvidersToDevice(ctx, dev, false); err == nil {
						s.hub.publish("toast", map[string]any{"message": fmt.Sprintf("已自动同步模型配置至 %s", dev.DeviceName)})
					}
				}()
			}
		}
		writeJSON(w, http.StatusOK, updated)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

func (s *Server) handleRotatePIN(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	pin, err := s.store.RotatePIN()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.hub.publish("settings_updated", map[string]any{"settings": s.store.GetSettings()})
	writeJSON(w, http.StatusOK, map[string]any{"pair_pin": pin})
}

func (s *Server) handleProviderModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var p protocol.AIProvider
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	models, err := solver.FetchModels(r.Context(), p)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"devices": s.store.ListDevices()})
}

func (s *Server) handleDeviceAction(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/devices/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "device id required"})
		return
	}
	deviceID := parts[0]
	if len(parts) == 1 && r.Method == http.MethodDelete {
		if !s.store.DeleteDevice(deviceID) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "device not found"})
			return
		}
		s.hub.publish("device_updated", map[string]any{"devices": s.store.ListDevices(), "stats": s.store.Stats()})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if len(parts) == 2 && parts[1] == "capture" && r.Method == http.MethodPost {
		s.handleRemoteDeviceCapture(w, r, deviceID)
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"error": "unsupported device action"})
}

func (s *Server) handleRemoteDeviceCapture(w http.ResponseWriter, r *http.Request, deviceID string) {
	dev, ok := s.store.GetDevice(deviceID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "设备不存在"})
		return
	}
	if dev.LastIP == "" || dev.CallbackPort <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该设备未上报远程截屏端口，请确认手机端守护进程已运行"})
		return
	}
	var opts struct {
		AutoSolve bool   `json:"auto_solve"`
		Mode      string `json:"mode"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&opts)
	if opts.Mode == "" {
		opts.Mode = s.store.GetSettings().DefaultMode
	}

	target := fmt.Sprintf("http://%s:%d/remote/capture", dev.LastIP, dev.CallbackPort)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	req.Header.Set("X-QA-Token", dev.Token)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "连接手机远程截屏失败: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("手机截屏失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))})
		return
	}
	pngBytes, err := io.ReadAll(io.LimitReader(resp.Body, 24*1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	rec, err := s.store.CreateRecord(pngBytes, "image/png", protocol.Record{
		DeviceID:   dev.DeviceID,
		DeviceName: dev.DeviceName,
		Source:     "phone-remote",
		Mode:       opts.Mode,
		Status:     "uploaded",
		Tags:       defaultTagsForMode(opts.Mode),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.hub.publish("record_created", map[string]any{
		"record": rec,
		"stats":  s.store.Stats(),
		"toast":  fmt.Sprintf("已远程截取 %s 屏幕", dev.DeviceName),
	})
	if opts.AutoSolve {
		s.launchAsyncSolve(rec.ID, opts.Mode, "", "", "")
	}
	writeJSON(w, http.StatusOK, map[string]any{"record": rec})
}

func (s *Server) handleRecords(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET required"})
		return
	}
	q := r.URL.Query()
	list := s.store.ListRecords(store.RecordFilter{
		Query:    q.Get("q"),
		Status:   q.Get("status"),
		Mode:     q.Get("mode"),
		Tag:      q.Get("tag"),
		DeviceID: q.Get("device_id"),
		Favorite: q.Get("favorite") == "1" || q.Get("favorite") == "true",
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"records": list,
		"stats":   s.store.Stats(),
	})
}

func (s *Server) handleRecordUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		ImageBase64 string   `json:"image_base64"`
		Title       string   `json:"title"`
		Mode        string   `json:"mode"`
		Prompt      string   `json:"prompt"`
		Tags        []string `json:"tags"`
		AutoSolve   bool     `json:"auto_solve"`
		ProviderID  string   `json:"provider_id"`
		Model       string   `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 24*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	imgBytes, mime, err := protocol.DecodeImageDataURI(req.ImageBase64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无效的图片数据: " + err.Error()})
		return
	}
	mode := req.Mode
	if mode == "" {
		mode = s.store.GetSettings().DefaultMode
	}
	tags := req.Tags
	if len(tags) == 0 {
		tags = defaultTagsForMode(mode)
	}
	rec, err := s.store.CreateRecord(imgBytes, mime, protocol.Record{
		Title:  req.Title,
		Source: "pc-upload",
		Mode:   mode,
		Status: "uploaded",
		Prompt: req.Prompt,
		Tags:   tags,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.hub.publish("record_created", map[string]any{
		"record": rec,
		"stats":  s.store.Stats(),
	})
	if req.AutoSolve {
		s.launchAsyncSolve(rec.ID, mode, req.Prompt, req.ProviderID, req.Model)
	}
	writeJSON(w, http.StatusOK, map[string]any{"record": rec})
}

func (s *Server) handleBatchDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	for _, id := range req.IDs {
		s.stopTask(id)
	}
	n := s.store.BatchDeleteRecords(req.IDs)
	s.hub.publish("record_deleted", map[string]any{"ids": req.IDs, "stats": s.store.Stats()})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": n})
}

func (s *Server) handleExportMarkdown(w http.ResponseWriter, r *http.Request) {
	var ids []string
	if raw := strings.TrimSpace(r.URL.Query().Get("ids")); raw != "" {
		for _, id := range strings.Split(raw, ",") {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
	}
	md := s.store.ExportMarkdown(ids)
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"QuickAgent-Records-%s.md\"", time.Now().Format("20060102-150405")))
	_, _ = io.WriteString(w, md)
}

func (s *Server) handleRecordAction(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/records/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "record id required"})
		return
	}
	id := parts[0]
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			rec, ok := s.store.GetRecord(id)
			if !ok {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": "记录不存在"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"record": rec})
		case http.MethodPatch:
			var patch store.RecordPatch
			if err := json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&patch); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			rec, ok := s.store.PatchRecord(id, patch)
			if !ok {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": "记录不存在"})
				return
			}
			s.hub.publish("record_updated", map[string]any{"record": rec, "stats": s.store.Stats()})
			writeJSON(w, http.StatusOK, map[string]any{"record": rec})
		case http.MethodDelete:
			s.stopTask(id)
			if !s.store.DeleteRecord(id) {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": "记录不存在"})
				return
			}
			s.hub.publish("record_deleted", map[string]any{"ids": []string{id}, "stats": s.store.Stats()})
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
		return
	}

	action := parts[1]
	switch action {
	case "solve":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		var req struct {
			Mode       string `json:"mode"`
			Prompt     string `json:"prompt"`
			ProviderID string `json:"provider_id"`
			Model      string `json:"model"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req)
		if _, ok := s.store.GetRecord(id); !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "记录不存在"})
			return
		}
		s.launchAsyncSolve(id, req.Mode, req.Prompt, req.ProviderID, req.Model)
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "id": id})

	case "stop":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		stopped := s.stopTask(id)
		writeJSON(w, http.StatusOK, map[string]any{"stopped": stopped})

	case "crop":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		var req struct {
			ImageBase64 string `json:"image_base64"`
			AsNew       bool   `json:"as_new"`
			AutoSolve   bool   `json:"auto_solve"`
			Mode        string `json:"mode"`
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
		orig, ok := s.store.GetRecord(id)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "记录不存在"})
			return
		}
		var target *protocol.Record
		if req.AsNew {
			target, err = s.store.CreateRecord(imgBytes, mime, protocol.Record{
				Title:      orig.Title + " (裁剪)",
				DeviceID:   orig.DeviceID,
				DeviceName: orig.DeviceName,
				Source:     orig.Source,
				Mode:       req.Mode,
				Status:     "uploaded",
				Tags:       append([]string(nil), orig.Tags...),
			})
			if err == nil {
				s.hub.publish("record_created", map[string]any{"record": target, "stats": s.store.Stats()})
			}
		} else {
			target, err = s.store.ReplaceRecordImage(id, imgBytes, mime)
			if err == nil {
				s.hub.publish("record_updated", map[string]any{"record": target, "stats": s.store.Stats()})
			}
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		if req.AutoSolve {
			s.launchAsyncSolve(target.ID, req.Mode, "", "", "")
		}
		writeJSON(w, http.StatusOK, map[string]any{"record": target})

	case "followup":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		var req struct {
			Question   string `json:"question"`
			ProviderID string `json:"provider_id"`
			Model      string `json:"model"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		req.Question = strings.TrimSpace(req.Question)
		if req.Question == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "追问内容不能为空"})
			return
		}
		s.launchAsyncFollowUp(id, req.Question, req.ProviderID, req.Model)
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown record action"})
	}
}

func (s *Server) launchAsyncSolve(recordID, mode, customPrompt, providerID, model string) {
	go func() {
		rec, ok := s.store.GetRecord(recordID)
		if !ok {
			return
		}
		if mode == "" {
			mode = rec.Mode
		}
		if mode == "" || mode == "upload_only" {
			mode = "solve"
		}
		provider, ok := s.store.ActiveProvider(providerID, model)
		if !ok || strings.TrimSpace(provider.APIKey) == "" {
			updated, _ := s.store.MutateRecord(recordID, func(r *protocol.Record) {
				r.Status = "error"
				r.Error = "请先在右上角「接口设置」中填写 AI 接口 API Key 与视觉模型"
			})
			s.hub.publish("record_updated", map[string]any{"record": updated, "stats": s.store.Stats()})
			return
		}
		imgBytes, mime, err := s.store.ReadRecordImage(recordID)
		if err != nil {
			updated, _ := s.store.MutateRecord(recordID, func(r *protocol.Record) {
				r.Status = "error"
				r.Error = "读取截图文件失败: " + err.Error()
			})
			s.hub.publish("record_updated", map[string]any{"record": updated, "stats": s.store.Stats()})
			return
		}

		started, _ := s.store.MutateRecord(recordID, func(r *protocol.Record) {
			r.Mode = mode
			if customPrompt != "" {
				r.Prompt = customPrompt
			}
			r.Status = "solving"
			r.Answer = ""
			r.ShortAnswer = ""
			r.Reasoning = ""
			r.Error = ""
			r.Model = provider.Model
			r.ProviderName = provider.Name
		})
		s.hub.publish("record_updated", map[string]any{"record": started, "stats": s.store.Stats()})

		ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
		s.registerCancel(recordID, cancel)
		defer func() {
			cancel()
			s.clearCancel(recordID)
		}()

		res, solveErr := solver.Solve(ctx, solver.SolveOptions{
			Mode:         mode,
			CustomPrompt: customPrompt,
			ImageBytes:   imgBytes,
			ImageMime:    mime,
			Provider:     provider,
			Callbacks: solver.StreamCallbacks{
				OnDelta: func(dc, dr string) {
					s.hub.publish("record_delta", map[string]any{
						"id":        recordID,
						"content":   dc,
						"reasoning": dr,
					})
				},
			},
		})

		finalRec, _ := s.store.MutateRecord(recordID, func(r *protocol.Record) {
			if res != nil {
				r.Answer = res.Answer
				r.ShortAnswer = res.ShortAnswer
				r.Reasoning = res.Reasoning
				r.PromptTokens = res.PromptTokens
				r.CompletionTokens = res.CompletionTokens
				r.FirstTokenMs = res.FirstTokenMs
				r.ElapsedMs = res.ElapsedMs
			}
			if solveErr != nil {
				if errors.Is(solveErr, context.Canceled) {
					r.Status = "stopped"
				} else {
					r.Status = "error"
					r.Error = solveErr.Error()
				}
			} else {
				r.Status = "done"
				r.Error = ""
				r.Title = refineTitleFromAnswer(r.Title, r.ShortAnswer, r.Answer)
			}
		})
		s.hub.publish("record_updated", map[string]any{"record": finalRec, "stats": s.store.Stats()})
	}()
}

func (s *Server) launchAsyncFollowUp(recordID, question, providerID, model string) {
	go func() {
		rec, ok := s.store.GetRecord(recordID)
		if !ok {
			return
		}
		provider, ok := s.store.ActiveProvider(providerID, model)
		if !ok || strings.TrimSpace(provider.APIKey) == "" {
			s.hub.publish("toast", map[string]any{"message": "请先在接口设置中配置 API Key"})
			return
		}
		imgBytes, mime, err := s.store.ReadRecordImage(recordID)
		if err != nil {
			return
		}
		userMsg := protocol.FollowUpMessage{
			ID:        "fu_" + protocol.RandomHex(4),
			Role:      "user",
			Content:   question,
			CreatedAt: time.Now().Unix(),
		}
		asstID := "fu_" + protocol.RandomHex(4)
		asstMsg := protocol.FollowUpMessage{
			ID:        asstID,
			Role:      "assistant",
			Content:   "",
			Model:     provider.Model,
			CreatedAt: time.Now().Unix(),
		}
		updated, _ := s.store.MutateRecord(recordID, func(r *protocol.Record) {
			r.FollowUps = append(r.FollowUps, userMsg, asstMsg)
		})
		s.hub.publish("record_updated", map[string]any{"record": updated, "stats": s.store.Stats()})

		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
		s.registerCancel(recordID, cancel)
		defer func() {
			cancel()
			s.clearCancel(recordID)
		}()

		res, err := solver.AskFollowUp(ctx, provider, imgBytes, mime, rec, question, solver.StreamCallbacks{
			OnDelta: func(dc, dr string) {
				s.hub.publish("followup_delta", map[string]any{
					"record_id":   recordID,
					"followup_id": asstID,
					"content":     dc,
					"reasoning":   dr,
				})
			},
		})
		finalRec, _ := s.store.MutateRecord(recordID, func(r *protocol.Record) {
			for i := range r.FollowUps {
				if r.FollowUps[i].ID == asstID {
					if res != nil {
						r.FollowUps[i].Content = res.Answer
						r.FollowUps[i].Reasoning = res.Reasoning
					}
					if err != nil && r.FollowUps[i].Content == "" {
						r.FollowUps[i].Content = "追问解答失败：" + err.Error()
					}
				}
			}
		})
		s.hub.publish("record_updated", map[string]any{"record": finalRec, "stats": s.store.Stats()})
	}()
}

func (s *Server) handleImageServe(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(strings.TrimPrefix(r.URL.Path, "/api/images/"))
	if name == "" || name == "." || name == "/" {
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(s.store.ImageDir(), name)
	if _, err := os.Stat(full); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(w, r, full)
}

func defaultTagsForMode(mode string) []string {
	switch mode {
	case "solve", "fast_solve", "deep_solve":
		return []string{"解题"}
	case "translate":
		return []string{"翻译"}
	case "upload_only":
		return []string{"待分析"}
	default:
		return []string{"截图分析"}
	}
}

func refineTitleFromAnswer(currentTitle, shortAnswer, answer string) string {
	// Keep custom user-edited titles; only enhance auto-generated timestamp titles
	if !strings.Contains(currentTitle, " · ") {
		return currentTitle
	}
	if shortAnswer != "" {
		clean := strings.NewReplacer("$", "", "\\boxed{", "", "}", "", "\n", " ").Replace(shortAnswer)
		clean = strings.TrimSpace(clean)
		if clean != "" {
			r := []rune(clean)
			if len(r) > 22 {
				clean = string(r[:22]) + "…"
			}
			return currentTitle + " [" + clean + "]"
		}
	}
	_ = log.Default()
	return currentTitle
}
