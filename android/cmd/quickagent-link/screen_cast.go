package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log"
	"math"
	"net/http"
	"os/exec"
	"strconv"
	"sync"
	"time"

	"quickagent/internal/protocol"
)

// ScreenCaster continuously captures the Android screen and pushes JPEG frames
// to the paired PC at the configured FPS, quality, and resolution scale.
type ScreenCaster struct {
	mu          sync.RWMutex
	active      bool
	sessionID   string
	cfg         protocol.HostingConfig
	cancel      context.CancelFunc
	lastScreenW int
	lastScreenH int
}

func NewScreenCaster() *ScreenCaster {
	return &ScreenCaster{
		cfg: protocol.DefaultHostingConfig(),
	}
}

func (c *ScreenCaster) IsActive() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.active
}

func (c *ScreenCaster) ScreenSize() (int, int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.lastScreenW > 0 && c.lastScreenH > 0 {
		return c.lastScreenW, c.lastScreenH
	}
	return 1080, 2400
}

func (c *ScreenCaster) UpdateConfig(cfg protocol.HostingConfig) {
	c.mu.Lock()
	c.cfg = cfg.Normalized()
	c.mu.Unlock()
}

func (c *ScreenCaster) GetConfig() protocol.HostingConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg
}

func (c *ScreenCaster) Start(sessionID string, cfg protocol.HostingConfig, onStopped func()) {
	c.Stop()
	c.mu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	c.active = true
	c.sessionID = sessionID
	c.cfg = cfg.Normalized()
	c.cancel = cancel
	c.mu.Unlock()

	go c.loop(ctx, sessionID, onStopped)
}

func (c *ScreenCaster) Stop() {
	c.mu.Lock()
	cancel := c.cancel
	c.active = false
	c.cancel = nil
	c.sessionID = ""
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *ScreenCaster) loop(ctx context.Context, sessionID string, onStopped func()) {
	defer func() {
		c.mu.Lock()
		if c.sessionID == sessionID {
			c.active = false
			c.cancel = nil
		}
		c.mu.Unlock()
		if onStopped != nil {
			onStopped()
		}
	}()

	transport := &http.Transport{
		MaxIdleConns:        4,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     60 * time.Second,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second,
	}
	defer transport.CloseIdleConnections()

	failCount := 0
	for {
		if ctx.Err() != nil {
			return
		}
		frameStart := time.Now()
		cfg := c.GetConfig()
		st := loadPairState()
		if !st.IsPaired() {
			time.Sleep(500 * time.Millisecond)
			continue
		}

		jpegBytes, sw, sh, fw, fh, err := captureScaledJPEG(cfg.Scale, cfg.Quality)
		if err != nil {
			failCount++
			log.Printf("[cast] capture error (%d): %v", failCount, err)
			if failCount >= 20 {
				return
			}
			time.Sleep(300 * time.Millisecond)
			continue
		}

		c.mu.Lock()
		c.lastScreenW = sw
		c.lastScreenH = sh
		c.mu.Unlock()

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, st.BaseURL()+"/api/hosting/frame", bytes.NewReader(jpegBytes))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "image/jpeg")
		req.Header.Set("X-QA-Token", st.Token)
		req.Header.Set("X-QA-Session-ID", sessionID)
		req.Header.Set("X-QA-Screen-W", strconv.Itoa(sw))
		req.Header.Set("X-QA-Screen-H", strconv.Itoa(sh))
		req.Header.Set("X-QA-Frame-W", strconv.Itoa(fw))
		req.Header.Set("X-QA-Frame-H", strconv.Itoa(fh))

		resp, err := client.Do(req)
		if err != nil {
			failCount++
			if failCount >= 12 {
				log.Printf("[cast] PC unreachable, stopping cast: %v", err)
				return
			}
			time.Sleep(250 * time.Millisecond)
			continue
		}
		status := resp.StatusCode
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()

		if status == http.StatusGone || status == http.StatusUnauthorized || status == http.StatusConflict {
			log.Printf("[cast] PC ended hosting session (HTTP %d)", status)
			return
		}
		failCount = 0

		targetInterval := time.Second / time.Duration(cfg.FPS)
		elapsed := time.Since(frameStart)
		if wait := targetInterval - elapsed; wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}
}

