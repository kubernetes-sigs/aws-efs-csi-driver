package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/golang/mock/gomock"

	"github.com/kubernetes-sigs/aws-efs-csi-driver/pkg/cloud"
	"github.com/kubernetes-sigs/aws-efs-csi-driver/pkg/driver/mocks"
	"github.com/kubernetes-sigs/aws-efs-csi-driver/pkg/util"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestCreateVolume(t *testing.T) {
	var (
		endpoint            = "endpoint"
		volumeName          = "volumeName"
		fsId                = "fs-abcd1234"
		apId                = "fsap-abcd1234"
		volumeId            = "fs-abcd1234::fsap-abcd1234"
		capacityRange int64 = 5368709120
		stdVolCap           = &csi.VolumeCapability{
			AccessType: &csi.VolumeCapability_Mount{
				Mount: &csi.VolumeCapability_MountVolume{},
			},
			AccessMode: &csi.VolumeCapability_AccessMode{
				Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER,
			},
		}
	)
	testCases := []struct {
		name     string
		testFunc func(t *testing.T)
	}{
		{
			name: "Success: Using fixed UID/GID",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						Uid:              "1000",
						Gid:              "1001",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointsOptions *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointsOptions.Uid != 1000 {
							t.Fatalf("Uid mismatched. Expected: %v, actual: %v", 1000, accessPointsOptions.Uid)
						}
						if accessPointsOptions.Gid != 1001 {
							t.Fatalf("Gid mismatched. Expected: %v, actual: %v", 1001, accessPointsOptions.Gid)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Using fixed UID/GID and GID range",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						GidMin:           "5000",
						GidMax:           "10000",
						Uid:              "1000",
						Gid:              "1001",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointOpts.Uid != 1000 {
							t.Fatalf("Uid mismatched. Expected: %v, actual: %v", 1000, accessPointOpts.Uid)
						}
						if accessPointOpts.Gid != 1001 {
							t.Fatalf("Gid mismatched. Expected: %v, actual: %v", 1001, accessPointOpts.Uid)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: avoiding GID collision",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						GidMin:           "1001",
						GidMax:           "1003",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				accessPoints := []*cloud.AccessPoint{
					{
						AccessPointId: apId,
						FileSystemId:  fsId,
						PosixUser: &cloud.PosixUser{
							Gid: 1001,
							Uid: 1001,
						},
					},
					{
						AccessPointId: apId,
						FileSystemId:  fsId,
						PosixUser: &cloud.PosixUser{
							Gid: 1002,
							Uid: 1002,
						},
					},
				}

				var expectedGid int64 = 1003 //1001 and 1002 are taken, next available is 1003
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointOpts.Uid != expectedGid {
							t.Fatalf("Uid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Uid)
						}
						if accessPointOpts.Gid != expectedGid {
							t.Fatalf("Gid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Gid)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: reuse released GID",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						GidMin:           "1001",
						GidMax:           "1005",
					},
				}

				ctx := context.Background()
				ap1 := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1001,
						Uid: 1001,
					},
				}
				ap2 := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1002,
						Uid: 1002,
					},
				}
				ap3 := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1003,
						Uid: 1003,
					},
				}
				ap4 := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1004,
						Uid: 1004,
					},
				}

				// Let allocator jump over some GIDS.
				accessPoints := []*cloud.AccessPoint{ap1, ap2, ap3}
				var expectedGid int64 = 1004 // 1001-1003 is taken.

				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(ap2, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointOpts.Uid != expectedGid {
							t.Fatalf("Uid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Uid)
						}
						if accessPointOpts.Gid != expectedGid {
							t.Fatalf("Gid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Gid)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				// 2. Simulate access point removal and verify their GIDs returned to allocator.
				accessPoints = []*cloud.AccessPoint{}
				expectedGid = 1001 // 1001 is now free and lowest possible, if no GID return would happen allocator would pick 1005.

				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(ap3, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointOpts.Uid != expectedGid {
							t.Fatalf("Uid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Uid)
						}
						if accessPointOpts.Gid != expectedGid {
							t.Fatalf("Gid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Gid)
						}
					})

				res, err = driver.CreateVolume(ctx, req)

				// 3. Simulate access point ID gap and verify their GIDs returned to allocator
				accessPoints = []*cloud.AccessPoint{ap1, ap4}
				expectedGid = 1002 // 1001 and 1004 are now taken, lowest available is 1002

				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(ap2, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointOpts.Uid != expectedGid {
							t.Fatalf("Uid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Uid)
						}
						if accessPointOpts.Gid != expectedGid {
							t.Fatalf("Gid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Gid)
						}
					})

				res, err = driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: EFS access point limit",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						GidMin:           "1000",
						GidMax:           "11000",
					},
				}

				ctx := context.Background()

				accessPoints := []*cloud.AccessPoint{}
				for i := int64(0); i < AccessPointPerFsLimit; i++ {
					gidMin, err := strconv.ParseInt(req.Parameters[GidMin], 10, 64)
					if err != nil {
						t.Fatalf("Failed to convert GidMax Parameter to int.")
					}
					userGid := gidMin + i
					ap := &cloud.AccessPoint{
						AccessPointId: apId,
						FileSystemId:  fsId,
						PosixUser: &cloud.PosixUser{
							Gid: userGid,
							Uid: userGid,
						},
					}
					accessPoints = append(accessPoints, ap)
				}

				lastAccessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 11000,
						Uid: 11000,
					},
				}

				expectedGid := 11000
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(lastAccessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointOpts.Uid != int64(expectedGid) {
							t.Fatalf("Uid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Uid)
						}
						if accessPointOpts.Gid != int64(expectedGid) {
							t.Fatalf("Gid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Gid)
						}
					})

				var err error

				// Allocate last available GID
				_, err = driver.CreateVolume(ctx, req)
				if err != nil {
					t.Fatalf("CreateVolume failed unexpectedly: %v", err)
				}

				accessPoints = append(accessPoints, lastAccessPoint)
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)

				// All 1000 GIDs are taken now, internal limit should take effect causing CreateVolume to fail.
				_, err = driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatalf("CreateVolume should have failed.")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: GID range exceeds EFS access point limit",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						GidMin:           "1000",
						GidMax:           "1000000",
					},
				}

				ctx := context.Background()

				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}

				expectedGid := 1000 // Allocator should pick lowest available GID
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointOpts.Uid != int64(expectedGid) {
							t.Fatalf("Uid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Uid)
						}
						if accessPointOpts.Gid != int64(expectedGid) {
							t.Fatalf("Gid mismatched. Expected: %v, actual: %v", expectedGid, accessPointOpts.Gid)
						}
					})

				var err error

				_, err = driver.CreateVolume(ctx, req)
				if err != nil {
					t.Fatalf("CreateVolume failed unexpectedly: %v", err)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
						AzName:           "us-east-1a",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				accessPoints := []*cloud.AccessPoint{accessPoint}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Race Normal flow",
			testFunc: func(t *testing.T) {
				numGoRoutines := 100
				rand.Seed(time.Now().UnixNano())
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
						AzName:           "us-east-1a",
					},
				}

				ctx := context.Background()
				// Generate random access points so we can return a new one every time
				accessPointArr := make([]*cloud.AccessPoint, numGoRoutines)
				for i := range accessPointArr {
					accessPointArr[i] = &cloud.AccessPoint{
						AccessPointId: fmt.Sprintf("fsap-%s", randStringBytes(12)),
						FileSystemId:  fsId,
						PosixUser: &cloud.PosixUser{
							Gid: 1000,
							Uid: 1000,
						},
					}
				}

				// Don't need to return any access points, but don't return any errors so the filesystems shows up as found
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil).Times(numGoRoutines)

				// Return a different generated access point every time this function is called
				var createCounter int32 = 0
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).DoAndReturn(
					func(_ context.Context, _ interface{}, _ interface{}, _ interface{}) (*cloud.AccessPoint, error) {
						current := atomic.AddInt32(&createCounter, 1) - 1
						return accessPointArr[current], nil
					},
				).Times(numGoRoutines)

				// Lock the volume mutex to hold threads until they are all scheduled
				for _, ap := range accessPointArr {
					driver.lockManager.lockMutex(ap.AccessPointId)
				}

				var wg sync.WaitGroup
				resultChan := make(chan struct {
					index int
					resp  *csi.CreateVolumeResponse
					err   error
				}, numGoRoutines)

				for i := 0; i < numGoRoutines; i++ {
					wg.Add(1)
					go func(index int) {
						defer wg.Done()
						resp, err := driver.CreateVolume(ctx, req)
						resultChan <- struct {
							index int
							resp  *csi.CreateVolumeResponse
							err   error
						}{index, resp, err}
					}(i)
				}

				// Unlock the mutex to force a race
				for _, ap := range accessPointArr {
					driver.lockManager.unlockMutex(ap.AccessPointId)
				}

				go func() {
					wg.Wait()
					close(resultChan)
				}()

				for result := range resultChan {
					if result.err != nil {
						t.Fatalf("CreateVolume failed: %v", result.err)
					}

					if result.resp.Volume == nil {
						t.Fatal("Volume is nil")
					}

					found := false
					for _, ap := range accessPointArr {
						if result.resp.Volume.VolumeId == fmt.Sprintf("%s::%s", ap.FileSystemId, ap.AccessPointId) {
							found = true
							break
						}
					}

					if !found {
						t.Fatalf("Volume Id %v was not found in the access point array", result.resp.Volume.VolumeId)
					}
				}

				// Ensure all keys were properly deleted from the lock manager
				keys, _ := driver.lockManager.GetLockCount()
				if keys > 0 {
					t.Fatalf("%d Keys are still in the lockManager", keys)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Using Default GID ranges",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: DefaultGidMin - 1, //use GID that is not in default range
					},
				}
				accessPoints := []*cloud.AccessPoint{accessPoint}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with tags",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr("cluster:efs tag2\\:name2:tag2\\:val2"),
				}

				if driver.tags["cluster"] != "efs" || driver.tags["tag2:name2"] != "tag2:val2" {
					t.Fatalf("Incorrect tags %v", driver.tags)
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				accessPoints := []*cloud.AccessPoint{accessPoint}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: enableTagging=true keeps the default cluster tag",
			testFunc: func(t *testing.T) {
				// GIVEN a StorageClass with enableTagging=true and no operator --tags
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						Uid:              "1000",
						Gid:              "1001",
						"enableTagging":  "true",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				// THEN the access point is still stamped with the default cluster tag
				// (customers key IAM condition keys on it, so it must stay present)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointsOptions *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointsOptions.Tags[DefaultTagKey] != DefaultTagValue {
							t.Fatalf("Expected default tag %q=%q to be present, got tags: %v", DefaultTagKey, DefaultTagValue, accessPointsOptions.Tags)
						}
					})

				// WHEN a volume is provisioned
				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}
				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}
				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: enableTagging=false skips all access point tagging",
			testFunc: func(t *testing.T) {
				// GIVEN a StorageClass with enableTagging=false and no operator --tags
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						Uid:              "1000",
						Gid:              "1001",
						"enableTagging":  "false",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				// THEN the access point is created with no tags at all, so the driver
				// issues no Tagris tagging write (this is the EFS-82385 relief path)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointsOptions *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if len(accessPointsOptions.Tags) != 0 {
							t.Fatalf("Expected no tags when enableTagging=false, got: %v", accessPointsOptions.Tags)
						}
					})

				// WHEN a volume is provisioned
				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}
				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}
				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: enableTagging=false with operator --tags returns InvalidArgument",
			testFunc: func(t *testing.T) {
				// GIVEN enableTagging=false but the operator also configured --tags
				// (a contradiction: "don't tag" vs "tag with these")
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr("cluster:efs"),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						Uid:              "1000",
						Gid:              "1001",
						"enableTagging":  "false",
					},
				}

				ctx := context.Background()

				// WHEN a volume is provisioned
				_, err := driver.CreateVolume(ctx, req)

				// THEN it fails loud with InvalidArgument and never creates the AP
				// (no CreateAccessPoint expectation is set on the mock)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("Did not throw InvalidArgument error, instead threw %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: invalid enableTagging value returns InvalidArgument",
			testFunc: func(t *testing.T) {
				// GIVEN a StorageClass with a non-boolean enableTagging value
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						Uid:              "1000",
						Gid:              "1001",
						"enableTagging":  "notabool",
					},
				}

				ctx := context.Background()

				// WHEN a volume is provisioned
				_, err := driver.CreateVolume(ctx, req)

				// THEN it fails with InvalidArgument and never creates the AP
				// (no CreateAccessPoint expectation is set on the mock)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("Did not throw InvalidArgument error, instead threw %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with invalid tags",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr("cluster-efs:value1:value2"),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				accessPoints := []*cloud.AccessPoint{accessPoint}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: reuseAccessPointName is true",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}
				pvcNameVal := "test-pvc"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						GidMin:              "1000",
						GidMax:              "2000",
						DirectoryPerms:      "777",
						AzName:              "us-east-1a",
						ReuseAccessPointKey: "true",
						PvcNameKey:          pvcNameVal,
					},
				}

				ctx := context.Background()

				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Eq(ctx), gomock.Any(), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: reuseAccessPoint is true but PVC name is empty",
			testFunc: func(t *testing.T) {
				// When the external-provisioner runs without --extra-create-metadata
				// the PVC name is not passed to the driver. Hashing an empty name
				// would collapse every reuse-enabled volume onto the sha256("")
				// token and a single shared access point, so the driver must reject
				// the request instead of silently colliding.
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						GidMin:              "1000",
						GidMax:              "2000",
						DirectoryPerms:      "777",
						AzName:              "us-east-1a",
						ReuseAccessPointKey: "true",
						// PvcNameKey intentionally omitted (empty PVC name).
					},
				}

				ctx := context.Background()

				// No access point lookup or creation should occur; the driver must
				// fail fast before touching the cloud.
				_, err := driver.CreateVolume(ctx, req)

				if err == nil {
					t.Fatal("CreateVolume succeeded but expected an error for empty PVC name")
				}

				st, ok := status.FromError(err)
				if !ok || st.Code() != codes.InvalidArgument {
					t.Fatalf("Expected InvalidArgument error, got: %v", err)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: reuseAccessPoint precheck rejects existing access point that violates requested StorageClass basePath and UID/GID",
			testFunc: func(t *testing.T) {
				// reuseAccessPoint precheck must validate the existing access
				// point against the requested StorageClass constraints instead
				// of binding to it unconditionally. A requester who can choose
				// the PVC name (which derives the reuse client token) must not
				// be able to bind to an access point rooted under a different
				// base path or with a different POSIX identity.
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}
				pvcNameVal := "shared-claim"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						BasePath:            "/tenant-a",
						Uid:                 "1000",
						Gid:                 "1000",
						DirectoryPerms:      "777",
						ReuseAccessPointKey: "true",
						PvcNameKey:          pvcNameVal,
					},
				}

				ctx := context.Background()

				// Existing access point belonging to a different tenant: rooted
				// under /tenant-b and owned by uid/gid 2000.
				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/tenant-b/shared-claim",
					PosixUser: &cloud.PosixUser{
						Gid: 2000,
						Uid: 2000,
					},
				}
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Eq(ctx), gomock.Any(), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume should have rejected the mismatched existing access point")
				}
				if status.Code(err) != codes.AlreadyExists {
					t.Fatalf("Expected error code %v, got %v (err: %v)", codes.AlreadyExists, status.Code(err), err)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: reuseAccessPoint precheck rejects existing access point whose root only shares a string prefix with basePath",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}
				pvcNameVal := "shared-claim"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						BasePath:            "/dir-1",
						Uid:                 "1000",
						Gid:                 "1000",
						DirectoryPerms:      "777",
						ReuseAccessPointKey: "true",
						PvcNameKey:          pvcNameVal,
					},
				}

				ctx := context.Background()

				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/dir-10/dependent-dir",
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Eq(ctx), gomock.Any(), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume should have rejected the prefix-only base path match")
				}
				if status.Code(err) != codes.AlreadyExists {
					t.Fatalf("Expected error code %v, got %v (err: %v)", codes.AlreadyExists, status.Code(err), err)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: reuseAccessPoint precheck accepts existing access point rooted under the requested basePath component",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}
				pvcNameVal := "shared-claim"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						BasePath:            "/dir-1",
						Uid:                 "1000",
						Gid:                 "1000",
						DirectoryPerms:      "777",
						ReuseAccessPointKey: "true",
						PvcNameKey:          pvcNameVal,
					},
				}

				ctx := context.Background()

				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/dir-1/shared-claim",
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Eq(ctx), gomock.Any(), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				res, err := driver.CreateVolume(ctx, req)
				if err != nil {
					t.Fatalf("CreateVolume failed for a valid reused access point: %v", err)
				}
				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}
				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: reuseAccessPointName is true with existing access point not found",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}
				pvcNameVal := "test-pvc"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						GidMin:              "1000",
						GidMax:              "2000",
						DirectoryPerms:      "777",
						AzName:              "us-east-1a",
						ReuseAccessPointKey: "true",
						PvcNameKey:          pvcNameVal,
					},
				}

				ctx := context.Background()

				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Eq(ctx), gomock.Any(), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)
				// When createVolume can't find existing access point name, it should create a new one
				accessPoints := []*cloud.AccessPoint{accessPoint}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Race with reuseAccessPointName is true",
			testFunc: func(t *testing.T) {
				const numGoRoutines = 100
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}
				pvcNameVal := "test-pvc"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						GidMin:              "1000",
						GidMax:              "2000",
						DirectoryPerms:      "777",
						AzName:              "us-east-1a",
						ReuseAccessPointKey: "true",
						PvcNameKey:          pvcNameVal,
					},
				}

				ctx := context.Background()

				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Eq(ctx), gomock.Any(), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).Times(numGoRoutines)

				// Lock the volume mutex to hold threads until they are all scheduled
				driver.lockManager.lockMutex(apId)

				var wg sync.WaitGroup
				resultChan := make(chan struct {
					index int
					resp  *csi.CreateVolumeResponse
					err   error
				}, numGoRoutines)

				for i := 0; i < numGoRoutines; i++ {
					wg.Add(1)
					go func(index int) {
						defer wg.Done()
						resp, err := driver.CreateVolume(ctx, req)
						resultChan <- struct {
							index int
							resp  *csi.CreateVolumeResponse
							err   error
						}{index, resp, err}
					}(i)
				}

				// Unlock the mutex to force a race
				driver.lockManager.unlockMutex(apId)

				go func() {
					wg.Wait()
					close(resultChan)
				}()

				for result := range resultChan {
					if result.err != nil {
						t.Fatalf("CreateVolume failed: %v", result.err)
					}

					if result.resp.Volume == nil {
						t.Fatal("Volume is nil")
					}

					if result.resp.Volume.VolumeId != volumeId {
						t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, result.resp.Volume.VolumeId)
					}
				}

				// Ensure all keys were properly deleted from the lock manager
				keys, _ := driver.lockManager.GetLockCount()
				if keys > 0 {
					t.Fatalf("%d Keys are still in the lockManager", keys)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: create volume mutex timeout",
			testFunc: func(t *testing.T) {
				const timeout = 3 * time.Second
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}
				pvcNameVal := "test-pvc"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						GidMin:              "1000",
						GidMax:              "2000",
						DirectoryPerms:      "777",
						AzName:              "us-east-1a",
						ReuseAccessPointKey: "true",
						PvcNameKey:          pvcNameVal,
					},
				}

				ctx := context.Background()

				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Eq(ctx), gomock.Any(), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).Times(1)

				// Lock the volume mutex to hold threads to force a timeout
				driver.lockManager.lockMutex(apId)

				start := time.Now()
				resp, err := driver.CreateVolume(ctx, req)
				elapsed := time.Since(start)

				// Check that it waited for at least the timeout duration
				if elapsed < timeout {
					t.Errorf("lockMutex returned before timeout. Expected to wait %v, but waited %v", timeout, elapsed)
				}

				// Check that it didn't wait too much longer than the timeout
				// We'll allow a 100ms buffer for system scheduling variations
				if elapsed > timeout+100*time.Millisecond {
					t.Errorf("lockMutex waited too long. Expected to wait %v, but waited %v", timeout, elapsed)
				}

				if err == nil {
					t.Fatalf("CreateVolume should have failed")
				}

				if resp != nil {
					t.Fatal("Response should have been nil")
				}

				driver.lockManager.unlockMutex(apId)

				// Ensure all keys were properly deleted from the lock manager even with a timeout
				keys, _ := driver.lockManager.GetLockCount()
				if keys > 0 {
					t.Fatalf("%d Keys are still in the lockManager", keys)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with a valid directory structure set",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				pvName := "foo"
				pvcName := "bar"
				directoryCreated := fmt.Sprintf("/%s/%s", pvName, pvcName)

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
						SubPathPattern:   "${.PV.name}/${.PVC.name}",
						PvName:           pvName,
						PvcName:          pvcName,
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if !verifyPathWhenUUIDIncluded(accessPointOpts.DirectoryPath, directoryCreated) {
							t.Fatalf("Root directory mismatch. Expected: %v (with UID appended), actual: %v",
								directoryCreated,
								accessPointOpts.DirectoryPath)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with a valid directory structure set, using a single element",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				pvcName := "foo"
				directoryCreated := fmt.Sprintf("/%s", pvcName)

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
						SubPathPattern:   "${.PVC.name}",
						PvcName:          pvcName,
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if !verifyPathWhenUUIDIncluded(accessPointOpts.DirectoryPath, directoryCreated) {
							t.Fatalf("Root directory mismatch. Expected: %v (with UID appended), actual: %v",
								directoryCreated,
								accessPointOpts.DirectoryPath)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with a valid directory structure set, and a basePath",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				pvcName := "foo"
				basePath := "bash"
				directoryCreated := fmt.Sprintf("/%s/%s", basePath, pvcName)

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:      "efs-ap",
						FsId:                  fsId,
						GidMin:                "1000",
						GidMax:                "2000",
						DirectoryPerms:        "777",
						SubPathPattern:        "${.PVC.name}",
						BasePath:              basePath,
						EnsureUniqueDirectory: "true",
						PvcName:               pvcName,
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if !verifyPathWhenUUIDIncluded(accessPointOpts.DirectoryPath, directoryCreated) {
							t.Fatalf("Root directory mismatch. Expected: %v (with UID appended), actual: %v",
								directoryCreated,
								accessPointOpts.DirectoryPath)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with a valid directory structure set, and a basePath, and uniqueness guarantees turned off",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				pvcName := "foo"
				basePath := "bash"
				directoryCreated := fmt.Sprintf("/%s/%s", basePath, pvcName)

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:      "efs-ap",
						FsId:                  fsId,
						GidMin:                "1000",
						GidMax:                "2000",
						DirectoryPerms:        "777",
						SubPathPattern:        "${.PVC.name}",
						BasePath:              basePath,
						EnsureUniqueDirectory: "false",
						PvcName:               pvcName,
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointOpts.DirectoryPath != directoryCreated {
							t.Fatalf("Root directory mismatch. Expected: %v, actual: %v",
								directoryCreated,
								accessPointOpts.DirectoryPath)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with a valid directory structure set, but ensuring uniqueness is set incorrectly, so default of true is used." +
				"",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				pvcName := "foo"
				directoryCreated := fmt.Sprintf("/%s", pvcName)

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:      "efs-ap",
						FsId:                  fsId,
						GidMin:                "1000",
						GidMax:                "2000",
						DirectoryPerms:        "777",
						SubPathPattern:        "${.PVC.name}",
						EnsureUniqueDirectory: "banana",
						PvcName:               pvcName,
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if !verifyPathWhenUUIDIncluded(accessPointOpts.DirectoryPath, directoryCreated) {
							t.Fatalf("Root directory mismatch. Expected: %v (with UID appended), actual: %v",
								directoryCreated,
								accessPointOpts.DirectoryPath)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with an empty subPath Pattern, no basePath and uniqueness guarantees turned off",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:      "efs-ap",
						FsId:                  fsId,
						GidMin:                "1000",
						GidMax:                "2000",
						DirectoryPerms:        "777",
						SubPathPattern:        "",
						EnsureUniqueDirectory: "false",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointOpts.DirectoryPath != "/" {
							t.Fatalf("Root directory mismatch. Expected: %v, actual: %v",
								"/",
								accessPointOpts.DirectoryPath)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with an empty subPath Pattern, and basePath set to /",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:      "efs-ap",
						FsId:                  fsId,
						GidMin:                "1000",
						GidMax:                "2000",
						DirectoryPerms:        "777",
						SubPathPattern:        "",
						BasePath:              "/",
						EnsureUniqueDirectory: "false",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointOpts.DirectoryPath != "/" {
							t.Fatalf("Root directory mismatch. Expected: %v, actual: %v",
								"/",
								accessPointOpts.DirectoryPath)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with a valid directory structure set, using repeated elements (uses PVC Name in subpath pattern multiple times)",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				pvcName := "foo"
				directoryCreated := fmt.Sprintf("/%s/%s", pvcName, pvcName)

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
						SubPathPattern:   "${.PVC.name}/${.PVC.name}",
						PvcName:          pvcName,
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointOpts *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if !verifyPathWhenUUIDIncluded(accessPointOpts.DirectoryPath, directoryCreated) {
							t.Fatalf("Root directory mismatch. Expected: %v (with UID appended), actual: %v",
								directoryCreated,
								accessPointOpts.DirectoryPath)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Volume name missing",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Capacity Range missing",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Volume capability Missing",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Volume capability Not Supported",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						{
							AccessType: &csi.VolumeCapability_Mount{
								Mount: &csi.VolumeCapability_MountVolume{},
							},
							AccessMode: &csi.VolumeCapability_AccessMode{
								Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_READER_ONLY,
							},
						},
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Volume fsType not supported",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					tags:         parseTagsFromStr(""),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						{
							AccessType: &csi.VolumeCapability_Mount{
								Mount: &csi.VolumeCapability_MountVolume{
									FsType: "abc",
								},
							},
							AccessMode: &csi.VolumeCapability_AccessMode{
								Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER,
							},
						},
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
						AzName:           "us-east-1a",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: AccessType is block",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						{
							AccessType: &csi.VolumeCapability_Block{
								Block: &csi.VolumeCapability_BlockVolume{},
							},
							AccessMode: &csi.VolumeCapability_AccessMode{
								Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER,
							},
						},
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Provisioning Mode Not Supported",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-fs",
						FsId:             fsId,
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Missing Provisioning Mode parameter",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						FsId:           fsId,
						DirectoryPerms: "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Missing Parameter FsId",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: FsId cannot be blank",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             "     ",
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Uid invalid",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						Uid:              "invalid",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Uid cannot be negative",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						Uid:              "-5",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Gid invalid",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						Gid:              "invalid",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Gid cannot be negative",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						Gid:              "-5",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Gid min cannot be 0",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						GidMin:           "0",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: GidMin must be an integer",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						GidMin:           "test",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: GidMax must be an integer",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						GidMin:           "2000",
						GidMax:           "test",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: GidMax must be greater than GidMin",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						GidMin:           "2000",
						GidMax:           "1000",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: GidMax must be provided with GidMin",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						GidMin:           "2000",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: GidMin must be provided with GidMax",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						GidMax:           "2000",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: File system does not exist with fixed uid/gid",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
						Uid:              "1000",
						Gid:              "1001",
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrNotFound)
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: File system does not exist",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrNotFound)
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: List access points call fails",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, errors.New("ListAccessPoints failed"))
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Create Access Point call fails",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return([]*cloud.AccessPoint{}, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, errors.New("CreateAccessPoint call failed"))
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: CreateAccessPoint Access Denied",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return([]*cloud.AccessPoint{}, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrAccessDenied)
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Run out of GIDs",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "1001",
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				ap1 := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				ap2 := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1001,
						Uid: 1001,
					},
				}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return([]*cloud.AccessPoint{ap1, ap2}, nil).AnyTimes()
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(ap2, nil).AnyTimes()

				var err error
				// All GIDs from available range are taken, CreateVolume should fail.
				_, err = driver.CreateVolume(ctx, req)

				if err == nil {
					t.Fatalf("CreateVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Cannot assume role for x-account",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					tags:         parseTagsFromStr(""),
				}

				secrets := map[string]string{}
				secrets["awsRoleArn"] = "arn:aws:iam::1234567890:role/EFSCrossAccountRole"
				secrets["externalId"] = "external-id"
				secrets["crossaccount"] = "true"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						DirectoryPerms:   "777",
						AzName:           "us-east-1a",
					},
					Secrets: secrets,
				}

				ctx := context.Background()

				_, err := driver.CreateVolume(ctx, req)

				if err == nil {
					t.Fatalf("CreateVolume did not fail")
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: crossaccount mount option passed in manually",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						{
							AccessType: &csi.VolumeCapability_Mount{
								Mount: &csi.VolumeCapability_MountVolume{
									MountFlags: []string{"crossaccount"},
								},
							},
							AccessMode: &csi.VolumeCapability_AccessMode{
								Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER,
							},
						},
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				expectedErrMsg := "mount option 'crossaccount' cannot be set manually. The CSI driver automatically configures this based on Kubernetes secrets. See: https://github.com/kubernetes-sigs/aws-efs-csi-driver/tree/master/examples/kubernetes/efs/cross_account_mount"
				if !strings.Contains(err.Error(), expectedErrMsg) {
					t.Fatalf("Actual error message '%v' doesn't contain '%v'", err.Error(), expectedErrMsg)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: subPathPattern is specified but uses unsupported attributes",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				subPathPattern := "${.PVC.name}/${foo}"

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						SubPathPattern:   subPathPattern,
					},
				}

				ctx := context.Background()

				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("Did not throw InvalidArgument error, instead threw %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: resulting accessPointDirectory is too over 100 characters",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				subPathPattern := "this-directory-name-is-far-too-long-for-any-practical-purposes-and-only-serves-to-prove-a-point"

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						SubPathPattern:   subPathPattern,
					},
				}

				ctx := context.Background()

				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("Did not throw InvalidArgument error, instead threw %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail:  resulting accessPointDirectory contains over 4 subdirectories",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				subPathPattern := "a/b/c/d/e/f"

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "777",
						SubPathPattern:   subPathPattern,
					},
				}

				ctx := context.Background()

				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)

				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume did not fail")
				}
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("Did not throw InvalidArgument error, instead threw %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Reuse existing access point",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						BasePath:         "/test",
						DirectoryPerms:   "777",
						PvcNameKey:       "test-pvc",
					},
				}

				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/test/directory",
					PosixUser: &cloud.PosixUser{
						Uid: 1000,
						Gid: 1500,
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().ListAccessPoints(gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrAlreadyExists)
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Any(), gomock.Any(), fsId, gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				expectedVolumeId := fsId + "::" + apId
				if res.Volume.VolumeId != expectedVolumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", expectedVolumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Reuse existing access point no leading slash in base path",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						BasePath:         "test",
						DirectoryPerms:   "777",
						PvcNameKey:       "test-pvc",
					},
				}

				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/test/directory",
					PosixUser: &cloud.PosixUser{
						Uid: 1000,
						Gid: 1500,
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().ListAccessPoints(gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrAlreadyExists)
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Any(), gomock.Any(), fsId, gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				expectedVolumeId := fsId + "::" + apId
				if res.Volume.VolumeId != expectedVolumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", expectedVolumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Reuse existing access point with UID and GID specified",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						Gid:              strconv.FormatInt(DefaultGidMin-1, 10),
						Uid:              strconv.FormatInt(DefaultGidMin-1, 10),
						BasePath:         "/test",
						DirectoryPerms:   "777",
						PvcNameKey:       "test-pvc",
					},
				}

				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/test/directory",
					PosixUser: &cloud.PosixUser{
						Uid: DefaultGidMin - 1,
						Gid: DefaultGidMin - 1,
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().CreateAccessPoint(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrAlreadyExists)
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Any(), gomock.Any(), fsId, gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				expectedVolumeId := fsId + "::" + apId
				if res.Volume.VolumeId != expectedVolumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", expectedVolumeId, res.Volume.VolumeId)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Reuse existing access point with GID outside specified range",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						BasePath:         "/test",
						DirectoryPerms:   "777",
						PvcNameKey:       "test-pvc",
					},
				}

				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/test/directory",
					PosixUser: &cloud.PosixUser{
						Uid: 1500,
						Gid: 2500, // Outside the specified range
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().ListAccessPoints(gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrAlreadyExists)
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Any(), gomock.Any(), fsId, gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				_, err := driver.CreateVolume(ctx, req)

				if err == nil {
					t.Fatal("CreateVolume should have failed due to invalid GID")
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Reuse existing access point with UID outside specified range",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						BasePath:         "/test",
						DirectoryPerms:   "777",
						PvcNameKey:       "test-pvc",
					},
				}

				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/test/directory",
					PosixUser: &cloud.PosixUser{
						Uid: 2500, // Outside the specified range
						Gid: 1500,
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().ListAccessPoints(gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrAlreadyExists)
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Any(), gomock.Any(), fsId, gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				_, err := driver.CreateVolume(ctx, req)

				if err == nil {
					t.Fatal("CreateVolume should have failed due to invalid UID")
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Reuse existing access point with GID not matching specified value",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						Gid:              strconv.FormatInt(DefaultGidMin-1, 10),
						Uid:              strconv.FormatInt(DefaultGidMin-1, 10),
						BasePath:         "/test",
						DirectoryPerms:   "777",
						PvcNameKey:       "test-pvc",
					},
				}

				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/test/directory",
					PosixUser: &cloud.PosixUser{
						Uid: DefaultGidMin - 1,
						Gid: DefaultGidMin, // Not matching
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().CreateAccessPoint(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrAlreadyExists)
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Any(), gomock.Any(), fsId, gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				_, err := driver.CreateVolume(ctx, req)

				if err == nil {
					t.Fatal("CreateVolume should have failed due to invalid GID")
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Reuse existing access point with UID not matching specified value",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						Gid:              strconv.FormatInt(DefaultGidMin-1, 10),
						Uid:              strconv.FormatInt(DefaultGidMin-1, 10),
						BasePath:         "/test",
						DirectoryPerms:   "777",
						PvcNameKey:       "test-pvc",
					},
				}

				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/test/directory",
					PosixUser: &cloud.PosixUser{
						Uid: DefaultGidMin, // Not matching
						Gid: DefaultGidMin - 1,
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().CreateAccessPoint(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrAlreadyExists)
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Any(), gomock.Any(), fsId, gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				_, err := driver.CreateVolume(ctx, req)

				if err == nil {
					t.Fatal("CreateVolume should have failed due to invalid GID")
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Reuse existing access point with different basepath from storageclass",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						GidMin:           "1000",
						GidMax:           "2000",
						BasePath:         "/test",
						DirectoryPerms:   "777",
						PvcNameKey:       "test-pvc",
					},
				}

				existingAP := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/wrong/directory",
					PosixUser: &cloud.PosixUser{
						Uid: 1500,
						Gid: 2500, // Outside the specified range
					},
				}

				ctx := context.Background()
				mockCloud.EXPECT().ListAccessPoints(gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrAlreadyExists)
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Any(), gomock.Any(), fsId, gomock.Eq(util.FileSystemTypeEFS)).Return(existingAP, nil)

				_, err := driver.CreateVolume(ctx, req)

				if err == nil {
					t.Fatal("CreateVolume should have failed due to invalid base path")
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Filesystem ID from ConfigMap",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				// Mock Kubernetes client with ConfigMap
				originalClient := cloud.DefaultKubernetesAPIClient
				defer func() { cloud.DefaultKubernetesAPIClient = originalClient }()

				mockK8sClient := createMockClientWithConfigMap("default", "efs-config", map[string]string{
					"fileSystemId": fsId,
				})
				cloud.DefaultKubernetesAPIClient = func() (kubernetes.Interface, error) {
					return mockK8sClient, nil
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:      "efs-ap",
						FileSystemIdConfigRef: "default/efs-config/fileSystemId",
						DirectoryPerms:        "777",
						Uid:                   "1000",
						Gid:                   "1001",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}

				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Filesystem ID from Secret",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				// Mock Kubernetes client with Secret
				originalClient := cloud.DefaultKubernetesAPIClient
				defer func() { cloud.DefaultKubernetesAPIClient = originalClient }()

				mockK8sClient := createMockClientWithSecret("kube-system", "efs-secret", map[string][]byte{
					"fileSystemId": []byte(fsId),
				})
				cloud.DefaultKubernetesAPIClient = func() (kubernetes.Interface, error) {
					return mockK8sClient, nil
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:      "efs-ap",
						FileSystemIdSecretRef: "kube-system/efs-secret/fileSystemId",
						DirectoryPerms:        "777",
						Uid:                   "1000",
						Gid:                   "1001",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}

				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: ConfigMap not found",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				// Mock Kubernetes client with empty clientset (no configmap)
				originalClient := cloud.DefaultKubernetesAPIClient
				defer func() { cloud.DefaultKubernetesAPIClient = originalClient }()

				mockK8sClient := createMockClientWithError("configmap not found")
				cloud.DefaultKubernetesAPIClient = func() (kubernetes.Interface, error) {
					return mockK8sClient, nil
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:      "efs-ap",
						FileSystemIdConfigRef: "default/nonexistent/fileSystemId",
						DirectoryPerms:        "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)

				if err == nil {
					t.Fatal("CreateVolume should have failed due to missing ConfigMap")
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Secret not found",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				// Mock Kubernetes client with empty clientset (no secret)
				originalClient := cloud.DefaultKubernetesAPIClient
				defer func() { cloud.DefaultKubernetesAPIClient = originalClient }()

				mockK8sClient := createMockClientWithError("secret not found")
				cloud.DefaultKubernetesAPIClient = func() (kubernetes.Interface, error) {
					return mockK8sClient, nil
				}

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:      "efs-ap",
						FileSystemIdSecretRef: "kube-system/nonexistent/fileSystemId",
						DirectoryPerms:        "777",
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)

				if err == nil {
					t.Fatal("CreateVolume should have failed due to missing Secret")
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: One Zone EFS with enforceZoneAffinity returns topology",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}
				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						DirectoryPerms:      "700",
						Uid:                 "1000",
						Gid:                 "1000",
						EnforceZoneAffinity: "true",
					},
				}
				ctx := context.Background()
				fileSystem := &cloud.FileSystem{
					FileSystemId:         fsId,
					AvailabilityZoneName: "us-east-1b",
				}
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().DescribeFileSystem(gomock.Eq(ctx), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(fileSystem, nil).Times(1)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				res, err := driver.CreateVolume(ctx, req)
				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}
				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}
				if res.Volume.AccessibleTopology == nil || len(res.Volume.AccessibleTopology) == 0 {
					t.Fatal("AccessibleTopology should be set for One Zone EFS with enforceZoneAffinity=true")
				}
				if len(res.Volume.AccessibleTopology) != 1 {
					t.Fatalf("Expected 1 topology, got %d", len(res.Volume.AccessibleTopology))
				}
				zone := res.Volume.AccessibleTopology[0].Segments["topology.kubernetes.io/zone"]
				if zone != "us-east-1b" {
					t.Fatalf("Expected zone us-east-1b, got %s", zone)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Regional EFS with enforceZoneAffinity returns no topology",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}
				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						DirectoryPerms:      "700",
						Uid:                 "1000",
						Gid:                 "1000",
						EnforceZoneAffinity: "true",
					},
				}
				ctx := context.Background()
				fileSystem := &cloud.FileSystem{
					FileSystemId:         fsId,
					AvailabilityZoneName: "",
				}
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().DescribeFileSystem(gomock.Eq(ctx), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(fileSystem, nil).Times(1)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				res, err := driver.CreateVolume(ctx, req)
				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}
				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}
				if res.Volume.AccessibleTopology != nil && len(res.Volume.AccessibleTopology) > 0 {
					t.Fatalf("AccessibleTopology should be nil/empty for Regional EFS, got %v", res.Volume.AccessibleTopology)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: enforceZoneAffinity not set returns no topology",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}
				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "efs-ap",
						FsId:             fsId,
						DirectoryPerms:   "700",
						Uid:              "1000",
						Gid:              "1000",
					},
				}
				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
				}
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				res, err := driver.CreateVolume(ctx, req)
				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}
				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}
				if res.Volume.AccessibleTopology != nil && len(res.Volume.AccessibleTopology) > 0 {
					t.Fatalf("AccessibleTopology should be nil/empty when enforceZoneAffinity not set, got %v", res.Volume.AccessibleTopology)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: enforceZoneAffinity accepts numeric 1",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}
				req := &csi.CreateVolumeRequest{
					Name:               volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{stdVolCap},
					CapacityRange:      &csi.CapacityRange{RequiredBytes: capacityRange},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						DirectoryPerms:      "700",
						Uid:                 "1000",
						Gid:                 "1000",
						EnforceZoneAffinity: "1",
					},
				}
				ctx := context.Background()
				fileSystem := &cloud.FileSystem{
					FileSystemId:         fsId,
					AvailabilityZoneName: "us-east-1a",
				}
				accessPoint := &cloud.AccessPoint{AccessPointId: apId, FileSystemId: fsId}
				mockCloud.EXPECT().DescribeFileSystem(gomock.Eq(ctx), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(fileSystem, nil).Times(1)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				res, err := driver.CreateVolume(ctx, req)
				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}
				if res.Volume.AccessibleTopology == nil || len(res.Volume.AccessibleTopology) == 0 {
					t.Fatal("AccessibleTopology should be set for enforceZoneAffinity=1")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: enforceZoneAffinity bad input",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}
				req := &csi.CreateVolumeRequest{
					Name:               volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{stdVolCap},
					CapacityRange:      &csi.CapacityRange{RequiredBytes: capacityRange},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						DirectoryPerms:      "700",
						Uid:                 "1000",
						Gid:                 "1000",
						EnforceZoneAffinity: "no",
					},
				}
				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume should have failed with invalid enforceZoneAffinity value")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: S3Files Normal flow with fixed UID/GID",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				s3FilesFsId := "fs-abcd1234"
				s3FilesApId := "fsap-abcd1234"
				s3FilesVolumeId := "s3files:fs-abcd1234::fsap-abcd1234"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "s3files-ap",
						FsId:             s3FilesFsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						Uid:              "1000",
						Gid:              "1001",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: s3FilesApId,
					FileSystemId:  s3FilesFsId,
				}
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Eq(volumeName), gomock.Any(), gomock.Eq(util.FileSystemTypeS3Files)).Return(accessPoint, nil).
					Do(func(ctx context.Context, clientToken string, accessPointsOptions *cloud.AccessPointOptions, fsType util.FileSystemType) {
						if accessPointsOptions.Uid != 1000 {
							t.Fatalf("Uid mismatched. Expected: %v, actual: %v", 1000, accessPointsOptions.Uid)
						}
						if accessPointsOptions.Gid != 1001 {
							t.Fatalf("Gid mismatched. Expected: %v, actual: %v", 1001, accessPointsOptions.Gid)
						}
					})

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != s3FilesVolumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", s3FilesVolumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: S3Files with dynamic GID allocation",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				s3FilesFsId := "fs-abcd1234"
				s3FilesApId := "fsap-abcd1234"
				s3FilesVolumeId := "s3files:fs-abcd1234::fsap-abcd1234"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "s3files-ap",
						FsId:             s3FilesFsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						GidMin:           "1000",
						GidMax:           "2000",
					},
				}

				ctx := context.Background()
				accessPoint := &cloud.AccessPoint{
					AccessPointId: s3FilesApId,
					FileSystemId:  s3FilesFsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
				}
				accessPoints := []*cloud.AccessPoint{accessPoint}
				mockCloud.EXPECT().ListAccessPoints(gomock.Eq(ctx), gomock.Any(), gomock.Eq(util.FileSystemTypeS3Files)).Return(accessPoints, nil)
				mockCloud.EXPECT().CreateAccessPoint(gomock.Eq(ctx), gomock.Any(), gomock.Any(), gomock.Eq(util.FileSystemTypeS3Files)).Return(accessPoint, nil)

				res, err := driver.CreateVolume(ctx, req)

				if err != nil {
					t.Fatalf("CreateVolume failed: %v", err)
				}

				if res.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if res.Volume.VolumeId != s3FilesVolumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", s3FilesVolumeId, res.Volume.VolumeId)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: S3Files with az parameter",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				s3FilesFsId := "fs-abcd1234"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode: "s3files-ap",
						FsId:             s3FilesFsId,
						DirectoryPerms:   "777",
						BasePath:         "test",
						Uid:              "1000",
						Gid:              "1001",
						AzName:           "us-east-1a", // az parameter not supported for S3Files
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume should have failed with az parameter for S3Files")
				}

				// Verify the error message contains the expected text
				expectedErrorMsg := "Parameter az is only supported for EFS file systems, not supported for s3files file systems"
				if !strings.Contains(err.Error(), expectedErrorMsg) {
					t.Fatalf("Expected error message to contain '%s', but got: %v", expectedErrorMsg, err.Error())
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: S3Files with reuseAccessPoint parameter",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				s3FilesFsId := "fs-abcd1234"

				req := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "s3files-ap",
						FsId:                s3FilesFsId,
						DirectoryPerms:      "777",
						BasePath:            "test",
						Uid:                 "1000",
						Gid:                 "1001",
						ReuseAccessPointKey: "true", // reuseAccessPoint parameter not supported for S3Files
					},
				}

				ctx := context.Background()
				_, err := driver.CreateVolume(ctx, req)
				if err == nil {
					t.Fatal("CreateVolume should have failed with reuseAccessPoint parameter for S3Files")
				}

				// Verify the error message contains the expected text
				expectedErrorMsg := "Parameter reuseAccessPoint is only supported for EFS file systems, not supported for s3files file systems"
				if !strings.Contains(err.Error(), expectedErrorMsg) {
					t.Fatalf("Expected error message to contain '%s', but got: %v", expectedErrorMsg, err.Error())
				}
				mockCtl.Finish()
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, tc.testFunc)
	}
}

