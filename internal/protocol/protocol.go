package protocol

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"strings"
)

const (
	Version            = "2.1.0"
	DefaultHTTPPort    = 18920
	DefaultUDPPort     = 18921
	DefaultPhonePort   = 18922
	OverlayBrushPort   = 18923
	LocalAgentAPIPort  = 18924
	MulticastGroup     = "239.255.189.21"
	DiscoveryMagic     = "QA_LAN_V1"
	VirtualHost        = "quickagent.local"
	VirtualBaseURL     = "https://quickagent.local/v1"
	VirtualAPIKey      = "lan-auto-pair"
	VirtualDisplayName = "电脑端分析 (局域网自动配对)"
)

// DiscoveryPacket is exchanged over UDP broadcast / multicast / unicast
// for zero-config LAN discovery between Android phones and the PC workbench.
type DiscoveryPacket struct {
	Magic      string `json:"magic"`
	Type       string `json:"type"` // "discover" (phone -> LAN) or "announce" (PC -> phone/LAN)
	ServerID   string `json:"server_id,omitempty"`
	ServerName string `json:"server_name,omitempty"`
	Host       string `json:"host,omitempty"`
	HTTPPort   int    `json:"http_port,omitempty"`
	AutoPair   bool   `json:"auto_pair,omitempty"`
	RequirePIN bool   `json:"require_pin,omitempty"`
	Version    string `json:"version,omitempty"`
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
	Timestamp  int64  `json:"ts,omitempty"`
}

// PairRequest is sent from Android to PC to establish or refresh a LAN pairing.
type PairRequest struct {
	DeviceID       string `json:"device_id"`
	DeviceName     string `json:"device_name"`
	AndroidVersion string `json:"android_version,omitempty"`
	AppVersion     string `json:"app_version,omitempty"`
	PhoneIP        string `json:"phone_ip,omitempty"`
	CallbackPort   int    `json:"callback_port,omitempty"`
	PIN            string `json:"pin,omitempty"`
	ExistingToken  string `json:"existing_token,omitempty"`
}

// PairResponse is returned by PC when pairing succeeds or requires PIN confirmation.
type PairResponse struct {
	Paired     bool   `json:"paired"`
	RequirePIN bool   `json:"require_pin,omitempty"`
	Message    string `json:"message,omitempty"`
	Token      string `json:"token,omitempty"`
	ServerID   string `json:"server_id,omitempty"`
	ServerName string `json:"server_name,omitempty"`
	Host       string `json:"host,omitempty"`
	HTTPPort   int    `json:"http_port,omitempty"`
	Version    string `json:"version,omitempty"`
}

// DeviceInfo represents a paired phone known to the PC workbench.
type DeviceInfo struct {
	DeviceID       string `json:"device_id"`
	DeviceName     string `json:"device_name"`
	AndroidVersion string `json:"android_version,omitempty"`
	AppVersion     string `json:"app_version,omitempty"`
	LastIP         string `json:"last_ip"`
	CallbackPort   int    `json:"callback_port,omitempty"`
	Token          string `json:"-"`
	PairedAt       int64  `json:"paired_at"`
	LastSeenAt     int64  `json:"last_seen_at"`
	Online         bool   `json:"online"`
	CaptureCount   int    `json:"capture_count"`
}

// HeartbeatRequest keeps device online status and remote-capture callback fresh.
type HeartbeatRequest struct {
	DeviceID       string `json:"device_id"`
	DeviceName     string `json:"device_name,omitempty"`
	AndroidVersion string `json:"android_version,omitempty"`
	CallbackPort   int    `json:"callback_port,omitempty"`
	HostingActive  bool   `json:"hosting_active,omitempty"`
}

// HeartbeatResponse returns server info and settings relevant to the phone.
type HeartbeatResponse struct {
	OK               bool   `json:"ok"`
	ServerID         string `json:"server_id"`
	ServerName       string `json:"server_name"`
	MirrorDirectToPC bool   `json:"mirror_direct_to_pc"`
	DefaultMode      string `json:"default_mode"`
}

