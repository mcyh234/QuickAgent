package store

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"quickagent/internal/protocol"
)

func makeTestPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func TestStorePairingAndRecordsCRUD(t *testing.T) {
	st, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New store: %v", err)
	}

	// 1. Auto-pairing succeeds by default
	dev, needPIN, err := st.PairDevice(protocol.PairRequest{
		DeviceID:   "phone-01",
		DeviceName: "Xiaomi 14",
	}, "192.168.1.50")
	if err != nil || needPIN || dev.Token == "" {
		t.Fatalf("auto pair failed: dev=%+v needPIN=%v err=%v", dev, needPIN, err)
	}
	if _, ok := st.AuthenticateToken(dev.Token); !ok {
		t.Fatal("expected valid token auth")
	}

	// 2. Enabling PIN blocks new device without PIN, but allows existing token reconnect
	cfg := st.GetSettings()
	cfg.RequirePIN = true
	if _, err := st.UpdateSettings(cfg); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	_, needPIN2, err2 := st.PairDevice(protocol.PairRequest{DeviceID: "phone-02", DeviceName: "Guest"}, "192.168.1.51")
	if err2 == nil || !needPIN2 {
		t.Fatalf("expected PIN required for unknown phone, got needPIN=%v err=%v", needPIN2, err2)
	}
	reconn, _, err := st.PairDevice(protocol.PairRequest{
		DeviceID:      "phone-01",
		DeviceName:    "Xiaomi 14",
		ExistingToken: dev.Token,
	}, "192.168.1.55")
	if err != nil || reconn.LastIP != "192.168.1.55" {
		t.Fatalf("existing token reconnect failed: %+v err=%v", reconn, err)
	}

	// 3. Create, search, patch, export, delete records
	pngBytes := makeTestPNG(120, 80)
	rec, err := st.CreateRecord(pngBytes, "image/png", protocol.Record{
		DeviceID:   "phone-01",
		DeviceName: "Xiaomi 14",
		Source:     "phone-crop",
		Mode:       "solve",
		Status:     "done",
		Answer:     "### 核心答案\n$\\boxed{x=3}$",
		ShortAnswer: "x=3",
		Tags:       []string{"数学"},
	})
	if err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	if rec.ImageWidth != 120 || rec.ImageHeight != 80 {
		t.Fatalf("unexpected image dimensions %dx%d", rec.ImageWidth, rec.ImageHeight)
	}

	fav := true
	note := "重点复盘"
	tags := []string{"数学", "错题本"}
	patched, ok := st.PatchRecord(rec.ID, RecordPatch{Favorite: &fav, Note: &note, Tags: &tags})
	if !ok || !patched.Favorite || len(patched.Tags) != 2 {
		t.Fatalf("PatchRecord failed: %+v", patched)
	}

	found := st.ListRecords(RecordFilter{Query: "复盘", Tag: "错题本", Favorite: true})
	if len(found) != 1 || found[0].ID != rec.ID {
		t.Fatalf("ListRecords filter mismatch: %+v", found)
	}

	md := st.ExportMarkdown([]string{rec.ID})
	if !strings.Contains(md, "重点复盘") || !strings.Contains(md, "x=3") {
		t.Fatalf("unexpected markdown export: %s", md)
	}

	if !st.DeleteRecord(rec.ID) {
		t.Fatal("DeleteRecord returned false")
	}
	if _, ok := st.GetRecord(rec.ID); ok {
		t.Fatal("record still exists after delete")
	}
}
