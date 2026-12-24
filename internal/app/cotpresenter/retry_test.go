package cotpresenter

import (
	"context"
	"errors"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"
)

type interruptedUpdates struct {
	fakeCOTClient
	calls    int
	failed   chan struct{}
	original []Event
}

func (c *interruptedUpdates) UpdateMessageCOT(ctx context.Context, req UpdateRequest) error {
	c.calls++
	if c.calls == 1 {
		c.original = append([]Event(nil), req.Events...)
		close(c.failed)
		return &net.DNSError{IsTimeout: true}
	}
	return c.fakeCOTClient.UpdateMessageCOT(ctx, req)
}

func TestCOTKeepsPendingUpdatesOrderedAcrossRetry(t *testing.T) {
	client := &interruptedUpdates{failed: make(chan struct{})}
	p := NewPublisher(PublisherOptions{Client: client, UpdateThrottle: time.Hour})
	if !p.Start(context.Background()) {
		t.Fatal("start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- p.Flush(ctx) }()
	select {
	case <-client.failed:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	p.Enqueue("later", map[string]string{"value": "last"})
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if p.Disabled() || len(client.updates) != 2 || !reflect.DeepEqual(client.original, client.updates[0].Events) || client.updates[1].Events[0].EventType != "later" {
		t.Fatalf("lost or reordered events: %#v", client.updates)
	}
	var group sync.WaitGroup
	for i := 0; i < 10; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := p.Finish(ctx, "done"); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	if client.completeAttempts != 1 {
		t.Fatalf("completed %d times", client.completeAttempts)
	}
}

func TestCOTQueueBoundAndCancellation(t *testing.T) {
	client := &fakeCOTClient{}
	p := NewPublisher(PublisherOptions{Client: client, UpdateThrottle: time.Hour})
	p.Start(context.Background())
	for i := 0; i < maxPendingEvents; i++ {
		p.Enqueue("test", map[string]int{"i": i})
	}
	if !p.Disabled() || len(p.buffer) != 0 {
		t.Fatal("queue overflow not handled")
	}
	if err := p.Finish(context.Background(), "done"); err != nil || client.completes[0].Reason != "error" {
		t.Fatal("overflow completion", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := retry(ctx, time.Second, func(context.Context) error { calls++; cancel(); return Retryable(context.DeadlineExceeded) })
	if calls != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
func TestCOTDoesNotReplayUnknownUpdate(t *testing.T) {
	calls := 0
	err := retry(context.Background(), time.Second, func(context.Context) error { calls++; return context.DeadlineExceeded })
	if calls != 1 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

type blockedUpdate struct {
	fakeCOTClient
	entered chan struct{}
	stopped chan struct{}
}

func (c *blockedUpdate) UpdateMessageCOT(ctx context.Context, _ UpdateRequest) error {
	close(c.entered)
	<-ctx.Done()
	close(c.stopped)
	return ctx.Err()
}

func (c *blockedUpdate) CompleteMessageCOT(ctx context.Context, req CompleteRequest) error {
	select {
	case <-c.stopped:
		return c.fakeCOTClient.CompleteMessageCOT(ctx, req)
	default:
		return errors.New("completion raced an active update")
	}
}

func TestCOTFinishReservesTimeToCloseAfterStalledUpdate(t *testing.T) {
	client := &blockedUpdate{entered: make(chan struct{}), stopped: make(chan struct{})}
	p := NewPublisher(PublisherOptions{Client: client, UpdateThrottle: time.Hour})
	p.Start(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Flush(ctx) }()
	select {
	case <-client.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	finish, stop := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stop()
	if err := p.Finish(finish, "done"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("missing flush timeout: %v", err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) || len(client.completes) != 1 || client.completes[0].Reason != "error" {
		t.Fatalf("flush=%v, completed=%v", err, client.completes)
	}
}