// HostingConfig controls real-time LAN screen streaming quality and frame rate.
type HostingConfig struct {
	FPS     int     `json:"fps"`     // 1..30
	Quality int     `json:"quality"` // JPEG quality 20..95
	Scale   float64 `json:"scale"`   // 0.30..1.00
}

func DefaultHostingConfig() HostingConfig {
	return HostingConfig{
		FPS:     15,
		Quality: 88,
		Scale:   1.00,
	}
}

func (c HostingConfig) Normalized() HostingConfig {
	if c.FPS < 1 {
		c.FPS = 15
	}
	if c.FPS > 30 {
		c.FPS = 30
	}
	if c.Quality < 20 {
		c.Quality = 20
	}
	if c.Quality > 95 {
		c.Quality = 95
	}
	if c.Scale < 0.25 {
		c.Scale = 1.00
	}
	if c.Scale > 1.0 {
		c.Scale = 1.0
	}
	return c
}

// HostingRequest is sent by a phone when user taps "托管模式".
type HostingRequest struct {
	RequestID      string `json:"request_id,omitempty"`
	DeviceID       string `json:"device_id"`
	DeviceName     string `json:"device_name"`
	AndroidVersion string `json:"android_version,omitempty"`
	PhoneIP        string `json:"phone_ip,omitempty"`
	CallbackPort   int    `json:"callback_port,omitempty"`
	ScreenWidth    int    `json:"screen_width,omitempty"`
	ScreenHeight   int    `json:"screen_height,omitempty"`
	CreatedAt      int64  `json:"created_at,omitempty"`
}

// HostingDecision is returned to the phone once PC approves or rejects hosting.
type HostingDecision struct {
	RequestID  string        `json:"request_id"`
	Status     string        `json:"status"` // "pending", "approved", "rejected", "expired"
	SessionID  string        `json:"session_id,omitempty"`
	Token      string        `json:"token,omitempty"`
	ServerID   string        `json:"server_id,omitempty"`
	ServerName string        `json:"server_name,omitempty"`
	Config     HostingConfig `json:"config"`
	Message    string        `json:"message,omitempty"`
}

// HostingState represents the live hosting session shown in the PC workbench.
type HostingState struct {
	Active         bool             `json:"active"`
	SessionID      string           `json:"session_id,omitempty"`
	DeviceID       string           `json:"device_id,omitempty"`
	DeviceName     string           `json:"device_name,omitempty"`
	DeviceIP       string           `json:"device_ip,omitempty"`
	ScreenWidth    int              `json:"screen_width,omitempty"`
	ScreenHeight   int              `json:"screen_height,omitempty"`
	FrameWidth     int              `json:"frame_width,omitempty"`
	FrameHeight    int              `json:"frame_height,omitempty"`
	MeasuredFPS    float64          `json:"measured_fps,omitempty"`
	FrameCount     int64            `json:"frame_count,omitempty"`
	Config         HostingConfig    `json:"config"`
	StartedAt      int64            `json:"started_at,omitempty"`
	PendingRequest *HostingRequest  `json:"pending_request,omitempty"`
}

// TouchEvent forwards pointer touch actions from PC mirror canvas to Android phone.
// Coordinates are normalized to [0.0, 1.0] relative to current screen orientation.
type TouchEvent struct {
	Action     string  `json:"action"` // "down", "move", "up", "tap", "swipe"
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	X2         float64 `json:"x2,omitempty"`
	Y2         float64 `json:"y2,omitempty"`
	DurationMs int     `json:"duration_ms,omitempty"`
}

// KeyEvent injects Android keycodes or text from PC.
type KeyEvent struct {
	KeyCode int    `json:"keycode,omitempty"`
	KeyName string `json:"key_name,omitempty"` // "back", "home", "recents", "vol_up", "vol_down", "power"
	Text    string `json:"text,omitempty"`
}

