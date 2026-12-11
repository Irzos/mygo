//go:build darwin && !ios

package mygo

import (
	"strconv"
	"strings"
	"syscall"

	"github.com/egoist/mygo/internal/darwin"
	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
)

func newBackend() platform.Backend { return darwin.New() }

func enableNotificationSenders() { darwin.EnableNotificationSenders() }

func notificationSendersSupported(b platform.Backend) bool {
	db, ok := b.(*darwin.Backend)
	return ok && darwin.NotificationSendersSupported(db)
}

func linkNotificationImages() { darwin.LinkNotificationImages() }

func linkContentRules() { darwin.LinkContentRules() }

func linkDownloadControls(progress platform.DownloadProgress) func(platform.Page, string, string, platform.DownloadAction) error {
	return darwin.LinkDownloadControls(progress)
}

func linkNowPlaying() { darwin.LinkNowPlaying() }

func linkMenuIcons() { darwin.LinkMenuIcons() }

func linkContextMenus() { darwin.LinkContextMenus() }

func supportsSessionProxy() bool {
	version, err := syscall.Sysctl("kern.osrelease")
	major, _, _ := strings.Cut(version, ".")
	n, parseErr := strconv.Atoi(major)
	return err == nil && parseErr == nil && n >= 23 // macOS 14
}

var openProxyStore = darwin.NewProxyDataStore

func fileDragStarter(s platform.Surface) func(platform.DragRequest, []transfer.FilePromise) {
	return darwin.FileDragStarter(s)
}
