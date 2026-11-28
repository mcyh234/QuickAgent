package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"quickagent/internal/protocol"
)

// Store manages persistent PC settings, paired devices, screenshot images, and problem records.
type Store struct {
	mu       sync.RWMutex
	dataDir  string
	imgDir   string
	settings protocol.PCSettings
	devices  map[string]*protocol.DeviceInfo
	records  []*protocol.Record
}

type RecordFilter struct {
	Query    string
	Status   string
	Mode     string
	Tag      string
	DeviceID string
	Favorite bool
}

type RecordPatch struct {
	Title    *string   `json:"title,omitempty"`
	Tags     *[]string `json:"tags,omitempty"`
	Note     *string   `json:"note,omitempty"`
	Favorite *bool     `json:"favorite,omitempty"`
}

type Stats struct {
	Total       int            `json:"total"`
	Solved      int            `json:"solved"`
	Pending     int            `json:"pending"`
	Favorites   int            `json:"favorites"`
	Today       int            `json:"today"`
	DevicesOn   int            `json:"devices_online"`
	DevicesAll  int            `json:"devices_total"`
	TagCounts   map[string]int `json:"tag_counts"`
}

func New(dataDir string) (*Store, error) {
	if dataDir == "" {
		dataDir = "data"
	}
	imgDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{
		dataDir: dataDir,
		imgDir:  imgDir,
		devices: map[string]*protocol.DeviceInfo{},
	}
	s.loadSettings()
	s.loadDevices()
	s.loadRecords()
	return s, nil
}

func (s *Store) DataDir() string  { return s.dataDir }
func (s *Store) ImageDir() string { return s.imgDir }

func (s *Store) settingsPath() string { return filepath.Join(s.dataDir, "settings.json") }
func (s *Store) devicesPath() string  { return filepath.Join(s.dataDir, "devices.json") }
func (s *Store) recordsPath() string  { return filepath.Join(s.dataDir, "records.json") }

func generatePIN() string {
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	return fmt.Sprintf("%06d", r.Intn(1000000))
}

func (s *Store) loadSettings() {
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "QuickAgent-PC"
	}
	def := protocol.PCSettings{
		ServerID:         "qa-pc-" + protocol.RandomHex(6),
		ServerName:       hostname,
		AutoPair:         true,
		RequirePIN:       false,
		PairPIN:          generatePIN(),
		DefaultMode:      "solve",
		AutoSolveUploads: true,
		MirrorDirectToPC: false,
		AutoSyncConfig:   true,
		Hosting:          protocol.DefaultHostingConfig(),
		ActiveProvider:   0,
		Providers: []protocol.AIProvider{
			{
				ID:          "default-openai",
				Name:        "默认视觉模型接口",
				BaseURL:     "https://api.openai.com/v1",
				APIKey:      "",
				Model:       "gpt-4o",
				Models:      []string{"gpt-4o", "gpt-4o-mini"},
				StreamUsage: true,
			},
		},
	}

	raw, err := os.ReadFile(s.settingsPath())
	if err != nil {
		s.settings = def
		_ = s.saveSettingsLocked()
		return
	}
	if err := json.Unmarshal(raw, &s.settings); err != nil {
		s.settings = def
		_ = s.saveSettingsLocked()
		return
	}
	dirty := false
	if s.settings.ServerID == "" {
		s.settings.ServerID = def.ServerID
		dirty = true
	}
	if s.settings.ServerName == "" {
		s.settings.ServerName = def.ServerName
		dirty = true
	}
	if s.settings.PairPIN == "" {
		s.settings.PairPIN = def.PairPIN
		dirty = true
	}
	if s.settings.DefaultMode == "" {
		s.settings.DefaultMode = "solve"
		dirty = true
	}
	if s.settings.Hosting.FPS <= 0 {
		s.settings.Hosting = protocol.DefaultHostingConfig()
		dirty = true
	} else {
		s.settings.Hosting = s.settings.Hosting.Normalized()
	}
	if len(s.settings.Providers) == 0 {
		s.settings.Providers = def.Providers
		dirty = true
	}
	if s.settings.ActiveProvider < 0 || s.settings.ActiveProvider >= len(s.settings.Providers) {
		s.settings.ActiveProvider = 0
		dirty = true
	}
	if dirty {
		_ = s.saveSettingsLocked()
	}
}

