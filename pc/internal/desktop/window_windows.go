//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var (
	ErrWebView2NotFound = errors.New("Microsoft Edge WebView2 Runtime not found")

	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modUser32   = syscall.NewLazyDLL("user32.dll")
	modGdi32    = syscall.NewLazyDLL("gdi32.dll")
	modOle32    = syscall.NewLazyDLL("ole32.dll")
	modDwmapi   = syscall.NewLazyDLL("dwmapi.dll")
	modShcore   = syscall.NewLazyDLL("shcore.dll")
	modAdvapi32 = syscall.NewLazyDLL("advapi32.dll")

	procGetModuleHandleW          = modKernel32.NewProc("GetModuleHandleW")
	procLoadLibraryExW            = modKernel32.NewProc("LoadLibraryExW")
	procGetProcAddress            = modKernel32.NewProc("GetProcAddress")
	procRegisterClassExW          = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW           = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW            = modUser32.NewProc("DefWindowProcW")
	procShowWindow                = modUser32.NewProc("ShowWindow")
	procUpdateWindow              = modUser32.NewProc("UpdateWindow")
	procGetMessageW               = modUser32.NewProc("GetMessageW")
	procTranslateMessage          = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW          = modUser32.NewProc("DispatchMessageW")
	procPostQuitMessage           = modUser32.NewProc("PostQuitMessage")
	procPostMessageW              = modUser32.NewProc("PostMessageW")
	procDestroyWindow             = modUser32.NewProc("DestroyWindow")
	procGetClientRect             = modUser32.NewProc("GetClientRect")
	procSystemParametersInfoW     = modUser32.NewProc("SystemParametersInfoW")
	procLoadCursorW               = modUser32.NewProc("LoadCursorW")
	procLoadIconW                 = modUser32.NewProc("LoadIconW")
	procSetWindowPos              = modUser32.NewProc("SetWindowPos")
	procSetWindowTextW            = modUser32.NewProc("SetWindowTextW")
	procSetProcessDpiAwarenessCtx = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDpiAwareness    = modShcore.NewProc("SetProcessDpiAwareness")
	procCreateSolidBrush          = modGdi32.NewProc("CreateSolidBrush")
	procCoInitializeEx            = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize            = modOle32.NewProc("CoUninitialize")
	procDwmSetWindowAttribute     = modDwmapi.NewProc("DwmSetWindowAttribute")
	procRegOpenKeyExW             = modAdvapi32.NewProc("RegOpenKeyExW")
	procRegQueryValueExW          = modAdvapi32.NewProc("RegQueryValueExW")
	procRegCloseKey               = modAdvapi32.NewProc("RegCloseKey")
)

const (
	csHRedraw = 0x0002
	csVRedraw = 0x0001

	wsOverlappedWindow = 0x00CF0000
	wsClipChildren     = 0x02000000
	wsVisible          = 0x10000000

	swShow = 5

	wmDestroy       = 0x0002
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmClose         = 0x0010
	wmGetMinMaxInfo = 0x0024
	wmMoving        = 0x0216
	wmApp           = 0x8000
	wmAppApplyTheme = wmApp + 1
	wmAppApplyPin   = wmApp + 2
	wmAppApplyTitle = wmApp + 3

	spiGetWorkArea = 0x0030

	idcArrow       = 32512
	idiApplication = 32512

	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpNoActivate = 0x0010

	coinitApartmentThreaded = 0x2

	dwmwaUseImmersiveDarkMode = 20
	dwmwaCaptionColor         = 35

	loadWithAlteredSearchPath = 0x00000008

	hkeyCurrentUser  = 0x80000001
	hkeyLocalMachine = 0x80000002
	keyRead          = 0x20019
)

var (
	hwndTopmost   = ^uintptr(0) // (HWND)-1
	hwndNoTopmost = ^uintptr(1) // (HWND)-2
)

type rect struct {
	Left, Top, Right, Bottom int32
}

type point struct {
	X, Y int32
}

type minMaxInfo struct {
	Reserved     point
	MaxSize      point
	MaxPosition  point
	MinTrackSize point
	MaxTrackSize point
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

// comVtbl mirrors a 4-method COM interface: QueryInterface, AddRef, Release, Invoke.
type comVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	Invoke         uintptr
}

type comObject struct {
	vtbl *comVtbl
}

