//go:build !linux

package main

import "quickagent/internal/protocol"

type TouchInjector struct{}

func NewTouchInjector() *TouchInjector { return &TouchInjector{} }
func (t *TouchInjector) Close()        {}
func (t *TouchInjector) HandleTouch(ev protocol.TouchEvent, screenW, screenH int) error {
	return nil
}
func injectAndroidKey(ev protocol.KeyEvent) error { return nil }