func (s *Store) saveSettingsLocked() error {
	b, err := json.MarshalIndent(s.settings, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(s.settingsPath(), append(b, '\n'))
}

func (s *Store) GetSettings() protocol.PCSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.settings
	cp.Providers = make([]protocol.AIProvider, len(s.settings.Providers))
	for i, p := range s.settings.Providers {
		pCopy := p
		pCopy.Models = append([]string(nil), p.Models...)
		cp.Providers[i] = pCopy
	}
	return cp
}

func (s *Store) UpdateSettings(in protocol.PCSettings) (protocol.PCSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Keep stable server ID
	if in.ServerID == "" {
		in.ServerID = s.settings.ServerID
	}
	if strings.TrimSpace(in.ServerName) == "" {
		in.ServerName = s.settings.ServerName
	}
	if strings.TrimSpace(in.PairPIN) == "" {
		in.PairPIN = s.settings.PairPIN
	}
	if in.DefaultMode == "" {
		in.DefaultMode = "solve"
	}
	in.Hosting = in.Hosting.Normalized()
	for i := range in.Providers {
		if in.Providers[i].ID == "" {
			in.Providers[i].ID = "prov-" + protocol.RandomHex(4)
		}
		in.Providers[i].BaseURL = strings.TrimRight(strings.TrimSpace(in.Providers[i].BaseURL), "/")
		in.Providers[i].Name = strings.TrimSpace(in.Providers[i].Name)
		in.Providers[i].Model = strings.TrimSpace(in.Providers[i].Model)
		in.Providers[i].APIKey = strings.TrimSpace(in.Providers[i].APIKey)
	}
	if len(in.Providers) == 0 {
		in.Providers = s.settings.Providers
	}
	if in.ActiveProvider < 0 || in.ActiveProvider >= len(in.Providers) {
		in.ActiveProvider = 0
	}
	s.settings = in
	if err := s.saveSettingsLocked(); err != nil {
		return protocol.PCSettings{}, err
	}
	return s.settings, nil
}

func (s *Store) RotatePIN() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings.PairPIN = generatePIN()
	if err := s.saveSettingsLocked(); err != nil {
		return "", err
	}
	return s.settings.PairPIN, nil
}

func (s *Store) ActiveProvider(overrideProviderID, overrideModel string) (protocol.AIProvider, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.settings.Providers) == 0 {
		return protocol.AIProvider{}, false
	}
	idx := s.settings.ActiveProvider
	if overrideProviderID != "" {
		for i, p := range s.settings.Providers {
			if p.ID == overrideProviderID || p.Name == overrideProviderID {
				idx = i
				break
			}
		}
	}
	if idx < 0 || idx >= len(s.settings.Providers) {
		idx = 0
	}
	p := s.settings.Providers[idx]
	if overrideModel != "" && !strings.HasPrefix(overrideModel, "pc-") {
		p.Model = strings.TrimPrefix(overrideModel, "pc:")
	}
	return p, true
}

// --- Devices ---

type persistedDevice struct {
	protocol.DeviceInfo
	Token string `json:"token"`
}

func (s *Store) loadDevices() {
	raw, err := os.ReadFile(s.devicesPath())
	if err != nil {
		return
	}
	var list []persistedDevice
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	for _, d := range list {
		dev := d.DeviceInfo
		dev.Token = d.Token
		s.devices[dev.DeviceID] = &dev
	}
}

func (s *Store) saveDevicesLocked() error {
	list := make([]persistedDevice, 0, len(s.devices))
	for _, d := range s.devices {
		list = append(list, persistedDevice{DeviceInfo: *d, Token: d.Token})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].PairedAt > list[j].PairedAt })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(s.devicesPath(), append(b, '\n'))
}

