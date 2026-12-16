//go:build linux

package clipboard

import (
	"context"
	"strings"

	"github.com/godbus/dbus/v5"
	"github.com/gopasspw/gopass/pkg/debug"
)

func clearClipboardHistory(ctx context.Context) error {
	conn, err := dbus.SessionBus()
	if err != nil {
		debug.Log("failed to connect to session bus: %s", err)

		return nil
	}

	obj := conn.Object("org.kde.klipper", "/klipper")
	call := obj.CallWithContext(ctx, "org.kde.klipper.klipper.clearClipboardHistory", 0)

	if call.Err != nil {
		if strings.HasPrefix(call.Err.Error(), "The name org.kde.klipper was not provided") {
			return nil
		}

		if strings.HasPrefix(call.Err.Error(), "The name is not activatable") {
			return nil
		}

		return call.Err
	}

	return nil
}
