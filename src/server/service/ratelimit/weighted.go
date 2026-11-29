// SPDX-License-Identifier: MIT
package ratelimit

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"time"
)

// CounterState stores the current and previous aligned fixed-window counts.
type CounterState struct {
	Count       int
	PrevCount   int
	WindowStart int64
	UpdatedAt   int64
}

// rateLimitKey derives an opaque, stable key for one identity and endpoint class.
func rateLimitKey(secret []byte, identity, class string) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("rate-limit-v1\x00"))
	_, _ = mac.Write([]byte(identity))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(class))
	return hex.EncodeToString(mac.Sum(nil))
}

func updateCounter(state CounterState, now time.Time, window time.Duration) CounterState {
	windowSeconds := int64(window / time.Second)
	if windowSeconds < 1 {
		windowSeconds = 1
	}
	nowSeconds := now.Unix()
	windowStart := nowSeconds / windowSeconds * windowSeconds
	if state.WindowStart != windowStart {
		if windowStart-state.WindowStart == windowSeconds {
			state.PrevCount = state.Count
		} else {
			state.PrevCount = 0
		}
		state.Count = 0
		state.WindowStart = windowStart
	}
	state.Count++
	state.UpdatedAt = nowSeconds
	return state
}

func weightedCount(state CounterState, now time.Time, window time.Duration) float64 {
	windowSeconds := float64(window / time.Second)
	if windowSeconds < 1 {
		windowSeconds = 1
	}
	elapsed := float64(now.Unix() - state.WindowStart)
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed > windowSeconds {
		elapsed = windowSeconds
	}
	return float64(state.PrevCount)*(1-elapsed/windowSeconds) + float64(state.Count)
}

func roundedWeightedCount(state CounterState, now time.Time, window time.Duration) int {
	return int(math.Ceil(weightedCount(state, now, window)))
}

func resetAt(state CounterState, now time.Time, limit int, window time.Duration) time.Time {
	if weightedCount(state, now, window) <= float64(limit) {
		return time.Time{}
	}
	windowSeconds := int64(window / time.Second)
	if windowSeconds < 1 {
		windowSeconds = 1
	}
	windowEnd := time.Unix(state.WindowStart+windowSeconds, 0)
	if state.Count > limit {
		decay := float64(window) * (1 - float64(limit)/float64(state.Count))
		return windowEnd.Add(time.Duration(decay))
	}
	if state.PrevCount <= 0 {
		return windowEnd
	}
	neededElapsed := float64(windowSeconds) * (1 - float64(limit-state.Count)/float64(state.PrevCount))
	neededAt := time.Unix(state.WindowStart, 0).Add(time.Duration(neededElapsed * float64(time.Second)))
	if neededAt.After(now) && neededAt.Before(windowEnd) {
		return neededAt
	}
	return windowEnd
}
