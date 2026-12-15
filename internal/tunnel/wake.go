package tunnel

import (
	"context"
	"time"
)

// Sleep and wake detection. Go's monotonic clock stops while macOS or Linux
// is suspended, but the wall clock doesn't, so after a wake the wall clock has
// run ahead of the monotonic one. Spotting that lets the client drop the dead
// session and reconnect at once (resuming the same session id, so the URLs
// stay the same) instead of waiting out the 45 s ping timeout and a long
// backoff. On a network change the transport usually fails by itself, which
// the reconnect loop already handles.

// wakeJump is how far the wall clock must run ahead before it counts as a wake.
// Small NTP corrections stay well below it.
const wakeJump = 5 * time.Second

// watchWake sends on the returned channel after each detected wake. wall is
// the wall clock (time.Now; tests move it).
func watchWake(ctx context.Context, every time.Duration, wall func() time.Time) <-chan struct{} {
	ch := make(chan struct{}, 1)
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		last, lastWall := time.Now(), wall().Round(0)
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			cur, curWall := time.Now(), wall().Round(0)
			mono := cur.Sub(last)            // monotonic: excludes the sleep
			elapsed := curWall.Sub(lastWall) // wall clock: includes it
			last, lastWall = cur, curWall
			if elapsed-mono > wakeJump {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}()
	return ch
}