// BrushPoint represents a single normalized point [0..1] along a stroke.
type BrushPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// BrushEvent synchronizes live PC-to-phone annotation strokes, eraser, undo, and clear.
type BrushEvent struct {
	Type     string       `json:"type"` // "start", "move", "end", "undo", "clear", "sync_all"
	StrokeID string       `json:"stroke_id,omitempty"`
	Color    string       `json:"color,omitempty"`  // "#RRGGBB"
	Width    float64      `json:"width,omitempty"`  // normalized width relative to screen width (e.g. 0.008)
	Eraser   bool         `json:"eraser,omitempty"`
	Points   []BrushPoint `json:"points,omitempty"`
	Strokes  []BrushStroke `json:"strokes,omitempty"`
}

// BrushStroke stores a completed or active stroke for full sync / undo.
type BrushStroke struct {
	ID     string       `json:"id"`
	Color  string       `json:"color"`
	Width  float64      `json:"width"`
	Eraser bool         `json:"eraser"`
	Points []BrushPoint `json:"points"`
}

// SyncProviderEntry is the normalized representation exchanged during bidirectional config sync
// between PC settings.json and Android /sdcard/QuickAgent/providers.json.
type SyncProviderEntry struct {
	ID          string   `json:"id,omitempty"`
	Name        string   `json:"name"`
	BaseURL     string   `json:"base_url"`
	APIKey      string   `json:"api_key"`
	Model       string   `json:"model"`
	Models      []string `json:"models,omitempty"`
	StreamUsage bool     `json:"stream_usage"`
}

// ProviderSyncPayload carries providers & active selection across phone <-> PC.
type ProviderSyncPayload struct {
	ActiveIndex int                 `json:"active_index"`
	Providers   []SyncProviderEntry `json:"providers"`
	UpdatedAt   int64               `json:"updated_at,omitempty"`
}

// PhoneUploadRequest carries a screenshot and optional solve/translate intent from phone to PC.
type PhoneUploadRequest struct {
	DeviceID          string `json:"device_id,omitempty"`
	DeviceName        string `json:"device_name,omitempty"`
	Source            string `json:"source,omitempty"` // "phone-crop", "phone-full", "phone-remote", "phone-mirror", "pc-upload", "hosting-crop"
	Action            string `json:"action,omitempty"` // "solve", "fast_solve", "deep_solve", "translate", "ocr", "identify", "upload_only"
	Model             string `json:"model,omitempty"`
	Prompt            string `json:"prompt,omitempty"`
	ImageBase64       string `json:"image_base64"`
	MimeType          string `json:"mime_type,omitempty"`
	Stream            bool   `json:"stream,omitempty"`
	IncludeUse        bool   `json:"include_usage,omitempty"`
	WithTools         bool   `json:"with_tools,omitempty"`
	ExistingAnswer    string `json:"existing_answer,omitempty"`
	ExistingReasoning string `json:"existing_reasoning,omitempty"`
	PromptTokens      int    `json:"prompt_tokens,omitempty"`
	CompletionTokens  int    `json:"completion_tokens,omitempty"`
	ElapsedMs         int64  `json:"elapsed_ms,omitempty"`
}