func TestDeleteVolume(t *testing.T) {
	var (
		apId      = "fsap-abcd1234"
		apId2     = "fsap-abcd1234abc"
		fsId      = "fs-abcd1234"
		endpoint  = "endpoint"
		volumeId  = "efs:fs-abcd1234::fsap-abcd1234"
		volumeId2 = "efs:fs-abcd1234::fsap-abcd1234abc"
	)

	testCases := []struct {
		name     string
		testFunc func(t *testing.T)
	}{
		{
			name: "Success: Normal flow",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil)
				_, err := driver.DeleteVolume(ctx, req)
				if err != nil {
					t.Fatalf("Delete Volume failed: %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			// An ARN volume ID takes the same path as a bare ID; the cleanup mount
			// uses the ARN as the device.
			name: "Success: Volume ID with a file system ARN is deleted like a bare ID",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				// Same Region as the driver, so the driver's own clients are used.
				fsArn := "arn:aws:elasticfilesystem:us-east-1:111122223333:file-system/" + fsId
				req := &csi.DeleteVolumeRequest{
					VolumeId: fsArn + "::" + apId,
				}
				mockCloud.EXPECT().GetMetadata().Return(&mockMetadata{}).AnyTimes()

				accessPoint := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/testDir",
				}
				dirPresent := mocks.NewMockFileInfo("testFile", 0, 0755, time.Now(), true, nil)

				ctx := context.Background()
				mockMounter.EXPECT().MakeDir(gomock.Any()).Return(nil)
				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil)
				mockMounter.EXPECT().Mount(gomock.Eq(fsArn), gomock.Any(), gomock.Eq("efs"), gomock.Any()).Return(nil)
				mockMounter.EXPECT().Stat(gomock.Any()).Return(dirPresent, nil)
				mockMounter.EXPECT().Unmount(gomock.Any()).Return(nil)
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil)

				_, err := driver.DeleteVolume(ctx, req)
				if err != nil {
					t.Fatalf("Delete Volume failed: %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Normal flow with deleteAccessPointRootDir",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				accessPoint := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/testDir",
					CapacityGiB:        0,
				}

				dirPresent := mocks.NewMockFileInfo(
					"testFile",
					0,
					0755,
					time.Now(),
					true,
					nil,
				)

				ctx := context.Background()
				mockMounter.EXPECT().MakeDir(gomock.Any()).Return(nil)
				mockMounter.EXPECT().Mount(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
				mockMounter.EXPECT().Unmount(gomock.Any()).Return(nil)
				mockMounter.EXPECT().Stat(gomock.Any()).Return(dirPresent, nil)
				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil)
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil)
				_, err := driver.DeleteVolume(ctx, req)
				if err != nil {
					t.Fatalf("Delete Volume failed: %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Race Delete with deleteAccessPointRootDir",
			testFunc: func(t *testing.T) {
				const numGoRoutines = 100
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				accessPoint := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/testDir",
					CapacityGiB:        0,
				}

				dirPresent := mocks.NewMockFileInfo(
					"testFile",
					0,
					0755,
					time.Now(),
					true,
					nil,
				)

				ctx := context.Background()
				// Expect the deletion scenario to only happen once
				mockMounter.EXPECT().MakeDir(gomock.Any()).Return(nil).Times(1)
				mockMounter.EXPECT().Mount(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(1)
				mockMounter.EXPECT().Unmount(gomock.Any()).Return(nil).Times(1)
				mockMounter.EXPECT().Stat(gomock.Any()).Return(dirPresent, nil).Times(1)
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil).Times(1)

				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil).Times(numGoRoutines)

				// Expect the first describe call to see the access point, then subsequent calls to see it as deleted
				var describeCallCount int32 = 0
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).
					DoAndReturn(func(ctx, accessPointId, fileSystemId, fsType interface{}) (*cloud.AccessPoint, error) {
						current := atomic.AddInt32(&describeCallCount, 1)
						if current == 1 {
							return accessPoint, nil
						}
						return accessPoint, cloud.ErrNotFound
					}).Times(numGoRoutines)

				// Lock the volume mutex to hold threads until they are all scheduled
				driver.lockManager.lockMutex(apId)

				var wg sync.WaitGroup
				resultChan := make(chan struct {
					index int
					resp  *csi.DeleteVolumeResponse
					err   error
				}, numGoRoutines)

				for i := 0; i < numGoRoutines; i++ {
					wg.Add(1)
					go func(index int) {
						defer wg.Done()
						resp, err := driver.DeleteVolume(ctx, req)
						resultChan <- struct {
							index int
							resp  *csi.DeleteVolumeResponse
							err   error
						}{index, resp, err}
					}(i)
				}

				// Unlock the mutex to force a race
				driver.lockManager.unlockMutex(apId)

				go func() {
					wg.Wait()
					close(resultChan)
				}()

				for result := range resultChan {
					if result.err != nil {
						t.Fatalf("Delete Volume failed on routine %d: %v", result.index, result.err)
					}
				}

				// Ensure all keys were properly deleted from the lock manager
				keys, _ := driver.lockManager.GetLockCount()
				if keys > 0 {
					t.Fatalf("%d Keys are still in the lockManager", keys)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: Race Delete different access points with deleteAccessPointRootDir",
			testFunc: func(t *testing.T) {
				const numGoRoutines = 100
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				req2 := &csi.DeleteVolumeRequest{
					VolumeId: volumeId2,
				}

				accessPoint1 := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/ap1",
					CapacityGiB:        0,
				}

				accessPoint2 := &cloud.AccessPoint{
					AccessPointId:      apId2,
					FileSystemId:       fsId,
					AccessPointRootDir: "/ap2",
					CapacityGiB:        0,
				}

				dirPresent := mocks.NewMockFileInfo(
					"testFile",
					0,
					0755,
					time.Now(),
					true,
					nil,
				)

				ctx := context.Background()
				// Expect the deletion scenario to only happen once per access point
				mockMounter.EXPECT().MakeDir(gomock.Any()).Return(nil).Times(2)
				mockMounter.EXPECT().Mount(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(2)
				mockMounter.EXPECT().Unmount(gomock.Any()).Return(nil).Times(2)
				mockMounter.EXPECT().Stat(gomock.Any()).Return(dirPresent, nil).Times(2)
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil).Times(1)
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId2), gomock.Eq(util.FileSystemTypeEFS)).Return(nil).Times(1)

				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil).Times(2 * numGoRoutines)

				// Expect the first describe call to see the access point, then subsequent calls to see it as deleted
				describeCallCountAp1 := 0
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).
					DoAndReturn(func(ctx, accessPointId, fileSystemId, fsType interface{}) (*cloud.AccessPoint, error) {
						describeCallCountAp1++
						if describeCallCountAp1 == 1 {
							return accessPoint1, nil
						}
						return accessPoint1, cloud.ErrNotFound
					}).Times(numGoRoutines)

				describeCallCountAp2 := 0
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId2), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).
					DoAndReturn(func(ctx, accessPointId, fileSystemId, fsType interface{}) (*cloud.AccessPoint, error) {
						describeCallCountAp2++
						if describeCallCountAp2 == 1 {
							return accessPoint2, nil
						}
						return accessPoint2, cloud.ErrNotFound
					}).Times(numGoRoutines)

				// Lock the volume mutex to hold threads until they are all scheduled
				driver.lockManager.lockMutex(apId)
				driver.lockManager.lockMutex(apId2)

				var wg sync.WaitGroup
				resultChan := make(chan struct {
					index int
					resp  *csi.DeleteVolumeResponse
					err   error
				}, numGoRoutines)

				// Add apId1 threads
				for i := 0; i < numGoRoutines; i++ {
					wg.Add(1)
					go func(index int) {
						defer wg.Done()
						resp, err := driver.DeleteVolume(ctx, req)
						resultChan <- struct {
							index int
							resp  *csi.DeleteVolumeResponse
							err   error
						}{index, resp, err}
					}(i)
				}

				// Add apId2 threads
				for i := 0; i < numGoRoutines; i++ {
					wg.Add(1)
					go func(index int) {
						defer wg.Done()
						resp, err := driver.DeleteVolume(ctx, req2)
						resultChan <- struct {
							index int
							resp  *csi.DeleteVolumeResponse
							err   error
						}{index, resp, err}
					}(i)
				}

				// Unlock the mutex to force a race
				driver.lockManager.unlockMutex(apId)
				driver.lockManager.unlockMutex(apId2)

				go func() {
					wg.Wait()
					close(resultChan)
				}()

				for result := range resultChan {
					if result.err != nil {
						t.Fatalf("Delete Volume failed on routine %d: %v", result.index, result.err)
					}
				}

				// Ensure all keys were properly deleted from the lock manager
				keys, _ := driver.lockManager.GetLockCount()
				if keys > 0 {
					t.Fatalf("%d Keys are still in the lockManager", keys)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Delete volume mutex timeout",
			testFunc: func(t *testing.T) {
				const timeout = 3 * time.Second
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()

				// Lock the volume mutex to hold thread and force it to timeout
				driver.lockManager.lockMutex(apId)

				start := time.Now()
				resp, err := driver.DeleteVolume(ctx, req)
				elapsed := time.Since(start)

				// Check that it waited for at least the timeout duration
				if elapsed < timeout {
					t.Errorf("lockMutex returned before timeout. Expected to wait %v, but waited %v", timeout, elapsed)
				}

				// Check that it didn't wait too much longer than the timeout
				// We'll allow a 100ms buffer for system scheduling variations
				if elapsed > timeout+100*time.Millisecond {
					t.Errorf("lockMutex waited too long. Expected to wait %v, but waited %v", timeout, elapsed)
				}

				if resp != nil {
					t.Errorf("Expected resp to be nil, but got %v", resp)
				}

				if err == nil {
					t.Errorf("Expected err to not be nil, but got %v", err)
				}

				driver.lockManager.unlockMutex(apId)

				// Ensure all keys were properly deleted from the lock manager even with a timeout
				keys, _ := driver.lockManager.GetLockCount()
				if keys > 0 {
					t.Fatalf("%d Keys are still in the lockManager", keys)
				}

				mockCtl.Finish()
			},
		},
		{
			name: "Success: DescribeAccessPoint Access Point Does not exist",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()
				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil)
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrNotFound)
				_, err := driver.DeleteVolume(ctx, req)
				if err != nil {
					t.Fatalf("Delete Volume failed: %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: DescribeAccessPoint Access Denied",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()
				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil)
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, cloud.ErrAccessDenied)
				_, err := driver.DeleteVolume(ctx, req)
				if err == nil {
					t.Fatalf("DeleteVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: DescribeAccessPoint failed",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()
				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil)
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil, errors.New("Describe Access Point failed"))
				_, err := driver.DeleteVolume(ctx, req)
				if err == nil {
					t.Fatalf("DeleteVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Fail to make directory for access point mount",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				accessPoint := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "",
					CapacityGiB:        0,
				}

				ctx := context.Background()
				mockMounter.EXPECT().MakeDir(gomock.Any()).Return(errors.New("Failed to makeDir"))
				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil)
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				_, err := driver.DeleteVolume(ctx, req)
				if err == nil {
					t.Fatal("DeleteVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Fail to mount file system on directory for access point root directory removal",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				accessPoint := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "",
					CapacityGiB:        0,
				}

				ctx := context.Background()
				mockMounter.EXPECT().MakeDir(gomock.Any()).Return(nil)
				mockMounter.EXPECT().Mount(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("Failed to mount"))
				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil).Times(2)
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				_, err := driver.DeleteVolume(ctx, req)
				if err == nil {
					t.Fatal("DeleteVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Fail to unmount file system after access point root directory removal",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					deleteAccessPointRootDir: true,
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				accessPoint := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "",
					CapacityGiB:        0,
				}

				dirPresent := mocks.NewMockFileInfo(
					"test",
					0,
					0755,
					time.Now(),
					true,
					nil,
				)

				ctx := context.Background()
				mockMounter.EXPECT().MakeDir(gomock.Any()).Return(nil)
				mockMounter.EXPECT().Mount(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
				mockMounter.EXPECT().Unmount(gomock.Any()).Return(errors.New("Failed to unmount"))
				mockMounter.EXPECT().Stat(gomock.Any()).Return(dirPresent, nil).Times(1)
				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil).Times(2)
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				_, err := driver.DeleteVolume(ctx, req)
				if err == nil {
					t.Fatal("DeleteVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Access Point already deleted",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(cloud.ErrNotFound)
				_, err := driver.DeleteVolume(ctx, req)
				if err != nil {
					t.Fatalf("Delete Volume failed: %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: DeleteAccessPoint access denied",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(cloud.ErrAccessDenied)
				_, err := driver.DeleteVolume(ctx, req)
				if err == nil {
					t.Fatal("DeleteVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: DeleteVolume fails",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(errors.New("Delete Volume failed"))
				_, err := driver.DeleteVolume(ctx, req)
				if err == nil {
					t.Fatal("DeleteVolume did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Access Point is missing in volume Id",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
				}

				req := &csi.DeleteVolumeRequest{
					VolumeId: "fs-abcd1234",
				}

				ctx := context.Background()
				_, err := driver.DeleteVolume(ctx, req)
				if err != nil {
					t.Fatalf("DeleteVolume failed: %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			// Cross-account cleanup mount without crossaccount DNS: the mount target IP is
			// selected with the controller's AZ ID. In the EFS account us-east-1a is use1-az1,
			// but the controller's us-east-1a is use1-az2, so the mount target in us-east-1b
			// (use1-az2) must be used.
			name: "Success: x-account deleteAccessPointRootDir selects mount target by controller AZ ID",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockRoleCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					tags:                     parseTagsFromStr(""),
					deleteAccessPointRootDir: true,
					newCloud: func(roleArn, externalId, region string, adaptiveRetryMode bool) (cloud.Cloud, error) {
						return mockRoleCloud, nil
					},
				}

				secrets := map[string]string{}
				secrets["awsRoleArn"] = "arn:aws:iam::1234567890:role/EFSCrossAccountRole"

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
					Secrets:  secrets,
				}

				accessPoint := &cloud.AccessPoint{
					AccessPointId:      apId,
					FileSystemId:       fsId,
					AccessPointRootDir: "/testDir",
					CapacityGiB:        0,
				}
				mountTargets := []*cloud.MountTarget{
					{AZName: "us-east-1a", AZId: "use1-az1", IPAddress: "10.0.1.10"},
					{AZName: "us-east-1b", AZId: "use1-az2", IPAddress: "10.0.2.10"},
				}
				expectedMountOptions := []string{"tls", "iam", "mounttargetip=10.0.2.10"}

				ctx := context.Background()
				mockCloud.EXPECT().GetMetadata().Return(&mockMetadata{availabilityZone: "us-east-1a", availabilityZoneId: "use1-az2"}).AnyTimes()
				mockRoleCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				mockRoleCloud.EXPECT().DescribeAvailableMountTargets(gomock.Eq(ctx), gomock.Eq(fsId)).Return(mountTargets, nil)
				mockRoleCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil)
				mockMounter.EXPECT().MakeDir(gomock.Any()).Return(nil)
				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil)
				mockMounter.EXPECT().Mount(gomock.Eq(fsId), gomock.Any(), gomock.Eq("efs"), gomock.Eq(expectedMountOptions)).Return(nil)
				mockMounter.EXPECT().Stat(gomock.Any()).Return(nil, os.ErrNotExist)
				mockMounter.EXPECT().Unmount(gomock.Any()).Return(nil)

				_, err := driver.DeleteVolume(ctx, req)
				if err != nil {
					t.Fatalf("DeleteVolume failed: %v", err)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Cannot assume role for x-account",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint:     endpoint,
					cloud:        mockCloud,
					gidAllocator: NewGidAllocator(),
					lockManager:  NewLockManagerMap(),
					tags:         parseTagsFromStr(""),
				}

				secrets := map[string]string{}
				secrets["awsRoleArn"] = "arn:aws:iam::1234567890:role/EFSCrossAccountRole"
				secrets["externalId"] = "external-id"

				req := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
					Secrets:  secrets,
				}

				ctx := context.Background()

				_, err := driver.DeleteVolume(ctx, req)

				if err == nil {
					t.Fatalf("DeleteVolume did not fail")
				}

				mockCtl.Finish()
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, tc.testFunc)
	}
}

func TestCreateDeleteVolumeRace(t *testing.T) {
	var (
		apId                = "fsap-abcd1234"
		fsId                = "fs-abcd1234"
		endpoint            = "endpoint"
		volumeId            = "fs-abcd1234::fsap-abcd1234"
		volumeName          = "volumeName"
		capacityRange int64 = 5368709120
		stdVolCap           = &csi.VolumeCapability{
			AccessType: &csi.VolumeCapability_Mount{
				Mount: &csi.VolumeCapability_MountVolume{},
			},
			AccessMode: &csi.VolumeCapability_AccessMode{
				Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER,
			},
		}
	)

	testCases := []struct {
		name     string
		testFunc func(t *testing.T)
	}{
		{
			name: "Success: Race Create with reused access point while Deleting with deleteAccessPointRootDir",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					tags:                     parseTagsFromStr(""),
					deleteAccessPointRootDir: true,
				}
				pvcNameVal := "test-pvc"

				createReq := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						GidMin:              "1000",
						GidMax:              "2000",
						DirectoryPerms:      "777",
						AzName:              "us-east-1a",
						ReuseAccessPointKey: "true",
						PvcNameKey:          pvcNameVal,
					},
				}

				deleteReq := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()

				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
					AccessPointRootDir: "/testDir",
					CapacityGiB:        0,
				}

				dirPresent := mocks.NewMockFileInfo(
					"testFile",
					0,
					0755,
					time.Now(),
					true,
					nil,
				)

				// Expected create function calls
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Eq(ctx), gomock.Any(), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)

				// Expected delete function calls
				mockMounter.EXPECT().MakeDir(gomock.Any()).Return(nil).Times(1)
				mockMounter.EXPECT().Mount(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(1)
				mockMounter.EXPECT().Unmount(gomock.Any()).Return(nil).Times(1)
				mockMounter.EXPECT().Stat(gomock.Any()).Return(dirPresent, nil).Times(1)
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil).Times(1)

				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil).Times(1)

				// Lock the volume mutex to hold threads until they are all scheduled
				driver.lockManager.lockMutex(apId)

				var wg sync.WaitGroup
				deleteResultChan := make(chan struct {
					resp *csi.DeleteVolumeResponse
					err  error
				})

				// Schedule delete volume first
				wg.Add(1)
				go func() {
					defer wg.Done()
					resp, err := driver.DeleteVolume(ctx, deleteReq)
					deleteResultChan <- struct {
						resp *csi.DeleteVolumeResponse
						err  error
					}{resp, err}
				}()

				// Let the deletion thread settle on the lock to ensure it goes first
				time.Sleep(100 * time.Millisecond)

				createResultChan := make(chan struct {
					resp *csi.CreateVolumeResponse
					err  error
				})

				// Schedule the volume create second
				wg.Add(1)
				go func() {
					defer wg.Done()
					resp, err := driver.CreateVolume(ctx, createReq)
					createResultChan <- struct {
						resp *csi.CreateVolumeResponse
						err  error
					}{resp, err}
				}()

				// Let the threads settle to force the race
				time.Sleep(100 * time.Millisecond)

				driver.lockManager.unlockMutex(apId)

				go func() {
					wg.Wait()
					close(createResultChan)
					close(deleteResultChan)
				}()

				createResult := <-createResultChan
				if createResult.err != nil {
					t.Fatalf("CreateVolume failed: %v", createResult.err)
				}

				if createResult.resp.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if createResult.resp.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, createResult.resp.Volume.VolumeId)
				}

				deleteResult := <-deleteResultChan
				if deleteResult.err != nil {
					t.Fatalf("Delete Volume failed: %v", deleteResult.err)
				}

				// Ensure all keys were properly deleted from the lock manager
				keys, _ := driver.lockManager.GetLockCount()
				if keys > 0 {
					t.Fatalf("%d Keys are still in the lockManager", keys)
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Race Delete with deleteAccessPointRootDir while creating volume with reused access point",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)
				mockMounter := mocks.NewMockMounter(mockCtl)

				driver := &Driver{
					endpoint:                 endpoint,
					cloud:                    mockCloud,
					mounter:                  mockMounter,
					gidAllocator:             NewGidAllocator(),
					lockManager:              NewLockManagerMap(),
					tags:                     parseTagsFromStr(""),
					deleteAccessPointRootDir: true,
				}
				pvcNameVal := "test-pvc"

				createReq := &csi.CreateVolumeRequest{
					Name: volumeName,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCap,
					},
					CapacityRange: &csi.CapacityRange{
						RequiredBytes: capacityRange,
					},
					Parameters: map[string]string{
						ProvisioningMode:    "efs-ap",
						FsId:                fsId,
						GidMin:              "1000",
						GidMax:              "2000",
						DirectoryPerms:      "777",
						AzName:              "us-east-1a",
						ReuseAccessPointKey: "true",
						PvcNameKey:          pvcNameVal,
					},
				}

				deleteReq := &csi.DeleteVolumeRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()

				accessPoint := &cloud.AccessPoint{
					AccessPointId: apId,
					FileSystemId:  fsId,
					PosixUser: &cloud.PosixUser{
						Gid: 1000,
						Uid: 1000,
					},
					AccessPointRootDir: "/testDir",
					CapacityGiB:        0,
				}

				dirPresent := mocks.NewMockFileInfo(
					"testFile",
					0,
					0755,
					time.Now(),
					true,
					nil,
				)

				// Expected create function calls
				mockCloud.EXPECT().DescribeAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)
				mockCloud.EXPECT().FindAccessPointByClientToken(gomock.Eq(ctx), gomock.Any(), gomock.Eq(fsId), gomock.Eq(util.FileSystemTypeEFS)).Return(accessPoint, nil)

				// Expected delete function calls
				mockMounter.EXPECT().MakeDir(gomock.Any()).Return(nil).Times(1)
				mockMounter.EXPECT().Mount(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(1)
				mockMounter.EXPECT().Unmount(gomock.Any()).Return(nil).Times(1)
				mockMounter.EXPECT().Stat(gomock.Any()).Return(dirPresent, nil).Times(1)
				mockMounter.EXPECT().IsLikelyNotMountPoint(gomock.Any()).Return(true, nil).Times(1)
				mockCloud.EXPECT().DeleteAccessPoint(gomock.Eq(ctx), gomock.Eq(apId), gomock.Eq(util.FileSystemTypeEFS)).Return(nil).Times(1)

				// Lock the volume mutex to hold threads until they are all scheduled
				driver.lockManager.lockMutex(apId)

				var wg sync.WaitGroup
				createResultChan := make(chan struct {
					resp *csi.CreateVolumeResponse
					err  error
				})

				// Schedule the volume create first
				wg.Add(1)
				go func() {
					defer wg.Done()
					resp, err := driver.CreateVolume(ctx, createReq)
					createResultChan <- struct {
						resp *csi.CreateVolumeResponse
						err  error
					}{resp, err}
				}()

				// Let the creation thread settle on the lock to ensure it goes first
				time.Sleep(100 * time.Millisecond)

				// Schedule the delete volume function
				deleteResultChan := make(chan struct {
					resp *csi.DeleteVolumeResponse
					err  error
				})

				wg.Add(1)
				go func() {
					defer wg.Done()
					resp, err := driver.DeleteVolume(ctx, deleteReq)
					deleteResultChan <- struct {
						resp *csi.DeleteVolumeResponse
						err  error
					}{resp, err}
				}()

				// Let the threads settle to force the race
				time.Sleep(100 * time.Millisecond)

				driver.lockManager.unlockMutex(apId)

				go func() {
					wg.Wait()
					close(createResultChan)
					close(deleteResultChan)
				}()

				createResult := <-createResultChan
				if createResult.err != nil {
					t.Fatalf("CreateVolume failed: %v", createResult.err)
				}

				if createResult.resp.Volume == nil {
					t.Fatal("Volume is nil")
				}

				if createResult.resp.Volume.VolumeId != volumeId {
					t.Fatalf("Volume Id mismatched. Expected: %v, Actual: %v", volumeId, createResult.resp.Volume.VolumeId)
				}

				deleteResult := <-deleteResultChan
				if deleteResult.err != nil {
					t.Fatalf("Delete Volume failed: %v", deleteResult.err)
				}

				// Ensure all keys were properly deleted from the lock manager
				keys, _ := driver.lockManager.GetLockCount()
				if keys > 0 {
					t.Fatalf("%d Keys are still in the lockManager", keys)
				}
				mockCtl.Finish()
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, tc.testFunc)
	}
}

