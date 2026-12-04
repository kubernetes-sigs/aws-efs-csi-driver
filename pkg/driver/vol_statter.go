/*
Copyright 2019 The Kubernetes Authors.
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/
package driver

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/klog/v2"
	"k8s.io/kubernetes/pkg/volume/util/fs"
)

type volMetrics struct {
	volPath   string
	timeStamp time.Time
	volUsage  []*csi.VolumeUsage
}

var (
	volUsageCache        = make(map[string]*volMetrics)
	volStatterJobTracker = make(map[string]bool)
	fsRateLimiter        = make(map[string]int)
	mu                   sync.RWMutex
	jitter               = time.Duration(5 * time.Minute)
)

type VolStatter interface {
	computeVolumeMetrics(volId, volPath string, refreshRate float64, fsRateLimit int, checkPath func(bool) error) (*volMetrics, error)
	retrieveFromCache(volId string) (*volMetrics, bool)
	removeFromCache(volId string)
	drainTarget(ctx context.Context, target string) error
	forgetTarget(target string)
}

// Stats use per-mount lifetimes even when several targets share one volume ID.
// All fields are protected by mu, the same lock used to enqueue scan jobs.
type volumeStatsTarget struct {
	stopping chan struct{}
	idle     chan struct{}
	active   int
	draining bool
	verified bool
}

type VolStatterImpl struct {
	targets    map[string]*volumeStatsTarget
	scanJitter time.Duration
}

func NewVolStatter() VolStatter {
	return &VolStatterImpl{
		targets:    make(map[string]*volumeStatsTarget),
		scanJitter: jitter,
	}
}

func (v *VolStatterImpl) target(path string) *volumeStatsTarget {
	target := v.targets[path]
	if target == nil {
		target = &volumeStatsTarget{stopping: make(chan struct{})}
		v.targets[path] = target
	}
	return target
}

func (t *volumeStatsTarget) acquire() {
	if t.active == 0 {
		t.idle = make(chan struct{})
	}
	t.active++
}

func (t *volumeStatsTarget) release() {
	t.active--
	if t.active == 0 {
		close(t.idle)
	}
}

func (v *VolStatterImpl) drainTarget(ctx context.Context, path string) error {
	path = filepath.Clean(path)
	mu.Lock()
	target := v.target(path)
	if !target.draining {
		target.draining = true
		close(target.stopping)
	}
	if target.active == 0 {
		mu.Unlock()
		return nil
	}
	idle := target.idle
	mu.Unlock()

	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (v *VolStatterImpl) forgetTarget(path string) {
	mu.Lock()
	delete(v.targets, filepath.Clean(path))
	mu.Unlock()
}

func (v *VolStatterImpl) computeVolumeMetrics(volId, volPath string, refreshRate float64, fsRateLimit int, checkPath func(bool) error) (*volMetrics, error) {
	path := filepath.Clean(volPath)
	mu.Lock()
	target := v.target(path)
	if target.draining {
		mu.Unlock()
		return nil, status.Errorf(codes.Aborted, "Volume stats are stopping for target %q", path)
	}
	target.acquire()
	verified := target.verified
	mu.Unlock()

	defer func() {
		mu.Lock()
		target.release()
		if target.active == 0 && !target.verified && !target.draining {
			delete(v.targets, path)
		}
		mu.Unlock()
	}()

	if err := checkPath(verified); err != nil {
		return nil, err
	}

	mu.Lock()
	target.verified = true
	mu.Unlock()

	if value, ok := v.retrieveFromCache(volId); ok {
		if time.Since(value.timeStamp).Minutes() > refreshRate {
			v.launchVolStatsRoutine(volId, volPath, fsRateLimit, target)
		}
		return value, nil
	}

	v.launchVolStatsRoutine(volId, volPath, fsRateLimit, target)
	klog.Warningf("Volume metrics computation is underway for Vol ID: %v and metrics are not available yet.", volId)
	return &volMetrics{
		volPath:   volPath,
		timeStamp: time.Now(),
		volUsage:  []*csi.VolumeUsage{{Unit: csi.VolumeUsage_UNKNOWN}},
	}, nil
}

func (v *VolStatterImpl) retrieveFromCache(volId string) (*volMetrics, bool) {
	mu.RLock()
	defer mu.RUnlock()
	if value, ok := volUsageCache[volId]; ok {
		return value, true
	} else {
		return nil, false
	}
}

func (v *VolStatterImpl) removeFromCache(volId string) {
	mu.Lock()
	delete(volUsageCache, volId)
	mu.Unlock()
}

func (v *VolStatterImpl) launchVolStatsRoutine(volId, volPath string, fsRateLimit int, target *volumeStatsTarget) {
	fsId, _, _, _, err := parseVolumeId(volId)
	if err != nil {
		klog.Errorf("Failed to launch Stat routine: Could not parse File System ID from volume Id - %s.", volId)
		return
	}

	mu.Lock()
	defer mu.Unlock()
	if target.draining || volStatterJobTracker[volId] || !canStatFS(fsId, fsRateLimit) {
		return
	}
	volStatterJobTracker[volId] = true
	target.acquire()
	go v.computeDiskUsage(fsId, volId, volPath, target)
}

func (v *VolStatterImpl) computeDiskUsage(fsId, volId, volPath string, target *volumeStatsTarget) {
	var result *volMetrics
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		if result != nil && !target.draining {
			volUsageCache[volId] = result
		}
		delete(volStatterJobTracker, volId)
		if count := fsRateLimiter[fsId]; count > 0 {
			fsRateLimiter[fsId] = count - 1
		}
		target.release()
	}()

	timer := time.NewTimer(wait.Jitter(v.scanJitter, 2.0))
	defer timer.Stop()
	select {
	case <-target.stopping:
		klog.V(4).Infof("Cancelled queued volume stats for target %q", volPath)
		return
	case <-timer.C:
	}

	// Prefer a pending teardown if the timer fired at the same time.
	select {
	case <-target.stopping:
		return
	default:
	}

	klog.V(4).Infof("Starting volume stats scan for target %q", volPath)
	defer klog.V(4).Infof("Finished volume stats scan for target %q", volPath)
	used, err := fs.DiskUsage(volPath)
	if err != nil {
		klog.Errorf("Failed to compute volume usage on path %s: %v", volPath, err)
		return
	}

	// DiskUsage and Info can block in NFS. Drain the call already running
	// and skip subsequent filesystem work when the target is stopping.
	select {
	case <-target.stopping:
		return
	default:
	}

	available, capacity, _, _, _, _, err := fs.Info(volPath)
	if err != nil {
		klog.Errorf("Failed to fetch FsInfo on volume path %s: %v", volPath, err)
		return
	}
	result = &volMetrics{
		volPath:   volPath,
		timeStamp: time.Now(),
		volUsage:  []*csi.VolumeUsage{{Unit: csi.VolumeUsage_BYTES, Used: used.Bytes, Available: available, Total: capacity}},
	}
}

func canStatFS(fsId string, fsRateLimit int) bool {
	if count, ok := fsRateLimiter[fsId]; ok {
		if count < fsRateLimit {
			fsRateLimiter[fsId] = count + 1
		} else {
			return false
		}
	} else {
		fsRateLimiter[fsId] = 1
	}

	return true
}
