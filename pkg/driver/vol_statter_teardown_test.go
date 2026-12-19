package driver

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestVolumeStatsDrainWaitsForExactTarget(t *testing.T) {
	statter := NewVolStatter().(*VolStatterImpl)
	const retiring = "/var/lib/kubelet/pods/old/mount"
	const sibling = "/var/lib/kubelet/pods/new/mount"

	mu.Lock()
	worker := statter.target(retiring)
	worker.acquire()
	mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := statter.drainTarget(ctx, retiring); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("drain with an active worker = %v, want deadline exceeded", err)
	}

	mu.Lock()
	retiringBlocked := statter.target(retiring).draining
	siblingAllowed := !statter.target(sibling).draining
	mu.Unlock()
	if !retiringBlocked || !siblingAllowed {
		t.Fatalf("drain blocked wrong targets: retiring=%t sibling=%t", retiringBlocked, siblingAllowed)
	}

	mu.Lock()
	worker.release()
	mu.Unlock()
	if err := statter.drainTarget(context.Background(), retiring); err != nil {
		t.Fatalf("retry after worker exits: %v", err)
	}
	statter.forgetTarget(retiring)

	mu.Lock()
	republishedAllowed := !statter.target(retiring).draining
	mu.Unlock()
	if !republishedAllowed {
		t.Fatal("successful teardown did not allow a future target lifetime")
	}
}

func TestVolumeStatsTeardownCancelsQueuedScan(t *testing.T) {
	statter := NewVolStatter().(*VolStatterImpl)
	statter.scanJitter = time.Hour
	const path = "/test/retiring"
	const volume = "fs-162425aa"
	checkPath := func(bool) error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if _, err := statter.computeVolumeMetrics(volume, path, 240, 1, checkPath); err != nil {
		t.Fatal(err)
	}
	if err := statter.drainTarget(ctx, path); err != nil {
		t.Fatalf("queued scan did not cancel: %v", err)
	}
	if _, err := statter.computeVolumeMetrics(volume, path+"/.", 240, 1, checkPath); status.Code(err) != codes.Aborted {
		t.Fatalf("queued scan reopened during teardown: %v", err)
	}

	const sibling = "/test/sibling"
	if _, err := statter.computeVolumeMetrics(volume, sibling, 240, 1, checkPath); err != nil {
		t.Fatal(err)
	}
	mu.RLock()
	siblingQueued := volStatterJobTracker[volume] && statter.targets[sibling].active == 1
	mu.RUnlock()
	if err := statter.drainTarget(ctx, sibling); err != nil {
		t.Fatal(err)
	}
	if !siblingQueued {
		t.Fatal("cancelled scan did not release the volume job and file-system rate limit")
	}
	statter.forgetTarget(path)
	if _, err := statter.computeVolumeMetrics(volume, path, 240, 1, func(verified bool) error {
		if verified {
			t.Error("new stats request reused verification from the removed mount")
		}
		return status.Error(codes.NotFound, "mount absent")
	}); status.Code(err) != codes.NotFound {
		t.Fatalf("expected stale stats to fail mount validation: %v", err)
	}
}