func TestValidateVolumeCapabilities(t *testing.T) {
	var (
		endpoint       = "endpoint"
		volumeId       = "fs-abcd1234::fsap-abcd1234"
		stdVolCapValid = &csi.VolumeCapability{
			AccessType: &csi.VolumeCapability_Mount{
				Mount: &csi.VolumeCapability_MountVolume{},
			},
			AccessMode: &csi.VolumeCapability_AccessMode{
				Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER,
			},
		}
		stdVolCapInvalid = &csi.VolumeCapability{
			AccessType: &csi.VolumeCapability_Mount{
				Mount: &csi.VolumeCapability_MountVolume{},
			},
			AccessMode: &csi.VolumeCapability_AccessMode{
				Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY,
			},
		}
	)
	testCases := []struct {
		name     string
		testFunc func(t *testing.T)
	}{
		{
			name: "Success",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint: endpoint,
					cloud:    mockCloud,
				}

				req := &csi.ValidateVolumeCapabilitiesRequest{
					VolumeId: volumeId,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCapValid,
					},
				}

				ctx := context.Background()
				res, err := driver.ValidateVolumeCapabilities(ctx, req)
				if err != nil {
					t.Fatalf("ValidateVolumeCapabilities failed: %v", err)
				}

				if res.Confirmed == nil {
					t.Fatalf("Capability is not supported")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Success: Unsupported volume capability",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint: endpoint,
					cloud:    mockCloud,
				}

				req := &csi.ValidateVolumeCapabilitiesRequest{
					VolumeId: volumeId,
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCapInvalid,
					},
				}

				ctx := context.Background()
				res, err := driver.ValidateVolumeCapabilities(ctx, req)
				if err != nil {
					t.Fatalf("ValidateVolumeCapabilities failed: %v", err)
				}

				if res.Confirmed != nil {
					t.Fatal("ValidateVolumeCapabilities did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Volume Id is missing",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint: endpoint,
					cloud:    mockCloud,
				}

				req := &csi.ValidateVolumeCapabilitiesRequest{
					VolumeCapabilities: []*csi.VolumeCapability{
						stdVolCapValid,
					},
				}

				ctx := context.Background()
				_, err := driver.ValidateVolumeCapabilities(ctx, req)
				if err == nil {
					t.Fatal("ValidateVolumeCapabilities did not fail")
				}
				mockCtl.Finish()
			},
		},
		{
			name: "Fail: Volume Capabilities is missing",
			testFunc: func(t *testing.T) {
				mockCtl := gomock.NewController(t)
				mockCloud := mocks.NewMockCloud(mockCtl)

				driver := &Driver{
					endpoint: endpoint,
					cloud:    mockCloud,
				}

				req := &csi.ValidateVolumeCapabilitiesRequest{
					VolumeId: volumeId,
				}

				ctx := context.Background()
				_, err := driver.ValidateVolumeCapabilities(ctx, req)
				if err == nil {
					t.Fatal("ValidateVolumeCapabilities did not fail")
				}
				mockCtl.Finish()
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, tc.testFunc)
	}
}

