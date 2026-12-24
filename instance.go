package main

import (
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// singleInstanceID identifies the desktop application for the
// single-instance lock.
const singleInstanceID = "io.lightproxy.desktop"

// otherInstanceRunning reports whether another LightProxy desktop instance
// holds the single-instance lock.
//
// Wails starts the application's startup hook in a goroutine and only then
// checks the lock, handing the arguments to the running instance and exiting.
// A second launch would therefore begin to initialise its own engine (open
// the history database, save settings, load --config-file) in the moments
// before it exits. Checking first lets the startup hook stand back.
//
// The bus name is the one Wails v2 registers (single_instance.go). If that
// ever changes this returns false and startup proceeds as it always did.
func otherInstanceRunning() bool {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false
	}
	id := "wails_app_" + strings.ReplaceAll(strings.ReplaceAll(singleInstanceID, "-", "_"), ".", "_")
	var owned bool
	if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, "org."+id+".SingleInstance").Store(&owned); err != nil {
		return false
	}
	return owned
}

// handOffGrace is how long a second launch waits for Wails to pass its
// arguments to the running instance and exit. If it is still alive after
// that, the hand-off failed and it starts up as a normal instance.
const handOffGrace = 3 * time.Second