func (s *Store) PairDevice(req protocol.PairRequest, remoteIP string) (*protocol.DeviceInfo, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if req.DeviceID == "" {
		req.DeviceID = "android-" + protocol.RandomHex(6)
	}
	if req.DeviceName == "" {
		req.DeviceName = "Android 手机"
	}
	now := time.Now().Unix()

	// Check if already paired with valid existing token
	if existing, ok := s.devices[req.DeviceID]; ok && req.ExistingToken != "" && existing.Token == req.ExistingToken {
		existing.DeviceName = req.DeviceName
		if req.AndroidVersion != "" {
			existing.AndroidVersion = req.AndroidVersion
		}
		if req.AppVersion != "" {
			existing.AppVersion = req.AppVersion
		}
		if remoteIP != "" {
			existing.LastIP = remoteIP
		}
		if req.CallbackPort > 0 {
			existing.CallbackPort = req.CallbackPort
		}
		existing.LastSeenAt = now
		existing.Online = true
		_ = s.saveDevicesLocked()
		cp := *existing
		return &cp, false, nil
	}

	// Enforce PIN if required or auto-pair disabled
	if s.settings.RequirePIN || !s.settings.AutoPair {
		if strings.TrimSpace(req.PIN) == "" || strings.TrimSpace(req.PIN) != s.settings.PairPIN {
			return nil, true, errors.New("需要电脑端 6 位配对码")
		}
	}

	tok := "qa_" + protocol.RandomHex(20)
	dev := &protocol.DeviceInfo{
		DeviceID:       req.DeviceID,
		DeviceName:     req.DeviceName,
		AndroidVersion: req.AndroidVersion,
		AppVersion:     req.AppVersion,
		LastIP:         remoteIP,
		CallbackPort:   req.CallbackPort,
		Token:          tok,
		PairedAt:       now,
		LastSeenAt:     now,
		Online:         true,
	}
	if old, ok := s.devices[req.DeviceID]; ok {
		dev.CaptureCount = old.CaptureCount
	}
	s.devices[req.DeviceID] = dev
	if err := s.saveDevicesLocked(); err != nil {
		return nil, false, err
	}
	cp := *dev
	return &cp, false, nil
}

// EnsureDeviceApproved registers or updates a device after explicit PC user approval (e.g. Hosting Mode).
func (s *Store) EnsureDeviceApproved(req protocol.PairRequest, remoteIP string) (*protocol.DeviceInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.DeviceID == "" {
		req.DeviceID = "android-" + protocol.RandomHex(6)
	}
	if req.DeviceName == "" {
		req.DeviceName = "Android 手机"
	}
	now := time.Now().Unix()
	if existing, ok := s.devices[req.DeviceID]; ok {
		existing.DeviceName = req.DeviceName
		if req.AndroidVersion != "" {
			existing.AndroidVersion = req.AndroidVersion
		}
		if remoteIP != "" {
			existing.LastIP = remoteIP
		}
		if req.CallbackPort > 0 {
			existing.CallbackPort = req.CallbackPort
		}
		existing.LastSeenAt = now
		existing.Online = true
		if existing.Token == "" {
			existing.Token = "qa_" + protocol.RandomHex(20)
		}
		if err := s.saveDevicesLocked(); err != nil {
			return nil, err
		}
		cp := *existing
		return &cp, nil
	}
	dev := &protocol.DeviceInfo{
		DeviceID:       req.DeviceID,
		DeviceName:     req.DeviceName,
		AndroidVersion: req.AndroidVersion,
		LastIP:         remoteIP,
		CallbackPort:   req.CallbackPort,
		Token:          "qa_" + protocol.RandomHex(20),
		PairedAt:       now,
		LastSeenAt:     now,
		Online:         true,
	}
	s.devices[req.DeviceID] = dev
	if err := s.saveDevicesLocked(); err != nil {
		return nil, err
	}
	cp := *dev
	return &cp, nil
}