func TestControllerGetCapabilities(t *testing.T) {
	var endpoint = "endpoint"
	mockCtl := gomock.NewController(t)
	mockCloud := mocks.NewMockCloud(mockCtl)

	driver := &Driver{
		endpoint: endpoint,
		cloud:    mockCloud,
	}

	ctx := context.Background()
	_, err := driver.ControllerGetCapabilities(ctx, &csi.ControllerGetCapabilitiesRequest{})
	if err != nil {
		t.Fatalf("ControllerGetCapabilities failed: %v", err)
	}
}

func TestTaggingCapabilitites(t *testing.T) {
	testCases := []struct {
		name     string
		testFunc func(t *testing.T)
	}{
		{
			name: "Success: complex split key value colon with backslash",
			testFunc: func(t *testing.T) {
				given := "aa\\:bb cc\\\\dd:ee\\:ff gg\\\\hh"
				expected := []string{"aa:bb cc\\dd", "ee:ff gg\\hh"}
				result := splitToList(given, byte(':'))
				if !reflect.DeepEqual(result, expected) {
					t.Fatalf("Incorrect tags: %v vs. %v", result, expected)
				}
			},
		},
		{
			name: "Success: complex split key only colon with backslash",
			testFunc: func(t *testing.T) {
				given := "aa\\:bb cc\\\\dd\\\\"
				expected := []string{"aa:bb cc\\dd\\"}
				result := splitToList(given, byte(':'))
				if !reflect.DeepEqual(result, expected) {
					t.Fatalf("Incorrect tags: %v vs. %v", result, expected)
				}
			},
		},
		{
			name: "Success: simple split whitespace",
			testFunc: func(t *testing.T) {
				given := "aa:bb cc:dd ee:ff"
				expected := []string{"aa:bb", "cc:dd", "ee:ff"}
				result := splitToList(given, byte(' '))
				if !reflect.DeepEqual(result, expected) {
					t.Fatalf("Incorrect tags: %v vs. %v", result, expected)
				}
			},
		},
		{
			name: "Success: simple single tag",
			testFunc: func(t *testing.T) {
				expected := map[string]string{"happy": "case"}
				result := parseTagsFromStr("happy:case")
				if !reflect.DeepEqual(result, expected) {
					t.Fatalf("Incorrect tags: %v vs. %v", result, expected)
				}
			},
		},
		{
			name: "Success: simple multiple tags",
			testFunc: func(t *testing.T) {
				expected := map[string]string{"firstkey": "firstvalue", "secondkey": "secondvalue"}
				result := parseTagsFromStr("firstkey:firstvalue secondkey:secondvalue")
				if !reflect.DeepEqual(result, expected) {
					t.Fatalf("Incorrect tags: %v vs. %v", result, expected)
				}
			},
		},
		{
			name: "Success: complex key escaping",
			testFunc: func(t *testing.T) {
				expected := map[string]string{"first:key": "first value", "second key": "second:value"}
				result := parseTagsFromStr("first\\:key:first\\ value second\\ key:second\\:value")
				if !reflect.DeepEqual(result, expected) {
					t.Fatalf("Incorrect tags: %v vs. %v", result, expected)
				}
			},
		},
		{
			name: "Success: complex key escaping maintain backslash",
			testFunc: func(t *testing.T) {
				expected := map[string]string{"first:key": "first\\value", "second key": "second:value"}
				result := parseTagsFromStr("first\\:key:first\\\\value second\\ key:second\\:value")
				if !reflect.DeepEqual(result, expected) {
					t.Fatalf("Incorrect tags: %v vs. %v", result, expected)
				}
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.testFunc)
	}
}

// Helper function to create mock client that returns error
func createMockClientWithError(errorMsg string) kubernetes.Interface {
	return fake.NewSimpleClientset()
}

func verifyPathWhenUUIDIncluded(pathToVerify string, expectedPathWithoutUUID string) bool {
	r := regexp.MustCompile("(.*)-([0-9A-fA-F]+-[0-9A-fA-F]+-[0-9A-fA-F]+-[0-9A-fA-F]+-[0-9A-fA-F]+$)")
	matches := r.FindStringSubmatch(pathToVerify)
	doesPathMatchWithUuid := matches[1] == expectedPathWithoutUUID
	_, err := uuid.Parse(matches[2])
	return err == nil && doesPathMatchWithUuid
}

// Helper function to return a random string of a specified length. Useful when generating random apIds
func randStringBytes(n int) string {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = chars[rand.Intn(len(chars))]
	}
	return string(b)
}

