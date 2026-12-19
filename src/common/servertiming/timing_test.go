// SPDX-License-Identifier: MIT
package servertiming

import (
	"context"
	"testing"
	"time"
)

func TestRequestTimingsAccumulateSubsystemDurations(t *testing.T) {
	ctx, timings := WithTimings(context.Background())
	AddDB(ctx, 12*time.Millisecond)
	AddRender(ctx, 3*time.Millisecond)
	database, render := timings.Snapshot()
	if database != 12*time.Millisecond || render != 3*time.Millisecond {
		t.Fatalf("timing snapshot = (%s, %s), want (12ms, 3ms)", database, render)
	}
}

func TestTimingObserversIgnoreRequestsWithoutTimingState(t *testing.T) {
	AddDB(context.Background(), time.Second)
	AddRender(context.Background(), time.Second)
}
