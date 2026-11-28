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
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"quickagent/internal/protocol"
)

type parsedCurlInvocation struct {
	ConfigPath     string
	DumpHeaderPath string
	DataBinaryArg  string
	MaxTimeSec     int
	ConnectSec     int
	RawArgs        []string
}

type parsedCurlConf struct {
	URL     string
	Headers map[string]string
	CACert  string
}

func parseCurlArgs(args []string) parsedCurlInvocation {
	inv := parsedCurlInvocation{
		MaxTimeSec: 120,
		ConnectSec: 10,
		RawArgs:    args,
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--config", "-K":
			if i+1 < len(args) {
				i++
				inv.ConfigPath = args[i]
			}
		case "--dump-header", "-D":
			if i+1 < len(args) {
				i++
				inv.DumpHeaderPath = args[i]
			}
		case "--data-binary", "-d":
			if i+1 < len(args) {
				i++
				inv.DataBinaryArg = args[i]
			}
		case "--max-time", "-m":
			if i+1 < len(args) {
				i++
				if n, err := strconv.Atoi(args[i]); err == nil && n > 0 {
					inv.MaxTimeSec = n
				}
			}
		case "--connect-timeout":
			if i+1 < len(args) {
				i++
				if n, err := strconv.Atoi(args[i]); err == nil && n > 0 {
					inv.ConnectSec = n
				}
			}
		}
	}
	return inv
}

func parseCurlConfigFile(path string) (*parsedCurlConf, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	conf := &parsedCurlConf{Headers: map[string]string{}}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if unq, err := strconv.Unquote(val); err == nil {
			val = unq
		} else {
			val = strings.Trim(val, "\"")
		}
		switch strings.ToLower(key) {
		case "url":
			conf.URL = val
		case "header":
			if colon := strings.IndexByte(val, ':'); colon > 0 {
				hk := strings.TrimSpace(val[:colon])
				hv := strings.TrimSpace(val[colon+1:])
				conf.Headers[hk] = hv
			}
		case "cacert":
			conf.CACert = val
		}
	}
	return conf, sc.Err()
}

func readDataBinaryArg(arg string) ([]byte, error) {
	if arg == "" {
		return nil, nil
	}
	if strings.HasPrefix(arg, "@") {
		return os.ReadFile(arg[1:])
	}
	return []byte(arg), nil
}

// runCurlBridge acts as a drop-in curl_path binary for the native quickagent overlay.
// Requests to https://quickagent.local/v1/* are routed to the paired LAN PC workbench.
// All other HTTPS requests are transparently forwarded to /system/bin/curl (with optional PC mirroring).
func runCurlBridge(args []string) int {
	inv := parseCurlArgs(args)
	var conf *parsedCurlConf
	if inv.ConfigPath != "" {
		conf, _ = parseCurlConfigFile(inv.ConfigPath)
	}

	if conf != nil && isVirtualPCHost(conf.URL) {
		return handleVirtualPCRequest(inv, conf)
	}
	return passthroughRealCurl(inv, conf)
}

func isVirtualPCHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), protocol.VirtualHost)
}

func writeHeaderFile(path string, statusCode int, statusText string, headers http.Header) {
	if path == "" {
		return
	}
	if statusText == "" {
		statusText = http.StatusText(statusCode)
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "HTTP/1.1 %d %s\r\n", statusCode, statusText)
	for k, vals := range headers {
		for _, v := range vals {
			fmt.Fprintf(&buf, "%s: %s\r\n", k, v)
		}
	}
	buf.WriteString("\r\n")
	_ = os.WriteFile(path, buf.Bytes(), 0o600)
}

func writeSyntheticError(headerPath string, statusCode int, message string) int {
	hdr := http.Header{"Content-Type": []string{"application/json"}}
	writeHeaderFile(headerPath, statusCode, http.StatusText(statusCode), hdr)
	payload, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "quickagent_lan_error",
		},
	})
	_, _ = os.Stdout.Write(payload)
	_, _ = os.Stdout.Write([]byte("\n"))
	fmt.Fprintln(os.Stderr, message)
	return 22
}

