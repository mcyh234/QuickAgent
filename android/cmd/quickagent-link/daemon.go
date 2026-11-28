package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"quickagent/internal/protocol"
)

func screencapBinary() string {
	if v := strings.TrimSpace(os.Getenv("QUICKAGENT_SCREENCAP")); v != "" {
		return v
	}
	return "/system/bin/screencap"
}

func captureScreenPNG() ([]byte, error) {
	cmd := exec.Command(screencapBinary(), "-p")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("screencap failed: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	out := stdout.Bytes()
	if len(out) < 8 || !bytes.Equal(out[:4], []byte{0x89, 'P', 'N', 'G'}) {
		return nil, errors.New("screencap did not produce valid PNG output")
	}
	return out, nil
}

// runDaemon runs in the background on Android:
// 1. Auto-discovers & pairs with QuickAgent PC on LAN, maintaining heartbeat
// 2. Serves LAN remote callback API (:18922): remote capture, hosting control, touch, keys, brush relay, provider sync
// 3. Serves Local Overlay IPC API (127.0.0.1:18924) for the remade Android OverlayService APK
// 4. Watches hardware volume keys to toggle/hide the floating overlay
func runDaemon() int {
	st := loadPairState()
	caster := NewScreenCaster()
	defer caster.Stop()

	touch := NewTouchInjector()
	defer touch.Close()

	overlay := NewOverlayIPC()
	defer overlay.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Volume keys are handled directly inside the native Dear ImGui TouchRouter.

	// 1. LAN Remote Control HTTP server (:18922)
	lanLn, err := net.Listen("tcp4", fmt.Sprintf(":%d", protocol.DefaultPhonePort))
	if err != nil {
		lanLn, err = net.Listen("tcp4", ":0")
	}
	if err != nil {
		log.Printf("[daemon] failed to open LAN listener: %v", err)
	} else {
		st.CallbackPort = lanLn.Addr().(*net.TCPAddr).Port
		_ = savePairState(st)
		lanSrv := &http.Server{
			Handler:           buildLANHandler(caster, touch, overlay),
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			log.Printf("[daemon] LAN control listener active on :%d", st.CallbackPort)
			_ = lanSrv.Serve(lanLn)
		}()
		defer lanSrv.Close()
	}

	// 2. Local Overlay Control API (127.0.0.1:18924)
	localLn, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", protocol.LocalAgentAPIPort))
	if err != nil {
		log.Printf("[daemon] failed to open local overlay API :%d: %v", protocol.LocalAgentAPIPort, err)
	} else {
		localSrv := &http.Server{
			Handler:           buildLocalOverlayHandler(caster, overlay),
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			log.Printf("[daemon] local overlay API active on 127.0.0.1:%d", protocol.LocalAgentAPIPort)
			_ = localSrv.Serve(localLn)
		}()
		defer localSrv.Close()
	}

	log.Printf("[daemon] QuickAgent LAN Link v%s started (device=%s id=%s)", protocol.Version, st.DeviceName, st.DeviceID)

	syncOnce := func() {
		st = loadPairState()
		if st.IsPaired() {
			hbCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			ok := sendHeartbeat(hbCtx, st, caster.IsActive())
			cancel()
			if ok {
				return
			}
			log.Printf("[daemon] paired PC %s:%d unreachable, re-discovering on LAN...", st.Host, st.Port)
		}
		discCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := ensurePaired(discCtx, st, 2500*time.Millisecond)
		cancel()
		if err == nil {
			log.Printf("[daemon] auto-paired with PC %q at %s:%d", st.ServerName, st.Host, st.Port)
			overlay.SendUI("status_update", st.ServerName)
		}
	}

	syncOnce()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Printf("[daemon] shutting down cleanly")
			return 0
		case <-ticker.C:
			syncOnce()
		}
	}
}