func TestSelectMountTargetIP(t *testing.T) {
	tests := []struct {
		name          string
		mountTargets  []*cloud.MountTarget
		preferredAZId string
		preferredAZ   string
		expectedIP    string
	}{
		{
			name:         "empty mount targets",
			mountTargets: []*cloud.MountTarget{},
			preferredAZ:  "us-west-2a",
			expectedIP:   "",
		},
		{
			name: "preferred AZ found",
			mountTargets: []*cloud.MountTarget{
				{AZName: "us-west-2a", IPAddress: "10.0.1.1"},
				{AZName: "us-west-2b", IPAddress: "10.0.2.1"},
				{AZName: "us-west-2c", IPAddress: "10.0.3.1"},
			},
			preferredAZ: "us-west-2b",
			expectedIP:  "10.0.2.1",
		},
		{
			name: "preferred AZ not found falls back to random",
			mountTargets: []*cloud.MountTarget{
				{AZName: "us-west-2a", IPAddress: "10.0.1.1"},
				{AZName: "us-west-2c", IPAddress: "10.0.3.1"},
			},
			preferredAZ: "us-west-2b",
			expectedIP:  "10.0.1.1",
		},
		{
			name: "single mount target matches",
			mountTargets: []*cloud.MountTarget{
				{AZName: "us-west-2a", IPAddress: "10.0.1.1"},
			},
			preferredAZ: "us-west-2a",
			expectedIP:  "10.0.1.1",
		},
		{
			name: "single mount target does not match",
			mountTargets: []*cloud.MountTarget{
				{AZName: "us-west-2a", IPAddress: "10.0.1.1"},
			},
			preferredAZ: "us-west-2c",
			expectedIP:  "10.0.1.1",
		},
		{
			// Cross-account: the controller's AZ name points to a different physical AZ
			// in the EFS account. The AZ ID match must win over the AZ name match.
			name: "preferred AZ ID wins over AZ name",
			mountTargets: []*cloud.MountTarget{
				{AZName: "eu-west-1a", AZId: "euw1-az3", IPAddress: "10.50.1.99"},
				{AZName: "eu-west-1b", AZId: "euw1-az1", IPAddress: "10.50.2.128"},
				{AZName: "eu-west-1c", AZId: "euw1-az2", IPAddress: "10.50.3.74"},
			},
			preferredAZId: "euw1-az2",
			preferredAZ:   "eu-west-1a",
			expectedIP:    "10.50.3.74",
		},
		{
			name: "preferred AZ ID not found falls back to AZ name",
			mountTargets: []*cloud.MountTarget{
				{AZName: "us-west-2a", AZId: "usw2-az1", IPAddress: "10.0.1.1"},
				{AZName: "us-west-2b", AZId: "usw2-az2", IPAddress: "10.0.2.1"},
			},
			preferredAZId: "usw2-az9",
			preferredAZ:   "us-west-2b",
			expectedIP:    "10.0.2.1",
		},
		{
			name: "neither AZ ID nor AZ name found falls back to first",
			mountTargets: []*cloud.MountTarget{
				{AZName: "us-west-2a", AZId: "usw2-az1", IPAddress: "10.0.1.1"},
				{AZName: "us-west-2b", AZId: "usw2-az2", IPAddress: "10.0.2.1"},
			},
			preferredAZId: "usw2-az9",
			preferredAZ:   "us-west-2d",
			expectedIP:    "10.0.1.1",
		},
		{
			name: "empty preferred AZ ID does not match mount targets without AZ ID",
			mountTargets: []*cloud.MountTarget{
				{AZName: "us-west-2a", IPAddress: "10.0.1.1"},
				{AZName: "us-west-2b", IPAddress: "10.0.2.1"},
			},
			preferredAZId: "",
			preferredAZ:   "us-west-2b",
			expectedIP:    "10.0.2.1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := selectMountTargetIP(tc.mountTargets, tc.preferredAZId, tc.preferredAZ)
			if result != tc.expectedIP {
				t.Errorf("selectMountTargetIP() = %q, want %q", result, tc.expectedIP)
			}
		})
	}
}

