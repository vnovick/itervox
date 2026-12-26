//go:build linux

package agent

import (
	"strings"
	"testing"
)

// TestIsolationRealProcessLandlock is the Linux real-process acceptance for
// the Landlock fallback (#258): the same checks as bubblewrap, through the
// re-executed launcher (this test binary handles LandlockEntrypoint in
// TestMain, as itervox's main does). Skipped when the kernel has no
// Landlock.
func TestIsolationRealProcessLandlock(t *testing.T) {
	m := newLandlock()
	if err := m.Available(); err != nil {
		t.Skipf("landlock unavailable: %v", err)
	}
	assertConfined(t, m, newIsolationFixture(t))
}

// TestLandlockPartialByABI: before Landlock ABI 3 (Linux 6.2) truncation is
// not handled, so it is allowed everywhere and doctor must say the sandbox
// is only partly enforced; from ABI 3 on the policy is fully enforced.
func TestLandlockPartialByABI(t *testing.T) {
	for abi := 1; abi <= 2; abi++ {
		got := landlockPartial(abi)
		if !strings.Contains(got, "truncating files") || !strings.Contains(got, "6.2") {
			t.Errorf("landlockPartial(%d) = %q, want the truncation gap and the kernel that closes it", abi, got)
		}
	}
	for abi := 3; abi <= 7; abi++ {
		if got := landlockPartial(abi); got != "" {
			t.Errorf("landlockPartial(%d) = %q, want full enforcement", abi, got)
		}
	}
}
