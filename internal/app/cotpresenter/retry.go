package cotpresenter

import (
	"context"
	"errors"
	"net"
	"time"
)

// 只有确认请求没有发出或被服务端明确拒绝时，才能重新创建消息或追加事件。
type unsentError struct{ error }

func (e unsentError) Unwrap() error        { return e.error }
func (e unsentError) SafeToRetryCOT() bool { return true }
func Unsent(err error) error {
	if err == nil {
		return nil
	}
	return unsentError{err}
}

type attemptKey struct{}

func Attempt(ctx context.Context) int {
	n, _ := ctx.Value(attemptKey{}).(int)
	return n
}

func canRetry(err error) bool {
	var classified interface{ SafeToRetryCOT() bool }
	if errors.As(err, &classified) {
		return classified.SafeToRetryCOT()
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return dns.IsTimeout || dns.IsTemporary
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

func retry(ctx context.Context, timeout time.Duration, send func(context.Context) error) error {
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		request, cancel := context.WithTimeout(context.WithValue(ctx, attemptKey{}, attempt), timeout)
		err := send(request)
		cancel()
		if err == nil || attempt >= 3 || !canRetry(err) {
			return err
		}
		delay := time.NewTimer(250 * time.Millisecond << (attempt - 1))
		select {
		case <-ctx.Done():
			delay.Stop()
			return ctx.Err()
		case <-delay.C:
		}
	}
}
