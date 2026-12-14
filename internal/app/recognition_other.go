//go:build !darwin

package app

import (
	"context"
	"errors"
)

// MaybeRunVisionHelper reports whether the current process was launched as an
// isolated Vision recognition helper and has already completed its work.
func MaybeRunVisionHelper() bool { return false }

func recognizeWithVision(context.Context, string, []string, []byte) ([]string, error) {
	return nil, errors.New("截图识别目前支持 macOS")
}
