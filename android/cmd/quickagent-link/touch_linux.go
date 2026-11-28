//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"quickagent/internal/protocol"
)

const (
	evSyn = 0x00
	evKey = 0x01
	evAbs = 0x03

	synReport = 0x00

	btnTouch = 0x14a

	absX            = 0x00
	absY            = 0x01
	absMtSlot       = 0x2f
	absMtPositionX  = 0x35
	absMtPositionY  = 0x36
	absMtTrackingID = 0x39

	uiDevCreate  = 0x5501
	uiDevDestroy = 0x5502
	uiSetEvBit   = 0x40045564
	uiSetKeyBit  = 0x40045565
	uiSetAbsBit  = 0x40045567

	inputPropDirect = 0x01
	uiSetPropBit    = 0x4004556e

	uinputMaxNameSize = 80
	absCnt            = 64
	virtAxisMax       = 32767
)

type inputID struct {
	BusType uint16
	Vendor  uint16
	Product uint16
	Version uint16
}

type uinputUserDev struct {
	Name       [uinputMaxNameSize]byte
	ID         inputID
	FFEffects  uint32
	AbsMax     [absCnt]int32
	AbsMin     [absCnt]int32
	AbsFuzz    [absCnt]int32
	AbsFlat    [absCnt]int32
}

type linuxInputEvent struct {
	Sec   int64
	Usec  int64
	Type  uint16
	Code  uint16
	Value int32
}

// TouchInjector injects sub-millisecond virtual touch events via /dev/uinput,
// falling back automatically to /system/bin/input if uinput is unavailable.
type TouchInjector struct {
	mu        sync.Mutex
	fd        *os.File
	uinputOK  bool
	tracking  int32
	isDown    bool
	lastDownX float64
	lastDownY float64
}

func NewTouchInjector() *TouchInjector {
	t := &TouchInjector{}
	t.initUinput()
	return t
}

func (t *TouchInjector) initUinput() {
	var f *os.File
	var err error
	for _, path := range []string{"/dev/uinput", "/dev/input/uinput"} {
		f, err = os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			break
		}
	}
	if f == nil {
		log.Printf("[touch] /dev/uinput unavailable, using /system/bin/input fallback: %v", err)
		return
	}

	ioctl := func(req uintptr, val uintptr) error {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, val)
		if errno != 0 {
			return errno
		}
		return nil
	}

	ok := true
	for _, call := range [][2]uintptr{
		{uiSetEvBit, evKey},
		{uiSetEvBit, evAbs},
		{uiSetEvBit, evSyn},
		{uiSetKeyBit, btnTouch},
		{uiSetAbsBit, absX},
		{uiSetAbsBit, absY},
		{uiSetAbsBit, absMtSlot},
		{uiSetAbsBit, absMtTrackingID},
		{uiSetAbsBit, absMtPositionX},
		{uiSetAbsBit, absMtPositionY},
		{uiSetPropBit, inputPropDirect},
	} {
		if err := ioctl(call[0], call[1]); err != nil {
			log.Printf("[touch] ioctl 0x%x failed: %v", call[0], err)
			ok = false
			break
		}
	}
	if !ok {
		f.Close()
		return
	}

	var udev uinputUserDev
	copy(udev.Name[:], "QuickAgent Virtual Touch")
	udev.ID = inputID{BusType: 0x06, Vendor: 0x18d1, Product: 0x4ee7, Version: 1}
	udev.AbsMax[absX] = virtAxisMax
	udev.AbsMax[absY] = virtAxisMax
	udev.AbsMax[absMtSlot] = 9
	udev.AbsMax[absMtTrackingID] = 65535
	udev.AbsMax[absMtPositionX] = virtAxisMax
	udev.AbsMax[absMtPositionY] = virtAxisMax

	buf := (*[unsafe.Sizeof(udev)]byte)(unsafe.Pointer(&udev))[:]
	if _, err := f.Write(buf); err != nil {
		f.Close()
		log.Printf("[touch] uinput setup write failed: %v", err)
		return
	}
	if err := ioctl(uiDevCreate, 0); err != nil {
		f.Close()
		log.Printf("[touch] UI_DEV_CREATE failed: %v", err)
		return
	}
	t.fd = f
	t.uinputOK = true
	log.Printf("[touch] /dev/uinput virtual touchscreen ready (0..%d)", virtAxisMax)
}

func (t *TouchInjector) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.fd != nil {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, t.fd.Fd(), uiDevDestroy, 0)
		_ = t.fd.Close()
		t.fd = nil
		t.uinputOK = false
	}
}