// captureScaledJPEG prefers raw `screencap` (no PNG compression overhead) for fast LAN streaming,
// falling back to `screencap -p` if the raw format differs.
func captureScaledJPEG(scale float64, quality int) (jpegBytes []byte, screenW, screenH, frameW, frameH int, err error) {
	if scale <= 0 || scale > 1 {
		scale = 0.60
	}
	if quality < 20 || quality > 95 {
		quality = 72
	}

	raw, rawErr := exec.Command(screencapBinary()).Output()
	if rawErr == nil && len(raw) >= 16 {
		w := int(binary.LittleEndian.Uint32(raw[0:4]))
		h := int(binary.LittleEndian.Uint32(raw[4:8]))
		format := binary.LittleEndian.Uint32(raw[8:12])
		pixelBytes := w * h * 4
		// format 1 == PIXEL_FORMAT_RGBA_8888
		if format == 1 && w > 64 && w <= 8192 && h > 64 && h <= 8192 && len(raw) >= pixelBytes+12 {
			hdrLen := len(raw) - pixelBytes
			if hdrLen == 12 || hdrLen == 16 || hdrLen == 20 {
				rgbaPixels := raw[hdrLen : hdrLen+pixelBytes]
				img, fw, fh := downscaleRGBA(rgbaPixels, w, h, scale)
				var out bytes.Buffer
				if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: quality}); err == nil {
					return out.Bytes(), w, h, fw, fh, nil
				}
			}
		}
	}

	// Fallback: screencap -p (PNG)
	pngBytes, err := captureScreenPNG()
	if err != nil {
		return nil, 0, 0, 0, 0, err
	}
	srcImg, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return nil, 0, 0, 0, 0, err
	}
	b := srcImg.Bounds()
	w, h := b.Dx(), b.Dy()
	dst, fw, fh := downscaleImage(srcImg, scale)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, 0, 0, err
	}
	return out.Bytes(), w, h, fw, fh, nil
}

