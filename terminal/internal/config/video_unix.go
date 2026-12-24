//go:build !windows

package config

import (
	"context"
)

func probeNativeVideo(_ context.Context, _ string, missing error) error {
	return missing
}