func (t *TouchInjector) writeEvents(events ...linuxInputEvent) error {
	if t.fd == nil {
		return fmt.Errorf("uinput closed")
	}
	var buf [24 * 12]byte
	off := 0
	for _, ev := range events {
		binary.LittleEndian.PutUint64(buf[off:], uint64(ev.Sec))
		binary.LittleEndian.PutUint64(buf[off+8:], uint64(ev.Usec))
		binary.LittleEndian.PutUint16(buf[off+16:], ev.Type)
		binary.LittleEndian.PutUint16(buf[off+18:], ev.Code)
		binary.LittleEndian.PutUint32(buf[off+20:], uint32(ev.Value))
		off += 24
	}
	_, err := t.fd.Write(buf[:off])
	return err
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func (t *TouchInjector) HandleTouch(ev protocol.TouchEvent, screenW, screenH int) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if screenW <= 0 {
		screenW = 1080
	}
	if screenH <= 0 {
		screenH = 2400
	}
	nx := clamp01(ev.X)
	ny := clamp01(ev.Y)

	if t.uinputOK && (ev.Action == "down" || ev.Action == "move" || ev.Action == "up") {
		ax := int32(math.Round(nx * virtAxisMax))
		ay := int32(math.Round(ny * virtAxisMax))
		switch ev.Action {
		case "down":
			t.tracking++
			if t.tracking <= 0 || t.tracking > 60000 {
				t.tracking = 1
			}
			t.isDown = true
			return t.writeEvents(
				linuxInputEvent{Type: evAbs, Code: absMtSlot, Value: 0},
				linuxInputEvent{Type: evAbs, Code: absMtTrackingID, Value: t.tracking},
				linuxInputEvent{Type: evAbs, Code: absMtPositionX, Value: ax},
				linuxInputEvent{Type: evAbs, Code: absMtPositionY, Value: ay},
				linuxInputEvent{Type: evAbs, Code: absX, Value: ax},
				linuxInputEvent{Type: evAbs, Code: absY, Value: ay},
				linuxInputEvent{Type: evKey, Code: btnTouch, Value: 1},
				linuxInputEvent{Type: evSyn, Code: synReport, Value: 0},
			)
		case "move":
			if !t.isDown {
				return nil
			}
			return t.writeEvents(
				linuxInputEvent{Type: evAbs, Code: absMtSlot, Value: 0},
				linuxInputEvent{Type: evAbs, Code: absMtPositionX, Value: ax},
				linuxInputEvent{Type: evAbs, Code: absMtPositionY, Value: ay},
				linuxInputEvent{Type: evAbs, Code: absX, Value: ax},
				linuxInputEvent{Type: evAbs, Code: absY, Value: ay},
				linuxInputEvent{Type: evSyn, Code: synReport, Value: 0},
			)
		case "up":
			if !t.isDown {
				return nil
			}
			t.isDown = false
			return t.writeEvents(
				linuxInputEvent{Type: evAbs, Code: absMtSlot, Value: 0},
				linuxInputEvent{Type: evAbs, Code: absMtTrackingID, Value: -1},
				linuxInputEvent{Type: evKey, Code: btnTouch, Value: 0},
				linuxInputEvent{Type: evSyn, Code: synReport, Value: 0},
			)
		}
	}

	// Fallback / high-level tap & swipe via /system/bin/input
	px := int(math.Round(nx * float64(screenW)))
	py := int(math.Round(ny * float64(screenH)))
	switch ev.Action {
	case "down":
		t.lastDownX, t.lastDownY = nx, ny
		return nil
	case "move":
		return nil
	case "up":
		dx := math.Abs(nx - t.lastDownX)
		dy := math.Abs(ny - t.lastDownY)
		if dx < 0.015 && dy < 0.015 {
			return exec.Command("/system/bin/input", "tap", strconv.Itoa(px), strconv.Itoa(py)).Run()
		}
		x1 := int(math.Round(t.lastDownX * float64(screenW)))
		y1 := int(math.Round(t.lastDownY * float64(screenH)))
		return exec.Command("/system/bin/input", "swipe", strconv.Itoa(x1), strconv.Itoa(y1), strconv.Itoa(px), strconv.Itoa(py), "180").Run()
	case "tap":
		return exec.Command("/system/bin/input", "tap", strconv.Itoa(px), strconv.Itoa(py)).Run()
	case "swipe":
		x2 := int(math.Round(clamp01(ev.X2) * float64(screenW)))
		y2 := int(math.Round(clamp01(ev.Y2) * float64(screenH)))
		dur := ev.DurationMs
		if dur <= 0 {
			dur = 220
		}
		return exec.Command("/system/bin/input", "swipe", strconv.Itoa(px), strconv.Itoa(py), strconv.Itoa(x2), strconv.Itoa(y2), strconv.Itoa(dur)).Run()
	}
	return nil
}

func injectAndroidKey(ev protocol.KeyEvent) error {
	if strings.TrimSpace(ev.Text) != "" {
		safe := strings.ReplaceAll(ev.Text, " ", "%s")
		return exec.Command("/system/bin/input", "text", safe).Run()
	}
	code := ev.KeyCode
	if code <= 0 {
		switch strings.ToLower(strings.TrimSpace(ev.KeyName)) {
		case "back":
			code = 4
		case "home":
			code = 3
		case "recents", "app_switch":
			code = 187
		case "vol_up":
			code = 24
		case "vol_down":
			code = 25
		case "power":
			code = 26
		case "enter":
			code = 66
		case "del", "backspace":
			code = 67
		}
	}
	if code <= 0 {
		return nil
	}
	return exec.Command("/system/bin/input", "keyevent", strconv.Itoa(code)).Run()
}
