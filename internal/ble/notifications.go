package ble

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// Own the notification reader and bus for exactly one session. TinyGo's Linux
// notification API does not join its reader on unsubscribe. Cancel and join
// this reader before closing session outputs, including on failed StartNotify.
func subscribeTapeNotifications(ctx context.Context, device dbus.ObjectPath,
	callback func(context.Context, []byte)) (func(), error) {
	conn, err := dbus.SystemBusPrivate()
	if err != nil {
		return nil, err
	}
	fail := func(err error) (func(), error) { conn.Close(); return nil, err }
	if err := conn.Auth(nil); err != nil {
		return fail(err)
	}
	if err := conn.Hello(); err != nil {
		return fail(err)
	}

	setupCtx, cancelSetup := context.WithTimeout(ctx, 5*time.Second)
	defer cancelSetup()
	var objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	if err := conn.Object("org.bluez", "/").CallWithContext(setupCtx,
		"org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&objects); err != nil {
		return fail(err)
	}
	var characteristic dbus.ObjectPath
	for path, interfaces := range objects {
		service, _ := interfaces["org.bluez.GattService1"]["UUID"].Value().(string)
		if !strings.HasPrefix(string(path), string(device)+"/") || !strings.EqualFold(service, dspsServiceUUID) {
			continue
		}
		for charPath, charInterfaces := range objects {
			uuid, _ := charInterfaces["org.bluez.GattCharacteristic1"]["UUID"].Value().(string)
			if strings.HasPrefix(string(charPath), string(path)+"/") && strings.EqualFold(uuid, dspsNotifyCharUUID) {
				characteristic = charPath
				break
			}
		}
	}
	if characteristic == "" {
		return fail(fmt.Errorf("notify characteristic %s not found", dspsNotifyCharUUID))
	}
	signals := make(chan *dbus.Signal, 32)
	conn.Signal(signals)
	if err := conn.AddMatchSignal(dbus.WithMatchSender("org.bluez"),
		dbus.WithMatchObjectPath(characteristic),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
		dbus.WithMatchMember("PropertiesChanged"),
		dbus.WithMatchArg(0, "org.bluez.GattCharacteristic1")); err != nil {
		return fail(err)
	}

	readCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-readCtx.Done():
				return
			case signal, ok := <-signals:
				if !ok {
					return
				}
				if signal == nil || signal.Path != characteristic || len(signal.Body) < 2 {
					continue
				}
				props, ok := signal.Body[1].(map[string]dbus.Variant)
				if !ok {
					continue
				}
				if value, ok := props["Value"].Value().([]byte); ok && readCtx.Err() == nil {
					callback(readCtx, value)
				}
			}
		}
	}()
	notifying := false
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if notifying {
				cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 2*time.Second)
				// Closing the private bus releases ownership even if the tape
				// has already disconnected or StopNotify fails.
				conn.Object("org.bluez", characteristic).CallWithContext(cleanupCtx, "org.bluez.GattCharacteristic1.StopNotify", 0)
				cancelCleanup()
			}
			conn.Close()
			<-done
		})
	}
	if err := conn.Object("org.bluez", characteristic).CallWithContext(setupCtx,
		"org.bluez.GattCharacteristic1.StartNotify", 0).Err; err != nil {
		stop()
		return nil, err
	}
	notifying = true
	return stop, nil
}