// ExportSyncProviders converts PC providers to the shared bidirectional sync format.
func (s *Store) ExportSyncProviders() protocol.ProviderSyncPayload {
	cfg := s.GetSettings()
	entries := make([]protocol.SyncProviderEntry, 0, len(cfg.Providers))
	for _, p := range cfg.Providers {
		entries = append(entries, protocol.SyncProviderEntry{
			ID:          p.ID,
			Name:        p.Name,
			BaseURL:     strings.TrimRight(strings.TrimSpace(p.BaseURL), "/"),
			APIKey:      p.APIKey,
			Model:       p.Model,
			Models:      append([]string(nil), p.Models...),
			StreamUsage: p.StreamUsage,
		})
	}
	return protocol.ProviderSyncPayload{
		ActiveIndex: cfg.ActiveProvider,
		Providers:   entries,
		UpdatedAt:   time.Now().Unix(),
	}
}

// ApplySyncProviders merges or replaces PC providers using a synced payload from a phone.
func (s *Store) ApplySyncProviders(incoming protocol.ProviderSyncPayload, merge bool) (protocol.PCSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cur := make([]protocol.SyncProviderEntry, 0, len(s.settings.Providers))
	for _, p := range s.settings.Providers {
		// Skip empty placeholder provider if incoming has real configured providers
		if len(incoming.Providers) > 0 && p.APIKey == "" && p.ID == "default-openai" {
			continue
		}
		cur = append(cur, protocol.SyncProviderEntry{
			ID:          p.ID,
			Name:        p.Name,
			BaseURL:     p.BaseURL,
			APIKey:      p.APIKey,
			Model:       p.Model,
			Models:      append([]string(nil), p.Models...),
			StreamUsage: p.StreamUsage,
		})
	}

	var merged []protocol.SyncProviderEntry
	if merge {
		merged = protocol.MergeProviders(cur, incoming.Providers)
	} else {
		merged = protocol.MergeProviders(incoming.Providers, nil)
	}
	if len(merged) == 0 {
		return s.settings, nil
	}

	next := make([]protocol.AIProvider, 0, len(merged))
	for i, sp := range merged {
		id := sp.ID
		if id == "" {
			id = fmt.Sprintf("sync_%d_%s", i, protocol.RandomHex(3))
		}
		name := sp.Name
		if name == "" {
			name = fmt.Sprintf("同步接口 %d", i+1)
		}
		next = append(next, protocol.AIProvider{
			ID:          id,
			Name:        name,
			BaseURL:     sp.BaseURL,
			APIKey:      sp.APIKey,
			Model:       sp.Model,
			Models:      append([]string(nil), sp.Models...),
			StreamUsage: sp.StreamUsage,
		})
	}
	s.settings.Providers = next
	if s.settings.ActiveProvider < 0 || s.settings.ActiveProvider >= len(next) {
		if incoming.ActiveIndex >= 0 && incoming.ActiveIndex < len(next) {
			s.settings.ActiveProvider = incoming.ActiveIndex
		} else {
			s.settings.ActiveProvider = 0
		}
	}
	if err := s.saveSettingsLocked(); err != nil {
		return protocol.PCSettings{}, err
	}
	return s.settings, nil
}

func (s *Store) AuthenticateToken(token string) (*protocol.DeviceInfo, bool) {
	if token == "" {
		return nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.devices {
		if d.Token == token {
			cp := *d
			cp.Online = time.Now().Unix()-d.LastSeenAt <= 25
			return &cp, true
		}
	}
	return nil, false
}

func (s *Store) TouchDevice(token string, hb protocol.HeartbeatRequest, remoteIP string) (*protocol.DeviceInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.devices {
		if d.Token == token {
			if hb.DeviceName != "" {
				d.DeviceName = hb.DeviceName
			}
			if hb.AndroidVersion != "" {
				d.AndroidVersion = hb.AndroidVersion
			}
			if hb.CallbackPort > 0 {
				d.CallbackPort = hb.CallbackPort
			}
			if remoteIP != "" {
				d.LastIP = remoteIP
			}
			d.LastSeenAt = time.Now().Unix()
			d.Online = true
			_ = s.saveDevicesLocked()
			cp := *d
			return &cp, true
		}
	}
	return nil, false
}

func (s *Store) GetDevice(deviceID string) (*protocol.DeviceInfo, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.devices[deviceID]
	if !ok {
		return nil, false
	}
	cp := *d
	cp.Online = time.Now().Unix()-d.LastSeenAt <= 25
	return &cp, true
}

func (s *Store) ListDevices() []protocol.DeviceInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().Unix()
	out := make([]protocol.DeviceInfo, 0, len(s.devices))
	for _, d := range s.devices {
		cp := *d
		cp.Online = now-d.LastSeenAt <= 25
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return out[i].LastSeenAt > out[j].LastSeenAt
	})
	return out
}

