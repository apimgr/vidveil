// SPDX-License-Identifier: MIT
package dbstore

import (
	"context"
	"sync/atomic"
)

type cacheStateKey struct{}

// CacheState records whether a request needed a remote read that had no usable
// local replica. The HTTP layer uses it to return maintenance status 503.
type CacheState struct {
	unavailable atomic.Bool
}

func (s *CacheState) IsUnavailable() bool { return s != nil && s.unavailable.Load() }

func WithCacheState(ctx context.Context) (context.Context, *CacheState) {
	state := &CacheState{}
	return context.WithValue(ctx, cacheStateKey{}, state), state
}

func MarkCacheUnavailable(ctx context.Context) {
	if state, ok := ctx.Value(cacheStateKey{}).(*CacheState); ok && state != nil {
		state.unavailable.Store(true)
	}
}
