package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"quickagent/internal/protocol"
	"quickagent/pc/internal/discovery"
	"quickagent/pc/internal/store"
)

func testPNGDataURI() string {
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes())
}

func testJPEGBytes() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 64, 96))
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, &jpeg.Options{Quality: 70})
	return b.Bytes()
}

func TestEndToEndDiscoveryPairAndPhoneAnalyze(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"### 核心答案\\n$\\\\boxed{B}$\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":55,\"completion_tokens\":12}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	cfg := st.GetSettings()
	cfg.Providers = []protocol.AIProvider{{
		ID:          "p1",
		Name:        "MockAPI",
		BaseURL:     upstream.URL + "/v1",
		APIKey:      "sk-mock",
		Model:       "vision-pro",
		StreamUsage: true,
	}}
	_, _ = st.UpdateSettings(cfg)

	srv := New(st, 18920, 0)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	probeConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("probe udp: %v", err)
	}
	defer probeConn.Close()
	tmpUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		t.Fatalf("alloc udp port: %v", err)
	}
	udpPort := tmpUDP.LocalAddr().(*net.UDPAddr).Port
	tmpUDP.Close()

	discCtx, discCancel := context.WithCancel(context.Background())
	defer discCancel()
	disc := discovery.NewService(udpPort, 18920, st.GetSettings)
	if err := disc.Start(discCtx); err != nil {
		t.Fatalf("discovery start: %v", err)
	}

	probePkt, _ := json.Marshal(protocol.DiscoveryPacket{
		Magic:      protocol.DiscoveryMagic,
		Type:       "discover",
		DeviceID:   "android-test",
		DeviceName: "Pixel 9",
	})
	_, _ = probeConn.WriteToUDP(probePkt, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: udpPort})
	_ = probeConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	n, _, err := probeConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("did not receive discovery announce: %v", err)
	}
	var ann protocol.DiscoveryPacket
	if err := json.Unmarshal(buf[:n], &ann); err != nil || ann.Type != "announce" || ann.HTTPPort != 18920 {
		t.Fatalf("unexpected announce packet: %+v err=%v", ann, err)
	}

	pairRaw, _ := json.Marshal(protocol.PairRequest{DeviceID: "android-test", DeviceName: "Pixel 9"})
	resp, err := http.Post(ts.URL+"/api/pair", "application/json", bytes.NewReader(pairRaw))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("pair failed: resp=%v err=%v", resp, err)
	}
	var pairRes protocol.PairResponse
	_ = json.NewDecoder(resp.Body).Decode(&pairRes)
	resp.Body.Close()
	if !pairRes.Paired || pairRes.Token == "" {
		t.Fatalf("expected paired token, got %+v", pairRes)
	}

	upRaw, _ := json.Marshal(protocol.PhoneUploadRequest{
		DeviceID:    "android-test",
		DeviceName:  "Pixel 9",
		Source:      "phone-crop",
		Action:      "solve",
		Model:       "pc-quick-solve",
		ImageBase64: testPNGDataURI(),
		Stream:      true,
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/phone/analyze", bytes.NewReader(upRaw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-QA-Token", pairRes.Token)
	anResp, err := http.DefaultClient.Do(req)
	if err != nil || anResp.StatusCode != 200 {
		t.Fatalf("phone analyze failed: %v %v", anResp, err)
	}
	sseOut, _ := io.ReadAll(anResp.Body)
	anResp.Body.Close()
	if !strings.Contains(string(sseOut), "boxed{B}") || !strings.Contains(string(sseOut), "[DONE]") {
		t.Fatalf("unexpected SSE output to phone: %s", string(sseOut))
	}

	recs := st.ListRecords(store.RecordFilter{})
	if len(recs) != 1 || recs[0].Status != "done" || recs[0].ShortAnswer != "B" {
		t.Fatalf("unexpected PC records after phone solve: %+v", recs)
	}
	uiResp, err := http.Get(ts.URL + "/")
	if err != nil || uiResp.StatusCode != 200 {
		t.Fatalf("embedded UI failed: %v %v", uiResp, err)
	}
	uiHTML, _ := io.ReadAll(uiResp.Body)
	uiResp.Body.Close()
	if !strings.Contains(string(uiHTML), "QuickAgent 电脑端工作台") {
		t.Fatal("embedded index.html missing expected title")
	}
}