func buildLANHandler(caster *ScreenCaster, touch *TouchInjector, overlay *OverlayIPC) http.Handler {
	mux := http.NewServeMux()
	checkAuth := func(w http.ResponseWriter, r *http.Request) (*PairState, bool) {
		cur := loadPairState()
		if cur.Token == "" || r.Header.Get("X-QA-Token") != cur.Token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return nil, false
		}
		return cur, true
	}

	mux.HandleFunc("/remote/status", func(w http.ResponseWriter, r *http.Request) {
		cur, ok := checkAuth(w, r)
		if !ok {
			return
		}
		sw, sh := caster.ScreenSize()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":              true,
			"device_id":       cur.DeviceID,
			"device_name":     cur.DeviceName,
			"android_version": cur.AndroidVersion,
			"version":         protocol.Version,
			"hosting_active":  caster.IsActive(),
			"screen_width":    sw,
			"screen_height":   sh,
		})
	})

	mux.HandleFunc("/remote/capture", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if _, ok := checkAuth(w, r); !ok {
			return
		}
		png, err := captureScreenPNG()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(png)
	})

	mux.HandleFunc("/remote/hosting/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		cur, ok := checkAuth(w, r)
		if !ok {
			return
		}
		var req struct {
			SessionID string                 `json:"session_id"`
			Config    protocol.HostingConfig `json:"config"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
		if req.SessionID == "" {
			req.SessionID = "sess_" + protocol.RandomHex(6)
		}
		caster.Start(req.SessionID, req.Config, func() {
			overlay.SendUI("hosting_stopped", "")
		})
		overlay.SendUI("hosting_started", cur.ServerName)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "session_id": req.SessionID})
	})

	mux.HandleFunc("/remote/hosting/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if _, ok := checkAuth(w, r); !ok {
			return
		}
		caster.Stop()
		_ = overlay.SendBrush(protocol.BrushEvent{Type: "clear"})
		overlay.SendUI("hosting_stopped", "")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	mux.HandleFunc("/remote/hosting/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if _, ok := checkAuth(w, r); !ok {
			return
		}
		var cfg protocol.HostingConfig
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&cfg); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		caster.UpdateConfig(cfg)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "config": caster.GetConfig()})
	})

	mux.HandleFunc("/remote/touch", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if _, ok := checkAuth(w, r); !ok {
			return
		}
		var ev protocol.TouchEvent
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&ev); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sw, sh := caster.ScreenSize()
		if err := touch.HandleTouch(ev, sw, sh); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	mux.HandleFunc("/remote/key", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if _, ok := checkAuth(w, r); !ok {
			return
		}
		var ev protocol.KeyEvent
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&ev); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := injectAndroidKey(ev); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	mux.HandleFunc("/remote/brush", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if _, ok := checkAuth(w, r); !ok {
			return
		}
		var ev protocol.BrushEvent
		if err := json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&ev); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = overlay.SendBrush(ev)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	mux.HandleFunc("/remote/providers", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := checkAuth(w, r); !ok {
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(readSyncProviders())
		case http.MethodPost, http.MethodPut:
			var req struct {
				protocol.ProviderSyncPayload
				Merge bool `json:"merge"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			res, err := applySyncProviders(req.ProviderSyncPayload, req.Merge)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			overlay.SendUI("status_update", "")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(res)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	return mux
}

func buildLocalOverlayHandler(caster *ScreenCaster, overlay *OverlayIPC) http.Handler {
	mux := http.NewServeMux()
	var cropMu sync.Mutex
	var cropCancel context.CancelFunc
	var lastCropPNG []byte
	setCropCancel := func(fn context.CancelFunc) {
		cropMu.Lock()
		if cropCancel != nil {
			cropCancel()
		}
		cropCancel = fn
		cropMu.Unlock()
	}
	cancelActiveCrop := func() {
		cropMu.Lock()
		fn := cropCancel
		cropCancel = nil
		cropMu.Unlock()
		if fn != nil {
			fn()
		}
	}
	saveLastCrop := func(b []byte) {
		cropMu.Lock()
		lastCropPNG = append([]byte(nil), b...)
		cropMu.Unlock()
	}
	getLastCrop := func() []byte {
		cropMu.Lock()
		defer cropMu.Unlock()
		return append([]byte(nil), lastCropPNG...)
	}

	writeLocalJSON := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}

	mux.HandleFunc("/local/status", func(w http.ResponseWriter, r *http.Request) {
		st := loadPairState()
		online := false
		if st.IsPaired() {
			pCtx, cancel := context.WithTimeout(r.Context(), 1200*time.Millisecond)
			online = pingPC(pCtx, st.Host, st.Port, st.Token)
			cancel()
		}
		cfg := loadProvidersConfig()
		writeLocalJSON(w, http.StatusOK, map[string]any{
			"device_id":       st.DeviceID,
			"device_name":     st.DeviceName,
			"pc_online":       online,
			"server_name":     st.ServerName,
			"pc_host":         st.Host,
			"pc_port":         st.Port,
			"hosting_active":  caster.IsActive(),
			"active_provider": cfg.Active,
			"providers":       cfg.Providers,
		})
	})

	mux.HandleFunc("/local/pair", func(w http.ResponseWriter, r *http.Request) {
		st := loadPairState()
		pCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := ensurePaired(pCtx, st, 4*time.Second); err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"paired": false, "error": err.Error()})
			return
		}
		writeLocalJSON(w, http.StatusOK, map[string]any{
			"paired":      true,
			"server_name": st.ServerName,
			"host":        st.Host,
			"port":        st.Port,
		})
	})

	mux.HandleFunc("/local/hosting/request", func(w http.ResponseWriter, r *http.Request) {
		st := loadPairState()
		var body struct {
			ScreenWidth  int `json:"screen_width"`
			ScreenHeight int `json:"screen_height"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&body)

		// Discover PC on LAN if we don't have a live endpoint yet
		host := st.Host
		port := st.Port
		discCtx, discCancel := context.WithTimeout(r.Context(), 4*time.Second)
		if host == "" || !pingPC(discCtx, host, port, st.Token) {
			servers, _ := discoverLAN(discCtx, st, 3*time.Second)
			if len(servers) > 0 {
				host = servers[0].Host
				port = servers[0].HTTPPort
			}
		}
		discCancel()
		if host == "" {
			writeLocalJSON(w, http.StatusOK, map[string]any{
				"approved": false,
				"message":  "未在局域网内发现 QuickAgent 电脑端，请先启动电脑端",
			})
			return
		}

		// Send hosting pairing request to PC & await PC user consent
		reqPayload := protocol.HostingRequest{
			DeviceID:       st.DeviceID,
			DeviceName:     st.DeviceName,
			AndroidVersion: st.AndroidVersion,
			PhoneIP:        protocol.PickBestLocalIPForPeer(net.ParseIP(host)),
			CallbackPort:   st.CallbackPort,
			ScreenWidth:    body.ScreenWidth,
			ScreenHeight:   body.ScreenHeight,
		}
		rawReq, _ := json.Marshal(reqPayload)
		client := &http.Client{Timeout: 40 * time.Second}
		pcReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, fmt.Sprintf("http://%s:%d/api/hosting/request", host, port), bytes.NewReader(rawReq))
		if err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"approved": false, "message": err.Error()})
			return
		}
		pcReq.Header.Set("Content-Type", "application/json")
		if st.Token != "" {
			pcReq.Header.Set("X-QA-Token", st.Token)
		}
		resp, err := client.Do(pcReq)
		if err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"approved": false, "message": "连接电脑端失败：" + err.Error()})
			return
		}
		var initial protocol.HostingDecision
		_ = json.NewDecoder(resp.Body).Decode(&initial)
		resp.Body.Close()

		decision := initial
		if decision.Status == "pending" && decision.RequestID != "" {
			waitReq, _ := http.NewRequestWithContext(r.Context(), http.MethodGet,
				fmt.Sprintf("http://%s:%d/api/hosting/wait/%s", host, port, decision.RequestID), nil)
			waitResp, err := client.Do(waitReq)
			if err != nil {
				writeLocalJSON(w, http.StatusOK, map[string]any{"approved": false, "message": "等待电脑端同意超时或中断"})
				return
			}
			_ = json.NewDecoder(waitResp.Body).Decode(&decision)
			waitResp.Body.Close()
		}

		if decision.Status != "approved" {
			msg := decision.Message
			if msg == "" {
				msg = "电脑端拒绝了托管请求或等待超时"
			}
			writeLocalJSON(w, http.StatusOK, map[string]any{"approved": false, "message": msg})
			return
		}

		// Save updated pairing token & endpoint
		st.Host = host
		st.Port = port
		if decision.Token != "" {
			st.Token = decision.Token
		}
		if decision.ServerID != "" {
			st.ServerID = decision.ServerID
		}
		if decision.ServerName != "" {
			st.ServerName = decision.ServerName
		}
		st.PairedAt = time.Now().Unix()
		_ = savePairState(st)

		// Start real-time screen casting!
		caster.Start(decision.SessionID, decision.Config, func() {
			overlay.SendUI("hosting_stopped", "")
		})

		writeLocalJSON(w, http.StatusOK, map[string]any{
			"approved":    true,
			"session_id":  decision.SessionID,
			"server_name": st.ServerName,
		})
	})

	mux.HandleFunc("/local/hosting/stop", func(w http.ResponseWriter, r *http.Request) {
		caster.Stop()
		_ = overlay.SendBrush(protocol.BrushEvent{Type: "clear"})
		st := loadPairState()
		if st.IsPaired() {
			c := &http.Client{Timeout: 2 * time.Second}
			req, _ := http.NewRequest(http.MethodPost, st.BaseURL()+"/api/hosting/stop", bytes.NewReader([]byte(`{}`)))
			req.Header.Set("X-QA-Token", st.Token)
			if resp, err := c.Do(req); err == nil {
				resp.Body.Close()
			}
		}
		writeLocalJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	runImageAnalyze := func(w http.ResponseWriter, r *http.Request, pngBytes []byte, action, targetLang string) {
		cropCtx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
		setCropCancel(cancel)
		defer func() {
			cancel()
			cropMu.Lock()
			cropCancel = nil
			cropMu.Unlock()
		}()

		if cropCtx.Err() != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"error": "已取消"})
			return
		}

		st := loadPairState()
		pCtx, pCancel := context.WithTimeout(cropCtx, 4*time.Second)
		err := ensurePaired(pCtx, st, 3*time.Second)
		pCancel()
		if err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
			return
		}

		if action == "" {
			action = "solve"
		}
		customPrompt := ""
		if action == "translate" {
			tl := strings.TrimSpace(targetLang)
			if tl == "" || tl == "自动" || tl == "auto" {
				customPrompt = "请精准识别图片中的文字并翻译：如果原文是英文或其他外文，请直接翻译成自然流畅的中文；如果原文主要是中文，请直接翻译成自然地道的英文。仅输出干净的译文，保留段落结构，不要添加额外解释或前缀。"
			} else {
				customPrompt = fmt.Sprintf("请精准识别图片中的文字并翻译：如果原文是英文或其他外文，请直接翻译成自然流畅的中文；如果原文主要是中文，请精准翻译为%s。仅输出干净的译文，保留段落结构，不要添加额外解释或前缀。", tl)
			}
		}

		upReq := protocol.PhoneUploadRequest{
			DeviceID:    st.DeviceID,
			DeviceName:  st.DeviceName,
			Source:      "phone-crop",
			Action:      action,
			Prompt:      customPrompt,
			Model:       "pc-quick-solve",
			ImageBase64: "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes),
			Stream:      true,
		}
		if action == "upload_only" {
			upReq.Model = "pc-upload-only"
		} else if action == "translate" {
			upReq.Model = "pc-translate"
		}
		raw, _ := json.Marshal(upReq)
		client := &http.Client{Timeout: 120 * time.Second}
		hReq, _ := http.NewRequestWithContext(cropCtx, http.MethodPost, st.BaseURL()+"/api/phone/analyze", bytes.NewReader(raw))
		hReq.Header.Set("Content-Type", "application/json")
		hReq.Header.Set("X-QA-Token", st.Token)
		resp, err := client.Do(hReq)
		if err != nil {
			if cropCtx.Err() != nil {
				writeLocalJSON(w, http.StatusOK, map[string]any{"error": "已取消"})
				return
			}
			writeLocalJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
			return
		}
		defer resp.Body.Close()

		// Stream SSE incrementally and push structured {reasoning, answer, thinking, action} to ImGui!
		var fullBuf bytes.Buffer
		var answerSB strings.Builder
		var reasonSB strings.Builder
		lastPush := time.Time{}

		pushStream := func(force bool) {
			if !force && time.Since(lastPush) < 100*time.Millisecond {
				return
			}
			lastPush = time.Now()
			ans := answerSB.String()
			reas := reasonSB.String()
			thinking := reas != "" && strings.TrimSpace(ans) == ""
			evBytes, _ := json.Marshal(map[string]any{
				"action":    action,
				"thinking":  thinking,
				"reasoning": reas,
				"answer":    ans,
			})
			overlay.SendUI("analyze_stream", string(evBytes))
		}

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			if cropCtx.Err() != nil {
				writeLocalJSON(w, http.StatusOK, map[string]any{"error": "已取消"})
				return
			}
			line := scanner.Text()
			fullBuf.WriteString(line)
			fullBuf.WriteByte('\n')
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if payload == "" || payload == "[DONE]" {
				continue
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content          string `json:"content"`
						ReasoningContent string `json:"reasoning_content"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if json.Unmarshal([]byte(payload), &chunk) == nil && len(chunk.Choices) > 0 {
				dc := chunk.Choices[0].Delta.Content
				dr := chunk.Choices[0].Delta.ReasoningContent
				wasThinking := reasonSB.Len() > 0 && strings.TrimSpace(answerSB.String()) == ""
				if dc != "" {
					answerSB.WriteString(dc)
				}
				if dr != "" {
					reasonSB.WriteString(dr)
				}
				nowAnswered := strings.TrimSpace(answerSB.String()) != ""
				if dc != "" || dr != "" {
					pushStream(wasThinking && nowAnswered)
				}
			}
		}

		ans := strings.TrimSpace(answerSB.String())
		reas := strings.TrimSpace(reasonSB.String())
		if ans == "" {
			parsed, parsedReas, _, _ := reconstructSSEContent(fullBuf.Bytes())
			ans = strings.TrimSpace(parsed)
			if reas == "" {
				reas = strings.TrimSpace(parsedReas)
			}
		}
		if ans == "" {
			ans = strings.TrimSpace(fullBuf.String())
		}
		if ans == "" {
			ans = "模型未返回内容"
		}
		writeLocalJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"action":    action,
			"answer":    ans,
			"reasoning": reas,
		})
	}

	mux.HandleFunc("/local/crop-cancel", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("[crop] canceled by user / emergency stop")
		cancelActiveCrop()
		writeLocalJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/local/crop-analyze", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			X          float64 `json:"x"`
			Y          float64 `json:"y"`
			W          float64 `json:"w"`
			H          float64 `json:"h"`
			Action     string  `json:"action"`
			TargetLang string  `json:"target_lang"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
			overlay.SendUI("crop_captured", "")
			writeLocalJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}

		pngBytes, err := cropScreenRegion(req.X, req.Y, req.W, req.H)
		// Immediately tell ImGui that screencap finished so touch control returns right away!
		overlay.SendUI("crop_captured", req.Action)
		if err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
			return
		}
		saveLastCrop(pngBytes)
		runImageAnalyze(w, r, pngBytes, req.Action, req.TargetLang)
	})

	mux.HandleFunc("/local/retranslate", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			TargetLang string `json:"target_lang"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4*1024)).Decode(&req)
		pngBytes := getLastCrop()
		if len(pngBytes) == 0 {
			writeLocalJSON(w, http.StatusOK, map[string]any{"error": "暂无上次框选截图，请先框选翻译"})
			return
		}
		runImageAnalyze(w, r, pngBytes, "translate", req.TargetLang)
	})

	mux.HandleFunc("/local/simulate-input", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
			writeLocalJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		// Give ImGui 220ms to hide so focus returns cleanly to the underlying input box
		time.Sleep(220 * time.Millisecond)
		if err := simulateAndroidTextInput(req.Text); err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeLocalJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/local/fetch-image", func(w http.ResponseWriter, r *http.Request) {
		imgURL := strings.TrimSpace(r.URL.Query().Get("url"))
		rawRGBA, err := fetchImageRGBA(r.Context(), imgURL, 820)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(rawRGBA)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rawRGBA)
	})

	mux.HandleFunc("/local/sync-providers", func(w http.ResponseWriter, r *http.Request) {
		st := loadPairState()
		pCtx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		err := ensurePaired(pCtx, st, 3*time.Second)
		cancel()
		if err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		localPayload := readSyncProviders()
		raw, _ := json.Marshal(map[string]any{
			"device_id": st.DeviceID,
			"phone":     localPayload,
		})
		client := &http.Client{Timeout: 6 * time.Second}
		hReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, st.BaseURL()+"/api/sync/providers/phone-merge", bytes.NewReader(raw))
		hReq.Header.Set("Content-Type", "application/json")
		hReq.Header.Set("X-QA-Token", st.Token)
		resp, err := client.Do(hReq)
		if err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		defer resp.Body.Close()
		var merged protocol.ProviderSyncPayload
		if err := json.NewDecoder(resp.Body).Decode(&merged); err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		res, err := applySyncProviders(merged, false)
		if err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeLocalJSON(w, http.StatusOK, map[string]any{"ok": true, "count": len(res.Providers)})
	})

	mux.HandleFunc("/local/providers/active", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Active int `json:"active"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4*1024)).Decode(&body); err != nil {
			writeLocalJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		_ = setActiveProviderIndex(body.Active)
		writeLocalJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	return mux
}

func sendHeartbeat(ctx context.Context, st *PairState, hostingActive bool) bool {
	hb := protocol.HeartbeatRequest{
		DeviceID:       st.DeviceID,
		DeviceName:     st.DeviceName,
		AndroidVersion: st.AndroidVersion,
		CallbackPort:   st.CallbackPort,
		HostingActive:  hostingActive,
	}
	raw, _ := json.Marshal(hb)
	client := &http.Client{Timeout: 2500 * time.Millisecond}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, st.BaseURL()+"/api/devices/heartbeat", bytes.NewReader(raw))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-QA-Token", st.Token)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var out protocol.HeartbeatResponse
	if json.NewDecoder(resp.Body).Decode(&out) == nil && out.OK {
		changed := false
		if out.ServerName != "" && out.ServerName != st.ServerName {
			st.ServerName = out.ServerName
			changed = true
		}
		if out.MirrorDirectToPC != st.MirrorDirectToPC {
			st.MirrorDirectToPC = out.MirrorDirectToPC
			changed = true
		}
		if out.DefaultMode != "" && out.DefaultMode != st.DefaultMode {
			st.DefaultMode = out.DefaultMode
			changed = true
		}
		if changed {
			_ = savePairState(st)
		}
	}
	return true
}
