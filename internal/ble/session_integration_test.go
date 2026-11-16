package ble

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

const testDevice = dbus.ObjectPath("/org/bluez/hci0/dev_D0_3E_7D_7A_5A_94")
const testService = dbus.ObjectPath(string(testDevice) + "/service000c")
const testCharacteristic = dbus.ObjectPath(string(testService) + "/char000d")

type fakeBlueZ struct {
	bus        *dbus.Conn
	device     *prop.Properties
	mu         sync.Mutex
	notifiers  map[dbus.Sender]bool
	failNotify atomic.Bool
}

func (f *fakeBlueZ) GetManagedObjects() (map[dbus.ObjectPath]map[string]map[string]dbus.Variant, *dbus.Error) {
	return map[dbus.ObjectPath]map[string]map[string]dbus.Variant{
		"/org/bluez/hci0":  {"org.bluez.Adapter1": {"Address": dbus.MakeVariant("AC:A7:F1:3E:15:2D")}},
		testService:        {"org.bluez.GattService1": {"UUID": dbus.MakeVariant(dspsServiceUUID)}},
		testCharacteristic: {"org.bluez.GattCharacteristic1": {"UUID": dbus.MakeVariant(dspsNotifyCharUUID)}},
	}, nil
}
func (f *fakeBlueZ) StartDiscovery() *dbus.Error {
	f.bus.Emit(testDevice, "org.freedesktop.DBus.Properties.PropertiesChanged", "org.bluez.Device1",
		map[string]dbus.Variant{"RSSI": dbus.MakeVariant(int16(-45))}, []string{})
	return nil
}
func (f *fakeBlueZ) StopDiscovery() *dbus.Error { return nil }
func (f *fakeBlueZ) Connect() *dbus.Error {
	f.device.SetMust("org.bluez.Device1", "Connected", true)
	f.device.SetMust("org.bluez.Device1", "ServicesResolved", true)
	return nil
}
func (f *fakeBlueZ) Disconnect() *dbus.Error {
	f.device.SetMust("org.bluez.Device1", "Connected", false)
	f.device.SetMust("org.bluez.Device1", "ServicesResolved", false)
	return nil
}
func (f *fakeBlueZ) StartNotify(sender dbus.Sender) *dbus.Error {
	if f.failNotify.Load() {
		return dbus.NewError("org.bluez.Error.NotConnected", []interface{}{"Not Connected"})
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notifiers[sender] = true
	return nil
}
func (f *fakeBlueZ) StopNotify(sender dbus.Sender) *dbus.Error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.notifiers, sender)
	return nil
}
func (f *fakeBlueZ) active() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.notifiers)
}
func (f *fakeBlueZ) notify(t *testing.T) {
	t.Helper()
	if err := f.bus.Emit(testCharacteristic, "org.freedesktop.DBus.Properties.PropertiesChanged",
		"org.bluez.GattCharacteristic1", map[string]dbus.Variant{"Value": dbus.MakeVariant([]byte("*08340;00000;0000PM\n"))}, []string{}); err != nil {
		t.Fatal(err)
	}
}

func startFakeBlueZ(t *testing.T) *fakeBlueZ {
	t.Helper()
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("integration test needs dbus-daemon")
	}
	daemon := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address=1")
	stdout, err := daemon.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { daemon.Process.Kill(); daemon.Wait() })
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() {
		t.Fatal("private test bus did not report address")
	}
	address := scanner.Text()
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", address)
	t.Setenv("BLE_ADAPTER", "hci0")
	bus, err := dbus.Dial(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bus.Close() })
	if err := bus.Auth(nil); err != nil {
		t.Fatal(err)
	}
	if err := bus.Hello(); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.RequestName("org.bluez", dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	if _, err := prop.Export(bus, "/org/bluez/hci0", prop.Map{"org.bluez.Adapter1": {
		"Address": {Value: "AC:A7:F1:3E:15:2D"}, "Powered": {Value: true},
	}}); err != nil {
		t.Fatal(err)
	}
	properties, err := prop.Export(bus, testDevice, prop.Map{"org.bluez.Device1": {
		"Connected": {Value: false, Emit: prop.EmitTrue}, "ServicesResolved": {Value: false, Emit: prop.EmitTrue},
	}})
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeBlueZ{bus: bus, device: properties, notifiers: make(map[dbus.Sender]bool)}
	for path, iface := range map[dbus.ObjectPath]string{
		"/": "org.freedesktop.DBus.ObjectManager", "/org/bluez/hci0": "org.bluez.Adapter1",
		testDevice: "org.bluez.Device1", testCharacteristic: "org.bluez.GattCharacteristic1",
	} {
		if err := bus.Export(fake, path, iface); err != nil {
			t.Fatal(err)
		}
	}
	return fake
}

