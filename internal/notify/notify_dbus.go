//go:build linux

package notify

import (
	"context"
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

var markup = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// body returns msg as plain text for the notification body, which servers
// render as markup.
func body(msg string) string {
	return markup.Replace(out.UntrustedText(msg).String())
}

// Notify displays a desktop notification with dbus.
func Notify(ctx context.Context, subj, msg string) error {
	if os.Getenv("GOPASS_NO_NOTIFY") != "" || !config.UserBool(ctx, "core.notifications") {
		debug.Log("Notifications disabled")

		return nil
	}
	conn, err := dbus.SessionBus()
	if err != nil {
		debug.Log("DBus failure: %s", err)

		return err
	}

	obj := conn.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications")
	call := obj.Call("org.freedesktop.Notifications.Notify", 0, "gopass", uint32(0), iconURI(ctx), out.Untrusted(subj).String(), body(msg), []string{}, map[string]dbus.Variant{"transient": dbus.MakeVariant(true)}, int32(3000))
	if call.Err != nil {
		debug.Log("DBus notification failure: %s", call.Err)

		return call.Err
	}

	return nil
}
