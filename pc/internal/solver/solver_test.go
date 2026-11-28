package solver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"quickagent/internal/protocol"
)

func TestExtractShortAnswer(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"### 核心答案\n$$\\boxed{\\frac{1}{2}}$$\n过程略", `\frac{1}{2}`},
		{"核心答案：选项 B\n因为 f(x) 单调递增。", "选项 B"},
		{"经推导可知，本题答案是 C。", "选项 C"},
	}
	for _, tc := range cases {
		got := ExtractShortAnswer(tc.in)
		if got != tc.want {
			t.Fatalf("ExtractShortAnswer(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSolveStreamingAndModels(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gemini-2.5-flash"}]}`))
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "text/event-stream")
			chunks := []string{
				`data: {"choices":[{"delta":{"reasoning_content":"先移项计算"}}]}`,
				`data: {"choices":[{"delta":{"content":"### 核心答案\n"}}]}`,
				`data: {"choices":[{"delta":{"content":"$\\boxed{42}$"}}]}`,
				`data: {"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":20}}`,
				`data: [DONE]`,
			}
			for _, c := range chunks {
				_, _ = w.Write([]byte(c + "\n\n"))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	prov := protocol.AIProvider{
		ID:          "mock",
		Name:        "MockVision",
		BaseURL:     upstream.URL + "/v1",
		APIKey:      "sk-test",
		Model:       "gpt-4o",
		StreamUsage: true,
	}

	models, err := FetchModels(context.Background(), prov)
	if err != nil || len(models) != 2 {
		t.Fatalf("FetchModels failed: %v %v", models, err)
	}

	var streamed strings.Builder
	var rawLines int
	res, err := Solve(context.Background(), SolveOptions{
		Mode:       "solve",
		ImageBytes: []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a},
		ImageMime:  "image/png",
		Provider:   prov,
		Callbacks: StreamCallbacks{
			OnDelta:  func(dc, dr string) { streamed.WriteString(dc) },
			OnRawSSE: func(line string) { rawLines++ },
		},
	})
	if err != nil {
		t.Fatalf("Solve failed: %v", err)
	}
	if res.ShortAnswer != "42" || res.Reasoning != "先移项计算" || res.PromptTokens != 100 || res.CompletionTokens != 20 {
		t.Fatalf("unexpected solve result: %+v", res)
	}
	if streamed.String() != res.Answer || rawLines < 4 {
		t.Fatalf("streaming callback mismatch: streamed=%q rawLines=%d", streamed.String(), rawLines)
	}
}
