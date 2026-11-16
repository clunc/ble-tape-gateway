package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ble-tape-gateway/internal/ble"
)

type failingClient struct {
	err    error
	calls  int
	closed bool
	cancel context.CancelFunc
}

type streamingClient struct {
	measurements chan ble.Measurement
	errors       chan error
	calls        atomic.Int32
	closes       atomic.Int32
}

func (c *streamingClient) Stream(context.Context) (<-chan ble.Measurement, <-chan error, error) {
	c.calls.Add(1)
	return c.measurements, c.errors, nil
}

func (c *streamingClient) Close() error { c.closes.Add(1); return nil }

type countingPublisher struct {
	closingPublisher
	measurements atomic.Int32
}

func (p *countingPublisher) Publish(context.Context, ble.Measurement) error {
	p.measurements.Add(1)
	return nil
}

func TestSessionAllowsBriefSilenceAndRecoversStalledStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		client := &streamingClient{measurements: make(chan ble.Measurement, 1), errors: make(chan error)}
		publisher := &countingPublisher{}
		fsm := newSessionFSM(client, publisher, log.New(io.Discard, "", 0))
		fsm.bo = newBackoff(0, 0)
		done := make(chan error, 1)
		go func() { done <- fsm.run(ctx) }()
		synctest.Wait()

		// A pause while positioning the tape must not tear down the BLE link.
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if client.calls.Load() != 1 || client.closes.Load() != 0 {
			t.Fatalf("brief silence restarted the connection: streams=%d closes=%d", client.calls.Load(), client.closes.Load())
		}
		client.measurements <- ble.Measurement{DeviceID: "test-tape", CircumferenceMM: 500}
		synctest.Wait()
		if publisher.measurements.Load() != 1 {
			t.Fatal("measurement after a pause was not published")
		}

		// New activity resets the watchdog, but a truly stalled stream still recovers.
		time.Sleep(29 * time.Second)
		synctest.Wait()
		if client.calls.Load() != 1 {
			t.Fatal("watchdog was not reset by the measurement")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if client.calls.Load() != 2 || client.closes.Load() != 1 {
			t.Fatalf("stalled stream did not reconnect: streams=%d closes=%d", client.calls.Load(), client.closes.Load())
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("shutdown error = %v", err)
		}
	})
}

func (c *failingClient) Stream(ctx context.Context) (<-chan ble.Measurement, <-chan error, error) {
	c.calls++
	if c.calls > 1 {
		c.cancel()
		return nil, nil, ctx.Err()
	}
	return nil, nil, c.err
}

func (c *failingClient) Close() error { c.closed = true; return nil }

type closingPublisher struct{ closed bool }

func (p *closingPublisher) Publish(context.Context, ble.Measurement) error { return nil }
func (p *closingPublisher) Close(context.Context) error                    { p.closed = true; return nil }

func TestSessionAdapterRecovery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		startErr  error
		wantErr   error
		wantCalls int
	}{
		{"removed adapter exits for restart", fmt.Errorf("start discovery: %w", ble.ErrAdapterUnavailable), ble.ErrAdapterUnavailable, 1},
		{"sleeping tape keeps retrying", fmt.Errorf("no advertisement: %w", ble.ErrScanTimeout), context.Canceled, 2},
		{"temporary error keeps retrying", errors.New("temporary error"), context.Canceled, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			client := &failingClient{err: tc.startErr, cancel: cancel}
			publisher := &closingPublisher{}
			fsm := newSessionFSM(client, publisher, log.New(io.Discard, "", 0))
			fsm.bo = newBackoff(0, 0)
			err := fsm.run(ctx)
			if !errors.Is(err, tc.wantErr) || client.calls != tc.wantCalls {
				t.Fatalf("got error %v after %d attempts; want %v after %d", err, client.calls, tc.wantErr, tc.wantCalls)
			}
			if !client.closed || !publisher.closed {
				t.Fatal("client and publisher must close on exit")
			}
		})
	}
}

type repeatedFailureClient struct {
	err      error
	attempts []time.Time
	cancel   context.CancelFunc
}

func (c *repeatedFailureClient) Stream(ctx context.Context) (<-chan ble.Measurement, <-chan error, error) {
	c.attempts = append(c.attempts, time.Now())
	if len(c.attempts) == 6 {
		c.cancel()
		return nil, nil, ctx.Err()
	}
	return nil, nil, c.err
}
func (c *repeatedFailureClient) Close() error { return nil }

func TestSleepingTapeDoesNotAccumulateLongRetryGaps(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		delays []time.Duration
	}{
		{"sleeping tape", fmt.Errorf("no advertisement: %w", ble.ErrScanTimeout), []time.Duration{2, 2, 2, 2, 2}},
		{"stack failure", errors.New("transport failed"), []time.Duration{2, 4, 8, 16, 20}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				client := &repeatedFailureClient{err: tc.err, cancel: cancel}
				fsm := newSessionFSM(client, &closingPublisher{}, log.New(io.Discard, "", 0))
				if err := fsm.run(ctx); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				for i, delay := range tc.delays {
					if got := client.attempts[i+1].Sub(client.attempts[i]); got != delay*time.Second {
						t.Fatalf("retry %d: %v, want %v", i, got, delay*time.Second)
					}
				}
			})
		})
	}
}