func TestHostingFlowBrushTouchOCRTranslateAndBidirectionalSync(t *testing.T) {
	// 1. Mock upstream LLM handling OCR, Translate, and Solve
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		rawBody, _ := json.Marshal(body)
		s := string(rawBody)
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.Contains(s, "OCR"):
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello QuickAgent OCR\"}}]}\n\ndata: [DONE]\n\n"))
		case strings.Contains(s, "翻译"):
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"你好，局域网托管！\"}}]}\n\ndata: [DONE]\n\n"))
		default:
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"### 核心答案\\n$\\\\boxed{42}$\"}}]}\n\ndata: [DONE]\n\n"))
		}
	}))
	defer upstream.Close()

	// 2. Mock Android phone callback server (:callback_port)
	var mu sync.Mutex
	var gotTouch protocol.TouchEvent
	var gotBrush []protocol.BrushEvent
	var gotHostCfg protocol.HostingConfig
	phoneProviders := protocol.ProviderSyncPayload{
		ActiveIndex: 0,
		Providers: []protocol.SyncProviderEntry{
			{
				Name:        "PhoneDeepSeek",
				BaseURL:     "https://api.deepseek.com/v1",
				APIKey:      "sk-phone-ds",
				Model:       "deepseek-chat",
				Models:      []string{"deepseek-chat"},
				StreamUsage: true,
			},
		},
	}

	mockPhone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/remote/touch":
			_ = json.NewDecoder(r.Body).Decode(&gotTouch)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/remote/brush":
			var ev protocol.BrushEvent
			_ = json.NewDecoder(r.Body).Decode(&ev)
			gotBrush = append(gotBrush, ev)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/remote/hosting/config":
			_ = json.NewDecoder(r.Body).Decode(&gotHostCfg)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/remote/hosting/stop":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/remote/providers":
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(phoneProviders)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&phoneProviders)
			_ = json.NewEncoder(w).Encode(phoneProviders)
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer mockPhone.Close()
	phoneURL, _ := url.Parse(mockPhone.URL)
	phonePort, _ := strconv.Atoi(phoneURL.Port())

	// 3. Start PC Server
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	cfg := st.GetSettings()
	cfg.Providers = []protocol.AIProvider{{
		ID:          "pc-openai",
		Name:        "PCMock",
		BaseURL:     upstream.URL + "/v1",
		APIKey:      "sk-pc-mock",
		Model:       "gpt-4o",
		Models:      []string{"gpt-4o"},
		StreamUsage: true,
	}}
	_, _ = st.UpdateSettings(cfg)

	srv := New(st, 18920, 0)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 4. Phone requests Hosting Mode -> PC approves -> Phone receives approved decision via /wait
	reqBody, _ := json.Marshal(protocol.HostingRequest{
		DeviceID:     "xiaomi-14",
		DeviceName:   "Xiaomi 14",
		PhoneIP:      "127.0.0.1",
		CallbackPort: phonePort,
		ScreenWidth:  1080,
		ScreenHeight: 2400,
	})
	resp, err := http.Post(ts.URL+"/api/hosting/request", "application/json", bytes.NewReader(reqBody))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("hosting request failed: %v %v", resp, err)
	}
	var pendDec protocol.HostingDecision
	_ = json.NewDecoder(resp.Body).Decode(&pendDec)
	resp.Body.Close()
	if pendDec.Status != "pending" || pendDec.RequestID == "" {
		t.Fatalf("expected pending request, got %+v", pendDec)
	}

	waitDone := make(chan protocol.HostingDecision, 1)
	go func() {
		wr, err := http.Get(ts.URL + "/api/hosting/wait/" + pendDec.RequestID)
		if err != nil {
			return
		}
		var d protocol.HostingDecision
		_ = json.NewDecoder(wr.Body).Decode(&d)
		wr.Body.Close()
		waitDone <- d
	}()

	time.Sleep(60 * time.Millisecond)
	appRaw, _ := json.Marshal(map[string]string{"request_id": pendDec.RequestID})
	appResp, err := http.Post(ts.URL+"/api/hosting/approve", "application/json", bytes.NewReader(appRaw))
	if err != nil || appResp.StatusCode != 200 {
		t.Fatalf("approve failed: %v %v", appResp, err)
	}
	appResp.Body.Close()

	var approved protocol.HostingDecision
	select {
	case approved = <-waitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for hosting approval")
	}
	if approved.Status != "approved" || approved.Token == "" || approved.SessionID == "" {
		t.Fatalf("unexpected hosting decision: %+v", approved)
	}

	// 5. Phone pushes a JPEG frame -> verify /api/hosting/snapshot returns it
	jpg := testJPEGBytes()
	fReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/hosting/frame", bytes.NewReader(jpg))
	fReq.Header.Set("X-QA-Token", approved.Token)
	fReq.Header.Set("X-QA-Session-ID", approved.SessionID)
	fReq.Header.Set("X-QA-Screen-W", "1080")
	fReq.Header.Set("X-QA-Screen-H", "2400")
	fResp, err := http.DefaultClient.Do(fReq)
	if err != nil || fResp.StatusCode != http.StatusNoContent {
		t.Fatalf("frame ingest failed: %v %v", fResp, err)
	}
	fResp.Body.Close()

	snapResp, err := http.Get(ts.URL + "/api/hosting/snapshot")
	if err != nil || snapResp.StatusCode != 200 {
		t.Fatalf("snapshot failed: %v %v", snapResp, err)
	}
	snapBytes, _ := io.ReadAll(snapResp.Body)
	snapResp.Body.Close()
	if !bytes.Equal(snapBytes, jpg) {
		t.Fatalf("snapshot bytes mismatch: got %d want %d", len(snapBytes), len(jpg))
	}

	// 6. Adjust FPS / Quality -> verify forwarded to phone
	cfgRaw, _ := json.Marshal(protocol.HostingConfig{FPS: 20, Quality: 85, Scale: 0.75})
	cResp, err := http.Post(ts.URL+"/api/hosting/config", "application/json", bytes.NewReader(cfgRaw))
	if err != nil || cResp.StatusCode != 200 {
		t.Fatalf("config update failed: %v %v", cResp, err)
	}
	cResp.Body.Close()

	// 7. Remote touch & live brush (stroke + eraser) -> verify forwarded to phone
	tRaw, _ := json.Marshal(protocol.TouchEvent{Action: "tap", X: 0.5, Y: 0.5})
	tResp, _ := http.Post(ts.URL+"/api/hosting/touch", "application/json", bytes.NewReader(tRaw))
	tResp.Body.Close()

	bRaw, _ := json.Marshal(protocol.BrushEvent{
		Type: "start", StrokeID: "s1", Color: "#ef4444", Width: 0.01,
		Points: []protocol.BrushPoint{{X: 0.2, Y: 0.3}},
	})
	bResp, _ := http.Post(ts.URL+"/api/hosting/brush", "application/json", bytes.NewReader(bRaw))
	bResp.Body.Close()

	eRaw, _ := json.Marshal(protocol.BrushEvent{
		Type: "start", StrokeID: "s2", Eraser: true, Width: 0.02,
		Points: []protocol.BrushPoint{{X: 0.2, Y: 0.3}},
	})
	eResp, _ := http.Post(ts.URL+"/api/hosting/brush", "application/json", bytes.NewReader(eRaw))
	eResp.Body.Close()

	mu.Lock()
	if gotHostCfg.FPS != 20 || gotHostCfg.Quality != 85 {
		t.Fatalf("phone did not receive updated hosting config: %+v", gotHostCfg)
	}
	if gotTouch.Action != "tap" || gotTouch.X != 0.5 {
		t.Fatalf("phone did not receive touch event: %+v", gotTouch)
	}
	if len(gotBrush) != 2 || !gotBrush[1].Eraser {
		t.Fatalf("phone did not receive brush+eraser events: %+v", gotBrush)
	}
	mu.Unlock()

	// 8. Hosting Selection Tools: OCR & Streaming Translate
	ocrReq, _ := json.Marshal(map[string]any{"image_base64": testPNGDataURI()})
	ocrResp, err := http.Post(ts.URL+"/api/hosting/ocr", "application/json", bytes.NewReader(ocrReq))
	if err != nil || ocrResp.StatusCode != 200 {
		t.Fatalf("hosting OCR failed: %v %v", ocrResp, err)
	}
	var ocrOut struct {
		Text string `json:"text"`
	}
	_ = json.NewDecoder(ocrResp.Body).Decode(&ocrOut)
	ocrResp.Body.Close()
	if !strings.Contains(ocrOut.Text, "Hello QuickAgent OCR") {
		t.Fatalf("unexpected OCR output: %q", ocrOut.Text)
	}

	trReq, _ := json.Marshal(map[string]any{"image_base64": testPNGDataURI(), "target_lang": "zh"})
	trResp, err := http.Post(ts.URL+"/api/hosting/translate", "application/json", bytes.NewReader(trReq))
	if err != nil || trResp.StatusCode != 200 {
		t.Fatalf("hosting translate failed: %v %v", trResp, err)
	}
	trRaw, _ := io.ReadAll(trResp.Body)
	trResp.Body.Close()
	if !strings.Contains(string(trRaw), "你好，局域网托管") {
		t.Fatalf("unexpected translate stream: %s", string(trRaw))
	}

	// 9. Bidirectional Provider Sync (PC <-> Phone)
	syncResp, err := http.Post(ts.URL+"/api/sync/providers/bidirectional", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil || syncResp.StatusCode != 200 {
		t.Fatalf("bidirectional sync failed: %v %v", syncResp, err)
	}
	syncResp.Body.Close()

	pcProvs := st.GetSettings().Providers
	if len(pcProvs) != 2 {
		t.Fatalf("expected 2 merged providers on PC, got %d: %+v", len(pcProvs), pcProvs)
	}
	mu.Lock()
	if len(phoneProviders.Providers) != 2 {
		t.Fatalf("expected 2 merged providers pushed back to phone, got %d: %+v", len(phoneProviders.Providers), phoneProviders.Providers)
	}
	mu.Unlock()
}