type nativeWindow struct {
	opts       Options
	hwnd       uintptr
	webview    uintptr // *ICoreWebView2
	controller uintptr // *ICoreWebView2Controller
	initErr    error

	// Keep COM objects & vtables alive for the lifetime of the window.
	envVtbl  comVtbl
	envObj   comObject
	ctrlVtbl comVtbl
	ctrlObj  comObject

	mu            sync.Mutex
	darkMode      bool
	captionColor  uint32
	topmost       atomic.Bool
	pendingTitle  string
	wvInitialized atomic.Bool
}

var (
	activeWinMu sync.Mutex
	activeWin   *nativeWindow
)

func rgbToColorRef(rgb uint32) uint32 {
	r := (rgb >> 16) & 0xFF
	g := (rgb >> 8) & 0xFF
	b := rgb & 0xFF
	return (b << 16) | (g << 8) | r
}

func enablePerMonitorDPI() {
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
	if procSetProcessDpiAwarenessCtx.Find() == nil {
		neg4 := ^uintptr(3)
		r, _, _ := procSetProcessDpiAwarenessCtx.Call(neg4)
		if r != 0 {
			return
		}
	}
	if procSetProcessDpiAwareness.Find() == nil {
		_, _, _ = procSetProcessDpiAwareness.Call(2) // PROCESS_PER_MONITOR_DPI_AWARE
	}
}

func queryRegString(root uintptr, subkey, valueName string) string {
	sk, err := syscall.UTF16PtrFromString(subkey)
	if err != nil {
		return ""
	}
	var hKey uintptr
	r, _, _ := procRegOpenKeyExW.Call(root, uintptr(unsafe.Pointer(sk)), 0, keyRead, uintptr(unsafe.Pointer(&hKey)))
	if r != 0 {
		return ""
	}
	defer procRegCloseKey.Call(hKey)

	vn, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return ""
	}
	var typ uint32
	var bufSize uint32 = 1024
	buf := make([]uint16, bufSize/2)
	r, _, _ = procRegQueryValueExW.Call(
		hKey,
		uintptr(unsafe.Pointer(vn)),
		0,
		uintptr(unsafe.Pointer(&typ)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufSize)),
	)
	if r != 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func compareVersionStrings(a, b string) int {
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var va, vb int
		if i < len(pa) {
			va, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			vb, _ = strconv.Atoi(pb[i])
		}
		if va != vb {
			if va < vb {
				return -1
			}
			return 1
		}
	}
	return 0
}