func TestBuildMountTargetIPMap(t *testing.T) {
	testFsId := "fs-abcd1234"
	tests := []struct {
		name         string
		mountTargets []*cloud.MountTarget
		describeErr  error
		expectErr    bool
		expectedMap  map[string]string
	}{
		{
			name: "success: multiple mount targets keyed by AZ ID and AZ name",
			mountTargets: []*cloud.MountTarget{
				{AZName: "us-west-2a", AZId: "usw2-az1", IPAddress: "10.0.1.1"},
				{AZName: "us-west-2b", AZId: "usw2-az2", IPAddress: "10.0.2.1"},
			},
			expectedMap: map[string]string{
				"usw2-az1": "10.0.1.1", "us-west-2a": "10.0.1.1",
				"usw2-az2": "10.0.2.1", "us-west-2b": "10.0.2.1",
			},
		},
		{
			name: "success: single mount target",
			mountTargets: []*cloud.MountTarget{
				{AZName: "us-west-2a", AZId: "usw2-az1", IPAddress: "10.0.1.1"},
			},
			expectedMap: map[string]string{"usw2-az1": "10.0.1.1", "us-west-2a": "10.0.1.1"},
		},
		{
			name: "success: AZ names map to different AZ IDs (cross-account), keys are AZ IDs and AZ names",
			mountTargets: []*cloud.MountTarget{
				{AZName: "eu-west-1a", AZId: "euw1-az3", IPAddress: "10.50.1.99"},
				{AZName: "eu-west-1b", AZId: "euw1-az1", IPAddress: "10.50.2.128"},
				{AZName: "eu-west-1c", AZId: "euw1-az2", IPAddress: "10.50.3.74"},
			},
			expectedMap: map[string]string{
				"euw1-az3": "10.50.1.99", "eu-west-1a": "10.50.1.99",
				"euw1-az1": "10.50.2.128", "eu-west-1b": "10.50.2.128",
				"euw1-az2": "10.50.3.74", "eu-west-1c": "10.50.3.74",
			},
		},
		{
			name: "success: empty AZ ID or AZ name is not written as a key",
			mountTargets: []*cloud.MountTarget{
				{AZName: "us-west-2a", AZId: "", IPAddress: "10.0.1.1"},
				{AZName: "", AZId: "usw2-az2", IPAddress: "10.0.2.1"},
			},
			expectedMap: map[string]string{"us-west-2a": "10.0.1.1", "usw2-az2": "10.0.2.1"},
		},
		{
			name:        "failure: DescribeAvailableMountTargets returns error",
			describeErr: fmt.Errorf("access denied"),
			expectErr:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockCtl := gomock.NewController(t)
			defer mockCtl.Finish()
			mockCloud := mocks.NewMockCloud(mockCtl)
			ctx := context.Background()

			mockCloud.EXPECT().DescribeAvailableMountTargets(gomock.Eq(ctx), gomock.Eq(testFsId)).Return(tc.mountTargets, tc.describeErr)

			result, err := buildMountTargetIPMap(ctx, mockCloud, testFsId)

			if tc.expectErr {
				if err == nil {
					t.Fatal("Expected error but got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			// Parse the JSON result and compare
			var gotMap map[string]string
			if err := json.Unmarshal([]byte(result), &gotMap); err != nil {
				t.Fatalf("Failed to parse result JSON: %v", err)
			}
			if !reflect.DeepEqual(gotMap, tc.expectedMap) {
				t.Errorf("buildMountTargetIPMap() = %v, want %v", gotMap, tc.expectedMap)
			}
		})
	}
}

func TestGetCloudCrossAccountDefaults(t *testing.T) {
	tests := []struct {
		name                  string
		secrets               map[string]string
		expectCrossAccountDNS bool
		expectErr             bool
	}{
		{
			name:                  "crossaccount not set defaults to false",
			secrets:               map[string]string{},
			expectCrossAccountDNS: false,
		},
		{
			name:                  "crossaccount explicitly true",
			secrets:               map[string]string{"crossaccount": "true"},
			expectCrossAccountDNS: true,
		},
		{
			name:                  "crossaccount explicitly false",
			secrets:               map[string]string{"crossaccount": "false"},
			expectCrossAccountDNS: false,
		},
		{
			name:      "crossaccount invalid value",
			secrets:   map[string]string{"crossaccount": "notabool"},
			expectErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockCtl := gomock.NewController(t)
			defer mockCtl.Finish()
			mockCloud := mocks.NewMockCloud(mockCtl)

			driver := &Driver{
				endpoint: "endpoint",
				cloud:    mockCloud,
			}

			// getCloud will fail on NewCloudWithRole for roleArn cases,
			// so we only test non-roleArn scenarios here.
			_, _, crossAccountDNS, err := getCloud(tc.secrets, driver, "")

			if tc.expectErr {
				if err == nil {
					t.Fatal("Expected error but got nil")
				}
				return
			}

			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}
			if crossAccountDNS != tc.expectCrossAccountDNS {
				t.Errorf("crossAccountDNSEnabled = %v, want %v", crossAccountDNS, tc.expectCrossAccountDNS)
			}
		})
	}
}