func handleVirtualPCRequest(inv parsedCurlInvocation, conf *parsedCurlConf) int {
	st := loadPairState()
	pairCtx, pairCancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
	defer pairCancel()

	if err := ensurePaired(pairCtx, st, 3*time.Second); err != nil {
		return writeSyntheticError(inv.DumpHeaderPath, http.StatusServiceUnavailable,
			"未连接到局域网电脑端："+err.Error())
	}

	u, _ := url.Parse(conf.URL)
	path := strings.TrimSuffix(u.Path, "/")

	switch {
	case strings.HasSuffix(path, "/models"):
		return handleVirtualModels(inv, st)
	case strings.HasSuffix(path, "/chat/completions"):
		return handleVirtualChatCompletions(inv, st)
	default:
		return writeSyntheticError(inv.DumpHeaderPath, http.StatusNotFound, "不支持的电脑端接口路径: "+path)
	}
}

func handleVirtualModels(inv parsedCurlInvocation, st *PairState) int {
	client := &http.Client{Timeout: time.Duration(inv.ConnectSec) * time.Second}
	req, err := http.NewRequest(http.MethodGet, st.BaseURL()+"/api/phone/models", nil)
	if err != nil {
		return writeSyntheticError(inv.DumpHeaderPath, http.StatusInternalServerError, err.Error())
	}
	req.Header.Set("X-QA-Token", st.Token)
	req.Header.Set("X-QA-Device-ID", st.DeviceID)

	resp, err := client.Do(req)
	if err != nil {
		return writeSyntheticError(inv.DumpHeaderPath, http.StatusBadGateway, "连接电脑端失败: "+err.Error())
	}
	defer resp.Body.Close()

	writeHeaderFile(inv.DumpHeaderPath, resp.StatusCode, "", resp.Header)
	_, _ = io.Copy(os.Stdout, resp.Body)
	if resp.StatusCode >= 400 {
		return 22
	}
	return 0
}

type openAIChatRequest struct {
	Model         string              `json:"model"`
	Stream        bool                `json:"stream"`
	Messages      []openAIMessage     `json:"messages"`
	Tools         []json.RawMessage   `json:"tools"`
	StreamOptions *openAIStreamOption `json:"stream_options"`
}

type openAIStreamOption struct {
	IncludeUsage bool `json:"include_usage"`
}

type openAIMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type openAIContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL *struct {
		URL string `json:"url"`
	} `json:"image_url,omitempty"`
}

func extractImageAndPrompt(rawReq []byte) (model, imageDataURI, prompt string, stream, includeUsage, withTools bool, err error) {
	var req openAIChatRequest
	if err = json.Unmarshal(rawReq, &req); err != nil {
		return "", "", "", false, false, false, err
	}
	model = strings.TrimSpace(req.Model)
	stream = req.Stream
	if req.StreamOptions != nil {
		includeUsage = req.StreamOptions.IncludeUsage
	}
	withTools = len(req.Tools) > 0

	var promptParts []string
	for _, msg := range req.Messages {
		if msg.Role != "user" {
			continue
		}
		var textOnly string
		if err := json.Unmarshal(msg.Content, &textOnly); err == nil {
			if strings.TrimSpace(textOnly) != "" {
				promptParts = append(promptParts, textOnly)
			}
			continue
		}
		var parts []openAIContentPart
		if err := json.Unmarshal(msg.Content, &parts); err == nil {
			for _, part := range parts {
				switch part.Type {
				case "text":
					if strings.TrimSpace(part.Text) != "" {
						promptParts = append(promptParts, part.Text)
					}
				case "image_url":
					if part.ImageURL != nil && part.ImageURL.URL != "" && imageDataURI == "" {
						imageDataURI = part.ImageURL.URL
					}
				}
			}
		}
	}
	prompt = strings.Join(promptParts, "\n")
	return model, imageDataURI, prompt, stream, includeUsage, withTools, nil
}

