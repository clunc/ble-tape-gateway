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

type connectionWatch struct {
	disconnected  <-chan error
	servicesReady <-chan struct{}
	stop          func()
}

func (w *connectionWatch) waitServices(ctx context.Context) error {
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-w.disconnected:
		return err
	case <-w.servicesReady:
		return nil
	case <-timer.C:
		return errors.New("timeout waiting for BlueZ services")
	}
}

// A private bus gives this session an independent subscription lifetime.
// Closing it removes every match and signal listener, including on setup errors.
func watchConnection(ctx context.Context, path dbus.ObjectPath) (*connectionWatch, error) {
	conn, err := dbus.SystemBusPrivate()
	if err != nil {
		return nil, fmt.Errorf("watch connection: %w", err)
	}
	fail := func(err error) (*connectionWatch, error) {
		conn.Close()
		return nil, fmt.Errorf("watch connection: %w", classifyAdapterError(err))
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
	var initial map[string]dbus.Variant
	err = conn.Object("org.bluez", path).CallWithContext(readCtx,
		"org.freedesktop.DBus.Properties.GetAll", 0, "org.bluez.Device1").Store(&initial)
	cancelRead()
	if err != nil {
		return fail(err)
	}
	if value, ok := initial["Connected"].Value().(bool); !ok || !value {
		return fail(errLinkDisconnected)
	}

	watchCtx, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	ready := make(chan struct{})
	var readyOnce sync.Once
	markReady := func(properties map[string]dbus.Variant) {
		if resolved, _ := properties["ServicesResolved"].Value().(bool); resolved {
			readyOnce.Do(func() { close(ready) })
		}
	}
	markReady(initial)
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
				markReady(properties)
			}
		}
	}()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); conn.Close(); <-done }) }
	return &connectionWatch{disconnected: result, servicesReady: ready, stop: stop}, nil
}