func findEmbeddedWebViewDLL() (string, error) {
	const clientGUID = `{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`
	archDir := "x64"
	if runtime.GOARCH == "arm64" {
		archDir = "arm64"
	} else if runtime.GOARCH == "386" {
		archDir = "x86"
	}

	var roots []string

	// 1. Query official WebView2 Runtime registry keys
	regPaths := []struct {
		root uintptr
		key  string
	}{
		{hkeyLocalMachine, `SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\` + clientGUID},
		{hkeyLocalMachine, `SOFTWARE\Microsoft\EdgeUpdate\Clients\` + clientGUID},
		{hkeyCurrentUser, `Software\Microsoft\EdgeUpdate\Clients\` + clientGUID},
	}
	for _, rp := range regPaths {
		loc := queryRegString(rp.root, rp.key, "location")
		pv := queryRegString(rp.root, rp.key, "pv")
		if loc != "" && pv != "" {
			cand := filepath.Join(loc, pv, "EBWebView", archDir, "EmbeddedBrowserWebView.dll")
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand, nil
			}
			roots = append(roots, loc)
		}
	}

	// 2. Scan standard Microsoft EdgeWebView2 & Edge installation directories
	for _, envName := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		base := os.Getenv(envName)
		if base == "" {
			continue
		}
		roots = append(roots,
			filepath.Join(base, "Microsoft", "EdgeWebView", "Application"),
			filepath.Join(base, "Microsoft", "Edge", "Application"),
		)
	}

	type candidate struct {
		ver  string
		path string
	}
	var found []candidate
	seen := map[string]bool{}
	for _, root := range roots {
		if root == "" || seen[root] {
			continue
		}
		seen[root] = true
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			cand := filepath.Join(root, e.Name(), "EBWebView", archDir, "EmbeddedBrowserWebView.dll")
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				found = append(found, candidate{ver: e.Name(), path: cand})
			}
		}
	}
	if len(found) == 0 {
		return "", ErrWebView2NotFound
	}
	sort.Slice(found, func(i, j int) bool {
		return compareVersionStrings(found[i].ver, found[j].ver) > 0
	})
	return found[0].path, nil
}

func vtblMethod(obj uintptr, idx uintptr) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(vtbl + idx*unsafe.Sizeof(uintptr(0))))
}

func comCall(obj uintptr, idx uintptr, args ...uintptr) uintptr {
	fn := vtblMethod(obj, idx)
	all := make([]uintptr, 0, len(args)+1)
	all = append(all, obj)
	all = append(all, args...)
	r, _, _ := syscall.SyscallN(fn, all...)
	return r
}

func (w *nativeWindow) applyDWMTheme() {
	if w.hwnd == 0 {
		return
	}
	w.mu.Lock()
	dark := w.darkMode
	capRGB := w.captionColor
	w.mu.Unlock()

	if procDwmSetWindowAttribute.Find() != nil {
		return
	}
	var darkVal uint32
	if dark {
		darkVal = 1
	}
	_, _, _ = procDwmSetWindowAttribute.Call(
		w.hwnd,
		dwmwaUseImmersiveDarkMode,
		uintptr(unsafe.Pointer(&darkVal)),
		unsafe.Sizeof(darkVal),
	)
	if capRGB != 0 {
		cr := rgbToColorRef(capRGB)
		_, _, _ = procDwmSetWindowAttribute.Call(
			w.hwnd,
			dwmwaCaptionColor,
			uintptr(unsafe.Pointer(&cr)),
			unsafe.Sizeof(cr),
		)
	}
}

func (w *nativeWindow) applyTopmost() {
	if w.hwnd == 0 {
		return
	}
	insertAfter := hwndNoTopmost
	if w.topmost.Load() {
		insertAfter = hwndTopmost
	}
	_, _, _ = procSetWindowPos.Call(w.hwnd, insertAfter, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
}

func (w *nativeWindow) resizeWebView() {
	if w.controller == 0 || w.hwnd == 0 {
		return
	}
	var rc rect
	_, _, _ = procGetClientRect.Call(w.hwnd, uintptr(unsafe.Pointer(&rc)))
	// ICoreWebView2Controller::put_Bounds (index 6). On Windows x64, 16-byte RECT is passed by pointer.
	_ = comCall(w.controller, 6, uintptr(unsafe.Pointer(&rc)))
}

func (w *nativeWindow) initWebView2(dllPath string) error {
	dllUTF16, err := syscall.UTF16PtrFromString(dllPath)
	if err != nil {
		return err
	}
	hMod, _, callErr := procLoadLibraryExW.Call(uintptr(unsafe.Pointer(dllUTF16)), 0, loadWithAlteredSearchPath)
	if hMod == 0 {
		return fmt.Errorf("LoadLibraryExW(%s): %w", dllPath, callErr)
	}

	procName := append([]byte("CreateWebViewEnvironmentWithOptionsInternal"), 0)
	createFn, _, callErr := procGetProcAddress.Call(hMod, uintptr(unsafe.Pointer(&procName[0])))
	if createFn == 0 {
		return fmt.Errorf("GetProcAddress(CreateWebViewEnvironmentWithOptionsInternal): %w", callErr)
	}

	qiCb := syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
		if ppv != 0 {
			*(*uintptr)(unsafe.Pointer(ppv)) = this
		}
		return 0
	})
	addRefCb := syscall.NewCallback(func(this uintptr) uintptr { return 1 })
	releaseCb := syscall.NewCallback(func(this uintptr) uintptr { return 1 })

	ctrlInvokeCb := syscall.NewCallback(func(this, hr, ctrl uintptr) uintptr {
		if int32(hr) < 0 || ctrl == 0 {
			w.initErr = fmt.Errorf("CreateCoreWebView2Controller failed: 0x%x", uint32(hr))
			return 0
		}
		w.controller = ctrl
		comCall(ctrl, 1) // AddRef

		var wv uintptr
		if hr2 := comCall(ctrl, 25, uintptr(unsafe.Pointer(&wv))); int32(hr2) >= 0 && wv != 0 {
			w.webview = wv
			comCall(wv, 1) // AddRef

			// Configure native-feeling WebView2 settings
			var settings uintptr
			if hr3 := comCall(wv, 3, uintptr(unsafe.Pointer(&settings))); int32(hr3) >= 0 && settings != 0 {
				comCall(settings, 10, 0) // put_IsStatusBarEnabled(FALSE)
				comCall(settings, 18, 0) // put_IsZoomControlEnabled(FALSE)
				comCall(settings, 2)     // Release settings
			}

			w.resizeWebView()
			comCall(ctrl, 4, 1) // put_IsVisible(TRUE)

			if urlPtr, err := syscall.UTF16PtrFromString(w.opts.URL); err == nil {
				comCall(wv, 5, uintptr(unsafe.Pointer(urlPtr))) // Navigate
			}
			w.wvInitialized.Store(true)
		}
		return 0
	})

	envInvokeCb := syscall.NewCallback(func(this, hr, env uintptr) uintptr {
		if int32(hr) < 0 || env == 0 {
			w.initErr = fmt.Errorf("CreateWebViewEnvironment failed: 0x%x", uint32(hr))
			return 0
		}
		// ICoreWebView2Environment::CreateCoreWebView2Controller (index 3)
		comCall(env, 3, w.hwnd, uintptr(unsafe.Pointer(&w.ctrlObj)))
		return 0
	})

	w.ctrlVtbl = comVtbl{QueryInterface: qiCb, AddRef: addRefCb, Release: releaseCb, Invoke: ctrlInvokeCb}
	w.ctrlObj.vtbl = &w.ctrlVtbl

	w.envVtbl = comVtbl{QueryInterface: qiCb, AddRef: addRefCb, Release: releaseCb, Invoke: envInvokeCb}
	w.envObj.vtbl = &w.envVtbl

	userDataDir := w.opts.UserDataDir
	if userDataDir == "" {
		userDataDir = filepath.Join(os.TempDir(), "QuickAgentPC_WebView2")
	}
	_ = os.MkdirAll(userDataDir, 0o755)
	udPtr, err := syscall.UTF16PtrFromString(userDataDir)
	if err != nil {
		return err
	}

	// HRESULT CreateWebViewEnvironmentWithOptionsInternal(
	//   bool checkRunningInstance, int runtimeType, PCWSTR userDataFolder,
	//   IUnknown* options, ICoreWebView2CreateCoreWebView2EnvironmentCompletedHandler* handler)
	hr, _, _ := syscall.SyscallN(
		createFn,
		1, // checkRunningInstance = true
		0, // runtimeType = Installed
		uintptr(unsafe.Pointer(udPtr)),
		0, // options = NULL
		uintptr(unsafe.Pointer(&w.envObj)),
	)
	if int32(hr) < 0 {
		return fmt.Errorf("CreateWebViewEnvironmentWithOptionsInternal failed: 0x%x", uint32(hr))
	}
	return nil
}

func wndProc(hwnd uintptr, uMsg uint32, wParam, lParam uintptr) uintptr {
	activeWinMu.Lock()
	w := activeWin
	activeWinMu.Unlock()

	if w != nil {
		switch uMsg {
		case wmSize:
			w.resizeWebView()
			return 0
		case wmMove, wmMoving:
			if w.controller != 0 {
				// NotifyParentWindowPositionChanged (index 23)
				comCall(w.controller, 23)
			}
		case wmGetMinMaxInfo:
			if lParam != 0 {
				mmi := (*minMaxInfo)(unsafe.Pointer(lParam))
				minW := w.opts.MinWidth
				minH := w.opts.MinHeight
				if minW <= 0 {
					minW = 860
				}
				if minH <= 0 {
					minH = 640
				}
				mmi.MinTrackSize.X = int32(minW)
				mmi.MinTrackSize.Y = int32(minH)
				return 0
			}
		case wmAppApplyTheme:
			w.applyDWMTheme()
			return 0
		case wmAppApplyPin:
			w.applyTopmost()
			return 0
		case wmAppApplyTitle:
			w.mu.Lock()
			t := w.pendingTitle
			w.mu.Unlock()
			if t != "" {
				if p, err := syscall.UTF16PtrFromString(t); err == nil {
					_, _, _ = procSetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(p)))
				}
			}
			return 0
		case wmClose:
			if w.controller != 0 {
				comCall(w.controller, 24) // Close
				comCall(w.controller, 2)  // Release
				w.controller = 0
			}
			if w.webview != 0 {
				comCall(w.webview, 2) // Release
				w.webview = 0
			}
			_, _, _ = procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			_, _, _ = procPostQuitMessage.Call(0)
			return 0
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(uMsg), wParam, lParam)
	return r
}

// Run opens the native Windows WebView2 window and blocks on the Win32 message loop
// until the user closes the window.
func Run(opts Options) error {
	dllPath, err := findEmbeddedWebViewDLL()
	if err != nil {
		return err
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	enablePerMonitorDPI()

	_, _, _ = procCoInitializeEx.Call(0, coinitApartmentThreaded)
	defer procCoUninitialize.Call()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := syscall.UTF16PtrFromString("QuickAgentDesktopWindowClass")
	title := opts.Title
	if title == "" {
		title = "QuickAgent"
	}
	titlePtr, _ := syscall.UTF16PtrFromString(title)

	// Dark M3 surface background (#111318) to avoid any white flash during load
	bgColor := uint32(0x111318)
	if !opts.DarkTitleBar {
		bgColor = 0xF8F9FA
	}
	hBrush, _, _ := procCreateSolidBrush.Call(uintptr(rgbToColorRef(bgColor)))
	hCursor, _, _ := procLoadCursorW.Call(0, idcArrow)
	hIcon, _, _ := procLoadIconW.Call(0, idiApplication)

	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		Style:         csHRedraw | csVRedraw,
		LpfnWndProc:   syscall.NewCallback(wndProc),
		HInstance:     hInst,
		HIcon:         hIcon,
		HCursor:       hCursor,
		HbrBackground: hBrush,
		LpszClassName: className,
		HIconSm:       hIcon,
	}
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	// Compute generous centered window geometry based on monitor work area
	var work rect
	_, _, _ = procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0)
	workW := int(work.Right - work.Left)
	workH := int(work.Bottom - work.Top)
	if workW <= 0 {
		workW = 1440
	}
	if workH <= 0 {
		workH = 900
	}

	winW := opts.Width
	if winW <= 0 {
		winW = int(float64(workW) * 0.82)
		if winW > 1400 {
			winW = 1400
		}
		if winW < 1040 {
			winW = workW - 40
		}
	}
	winH := opts.Height
	if winH <= 0 {
		winH = int(float64(workH) * 0.94)
		if winH > 1060 {
			winH = 1060
		}
		if winH < 720 {
			winH = workH - 24
		}
	}
	if winW > workW {
		winW = workW
	}
	if winH > workH {
		winH = workH
	}
	posX := int(work.Left) + (workW-winW)/2
	posY := int(work.Top) + (workH-winH)/2

	w := &nativeWindow{
		opts:         opts,
		darkMode:     opts.DarkTitleBar,
		captionColor: opts.CaptionColor,
	}
	activeWinMu.Lock()
	activeWin = w
	activeWinMu.Unlock()
	defer func() {
		activeWinMu.Lock()
		if activeWin == w {
			activeWin = nil
		}
		activeWinMu.Unlock()
		if opts.OnWindowClosed != nil {
			opts.OnWindowClosed()
		}
	}()

	hwnd, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsOverlappedWindow|wsClipChildren|wsVisible,
		uintptr(posX),
		uintptr(posY),
		uintptr(winW),
		uintptr(winH),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW failed: %w", createErr)
	}
	w.hwnd = hwnd
	w.applyDWMTheme()

	_, _, _ = procShowWindow.Call(hwnd, swShow)
	_, _, _ = procUpdateWindow.Call(hwnd)

	if err := w.initWebView2(dllPath); err != nil {
		_, _, _ = procDestroyWindow.Call(hwnd)
		return err
	}

	ctrl := &Controller{
		setTheme: func(dark bool, captionRGB uint32) {
			w.mu.Lock()
			w.darkMode = dark
			w.captionColor = captionRGB
			w.mu.Unlock()
			_, _, _ = procPostMessageW.Call(hwnd, wmAppApplyTheme, 0, 0)
		},
		setTopmost: func(topmost bool) bool {
			w.topmost.Store(topmost)
			_, _, _ = procPostMessageW.Call(hwnd, wmAppApplyPin, 0, 0)
			return topmost
		},
		isTopmost: func() bool {
			return w.topmost.Load()
		},
		isReady: func() bool {
			return w.wvInitialized.Load()
		},
		initErrStr: func() string {
			if w.initErr != nil {
				return w.initErr.Error()
			}
			return ""
		},
		setTitle: func(title string) {
			w.mu.Lock()
			w.pendingTitle = title
			w.mu.Unlock()
			_, _, _ = procPostMessageW.Call(hwnd, wmAppApplyTitle, 0, 0)
		},
		closeWin: func() {
			_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
		},
	}
	if opts.OnReady != nil {
		opts.OnReady(ctrl)
	}

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return w.initErr
}