func inferActionFromModelAndPrompt(model, prompt string) string {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "pc-upload-only":
		return "upload_only"
	case "pc-quick-solve":
		return "solve"
	case "pc-fast-answer":
		return "fast_solve"
	case "pc-deep-solve":
		return "deep_solve"
	case "pc-translate":
		return "translate"
	}
	// Auto-detect from native quickagent's built-in prompts
	if strings.Contains(prompt, "解答图片中的题目") {
		return "solve"
	}
	if strings.Contains(prompt, "翻译图片中的主要文本") || strings.Contains(prompt, "自动识别待翻译文本") {
		return "translate"
	}
	if strings.Contains(prompt, "识别图片内容并给出简明建议") {
		return "identify"
	}
	return "solve"
}

func handleVirtualChatCompletions(inv parsedCurlInvocation, st *PairState) int {
	rawBody, err := readDataBinaryArg(inv.DataBinaryArg)
	if err != nil {
		return writeSyntheticError(inv.DumpHeaderPath, http.StatusBadRequest, "读取请求体失败: "+err.Error())
	}

	model, imageURI, prompt, stream, includeUsage, withTools, err := extractImageAndPrompt(rawBody)
	if err != nil {
		return writeSyntheticError(inv.DumpHeaderPath, http.StatusBadRequest, "解析请求 JSON 失败: "+err.Error())
	}
	if imageURI == "" {
		return writeSyntheticError(inv.DumpHeaderPath, http.StatusBadRequest, "请求中未包含截图数据")
	}

	uploadReq := protocol.PhoneUploadRequest{
		DeviceID:    st.DeviceID,
		DeviceName:  st.DeviceName,
		Source:      "phone-crop",
		Action:      inferActionFromModelAndPrompt(model, prompt),
		Model:       model,
		Prompt:      prompt,
		ImageBase64: imageURI,
		Stream:      stream,
		IncludeUse:  includeUsage,
		WithTools:   withTools,
	}
	payload, _ := json.Marshal(uploadReq)

	timeout := time.Duration(inv.MaxTimeSec) * time.Second
	if timeout < 30*time.Second {
		timeout = 120 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequest(http.MethodPost, st.BaseURL()+"/api/phone/analyze", bytes.NewReader(payload))
	if err != nil {
		return writeSyntheticError(inv.DumpHeaderPath, http.StatusInternalServerError, err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-QA-Token", st.Token)
	req.Header.Set("X-QA-Device-ID", st.DeviceID)

	resp, err := client.Do(req)
	if err != nil {
		return writeSyntheticError(inv.DumpHeaderPath, http.StatusBadGateway, "上传截图到电脑端失败: "+err.Error())
	}
	defer resp.Body.Close()

	writeHeaderFile(inv.DumpHeaderPath, resp.StatusCode, "", resp.Header)

	// Flush chunk-by-chunk to stdout so native quickagent displays tokens live without buffering.
	buf := make([]byte, 4096)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := os.Stdout.Write(buf[:n]); werr != nil {
				return 23
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			fmt.Fprintf(os.Stderr, "stream read error: %v\n", readErr)
			return 56
		}
	}

	if resp.StatusCode >= 400 {
		return 22
	}
	return 0
}

func passthroughRealCurl(inv parsedCurlInvocation, conf *parsedCurlConf) int {
	curlBin := realCurlPath()
	cmd := exec.Command(curlBin, inv.RawArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr

	st := loadPairState()
	shouldMirror := st.IsPaired() && st.MirrorDirectToPC && conf != nil && strings.Contains(conf.URL, "/chat/completions") && inv.DataBinaryArg != ""

	if !shouldMirror {
		cmd.Stdout = os.Stdout
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return exitErr.ExitCode()
			}
			fmt.Fprintf(os.Stderr, "exec %s failed: %v\n", curlBin, err)
			return 127
		}
		return 0
	}

	// Mirror mode: stream directly to stdout while capturing response to archive on PC afterward
	var captureBuf bytes.Buffer
	start := time.Now()
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return 1
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "start %s failed: %v\n", curlBin, err)
		return 127
	}
	buf := make([]byte, 4096)
	for {
		n, rerr := stdoutPipe.Read(buf)
		if n > 0 {
			_, _ = os.Stdout.Write(buf[:n])
			if captureBuf.Len() < 2*1024*1024 {
				captureBuf.Write(buf[:n])
			}
		}
		if rerr != nil {
			break
		}
	}
	runErr := cmd.Wait()
	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
		}
	}
	if exitCode == 0 {
		mirrorDirectCaptureToPC(st, inv.DataBinaryArg, captureBuf.Bytes(), time.Since(start).Milliseconds())
	}
	return exitCode
}

