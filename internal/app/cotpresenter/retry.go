package cotpresenter

import (
	"context"
	"errors"
	"net"
	"time"
)

type retryableError struct{ error }

func (e retryableError) Unwrap() error        { return e.error }
func (e retryableError) SafeToRetryCOT() bool { return true }

// Retryable 标记当前操作可以安全重试。创建和追加仅允许确认尚未发送或明确被拒绝的请求。
func Retryable(err error) error {
	if err == nil {
		return nil
	}
	return retryableError{err}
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
