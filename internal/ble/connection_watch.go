package ble

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

var errLinkDisconnected = errors.New("BlueZ reported tape disconnected")

// A private bus gives this session an independent subscription lifetime.
// Closing it removes every match and signal listener, including on setup errors.
func watchDisconnect(ctx context.Context, path dbus.ObjectPath) (<-chan error, func(), error) {
	conn, err := dbus.SystemBusPrivate()
	if err != nil {
		return nil, nil, fmt.Errorf("watch connection: %w", err)
	}
	fail := func(err error) (<-chan error, func(), error) {
		conn.Close()
		return nil, nil, fmt.Errorf("watch connection: %w", classifyAdapterError(err))
	}
	if err := conn.Auth(nil); err != nil {
		return fail(err)
	}
	if err := conn.Hello(); err != nil {
		return fail(err)
	}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	if err := conn.AddMatchSignal(
		dbus.WithMatchSender("org.bluez"),
		dbus.WithMatchObjectPath(path),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
		dbus.WithMatchMember("PropertiesChanged"),
		dbus.WithMatchArg(0, "org.bluez.Device1"),
	); err != nil {
		return fail(err)
	}

	readCtx, cancelRead := context.WithTimeout(ctx, 3*time.Second)
	var connected dbus.Variant
	err = conn.Object("org.bluez", path).CallWithContext(readCtx,
		"org.freedesktop.DBus.Properties.Get", 0, "org.bluez.Device1", "Connected").Store(&connected)
	cancelRead()
	if err != nil {
		return fail(err)
	}
	if value, ok := connected.Value().(bool); !ok || !value {
		return fail(errLinkDisconnected)
	}

	watchCtx, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-watchCtx.Done():
				return
			case signal, ok := <-signals:
				if !ok {
					if watchCtx.Err() == nil {
						result <- fmt.Errorf("%w: connection monitor closed", ErrAdapterUnavailable)
					}
					return
				}
				if signal == nil || signal.Path != path || len(signal.Body) < 2 {
					continue
				}
				properties, ok := signal.Body[1].(map[string]dbus.Variant)
				if !ok {
					continue
				}
				if connected, ok := properties["Connected"].Value().(bool); ok && !connected {
					result <- errLinkDisconnected
					return
				}
			}
		}
	}()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); conn.Close(); <-done }) }
	return result, stop, nil
}