func downscaleRGBA(pix []byte, srcW, srcH int, scale float64) (*image.RGBA, int, int) {
	dstW := int(math.Round(float64(srcW) * scale))
	dstH := int(math.Round(float64(srcH) * scale))
	if dstW < 120 {
		dstW = srcW
		dstH = srcH
	}
	if dstW == srcW && dstH == srcH {
		return &image.RGBA{Pix: pix, Stride: srcW * 4, Rect: image.Rect(0, 0, srcW, srcH)}, srcW, srcH
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xRatio := float64(srcW) / float64(dstW)
	yRatio := float64(srcH) / float64(dstH)
	maxX := srcW - 1
	maxY := srcH - 1
	for y := 0; y < dstH; y++ {
		fy := (float64(y)+0.5)*yRatio - 0.5
		if fy < 0 {
			fy = 0
		}
		y0 := int(fy)
		y1 := y0 + 1
		if y0 > maxY {
			y0 = maxY
		}
		if y1 > maxY {
			y1 = maxY
		}
		wy1 := int((fy - float64(y0)) * 256)
		wy0 := 256 - wy1
		row0 := y0 * srcW * 4
		row1 := y1 * srcW * 4
		dstRow := y * dst.Stride
		for x := 0; x < dstW; x++ {
			fx := (float64(x)+0.5)*xRatio - 0.5
			if fx < 0 {
				fx = 0
			}
			x0 := int(fx)
			x1 := x0 + 1
			if x0 > maxX {
				x0 = maxX
			}
			if x1 > maxX {
				x1 = maxX
			}
			wx1 := int((fx - float64(x0)) * 256)
			wx0 := 256 - wx1

			i00 := row0 + x0*4
			i10 := row0 + x1*4
			i01 := row1 + x0*4
			i11 := row1 + x1*4

			w00 := wx0 * wy0
			w10 := wx1 * wy0
			w01 := wx0 * wy1
			w11 := wx1 * wy1

			di := dstRow + x*4
			dst.Pix[di] = byte((int(pix[i00])*w00 + int(pix[i10])*w10 + int(pix[i01])*w01 + int(pix[i11])*w11) >> 16)
			dst.Pix[di+1] = byte((int(pix[i00+1])*w00 + int(pix[i10+1])*w10 + int(pix[i01+1])*w01 + int(pix[i11+1])*w11) >> 16)
			dst.Pix[di+2] = byte((int(pix[i00+2])*w00 + int(pix[i10+2])*w10 + int(pix[i01+2])*w01 + int(pix[i11+2])*w11) >> 16)
			dst.Pix[di+3] = 255
		}
	}
	return dst, dstW, dstH
}

func downscaleImage(src image.Image, scale float64) (*image.RGBA, int, int) {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	dstW := int(math.Round(float64(srcW) * scale))
	dstH := int(math.Round(float64(srcH) * scale))
	if dstW < 120 {
		dstW = srcW
		dstH = srcH
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xRatio := float64(srcW) / float64(dstW)
	yRatio := float64(srcH) / float64(dstH)
	for y := 0; y < dstH; y++ {
		sy := b.Min.Y + int(float64(y)*yRatio)
		for x := 0; x < dstW; x++ {
			sx := b.Min.X + int(float64(x)*xRatio)
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst, dstW, dstH
}

// cropScreenRegion captures the phone screen and crops the normalized rectangle (nx, ny, nw, nh).
// Prefers raw `screencap` (zero full-screen PNG compression overhead, ~120ms instead of ~1200ms).
func cropScreenRegion(nx, ny, nw, nh float64) ([]byte, error) {
	clampRect := func(w, h int) (int, int, int, int, error) {
		x0 := int(math.Round(nx * float64(w)))
		y0 := int(math.Round(ny * float64(h)))
		cw := int(math.Round(nw * float64(w)))
		ch := int(math.Round(nh * float64(h)))
		if x0 < 0 {
			x0 = 0
		}
		if y0 < 0 {
			y0 = 0
		}
		if x0+cw > w {
			cw = w - x0
		}
		if y0+ch > h {
			ch = h - y0
		}
		if cw < 8 || ch < 8 {
			return 0, 0, 0, 0, errors.New("框选区域过小")
		}
		return x0, y0, cw, ch, nil
	}

	raw, rawErr := exec.Command(screencapBinary()).Output()
	if rawErr == nil && len(raw) >= 16 {
		w := int(binary.LittleEndian.Uint32(raw[0:4]))
		h := int(binary.LittleEndian.Uint32(raw[4:8]))
		format := binary.LittleEndian.Uint32(raw[8:12])
		pixelBytes := w * h * 4
		if format == 1 && w > 64 && w <= 8192 && h > 64 && h <= 8192 && len(raw) >= pixelBytes+12 {
			hdrLen := len(raw) - pixelBytes
			if hdrLen == 12 || hdrLen == 16 || hdrLen == 20 {
				x0, y0, cw, ch, err := clampRect(w, h)
				if err != nil {
					return nil, err
				}
				pix := raw[hdrLen : hdrLen+pixelBytes]
				dst := image.NewRGBA(image.Rect(0, 0, cw, ch))
				for y := 0; y < ch; y++ {
					srcOff := ((y0 + y)*w + x0) * 4
					dstOff := y * dst.Stride
					copy(dst.Pix[dstOff:dstOff+cw*4], pix[srcOff:srcOff+cw*4])
				}
				var out bytes.Buffer
				if err := png.Encode(&out, dst); err == nil {
					return out.Bytes(), nil
				}
			}
		}
	}

	pngBytes, err := captureScreenPNG()
	if err != nil {
		return nil, err
	}
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	x0, y0, cw, ch, err := clampRect(b.Dx(), b.Dy())
	if err != nil {
		return nil, err
	}
	dst := image.NewRGBA(image.Rect(0, 0, cw, ch))
	for y := 0; y < ch; y++ {
		for x := 0; x < cw; x++ {
			dst.Set(x, y, img.At(b.Min.X+x0+x, b.Min.Y+y0+y))
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, dst); err != nil {
		return nil, fmt.Errorf("encode crop png: %w", err)
	}
	return out.Bytes(), nil
}