// FollowUpMessage represents a follow-up Q&A turn attached to a record.
type FollowUpMessage struct {
	ID        string `json:"id"`
	Role      string `json:"role"` // "user" or "assistant"
	Content   string `json:"content"`
	Reasoning string `json:"reasoning,omitempty"`
	Model     string `json:"model,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

// Record represents a captured screenshot + AI analysis / problem solution managed on PC.
type Record struct {
	ID               string            `json:"id"`
	Title            string            `json:"title"`
	DeviceID         string            `json:"device_id,omitempty"`
	DeviceName       string            `json:"device_name,omitempty"`
	Source           string            `json:"source"`
	Mode             string            `json:"mode"`
	Status           string            `json:"status"`
	ImageFile        string            `json:"image_file"`
	ImageURL         string            `json:"image_url"`
	ImageWidth       int               `json:"image_width,omitempty"`
	ImageHeight      int               `json:"image_height,omitempty"`
	Prompt           string            `json:"prompt,omitempty"`
	Answer           string            `json:"answer"`
	ShortAnswer      string            `json:"short_answer,omitempty"`
	Reasoning        string            `json:"reasoning,omitempty"`
	Error            string            `json:"error,omitempty"`
	ProviderName     string            `json:"provider_name,omitempty"`
	Model            string            `json:"model,omitempty"`
	PromptTokens     int               `json:"prompt_tokens,omitempty"`
	CompletionTokens int               `json:"completion_tokens,omitempty"`
	FirstTokenMs     int64             `json:"first_token_ms,omitempty"`
	ElapsedMs        int64             `json:"elapsed_ms,omitempty"`
	Tags             []string          `json:"tags"`
	Note             string            `json:"note"`
	Favorite         bool              `json:"favorite"`
	FollowUps        []FollowUpMessage `json:"follow_ups"`
	CreatedAt        int64             `json:"created_at"`
	UpdatedAt        int64             `json:"updated_at"`
}

// AIProvider represents an OpenAI-compatible vision upstream configured on the PC side.
type AIProvider struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	BaseURL     string   `json:"base_url"`
	APIKey      string   `json:"api_key"`
	Model       string   `json:"model"`
	Models      []string `json:"models"`
	StreamUsage bool     `json:"stream_usage"`
}

// PCSettings stores persistent configuration on the PC server.
type PCSettings struct {
	ServerID         string        `json:"server_id"`
	ServerName       string        `json:"server_name"`
	AutoPair         bool          `json:"auto_pair"`
	RequirePIN       bool          `json:"require_pin"`
	PairPIN          string        `json:"pair_pin"`
	DefaultMode      string        `json:"default_mode"`
	AutoSolveUploads bool          `json:"auto_solve_uploads"`
	MirrorDirectToPC bool          `json:"mirror_direct_to_pc"`
	AutoSyncConfig   bool          `json:"auto_sync_config"`
	Hosting          HostingConfig `json:"hosting"`
	ActiveProvider   int           `json:"active_provider"`
	Providers        []AIProvider  `json:"providers"`
}

// LANInterface describes a local IPv4 network interface and its broadcast address.
type LANInterface struct {
	Name      string
	IP        net.IP
	Mask      net.IPMask
	Broadcast net.IP
	Network   *net.IPNet
}

// LocalIPv4Interfaces returns active, non-loopback IPv4 interfaces sorted so
// typical private LAN subnets (192.168.x.x, 10.x.x.x, 172.16-31.x.x) come first.
func LocalIPv4Interfaces() []LANInterface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var primary, secondary []LANInterface
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		lower := strings.ToLower(iface.Name)
		isVirtual := strings.Contains(lower, "wsl") ||
			strings.Contains(lower, "hyper-v") ||
			strings.Contains(lower, "vethernet") ||
			strings.Contains(lower, "vmware") ||
			strings.Contains(lower, "virtualbox") ||
			strings.Contains(lower, "docker") ||
			strings.Contains(lower, "tailscale") ||
			strings.Contains(lower, "zerotier") ||
			strings.Contains(lower, "loopback")

		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			mask := ipNet.Mask
			if len(mask) == 16 {
				mask = mask[12:16]
			}
			if len(mask) != 4 {
				continue
			}
			bcast := make(net.IP, 4)
			for i := 0; i < 4; i++ {
				bcast[i] = ip4[i] | ^mask[i]
			}
			item := LANInterface{
				Name:      iface.Name,
				IP:        ip4,
				Mask:      mask,
				Broadcast: bcast,
				Network:   &net.IPNet{IP: ip4.Mask(mask), Mask: mask},
			}
			if !isVirtual && isPrivateLAN(ip4) {
				primary = append(primary, item)
			} else {
				secondary = append(secondary, item)
			}
		}
	}
	return append(primary, secondary...)
}

func isPrivateLAN(ip net.IP) bool {
	if ip[0] == 192 && ip[1] == 168 {
		return true
	}
	if ip[0] == 10 {
		return true
	}
	if ip[0] == 172 && ip[1] >= 16 && ip[1] <= 31 {
		return true
	}
	return false
}

// PickBestLocalIPForPeer chooses the local IPv4 address on the same subnet as peerIP.
func PickBestLocalIPForPeer(peerIP net.IP) string {
	ifaces := LocalIPv4Interfaces()
	if peerIP != nil {
		if p4 := peerIP.To4(); p4 != nil {
			for _, iface := range ifaces {
				if iface.Network != nil && iface.Network.Contains(p4) {
					return iface.IP.String()
				}
			}
		}
	}
	if len(ifaces) > 0 {
		return ifaces[0].IP.String()
	}
	return "127.0.0.1"
}

// RandomHex returns a cryptographically random hex string of nBytes bytes (2*nBytes chars).
func RandomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "0000000000000000"
	}
	return hex.EncodeToString(buf)
}

// DecodeImageDataURI decodes either a data URI ("data:image/png;base64,...") or raw base64.
func DecodeImageDataURI(input string) ([]byte, string, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return nil, "", errors.New("empty image data")
	}
	mime := "image/png"
	if strings.HasPrefix(s, "data:") {
		comma := strings.IndexByte(s, ',')
		if comma < 0 {
			return nil, "", errors.New("malformed data URI")
		}
		meta := s[5:comma]
		if semi := strings.IndexByte(meta, ';'); semi >= 0 {
			if m := strings.TrimSpace(meta[:semi]); m != "" {
				mime = m
			}
		}
		s = s[comma+1:]
	}
	s = strings.NewReplacer("\n", "", "\r", "", " ", "").Replace(s)
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(s)
		if err != nil {
			return nil, "", err
		}
	}
	if len(raw) == 0 {
		return nil, "", errors.New("decoded image is empty")
	}
	return raw, mime, nil
}

// MergeProviders performs a smart bidirectional merge of two provider lists keyed by normalized base_url + name.
func MergeProviders(primary, secondary []SyncProviderEntry) []SyncProviderEntry {
	keyOf := func(p SyncProviderEntry) string {
		return strings.ToLower(strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")) + "|" + strings.ToLower(strings.TrimSpace(p.Name))
	}
	mergeModels := func(a, b []string) []string {
		seen := map[string]bool{}
		var out []string
		for _, list := range [][]string{a, b} {
			for _, m := range list {
				m = strings.TrimSpace(m)
				if m != "" && !seen[m] {
					seen[m] = true
					out = append(out, m)
				}
			}
		}
		return out
	}

	out := make([]SyncProviderEntry, 0, len(primary)+len(secondary))
	idxByKey := map[string]int{}
	for _, p := range primary {
		if strings.EqualFold(strings.TrimRight(p.BaseURL, "/"), VirtualBaseURL) {
			continue
		}
		if strings.TrimSpace(p.BaseURL) == "" {
			continue
		}
		p.BaseURL = strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
		p.Models = mergeModels(p.Models, []string{p.Model})
		k := keyOf(p)
		if idx, ok := idxByKey[k]; ok {
			out[idx].Models = mergeModels(out[idx].Models, p.Models)
			if out[idx].APIKey == "" && p.APIKey != "" {
				out[idx].APIKey = p.APIKey
			}
			if out[idx].Model == "" && p.Model != "" {
				out[idx].Model = p.Model
			}
			continue
		}
		idxByKey[k] = len(out)
		out = append(out, p)
	}
	for _, p := range secondary {
		if strings.EqualFold(strings.TrimRight(p.BaseURL, "/"), VirtualBaseURL) {
			continue
		}
		if strings.TrimSpace(p.BaseURL) == "" {
			continue
		}
		p.BaseURL = strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
		p.Models = mergeModels(p.Models, []string{p.Model})
		k := keyOf(p)
		if idx, ok := idxByKey[k]; ok {
			out[idx].Models = mergeModels(out[idx].Models, p.Models)
			if out[idx].APIKey == "" && p.APIKey != "" {
				out[idx].APIKey = p.APIKey
			}
			if out[idx].Model == "" && p.Model != "" {
				out[idx].Model = p.Model
			}
			continue
		}
		idxByKey[k] = len(out)
		out = append(out, p)
	}
	return out
}
