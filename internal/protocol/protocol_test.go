package protocol

import (
	"bytes"
	"encoding/base64"
	"net"
	"testing"
)

func TestDecodeImageDataURI(t *testing.T) {
	pngStub := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	b64 := base64.StdEncoding.EncodeToString(pngStub)

	raw, mime, err := DecodeImageDataURI("data:image/jpeg;base64," + b64)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("expected image/jpeg, got %s", mime)
	}
	if !bytes.Equal(raw, pngStub) {
		t.Fatalf("decoded bytes mismatch")
	}

	raw2, mime2, err := DecodeImageDataURI(b64)
	if err != nil {
		t.Fatalf("unexpected error for raw b64: %v", err)
	}
	if mime2 != "image/png" || !bytes.Equal(raw2, pngStub) {
		t.Fatalf("raw base64 decode mismatch")
	}
}

func TestPickBestLocalIPForPeer(t *testing.T) {
	ip := PickBestLocalIPForPeer(net.ParseIP("192.168.1.99"))
	if ip == "" {
		t.Fatal("expected non-empty IP")
	}
	if RandomHex(8) == RandomHex(8) {
		t.Fatal("expected unique random hex tokens")
	}
}

func TestMergeProvidersAndHostingConfig(t *testing.T) {
	cfg := (HostingConfig{FPS: 99, Quality: 5, Scale: 2.0}).Normalized()
	if cfg.FPS != 30 || cfg.Quality != 20 || cfg.Scale != 1.0 {
		t.Fatalf("unexpected normalized config: %+v", cfg)
	}

	merged := MergeProviders(
		[]SyncProviderEntry{
			{Name: "OpenAI", BaseURL: "https://api.openai.com/v1/", APIKey: "", Model: "gpt-4o", Models: []string{"gpt-4o"}},
			{Name: "PC", BaseURL: VirtualBaseURL, APIKey: VirtualAPIKey},
		},
		[]SyncProviderEntry{
			{Name: "OpenAI", BaseURL: "https://api.openai.com/v1", APIKey: "sk-phone", Model: "gpt-4o-mini", Models: []string{"gpt-4o-mini"}},
			{Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", APIKey: "sk-ds", Model: "deepseek-chat"},
		},
	)
	if len(merged) != 2 {
		t.Fatalf("expected 2 merged providers (virtual filtered out), got %d: %+v", len(merged), merged)
	}
	if merged[0].APIKey != "sk-phone" || len(merged[0].Models) != 2 {
		t.Fatalf("expected APIKey filled and models unioned: %+v", merged[0])
	}
}