// fakeCloudFactory records the arguments of each driver.newCloud call and
// returns the given cloud.
type fakeCloudFactory struct {
	cloud cloud.Cloud
	calls [][3]string
}

func (f *fakeCloudFactory) newCloud(roleArn, externalId, region string, _ bool) (cloud.Cloud, error) {
	f.calls = append(f.calls, [3]string{roleArn, externalId, region})
	return f.cloud, nil
}

func TestCreateVolumeFileSystemArn(t *testing.T) {
	const (
		fsId      = "fs-abcd1234"
		apId      = "fsap-abcd1234"
		efsArnUse = "arn:aws:elasticfilesystem:us-east-1:111122223333:file-system/" + fsId
		efsArnUsw = "arn:aws:elasticfilesystem:us-west-2:111122223333:file-system/" + fsId
		s3fArnUse = "arn:aws:s3files:us-east-1:111122223333:file-system/" + fsId
		roleArn   = "arn:aws:iam::111122223333:role/provisioner"
	)
	volCap := &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER},
	}
	testCases := []struct {
		name         string
		mode         string
		fileSystemId string
		extraParams  map[string]string
		secrets      map[string]string
		wantFactory  *[3]string // nil: the driver's own clients are used
		wantVolumeId string
		wantErr      string
	}{
		{
			name: "EFS ARN in the driver's Region uses the driver's clients",
			mode: "efs-ap", fileSystemId: efsArnUse,
			wantVolumeId: efsArnUse + "::" + apId,
		},
		{
			name: "EFS ARN in another Region creates the access point there",
			mode: "efs-ap", fileSystemId: efsArnUsw,
			wantFactory:  &[3]string{"", "", "us-west-2"},
			wantVolumeId: efsArnUsw + "::" + apId,
		},
		{
			name: "EFS ARN with a role in the file system's account writes no mount target addresses",
			mode: "efs-ap", fileSystemId: efsArnUse,
			secrets:      map[string]string{RoleArn: roleArn, ExternalId: "ext"},
			wantFactory:  &[3]string{roleArn, "ext", "us-east-1"},
			wantVolumeId: efsArnUse + "::" + apId,
		},
		{
			name: "S3 Files ARN",
			mode: "s3files-ap", fileSystemId: s3fArnUse,
			wantVolumeId: "s3files:" + s3fArnUse + "::" + apId,
		},
		{name: "zone affinity with an ARN in the driver's Region", mode: "efs-ap", fileSystemId: efsArnUse, extraParams: map[string]string{EnforceZoneAffinity: "true"}, wantErr: "enforceZoneAffinity is not supported with a file system ARN"},
		{name: "zone affinity with an ARN in another Region", mode: "efs-ap", fileSystemId: efsArnUsw, extraParams: map[string]string{EnforceZoneAffinity: "true"}, wantErr: "enforceZoneAffinity is not supported with a file system ARN"},
		{name: "zone affinity false with an ARN is allowed", mode: "efs-ap", fileSystemId: efsArnUse, extraParams: map[string]string{EnforceZoneAffinity: "false"}, wantVolumeId: efsArnUse + "::" + apId},
		{name: "ARN type differs from provisioningMode", mode: "efs-ap", fileSystemId: s3fArnUse, wantErr: "names an s3files file system"},
		{name: "az with an ARN", mode: "efs-ap", fileSystemId: efsArnUse, extraParams: map[string]string{AzName: "us-east-1a"}, wantErr: "not supported with a file system ARN"},
		{name: "role in another account", mode: "efs-ap", fileSystemId: efsArnUse, secrets: map[string]string{RoleArn: "arn:aws:iam::444455556666:role/r"}, wantErr: "must be a role in the file system's account 111122223333"},
		{name: "crossaccount with an ARN", mode: "efs-ap", fileSystemId: efsArnUse, secrets: map[string]string{CrossAccount: "true"}, wantErr: "not supported with a file system ARN"},
		{name: "malformed ARN", mode: "efs-ap", fileSystemId: "arn:aws:elasticfilesystem:us-east-1:111122223333:access-point/" + apId, wantErr: "Expected a file system ARN"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockCtl := gomock.NewController(t)
			defer mockCtl.Finish()
			driverCloud := mocks.NewMockCloud(mockCtl)
			otherCloud := mocks.NewMockCloud(mockCtl)
			factory := &fakeCloudFactory{cloud: otherCloud}
			driverCloud.EXPECT().GetMetadata().Return(&mockMetadata{}).AnyTimes()
			driver := &Driver{
				endpoint:     "endpoint",
				cloud:        driverCloud,
				gidAllocator: NewGidAllocator(),
				lockManager:  NewLockManagerMap(),
				newCloud:     factory.newCloud,
			}
			params := map[string]string{ProvisioningMode: tc.mode, FsId: tc.fileSystemId, DirectoryPerms: "700", Uid: "1000", Gid: "1000"}
			for k, v := range tc.extraParams {
				params[k] = v
			}
			req := &csi.CreateVolumeRequest{
				Name:               "volumeName",
				VolumeCapabilities: []*csi.VolumeCapability{volCap},
				CapacityRange:      &csi.CapacityRange{RequiredBytes: 5 << 30},
				Parameters:         params,
				Secrets:            tc.secrets,
			}
			if tc.wantErr == "" {
				used := driverCloud
				if tc.wantFactory != nil {
					used = otherCloud
				}
				// Only CreateAccessPoint is expected: no mount target lookups.
				used.EXPECT().CreateAccessPoint(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, opts *cloud.AccessPointOptions, fsType util.FileSystemType) (*cloud.AccessPoint, error) {
						if opts.FileSystemId != fsId {
							t.Errorf("CreateAccessPoint file system = %q, want the bare ID %q", opts.FileSystemId, fsId)
						}
						return &cloud.AccessPoint{AccessPointId: apId, FileSystemId: fsId}, nil
					})
			}

			res, err := driver.CreateVolume(context.Background(), req)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("CreateVolume error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("CreateVolume failed: %v", err)
			}
			if res.Volume.VolumeId != tc.wantVolumeId {
				t.Errorf("VolumeId = %q, want %q", res.Volume.VolumeId, tc.wantVolumeId)
			}
			if len(res.Volume.VolumeContext) != 0 {
				t.Errorf("VolumeContext = %v, want none", res.Volume.VolumeContext)
			}
			if len(res.Volume.AccessibleTopology) != 0 {
				t.Errorf("AccessibleTopology = %v, want none", res.Volume.AccessibleTopology)
			}
			switch {
			case tc.wantFactory == nil && len(factory.calls) != 0:
				t.Errorf("unexpected newCloud calls %v", factory.calls)
			case tc.wantFactory != nil && (len(factory.calls) != 1 || factory.calls[0] != *tc.wantFactory):
				t.Errorf("newCloud calls = %v, want [%v]", factory.calls, *tc.wantFactory)
			}
			// The volume ID round-trips through the node's parser.
			if h, err := parseVolumeHandle(res.Volume.VolumeId); err != nil || h.FsId != fsId || h.ApId != apId {
				t.Errorf("parseVolumeHandle(%q) = %+v, %v", res.Volume.VolumeId, h, err)
			}
		})
	}
}