func TestDSPSIsolatedReconnects(t *testing.T) {
	fake := startFakeBlueZ(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := NewDSPSClient("test-tape", "ES-Tape", "D0:3E:7D:7A:5A:94", true, log.New(io.Discard, "", 0))
	t.Cleanup(func() { client.Close() })

	t.Run("remote disconnect, one notification owner per reconnect", func(t *testing.T) {
		for cycle := 0; cycle < 8; cycle++ {
			measurements, errs, err := client.Stream(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if fake.active() != 1 {
				t.Fatalf("cycle %d: %d notification owners", cycle, fake.active())
			}
			fake.notify(t)
			select {
			case m := <-measurements:
				if m.CircumferenceMM != 834 {
					t.Fatalf("unexpected reading: %+v", m)
				}
			case <-time.After(time.Second):
				t.Fatal("notification not delivered")
			}
			select {
			case <-measurements:
				t.Fatal("duplicate measurement")
			case <-time.After(10 * time.Millisecond):
			}
			// A different peripheral disconnect must not end this session.
			fake.bus.Emit("/org/bluez/hci0/dev_00_00_00_00_00_01", "org.freedesktop.DBus.Properties.PropertiesChanged",
				"org.bluez.Device1", map[string]dbus.Variant{"Connected": dbus.MakeVariant(false)}, []string{})
			fake.notify(t)
			select {
			case <-measurements:
			case <-time.After(time.Second):
				t.Fatal("unrelated disconnect ended session")
			}
			fake.Disconnect()
			timeout := time.NewTimer(time.Second)
			var terminal error
		waitError:
			for {
				select {
				case err, ok := <-errs:
					if !ok {
						break waitError
					}
					if err != nil {
						terminal = err
						break waitError
					}
				case <-timeout.C:
					t.Fatal("remote disconnect was not detected promptly")
				}
			}
			timeout.Stop()
			if !errors.Is(terminal, errLinkDisconnected) {
				t.Fatalf("terminal error: %v", terminal)
			}
			if err := client.Close(); err != nil {
				t.Fatal(err)
			}
			if fake.active() != 0 {
				t.Fatal("notification owner survived cleanup")
			}
			if _, ok := <-measurements; ok {
				t.Fatal("session still publishing after Close")
			}
		}
	})
	t.Run("failed subscription cleans up before retry", func(t *testing.T) {
		fake.failNotify.Store(true)
		for i := 0; i < 4; i++ {
			if _, _, err := client.Stream(ctx); err == nil {
				t.Fatal("expected subscribe failure")
			}
			if err := client.Close(); err != nil {
				t.Fatal(err)
			}
			if fake.active() != 0 {
				t.Fatal("failed setup leaked an owner")
			}
		}
		fake.failNotify.Store(false)
		if _, _, err := client.Stream(ctx); err != nil {
			t.Fatal(err)
		}
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("close unblocks callback under consumer backpressure", func(t *testing.T) {
		if _, _, err := client.Stream(ctx); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 80; i++ {
			fake.notify(t)
		}
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		if fake.active() != 0 {
			t.Fatal("notification ownership survived cancellation")
		}
	})
	t.Run("already lost connection is detected during watch setup", func(t *testing.T) {
		fake.Disconnect()
		_, err := watchConnection(ctx, testDevice)
		if !errors.Is(err, errLinkDisconnected) {
			t.Fatalf("expected disconnect, got %v", err)
		}
	})
	t.Run("service discovery follows readiness and disconnect events", func(t *testing.T) {
		for _, disconnect := range []bool{false, true} {
			fake.Connect()
			fake.device.SetMust("org.bluez.Device1", "ServicesResolved", false)
			watch, err := watchConnection(ctx, testDevice)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- watch.waitServices(ctx) }()
			select {
			case err := <-done:
				t.Fatalf("discovery finished before readiness: %v", err)
			case <-time.After(10 * time.Millisecond):
			}
			if disconnect {
				fake.Disconnect()
			} else {
				fake.device.SetMust("org.bluez.Device1", "ServicesResolved", true)
			}
			select {
			case err := <-done:
				if disconnect && !errors.Is(err, errLinkDisconnected) {
					t.Fatalf("lost link while discovering: %v", err)
				}
				if !disconnect && err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("discovery did not react to BlueZ event")
			}
			watch.stop()
		}
	})
}

func TestCleanupTimeoutNeverAllowsOverlappingSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		client := &DSPSClient{cancel: cancel, done: make(chan struct{})}
		if err := client.Close(); err == nil {
			t.Fatal("expected bounded cleanup failure")
		}
		if ctx.Err() == nil {
			t.Fatal("close did not cancel session")
		}
		if _, _, err := client.Stream(context.Background()); err == nil {
			t.Fatal("new session overlapped unfinished cleanup")
		}
		close(client.done)
	})
}

func TestServiceDiscoveryCancellationAndDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		watch := &connectionWatch{disconnected: make(chan error), servicesReady: make(chan struct{})}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := watch.waitServices(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled discovery: %v", err)
		}
		start := time.Now()
		if err := watch.waitServices(context.Background()); err == nil {
			t.Fatal("unresolved services need a deadline")
		}
		if elapsed := time.Since(start); elapsed != 10*time.Second {
			t.Fatalf("discovery deadline: %v", elapsed)
		}
	})
}