func (s *Store) DeleteDevice(deviceID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.devices[deviceID]; !ok {
		return false
	}
	delete(s.devices, deviceID)
	_ = s.saveDevicesLocked()
	return true
}

// --- Records ---

func (s *Store) loadRecords() {
	raw, err := os.ReadFile(s.recordsPath())
	if err != nil {
		return
	}
	var list []*protocol.Record
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	for _, r := range list {
		if r.Tags == nil {
			r.Tags = []string{}
		}
		if r.FollowUps == nil {
			r.FollowUps = []protocol.FollowUpMessage{}
		}
		if r.Status == "solving" {
			r.Status = "stopped"
		}
	}
	s.records = list
}

func (s *Store) saveRecordsLocked() error {
	b, err := json.MarshalIndent(s.records, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(s.recordsPath(), append(b, '\n'))
}

func extForMime(mime string) string {
	switch strings.ToLower(mime) {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".png"
	}
}

func sourceLabel(source string) string {
	switch source {
	case "phone-crop":
		return "手机框选"
	case "phone-full":
		return "手机全屏"
	case "phone-remote":
		return "远程截屏"
	case "phone-mirror":
		return "手机同步"
	case "phone-file":
		return "手机上传"
	case "hosting-crop":
		return "托管框选"
	default:
		return "电脑上传"
	}
}

func (s *Store) CreateRecord(imgBytes []byte, mime string, rec protocol.Record) (*protocol.Record, error) {
	if len(imgBytes) == 0 {
		return nil, errors.New("image is empty")
	}
	now := time.Now()
	id := fmt.Sprintf("rec_%s_%s", now.Format("20060102_150405"), protocol.RandomHex(3))
	ext := extForMime(mime)
	fileName := id + ext
	fullPath := filepath.Join(s.imgDir, fileName)
	if err := os.WriteFile(fullPath, imgBytes, 0o644); err != nil {
		return nil, err
	}
	w, h := 0, 0
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(imgBytes)); err == nil {
		w, h = cfg.Width, cfg.Height
	}

	if rec.Source == "" {
		rec.Source = "pc-upload"
	}
	if rec.Mode == "" {
		rec.Mode = "solve"
	}
	if rec.Status == "" {
		rec.Status = "uploaded"
	}
	if strings.TrimSpace(rec.Title) == "" {
		rec.Title = fmt.Sprintf("%s · %s", sourceLabel(rec.Source), now.Format("15:04:05"))
	}
	if rec.Tags == nil {
		rec.Tags = []string{}
	}
	if rec.FollowUps == nil {
		rec.FollowUps = []protocol.FollowUpMessage{}
	}
	rec.ID = id
	rec.ImageFile = fileName
	rec.ImageURL = "/api/images/" + fileName
	rec.ImageWidth = w
	rec.ImageHeight = h
	rec.CreatedAt = now.Unix()
	rec.UpdatedAt = now.Unix()

	s.mu.Lock()
	defer s.mu.Unlock()
	stored := rec
	s.records = append([]*protocol.Record{&stored}, s.records...)
	if rec.DeviceID != "" {
		if d, ok := s.devices[rec.DeviceID]; ok {
			d.CaptureCount++
			d.LastSeenAt = now.Unix()
			_ = s.saveDevicesLocked()
		}
	}
	if err := s.saveRecordsLocked(); err != nil {
		return nil, err
	}
	return cloneRecord(&stored), nil
}

