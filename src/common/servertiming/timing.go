// SPDX-License-Identifier: MIT
package servertiming

import (
	"context"
	"sync"
	"time"
)

type contextKey struct{}

// Timings collects request-scoped database and template-render durations.
type Timings struct {
	mu     sync.Mutex
	db     time.Duration
	render time.Duration
}

// WithTimings attaches request timing state to ctx.
func WithTimings(ctx context.Context) (context.Context, *Timings) {
	timings := &Timings{}
	return context.WithValue(ctx, contextKey{}, timings), timings
}

// AddDB records database work performed during the request.
func AddDB(ctx context.Context, elapsed time.Duration) {
	add(ctx, elapsed, true)
}

// AddRender records server-template rendering performed during the request.
func AddRender(ctx context.Context, elapsed time.Duration) {
	add(ctx, elapsed, false)
}

// Snapshot returns the accumulated database and render durations.
func (t *Timings) Snapshot() (time.Duration, time.Duration) {
	if t == nil {
		return 0, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.db, t.render
}

func add(ctx context.Context, elapsed time.Duration, database bool) {
	if ctx == nil || elapsed <= 0 {
		return
	}
	timings, _ := ctx.Value(contextKey{}).(*Timings)
	if timings == nil {
		return
	}
	timings.mu.Lock()
	if database {
		timings.db += elapsed
	} else {
		timings.render += elapsed
	}
	timings.mu.Unlock()
}