// DeleteVolume reverses CreateVolume: an access point that CreateVolume created
// in a file system ARN's Region, with a role, is deleted there with that role.
func TestDeleteVolumeFileSystemArnRegion(t *testing.T) {
	const (
		apId    = "fsap-abcd1234"
		fsArn   = "arn:aws:elasticfilesystem:us-west-2:111122223333:file-system/fs-abcd1234"
		roleArn = "arn:aws:iam::111122223333:role/provisioner"
	)
	mockCtl := gomock.NewController(t)
	defer mockCtl.Finish()
	driverCloud := mocks.NewMockCloud(mockCtl)
	otherCloud := mocks.NewMockCloud(mockCtl)
	factory := &fakeCloudFactory{cloud: otherCloud}
	driverCloud.EXPECT().GetMetadata().Return(&mockMetadata{}).AnyTimes()
	driver := &Driver{
		endpoint:    "endpoint",
		cloud:       driverCloud,
		lockManager: NewLockManagerMap(),
		newCloud:    factory.newCloud,
	}
	otherCloud.EXPECT().DeleteAccessPoint(gomock.Any(), apId, util.FileSystemTypeEFS).Return(nil)

	_, err := driver.DeleteVolume(context.Background(), &csi.DeleteVolumeRequest{
		VolumeId: fsArn + "::" + apId,
		Secrets:  map[string]string{RoleArn: roleArn},
	})
	if err != nil {
		t.Fatalf("DeleteVolume failed: %v", err)
	}
	if want := [3]string{roleArn, "", "us-west-2"}; len(factory.calls) != 1 || factory.calls[0] != want {
		t.Errorf("newCloud calls = %v, want [%v]", factory.calls, want)
	}
}