func cloneRecord(r *protocol.Record) *protocol.Record {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Tags = append([]string(nil), r.Tags...)
	cp.FollowUps = append([]protocol.FollowUpMessage(nil), r.FollowUps...)
	return &cp
}

func (s *Store) GetRecord(id string) (*protocol.Record, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.records {
		if r.ID == id {
			return cloneRecord(r), true
		}
	}
	return nil, false
}

func (s *Store) ReadRecordImage(id string) ([]byte, string, error) {
	rec, ok := s.GetRecord(id)
	if !ok {
		return nil, "", os.ErrNotExist
	}
	raw, err := os.ReadFile(filepath.Join(s.imgDir, filepath.Base(rec.ImageFile)))
	if err != nil {
		return nil, "", err
	}
	mime := "image/png"
	switch strings.ToLower(filepath.Ext(rec.ImageFile)) {
	case ".jpg", ".jpeg":
		mime = "image/jpeg"
	case ".webp":
		mime = "image/webp"
	}
	return raw, mime, nil
}

func (s *Store) ReplaceRecordImage(id string, imgBytes []byte, mime string) (*protocol.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.records {
		if r.ID == id {
			ext := extForMime(mime)
			newFile := fmt.Sprintf("%s_crop_%s%s", r.ID, protocol.RandomHex(2), ext)
			if err := os.WriteFile(filepath.Join(s.imgDir, newFile), imgBytes, 0o644); err != nil {
				return nil, err
			}
			oldFile := r.ImageFile
			r.ImageFile = newFile
			r.ImageURL = "/api/images/" + newFile
			if cfg, _, err := image.DecodeConfig(bytes.NewReader(imgBytes)); err == nil {
				r.ImageWidth, r.ImageHeight = cfg.Width, cfg.Height
			}
			r.UpdatedAt = time.Now().Unix()
			if err := s.saveRecordsLocked(); err != nil {
				return nil, err
			}
			if oldFile != "" && oldFile != newFile {
				_ = os.Remove(filepath.Join(s.imgDir, filepath.Base(oldFile)))
			}
			return cloneRecord(r), nil
		}
	}
	return nil, os.ErrNotExist
}

func (s *Store) MutateRecord(id string, fn func(r *protocol.Record)) (*protocol.Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.records {
		if r.ID == id {
			fn(r)
			r.UpdatedAt = time.Now().Unix()
			_ = s.saveRecordsLocked()
			return cloneRecord(r), true
		}
	}
	return nil, false
}

func (s *Store) PatchRecord(id string, patch RecordPatch) (*protocol.Record, bool) {
	return s.MutateRecord(id, func(r *protocol.Record) {
		if patch.Title != nil {
			r.Title = strings.TrimSpace(*patch.Title)
		}
		if patch.Note != nil {
			r.Note = *patch.Note
		}
		if patch.Favorite != nil {
			r.Favorite = *patch.Favorite
		}
		if patch.Tags != nil {
			clean := make([]string, 0, len(*patch.Tags))
			seen := map[string]bool{}
			for _, t := range *patch.Tags {
				t = strings.TrimSpace(t)
				if t != "" && !seen[t] {
					seen[t] = true
					clean = append(clean, t)
				}
			}
			r.Tags = clean
		}
	})
}

