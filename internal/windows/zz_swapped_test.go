//go:build windows && (amd64 || arm64)

package windows

import (
	"testing"
	"time"
)

// Only for the fork's runner: it changes the session's mouse settings.
func TestSwappedButtons(t *testing.T) {
	swap, inject := user32.NewProc("SwapMouseButton"), user32.NewProc("mouse_event")
	down := func(vk uintptr) bool { k, _, _ := procGetAsyncKeyState.Call(vk); return k&0x8000 != 0 }
	for _, swapped := range []uintptr{0, 1} {
		swap.Call(swapped)
		n, _, _ := procGetSystemMetrics.Call(smSwapButton)
		for _, b := range []struct {
			name     string
			down, up uintptr
		}{{"left", 2, 4}, {"right", 8, 16}} {
			inject.Call(b.down, 0, 0, 0, 0)
			time.Sleep(100 * time.Millisecond)
			l, r, primary := down(1), down(2), primaryButtonDown()
			inject.Call(b.up, 0, 0, 0, 0)
			time.Sleep(100 * time.Millisecond)
			t.Logf("SM_SWAPBUTTON=%d inject %s: VK_LBUTTON=%t VK_RBUTTON=%t primary=%t", n, b.name, l, r, primary)
			if n != swapped || l == r || primary != (l != (swapped == 1)) {
				t.Errorf("wrong primary button")
			}
		}
	}
	swap.Call(0)
}
