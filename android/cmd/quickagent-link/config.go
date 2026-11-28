package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"quickagent/internal/protocol"
)

const (
	defaultConfigDir   = "/sdcard/QuickAgent"
	defaultCurlWrapper = "/data/local/tmp/quickagent-curl"
	defaultRealCurl    = "/system/bin/curl"
)

// PairState persists LAN pairing credentials on the Android device.
type PairState struct {
	DeviceID         string `json:"device_id"`
	DeviceName       string `json:"device_name"`
	AndroidVersion   string `json:"android_version,omitempty"`
	ServerID         string `json:"server_id,omitempty"`
	ServerName       string `json:"server_name,omitempty"`
	Host             string `json:"host,omitempty"`
	Port             int    `json:"port,omitempty"`
	Token            string `json:"token,omitempty"`
	PairedAt         int64  `json:"paired_at,omitempty"`
	CallbackPort     int    `json:"callback_port,omitempty"`
	MirrorDirectToPC bool   `json:"mirror_direct_to_pc,omitempty"`
	DefaultMode      string `json:"default_mode,omitempty"`
}

func (p *PairState) IsPaired() bool {
	return p != nil && p.Host != "" && p.Port > 0 && p.Token != ""
}

func (p *PairState) BaseURL() string {
	return fmt.Sprintf("http://%s:%d", p.Host, p.Port)
}

// ProviderEntry matches the exact JSON schema read/written by /sdcard/QuickAgent/providers.json.
type ProviderEntry struct {
	Name        string   `json:"name"`
	BaseURL     string   `json:"base_url"`
	APIKey      string   `json:"api_key"`
	Model       string   `json:"model"`
	Models      []string `json:"models,omitempty"`
	CurlPath    string   `json:"curl_path,omitempty"`
	CAFile      string   `json:"ca_file,omitempty"`
	StreamUsage bool     `json:"stream_usage"`
}

// ProvidersConfig matches /sdcard/QuickAgent/providers.json.
type ProvidersConfig struct {
	Active    int             `json:"active"`
	Providers []ProviderEntry `json:"providers"`
}

func configDir() string {
	if v := strings.TrimSpace(os.Getenv("QUICKAGENT_CONFIG_DIR")); v != "" {
		return v
	}
	return defaultConfigDir
}

func pairStatePath() string {
	return filepath.Join(configDir(), "pc_pair.json")
}

func providersPath() string {
	return filepath.Join(configDir(), "providers.json")
}

func realCurlPath() string {
	if v := strings.TrimSpace(os.Getenv("QUICKAGENT_REAL_CURL")); v != "" {
		return v
	}
	return defaultRealCurl
}

func loadPairState() *PairState {
	st := &PairState{}
	data, err := os.ReadFile(pairStatePath())
	if err == nil {
		_ = json.Unmarshal(data, st)
	}
	changed := false
	if st.DeviceID == "" {
		st.DeviceID = "android-" + protocol.RandomHex(6)
		changed = true
	}
	if st.DeviceName == "" {
		st.DeviceName = detectDeviceName()
		changed = true
	}
	if st.AndroidVersion == "" {
		st.AndroidVersion = detectAndroidVersion()
		if st.AndroidVersion != "" {
			changed = true
		}
	}
	if st.DefaultMode == "" {
		st.DefaultMode = "pc-quick-solve"
	}
	if changed {
		_ = savePairState(st)
	}
	return st
}