func (s *Store) ListRecords(f RecordFilter) []*protocol.Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	q := strings.ToLower(strings.TrimSpace(f.Query))
	out := make([]*protocol.Record, 0, len(s.records))
	for _, r := range s.records {
		if f.Status != "" && f.Status != "all" {
			if f.Status == "pending" && r.Status != "uploaded" && r.Status != "error" && r.Status != "stopped" {
				continue
			} else if f.Status != "pending" && r.Status != f.Status {
				continue
			}
		}
		if f.Mode != "" && f.Mode != "all" && r.Mode != f.Mode {
			continue
		}
		if f.DeviceID != "" && r.DeviceID != f.DeviceID {
			continue
		}
		if f.Favorite && !r.Favorite {
			continue
		}
		if f.Tag != "" {
			matched := false
			for _, t := range r.Tags {
				if t == f.Tag {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if q != "" {
			hay := strings.ToLower(r.Title + "\n" + r.ShortAnswer + "\n" + r.Answer + "\n" + r.Note + "\n" + r.DeviceName + "\n" + strings.Join(r.Tags, " "))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, cloneRecord(r))
	}
	return out
}

func (s *Store) DeleteRecord(id string) bool {
	return s.BatchDeleteRecords([]string{id}) > 0
}

func (s *Store) BatchDeleteRecords(ids []string) int {
	if len(ids) == 0 {
		return 0
	}
	target := map[string]bool{}
	for _, id := range ids {
		target[id] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := make([]*protocol.Record, 0, len(s.records))
	removed := 0
	for _, r := range s.records {
		if target[r.ID] {
			removed++
			if r.ImageFile != "" {
				_ = os.Remove(filepath.Join(s.imgDir, filepath.Base(r.ImageFile)))
			}
			continue
		}
		kept = append(kept, r)
	}
	if removed > 0 {
		s.records = kept
		_ = s.saveRecordsLocked()
	}
	return removed
}

func (s *Store) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	st := Stats{
		Total:      len(s.records),
		DevicesAll: len(s.devices),
		TagCounts:  map[string]int{},
	}
	for _, d := range s.devices {
		if now.Unix()-d.LastSeenAt <= 25 {
			st.DevicesOn++
		}
	}
	for _, r := range s.records {
		if r.Status == "done" {
			st.Solved++
		} else if r.Status == "uploaded" || r.Status == "error" || r.Status == "stopped" {
			st.Pending++
		}
		if r.Favorite {
			st.Favorites++
		}
		if r.CreatedAt >= todayStart {
			st.Today++
		}
		for _, t := range r.Tags {
			st.TagCounts[t]++
		}
	}
	return st
}

func (s *Store) ExportMarkdown(ids []string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	selected := map[string]bool{}
	for _, id := range ids {
		selected[id] = true
	}
	var b strings.Builder
	b.WriteString("# QuickAgent 解题与分析记录\n\n")
	fmt.Fprintf(&b, "> 导出时间：%s\n\n", time.Now().Format("2006-01-02 15:04:05"))
	count := 0
	for _, r := range s.records {
		if len(selected) > 0 && !selected[r.ID] {
			continue
		}
		count++
		fmt.Fprintf(&b, "## %d. %s\n\n", count, r.Title)
		fmt.Fprintf(&b, "- **时间**：%s\n", time.Unix(r.CreatedAt, 0).Format("2006-01-02 15:04:05"))
		fmt.Fprintf(&b, "- **来源**：%s", sourceLabel(r.Source))
		if r.DeviceName != "" {
			fmt.Fprintf(&b, "（%s）", r.DeviceName)
		}
		b.WriteString("\n")
		if len(r.Tags) > 0 {
			fmt.Fprintf(&b, "- **标签**：%s\n", strings.Join(r.Tags, ", "))
		}
		if r.Model != "" {
			fmt.Fprintf(&b, "- **模型**：`%s`\n", r.Model)
		}
		if r.ShortAnswer != "" {
			fmt.Fprintf(&b, "- **核心答案**：%s\n", r.ShortAnswer)
		}
		b.WriteString("\n")
		if r.Answer != "" {
			b.WriteString(r.Answer)
			b.WriteString("\n\n")
		}
		if r.Note != "" {
			fmt.Fprintf(&b, "### 个人笔记\n\n%s\n\n", r.Note)
		}
		if len(r.FollowUps) > 0 {
			b.WriteString("### 追问记录\n\n")
			for _, m := range r.FollowUps {
				role := "用户"
				if m.Role == "assistant" {
					role = "AI 解答"
				}
				fmt.Fprintf(&b, "**%s**：\n\n%s\n\n", role, m.Content)
			}
		}
		b.WriteString("---\n\n")
	}
	return b.String()
}

func atomicWrite(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
