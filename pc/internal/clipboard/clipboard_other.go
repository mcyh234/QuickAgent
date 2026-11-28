//go:build !windows

package clipboard

import "errors"

func SetText(text string) error {
	return errors.New("native clipboard supported on Windows; browser clipboard used instead")
}

func SetImage(imgBytes []byte) error {
	return errors.New("native clipboard supported on Windows; browser clipboard used instead")
}
