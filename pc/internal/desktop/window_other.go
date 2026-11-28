//go:build !windows

package desktop

import "errors"

var ErrUnsupported = errors.New("native webview2 desktop window is only supported on Windows")

func Run(opts Options) error {
	return ErrUnsupported
}
