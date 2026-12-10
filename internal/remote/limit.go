package remote

import (
	"context"
	"io"
	"sync"
	"time"
)

// Limiter paces transferred bytes to a steady rate. Every transfer that
// shares it shares the rate. A nil Limiter, or a rate of zero, never waits.
type Limiter struct {
	mu   sync.Mutex
	rate float64   // bytes per second; 0 is full bandwidth
	next time.Time // when the next byte may go
}

// limiterSlack is how much unused time an idle limiter may spend at once.
const limiterSlack = 50 * time.Millisecond

func (l *Limiter) SetRate(bytesPerSecond int64) {
	l.mu.Lock()
	l.rate = float64(max(0, bytesPerSecond))
	l.mu.Unlock()
}

func (l *Limiter) Rate() int64 {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return int64(l.rate)
}

// Chunk is the most bytes to pass at once so the rate stays even: about a
// twentieth of a second of data, between 1 KiB and most.
func (l *Limiter) Chunk(most int) int {
	rate := l.Rate()
	if rate <= 0 {
		return most
	}
	return int(min(int64(most), max(1<<10, rate/20)))
}

// take books n bytes and returns how long their sender must wait first.
// With wait unset it books nothing when the bytes cannot go now.
func (l *Limiter) take(n int, wait bool) (time.Duration, bool) {
	if l == nil {
		return 0, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rate <= 0 {
		return 0, true
	}
	now := time.Now()
	if floor := now.Add(-limiterSlack); l.next.Before(floor) {
		l.next = floor
	}
	delay := l.next.Sub(now)
	if delay > 0 && !wait {
		return 0, false
	}
	l.next = l.next.Add(time.Duration(float64(n) / l.rate * float64(time.Second)))
	return delay, true
}

// Wait blocks until n more bytes fit the rate.
func (l *Limiter) Wait(ctx context.Context, n int) error {
	delay, _ := l.take(n, true)
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// TryTake books n bytes when they fit the rate right now.
func (l *Limiter) TryTake(n int) bool {
	_, ok := l.take(n, false)
	return ok
}

// Limited is implemented by transports that pace their transfers.
type Limited interface {
	SetLimiters(upload, download *Limiter)
}

type limitedReader struct {
	ctx context.Context
	r   io.Reader
	l   *Limiter
}

// LimitReader paces reads from r. It returns r when l is nil.
func LimitReader(ctx context.Context, r io.Reader, l *Limiter) io.Reader {
	if l == nil {
		return r
	}
	return &limitedReader{ctx, r, l}
}

func (r *limitedReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return r.r.Read(p)
	}
	// A read can return less than it asked for, so the bytes are booked
	// once their count is known.
	n, err := r.r.Read(p[:r.l.Chunk(len(p))])
	if n > 0 {
		if waitErr := r.l.Wait(r.ctx, n); waitErr != nil {
			return n, waitErr
		}
	}
	return n, err
}