func mirrorDirectCaptureToPC(st *PairState, dataBinaryArg string, sseBytes []byte, elapsedMs int64) {
	rawBody, err := readDataBinaryArg(dataBinaryArg)
	if err != nil {
		return
	}
	model, imageURI, prompt, _, _, _, err := extractImageAndPrompt(rawBody)
	if err != nil || imageURI == "" {
		return
	}
	answer, reasoning, pTok, cTok := reconstructSSEContent(sseBytes)
	reqBody := protocol.PhoneUploadRequest{
		DeviceID:          st.DeviceID,
		DeviceName:        st.DeviceName,
		Source:            "phone-mirror",
		Action:            inferActionFromModelAndPrompt(model, prompt),
		Model:             model,
		Prompt:            prompt,
		ImageBase64:       imageURI,
		ExistingAnswer:    answer,
		ExistingReasoning: reasoning,
		PromptTokens:      pTok,
		CompletionTokens:  cTok,
		ElapsedMs:         elapsedMs,
	}
	raw, _ := json.Marshal(reqBody)
	client := &http.Client{Timeout: 4 * time.Second}
	req, err := http.NewRequest(http.MethodPost, st.BaseURL()+"/api/phone/mirror", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-QA-Token", st.Token)
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func reconstructSSEContent(raw []byte) (answer, reasoning string, promptTokens, completionTokens int) {
	var ans, reas strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"delta"`
				Message struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"message"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		for _, ch := range chunk.Choices {
			ans.WriteString(ch.Delta.Content)
			ans.WriteString(ch.Message.Content)
			reas.WriteString(ch.Delta.ReasoningContent)
			reas.WriteString(ch.Message.ReasoningContent)
		}
		if chunk.Usage != nil {
			if chunk.Usage.PromptTokens > 0 {
				promptTokens = chunk.Usage.PromptTokens
			}
			if chunk.Usage.CompletionTokens > 0 {
				completionTokens = chunk.Usage.CompletionTokens
			}
		}
	}
	if ans.Len() == 0 && len(raw) > 0 && raw[0] == '{' {
		var fallback struct {
			Choices []struct {
				Message struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(raw, &fallback) == nil && len(fallback.Choices) > 0 {
			return fallback.Choices[0].Message.Content, fallback.Choices[0].Message.ReasoningContent, promptTokens, completionTokens
		}
	}
	return ans.String(), reas.String(), promptTokens, completionTokens
}

// Helper for direct CLI screenshot/file upload to PC
func uploadBytesToPC(ctx context.Context, st *PairState, pngBytes []byte, action, source string, printStream bool) error {
	if err := ensurePaired(ctx, st, 4*time.Second); err != nil {
		return err
	}
	if action == "" {
		action = "solve"
	}
	reqBody := protocol.PhoneUploadRequest{
		DeviceID:    st.DeviceID,
		DeviceName:  st.DeviceName,
		Source:      source,
		Action:      action,
		Model:       "pc-quick-solve",
		ImageBase64: "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes),
		Stream:      printStream,
	}
	if action == "upload_only" {
		reqBody.Model = "pc-upload-only"
	}
	raw, _ := json.Marshal(reqBody)
	client := &http.Client{Timeout: 120 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, st.BaseURL()+"/api/phone/analyze", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-QA-Token", st.Token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("PC returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if !printStream {
		_, _ = io.Copy(os.Stdout, resp.Body)
		fmt.Println()
		return nil
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &chunk) == nil {
			for _, ch := range chunk.Choices {
				fmt.Print(ch.Delta.Content)
			}
		}
	}
	fmt.Println()
	return nil
}