func savePairState(st *PairState) error {
	if err := os.MkdirAll(configDir(), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(pairStatePath(), append(data, '\n'), 0o600)
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func detectDeviceName() string {
	for _, prop := range []string{"ro.product.marketname", "ro.product.vendor.marketname", "ro.product.model"} {
		if v := getAndroidProp(prop); v != "" {
			brand := getAndroidProp("ro.product.brand")
			if brand != "" && !strings.Contains(strings.ToLower(v), strings.ToLower(brand)) {
				return brand + " " + v
			}
			return v
		}
	}
	if host, err := os.Hostname(); err == nil && host != "" {
		return host
	}
	return "Android Device"
}

func detectAndroidVersion() string {
	return getAndroidProp("ro.build.version.release")
}

func getAndroidProp(key string) string {
	out, err := exec.Command("/system/bin/getprop", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func defaultPCModels() []string {
	return []string{
		"pc-quick-solve",
		"pc-fast-answer",
		"pc-deep-solve",
		"pc-upload-only",
		"pc-translate",
		"pc-auto",
	}
}

func loadProvidersConfig() ProvidersConfig {
	var cfg ProvidersConfig
	if raw, err := os.ReadFile(providersPath()); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		_ = json.Unmarshal(raw, &cfg)
	}
	return cfg
}

func saveProvidersConfig(cfg ProvidersConfig) error {
	if err := os.MkdirAll(configDir(), 0o755); err != nil {
		return err
	}
	if cfg.Active < 0 || cfg.Active >= len(cfg.Providers) {
		cfg.Active = 0
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(providersPath(), append(data, '\n'), 0o600)
}

// readSyncProviders returns all non-virtual real providers from /sdcard/QuickAgent/providers.json
// for syncing to the PC workbench.
func readSyncProviders() protocol.ProviderSyncPayload {
	cfg := loadProvidersConfig()
	out := protocol.ProviderSyncPayload{
		UpdatedAt: time.Now().Unix(),
	}
	activeRealIdx := 0
	for i, p := range cfg.Providers {
		if strings.EqualFold(strings.TrimRight(p.BaseURL, "/"), protocol.VirtualBaseURL) {
			continue
		}
		if i == cfg.Active {
			activeRealIdx = len(out.Providers)
		}
		out.Providers = append(out.Providers, protocol.SyncProviderEntry{
			Name:        p.Name,
			BaseURL:     strings.TrimRight(strings.TrimSpace(p.BaseURL), "/"),
			APIKey:      p.APIKey,
			Model:       p.Model,
			Models:      append([]string(nil), p.Models...),
			StreamUsage: p.StreamUsage,
		})
	}
	out.ActiveIndex = activeRealIdx
	return out
}

// applySyncProviders writes synced providers from PC into /sdcard/QuickAgent/providers.json
// while preserving the virtual LAN PC provider entry (if present or adding it).
func applySyncProviders(incoming protocol.ProviderSyncPayload, merge bool) (protocol.ProviderSyncPayload, error) {
	cfg := loadProvidersConfig()

	var virtualEntry *ProviderEntry
	for i := range cfg.Providers {
		if strings.EqualFold(strings.TrimRight(cfg.Providers[i].BaseURL, "/"), protocol.VirtualBaseURL) {
			cp := cfg.Providers[i]
			virtualEntry = &cp
			break
		}
	}
	if virtualEntry == nil {
		virtualEntry = &ProviderEntry{
			Name:        protocol.VirtualDisplayName,
			BaseURL:     protocol.VirtualBaseURL,
			APIKey:      protocol.VirtualAPIKey,
			Model:       "pc-quick-solve",
			Models:      defaultPCModels(),
			CurlPath:    defaultCurlWrapper,
			StreamUsage: true,
		}
	}

	var finalReal []protocol.SyncProviderEntry
	if merge {
		local := readSyncProviders()
		finalReal = protocol.MergeProviders(incoming.Providers, local.Providers)
	} else {
		finalReal = protocol.MergeProviders(incoming.Providers, nil)
	}

	newList := make([]ProviderEntry, 0, len(finalReal)+1)
	newList = append(newList, *virtualEntry)
	for _, sp := range finalReal {
		newList = append(newList, ProviderEntry{
			Name:        sp.Name,
			BaseURL:     sp.BaseURL,
			APIKey:      sp.APIKey,
			Model:       sp.Model,
			Models:      append([]string(nil), sp.Models...),
			CurlPath:    defaultCurlWrapper,
			StreamUsage: sp.StreamUsage,
		})
	}

	// Keep virtual PC entry active by default if user was using PC; otherwise preserve active real selection
	nextActive := 0
	if cfg.Active > 0 && incoming.ActiveIndex >= 0 && incoming.ActiveIndex < len(finalReal) {
		nextActive = incoming.ActiveIndex + 1
	}

	cfg.Providers = newList
	cfg.Active = nextActive
	if err := saveProvidersConfig(cfg); err != nil {
		return protocol.ProviderSyncPayload{}, err
	}
	return protocol.ProviderSyncPayload{
		ActiveIndex: incoming.ActiveIndex,
		Providers:   finalReal,
		UpdatedAt:   time.Now().Unix(),
	}, nil
}

func setActiveProviderIndex(idx int) error {
	cfg := loadProvidersConfig()
	if len(cfg.Providers) == 0 {
		return nil
	}
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cfg.Providers) {
		idx = len(cfg.Providers) - 1
	}
	cfg.Active = idx
	return saveProvidersConfig(cfg)
}

// syncProvidersConfig safely adds or updates the LAN PC provider in providers.json
// without removing or modifying the user's existing custom providers.
func syncProvidersConfig(curlWrapper string, selectedModel string, forceActivate bool) error {
	if curlWrapper == "" {
		curlWrapper = defaultCurlWrapper
	}
	if err := os.MkdirAll(configDir(), 0o755); err != nil {
		return err
	}

	var cfg ProvidersConfig
	existed := false
	if raw, err := os.ReadFile(providersPath()); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &cfg); err == nil && len(cfg.Providers) > 0 {
			existed = true
		} else {
			_ = os.WriteFile(providersPath()+".bak", raw, 0o600)
		}
	}

	pcIdx := -1
	for i, p := range cfg.Providers {
		if strings.EqualFold(strings.TrimRight(p.BaseURL, "/"), protocol.VirtualBaseURL) {
			pcIdx = i
			break
		}
	}

	if pcIdx >= 0 {
		p := &cfg.Providers[pcIdx]
		if p.Name == "" {
			p.Name = protocol.VirtualDisplayName
		}
		p.BaseURL = protocol.VirtualBaseURL
		if p.APIKey == "" {
			p.APIKey = protocol.VirtualAPIKey
		}
		p.CurlPath = curlWrapper
		if selectedModel != "" {
			p.Model = selectedModel
		} else if p.Model == "" {
			p.Model = "pc-quick-solve"
		}
		if len(p.Models) == 0 {
			p.Models = defaultPCModels()
		}
		p.StreamUsage = true
		if forceActivate {
			cfg.Active = pcIdx
		}
	} else {
		model := selectedModel
		if model == "" {
			model = "pc-quick-solve"
		}
		pcProvider := ProviderEntry{
			Name:        protocol.VirtualDisplayName,
			BaseURL:     protocol.VirtualBaseURL,
			APIKey:      protocol.VirtualAPIKey,
			Model:       model,
			Models:      defaultPCModels(),
			CurlPath:    curlWrapper,
			StreamUsage: true,
		}
		if !existed {
			cfg.Providers = []ProviderEntry{pcProvider}
			cfg.Active = 0
		} else {
			cfg.Providers = append(cfg.Providers, pcProvider)
			if forceActivate {
				cfg.Active = len(cfg.Providers) - 1
			}
		}
	}

	return saveProvidersConfig(cfg)
}
