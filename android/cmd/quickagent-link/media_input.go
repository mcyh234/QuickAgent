package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

// fetchImageRGBA downloads an http/https image using Go's full TLS + image decoder stack,
// scales it cleanly to maxDim, and packs [uint32 LE width][uint32 LE height][RGBA bytes].
func fetchImageRGBA(ctx context.Context, rawURL string, maxDim int) ([]byte, error) {
	u := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return nil, errors.New("仅支持 http/https 图片链接")
	}
	if maxDim <= 0 || maxDim > 1200 {
		maxDim = 820
	}

	client := &http.Client{Timeout: 12 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "QuickAgent/2.2 Android")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, err
	}

	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("图片解码失败: %w", err)
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return nil, errors.New("无效图片尺寸")
	}

	dw, dh := sw, sh
	if sw > maxDim || sh > maxDim {
		if sw >= sh {
			dw = maxDim
			dh = int(float64(sh) * float64(maxDim) / float64(sw))
		} else {
			dh = maxDim
			dw = int(float64(sw) * float64(maxDim) / float64(sh))
		}
		if dw < 1 {
			dw = 1
		}
		if dh < 1 {
			dh = 1
		}
	}

	rgba := image.NewRGBA(image.Rect(0, 0, dw, dh))
	xRatio := float64(sw) / float64(dw)
	yRatio := float64(sh) / float64(dh)
	for y := 0; y < dh; y++ {
		sy := b.Min.Y + int(float64(y)*yRatio)
		if sy >= b.Max.Y {
			sy = b.Max.Y - 1
		}
		for x := 0; x < dw; x++ {
			sx := b.Min.X + int(float64(x)*xRatio)
			if sx >= b.Max.X {
				sx = b.Max.X - 1
			}
			rgba.Set(x, y, src.At(sx, sy))
		}
	}

	out := make([]byte, 8+len(rgba.Pix))
	binary.LittleEndian.PutUint32(out[0:4], uint32(dw))
	binary.LittleEndian.PutUint32(out[4:8], uint32(dh))
	copy(out[8:], rgba.Pix)
	return out, nil
}

// simulateAndroidTextInput types or pastes UTF-8 text into the currently focused Android input field
// without requiring ANY APK!
// - Pure printable ASCII: uses native `/system/bin/input text` line-by-line (direct keystroke injection).
// - Unicode (Chinese/Japanese/Korean/etc.): sets Android system clipboard via native Binder `service call clipboard`
//   and triggers KEYCODE_PASTE (279).
func simulateAndroidTextInput(text string) error {
	clean := strings.TrimSpace(text)
	if clean == "" {
		return errors.New("输入内容为空")
	}

	isPureASCII := true
	for _, r := range clean {
		if r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		if r > 126 || r < 32 {
			isPureASCII = false
			break
		}
	}

	if isPureASCII {
		lines := strings.Split(strings.ReplaceAll(clean, "\r\n", "\n"), "\n")
		for i, line := range lines {
			if line != "" {
				escaped := escapeAndroidInputText(line)
				if err := exec.Command("/system/bin/input", "text", escaped).Run(); err != nil {
					return fmt.Errorf("input text failed: %w", err)
				}
			}
			if i+1 < len(lines) {
				_ = exec.Command("/system/bin/input", "keyevent", "66").Run()
			}
		}
		return nil
	}

	// For Unicode (CJK / European / Emoji), set clipboard via Binder service call & paste (KEYCODE_PASTE=279).
	if err := setAndroidClipboardText(clean); err != nil {
		return err
	}
	time.Sleep(80 * time.Millisecond)
	if err := exec.Command("/system/bin/input", "keyevent", "279").Run(); err != nil {
		return fmt.Errorf("KEYCODE_PASTE failed: %w", err)
	}
	return nil
}

