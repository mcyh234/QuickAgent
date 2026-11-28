package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"quickagent/internal/protocol"
)

func TestSyncProvidersConfigPreservesExisting(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("QUICKAGENT_CONFIG_DIR", tmp)

	// 1. Fresh initialization should create providers.json with PC provider active=0
	if err := syncProvidersConfig("/data/local/tmp/quickagent-curl", "", false); err != nil {
		t.Fatalf("fresh sync failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(tmp, "providers.json"))
	if err != nil {
		t.Fatalf("read providers.json: %v", err)
	}
	var cfg ProvidersConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Active != 0 || len(cfg.Providers) != 1 || cfg.Providers[0].BaseURL != protocol.VirtualBaseURL {
		t.Fatalf("unexpected fresh config: %+v", cfg)
	}

	// 2. Existing custom provider should be preserved untouched when syncing PC provider
	custom := ProvidersConfig{
		Active: 0,
		Providers: []ProviderEntry{
			{
				Name:        "MyOpenAI",
				BaseURL:     "https://api.example.com/v1",
				APIKey:      "sk-secret-123",
				Model:       "gpt-4o",
				CurlPath:    "/system/bin/curl",
				StreamUsage: true,
			},
		},
	}
	b, _ := json.MarshalIndent(custom, "", "  ")
	_ = os.WriteFile(filepath.Join(tmp, "providers.json"), b, 0o600)

	if err := syncProvidersConfig("/data/local/tmp/quickagent-curl", "pc-upload-only", false); err != nil {
		t.Fatalf("merge sync failed: %v", err)
	}
	raw2, _ := os.ReadFile(filepath.Join(tmp, "providers.json"))
	var merged ProvidersConfig
	_ = json.Unmarshal(raw2, &merged)
	if len(merged.Providers) != 2 {
		t.Fatalf("expected 2 providers, got %d", len(merged.Providers))
	}
	if merged.Providers[0].APIKey != "sk-secret-123" || merged.Active != 0 {
		t.Fatalf("existing user provider or active index clobbered: %+v", merged)
	}
	if merged.Providers[1].BaseURL != protocol.VirtualBaseURL || merged.Providers[1].Model != "pc-upload-only" {
		t.Fatalf("unexpected appended PC provider: %+v", merged.Providers[1])
	}
}

func TestCurlBridgeInterceptsVirtualPC(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("QUICKAGENT_CONFIG_DIR", tmp)

	var gotUpload protocol.PhoneUploadRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/phone/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"pc-quick-solve","object":"model"}]}`))
		case "/api/phone/analyze":
			if r.Header.Get("X-QA-Token") != "tok-test" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotUpload)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"答案是 42\"}}]}\n\ndata: [DONE]\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	st := &PairState{
		DeviceID:   "dev-1",
		DeviceName: "Pixel Test",
		ServerID:   "srv-1",
		ServerName: "TestPC",
		Host:       u.Hostname(),
		Port:       port,
		Token:      "tok-test",
	}
	if err := savePairState(st); err != nil {
		t.Fatalf("savePairState: %v", err)
	}

	curlConf := filepath.Join(tmp, "curl.conf")
	headerOut := filepath.Join(tmp, "headers.txt")
	reqJSON := filepath.Join(tmp, "request.json")

	_ = os.WriteFile(curlConf, []byte("url = \"https://quickagent.local/v1/chat/completions\"\nheader = \"Authorization: Bearer lan-auto-pair\"\nheader = \"Content-Type: application/json\"\n"), 0o600)

	pngData := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	body := fmt.Sprintf(`{"model":"pc-quick-solve","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"解答图片中的题目"},{"type":"image_url","image_url":{"url":"data:image/png;base64,%s"}}]}]}`, pngData)
	_ = os.WriteFile(reqJSON, []byte(body), 0o600)

	code := runCurlBridge([]string{
		"--config", curlConf,
		"--no-buffer",
		"--proto", "=https",
		"--max-time", "120",
		"--dump-header", headerOut,
		"--data-binary", "@" + reqJSON,
	})
	if code != 0 {
		t.Fatalf("expected exit 0, got %d", code)
	}
	if gotUpload.Action != "solve" || gotUpload.Source != "phone-crop" || !strings.HasPrefix(gotUpload.ImageBase64, "data:image/png;base64,") {
		t.Fatalf("unexpected uploaded payload: %+v", gotUpload)
	}
	hdrBytes, err := os.ReadFile(headerOut)
	if err != nil || !strings.Contains(string(hdrBytes), "HTTP/1.1 200") {
		t.Fatalf("unexpected headers.txt: %q err=%v", string(hdrBytes), err)
	}
}
