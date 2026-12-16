//go:build !windows

package plainstats

import (
	"errors"
	"time"
)

// startHelperProbe reports that the SChannel helper cannot be measured here:
// codex_xport is Windows-only, so on other systems the page keeps the profile
// template for Codex rows.
func startHelperProbe(_ string, _ int, _ time.Duration) (func(), error) {
	return nil, errors.New("plainstats: SChannel helper capture requires Windows")
}