func escapeAndroidInputText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsSpace(r) {
			b.WriteString("%s")
			continue
		}
		switch r {
		case '"', '\'', '\\', '&', '|', ';', '<', '>', '(', ')', '$', '`', '*', '?', '~', '!', '#':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// setAndroidClipboardText writes UTF-8 text to Android's system ClipboardService using root `service call clipboard`
// (zero APK). Handles Android 14/15/16 (with deviceId) and Android 12/13 parcel signatures.
func setAndroidClipboardText(text string) error {
	// ClipData parcel layout in Android frameworks/base/core/java/android/content/ClipData.java:
	// [ClipData non-null=1]
	//   [ClipDescription: label(CharSequence: kind=1, s16 "QA"), mimeTypes(len=1, s16 "text/plain"), extras(null=-1), timestamp(i64 0)]
	//   [mIcon=null (0)]
	//   [mItems: count=1, Item(mText: kind=1, s16 text; mHtmlText=null(-1? s16?); mIntent=0; mUri=0; mActivityInfo=0; mTextLinks=0)]
	// Note: Android's `service call` uses Parcel.writeString16 for s16 and writeInt32 for i32.
	// Android 13/14/15 IClipboard.setPrimaryClip (code 1):
	//   setPrimaryClip(in ClipData clip, in String callingPackage, in String attributionTag, int userId, int deviceId)
	// Let's try `cmd` / `service call` cleanly.
	sdk := getAndroidSDKInt()
	var args []string
	if sdk >= 34 {
		// Android 14/15/16 IClipboard code 1: setPrimaryClip(ClipData, pkg, attributionTag, userId, deviceId)
		args = []string{
			"call", "clipboard", "1",
			"i32", "1", // ClipData non-null
			"i32", "1", "s16", "QA", // ClipDescription.mLabel (TextUtils.CHAR_SEQUENCE_CREATOR: kind=1 String)
			"i32", "1", "s16", "text/plain", // mMimeTypes String[] len=1
			"i32", "-1", // mExtras = null PersistableBundle
			"i64", "0", // mTimeStamp
			"i32", "0", // mIsStyledText = false
			"i32", "0", // mClassificationStatus = 0
			"i32", "0", // mEntityConfidence map size = 0
			"i32", "0", // mIcon = null
			"i32", "1", // mItems.size() = 1
			"i32", "1", "s16", text, // Item.mText (CharSequence kind=1)
			"null",     // Item.mHtmlText = null
			"i32", "0", // Item.mIntent = null
			"i32", "0", // Item.mIntentSender = null
			"i32", "0", // Item.mUri = null
			"i32", "0", // Item.mActivityInfo = null
			"i32", "0", // Item.mTextLinks = null
			"s16", "com.android.shell", // callingPackage
			"null",     // attributionTag
			"i32", "0", // userId
			"i32", "0", // deviceId
		}
	} else {
		// Android 11-13 IClipboard code 2: setPrimaryClip(ClipData, pkg, userId)
		args = []string{
			"call", "clipboard", "2",
			"i32", "1",
			"i32", "1", "s16", "QA",
			"i32", "1", "s16", "text/plain",
			"i32", "-1",
			"i64", "0",
			"i32", "0",
			"i32", "1",
			"i32", "1", "s16", text,
			"null",
			"i32", "0",
			"i32", "0",
			"i32", "0",
			"i32", "0",
			"s16", "com.android.shell",
			"i32", "0",
		}
	}

	out, err := exec.Command("/system/bin/service", args...).CombinedOutput()
	if err != nil || strings.Contains(string(out), "Exception") || strings.Contains(string(out), "Error") {
		return fmt.Errorf("剪贴板写入受限（%s），请点击复制或用英文直输", strings.TrimSpace(string(out)))
	}
	return nil
}

func getAndroidSDKInt() int {
	out, err := exec.Command("/system/bin/getprop", "ro.build.version.sdk").Output()
	if err != nil {
		return 34
	}
	var sdk int
	_, _ = fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &sdk)
	if sdk <= 0 {
		return 34
	}
	return sdk
}
