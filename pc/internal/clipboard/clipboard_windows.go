//go:build windows

package clipboard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const (
	cfDIB         = 8
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procOpenClipboard    = user32.NewProc("OpenClipboard")
	procCloseClipboard   = user32.NewProc("CloseClipboard")
	procEmptyClipboard   = user32.NewProc("EmptyClipboard")
	procSetClipboardData = user32.NewProc("SetClipboardData")

	procGlobalAlloc  = kernel32.NewProc("GlobalAlloc")
	procGlobalFree   = kernel32.NewProc("GlobalFree")
	procGlobalLock   = kernel32.NewProc("GlobalLock")
	procGlobalUnlock = kernel32.NewProc("GlobalUnlock")

	clipMu sync.Mutex
)

func setClipboardBytes(format uintptr, data []byte) error {
	clipMu.Lock()
	defer clipMu.Unlock()

	r, _, err := procOpenClipboard.Call(0)
	if r == 0 {
		return err
	}
	defer procCloseClipboard.Call()

	if r, _, err := procEmptyClipboard.Call(); r == 0 {
		return err
	}

	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, uintptr(len(data)))
	if hMem == 0 {
		return err
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return err
	}
	dst := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), len(data))
	copy(dst, data)
	procGlobalUnlock.Call(hMem)

	if r, _, err := procSetClipboardData.Call(format, hMem); r == 0 {
		procGlobalFree.Call(hMem)
		return err
	}
	return nil
}

// SetText writes UTF-16LE text directly to the Windows system clipboard.
func SetText(text string) error {
	clean := strings.ReplaceAll(text, "\x00", "")
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\n", "\r\n")
	u16, err := syscall.UTF16FromString(clean)
	if err != nil {
		return err
	}
	buf := make([]byte, len(u16)*2)
	for i, c := range u16 {
		binary.LittleEndian.PutUint16(buf[i*2:], c)
	}
	return setClipboardBytes(cfUnicodeText, buf)
}

// SetImage decodes PNG/JPEG bytes and writes a standard 32-bit bottom-up CF_DIB bitmap
// directly to the Windows system clipboard (compatible with Word, WeChat, QQ, Paint, Chrome, etc.).
func SetImage(imgBytes []byte) error {
	img, _, err := image.Decode(bytes.NewReader(imgBytes))
	if err != nil {
		return err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return errors.New("empty image")
	}

	const headerSize = 40
	pixelBytes := w * h * 4
	dib := make([]byte, headerSize+pixelBytes)

	// BITMAPINFOHEADER
	binary.LittleEndian.PutUint32(dib[0:4], headerSize)          // biSize
	binary.LittleEndian.PutUint32(dib[4:8], uint32(w))           // biWidth
	binary.LittleEndian.PutUint32(dib[8:12], uint32(h))          // biHeight (positive = bottom-up)
	binary.LittleEndian.PutUint16(dib[12:14], 1)                 // biPlanes
	binary.LittleEndian.PutUint16(dib[14:16], 32)                // biBitCount
	binary.LittleEndian.PutUint32(dib[16:20], 0)                 // biCompression (BI_RGB)
	binary.LittleEndian.PutUint32(dib[20:24], uint32(pixelBytes))

	off := headerSize
	for y := h - 1; y >= 0; y-- {
		for x := 0; x < w; x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			dib[off] = byte(bl >> 8)
			dib[off+1] = byte(g >> 8)
			dib[off+2] = byte(r >> 8)
			dib[off+3] = byte(a >> 8)
			off += 4
		}
	}
	return setClipboardBytes(cfDIB, dib)
}
