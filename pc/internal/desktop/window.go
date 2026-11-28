package desktop

// Options configures the native desktop application window.
type Options struct {
	Title          string
	URL            string
	UserDataDir    string
	Width          int
	Height         int
	MinWidth       int
	MinHeight      int
	DarkTitleBar   bool
	CaptionColor   uint32 // 0x00RRGGBB (converted to COLORREF internally); 0 means default
	OnReady        func(ctrl *Controller)
	OnWindowClosed func()
}

// Controller allows the HTTP server / frontend to update native window properties
// (titlebar theme, always-on-top, window state) in real time.
type Controller struct {
	setTheme     func(dark bool, captionRGB uint32)
	setTopmost   func(topmost bool) bool
	isTopmost    func() bool
	isReady      func() bool
	initErrStr   func() string
	setTitle     func(title string)
	closeWin     func()
}

// WebViewReady reports whether the embedded WebView2 control finished initializing and navigated.
func (c *Controller) WebViewReady() bool {
	if c != nil && c.isReady != nil {
		return c.isReady()
	}
	return false
}

// InitError returns any asynchronous WebView2 initialization error.
func (c *Controller) InitError() string {
	if c != nil && c.initErrStr != nil {
		return c.initErrStr()
	}
	return ""
}

// SetTheme updates the native Windows title bar dark mode and caption color.
func (c *Controller) SetTheme(dark bool, captionRGB uint32) {
	if c != nil && c.setTheme != nil {
		c.setTheme(dark, captionRGB)
	}
}

// SetTopmost toggles whether the native window stays always on top.
func (c *Controller) SetTopmost(topmost bool) bool {
	if c != nil && c.setTopmost != nil {
		return c.setTopmost(topmost)
	}
	return false
}

// IsTopmost reports whether the native window is currently always on top.
func (c *Controller) IsTopmost() bool {
	if c != nil && c.isTopmost != nil {
		return c.isTopmost()
	}
	return false
}

// SetTitle updates the native window title text.
func (c *Controller) SetTitle(title string) {
	if c != nil && c.setTitle != nil {
		c.setTitle(title)
	}
}

// Close requests the native desktop window to close gracefully.
func (c *Controller) Close() {
	if c != nil && c.closeWin != nil {
		c.closeWin()
	}
}
