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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/kubernetes-sigs/aws-efs-csi-driver/pkg/cloud"
	"github.com/kubernetes-sigs/aws-efs-csi-driver/pkg/util"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
)

var (
	volumeCapAccessModes = []csi.VolumeCapability_AccessMode_Mode{
		csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
		csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER,
	}
	volumeIdCounter = make(map[string]int)
	// volumeIdCounterMu guards concurrent access to volumeIdCounter, which is
	// read/written/deleted from NodePublishVolume and NodeUnpublishVolume.
	// Those handlers run concurrently as independent goroutines per gRPC
	// call, so the map must be protected against concurrent access.
	volumeIdCounterMu sync.Mutex
	supportedFSTypes  = []string{util.FileSystemTypeEFS.String(), util.FileSystemTypeS3Files.String(), ""}
	hexSuffixRegex    = regexp.MustCompile(`^[0-9a-f]{8,40}$`)
	// dnsFileSystemIdRegex matches the DNS-name form of a file system ID used in
	// static PV volumeHandles. It validates the structure of the name rather than
	// enumerating known domains, covering:
	//   EFS bare:        fs-9919e11b.efs.us-east-1.amazonaws.com
	//   EFS AZ-prefixed: us-east-1a.fs-9919e11b.efs.us-east-1.amazonaws.com
	//   S3 Files:        use1-az1.fs-0123456abcdef0189.s3files.us-east-1.on.aws
	// An optional single leading AZ label may precede the strictly-validated
	// fs-[0-9a-f]{8,40} id label. The surrounding DNS labels are matched
	// case-insensitively (DNS names are case-insensitive), but the fs-<hex> id
	// label itself is kept strictly lowercase hex so that the DNS branch does not
	// accept ids (e.g. fs-ABCDEF12) that the bare-id branch would reject. The
	// remaining domain is constrained to the DNS charset ([a-zA-Z0-9.-]) only (no
	// commas, spaces, slashes, or '='), so a DNS-name volumeHandle cannot be used
	// to inject additional mount options into the mount source passed to efs-utils.
	dnsFileSystemIdRegex = regexp.MustCompile(`^([a-zA-Z0-9][a-zA-Z0-9-]*\.)?fs-[0-9a-f]{8,40}\.[a-zA-Z0-9][a-zA-Z0-9.-]*[a-zA-Z0-9]$`)
	// fileSystemArnRegex matches an EFS or S3 Files file system ARN; the
	// groups are the service and the file system ID.
	fileSystemArnRegex = regexp.MustCompile(`^arn:aws[a-z-]*:(elasticfilesystem|s3files):[a-z0-9-]+:[0-9]{12}:file-system/(fs-[0-9a-f]{8,40})$`)
)

const (
	// fileSystemArnFields is the number of ':'-separated fields in a file system ARN.
	fileSystemArnFields        = 6
	s3FilesArnService          = "s3files"
	fileSystemArnFormatMessage = "Expected a file system ARN of the form 'arn:<partition>:elasticfilesystem|s3files:<region>:<account>:file-system/fs-[0-9a-f]{8,40}'"

	maxInflightMountCallsReached        = "The number of concurrent mount calls is %v, which has reached the limit"
	GiB                                 = 1024 * 1024 * 1024
	minMemoryInBytesToEnableS3ReadCache = 30 * GiB
)

type efsVolumeMeta struct {
	SchemaVersion int                  `json:"schemaVersion"`
	Target        string               `json:"target"`
	FsType        string               `json:"fsType"`
	VolumeHandle  efsVolumeHandleMeta  `json:"volumeHandle"`
	VolumeContext efsVolumeContextMeta `json:"volumeContext"`
	MountFlags    []string             `json:"mountFlags"`
	ReadOnly      bool                 `json:"readOnly"`
	Iam           bool                 `json:"iam"`
}

type efsVolumeHandleMeta struct {
	FileSystemID  string `json:"fileSystemId"`
	ExportPath    string `json:"exportPath"`
	AccessPointID string `json:"accessPointId,omitempty"`
}

type efsVolumeContextMeta struct {
	EncryptInTransit bool   `json:"encryptInTransit"`
	MountTargetIP    string `json:"mountTargetIp,omitempty"`
	CrossAccount     bool   `json:"crossAccount"`
}

func (d *Driver) NodeStageVolume(ctx context.Context, req *csi.NodeStageVolumeRequest) (*csi.NodeStageVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) NodeUnstageVolume(ctx context.Context, req *csi.NodeUnstageVolumeRequest) (*csi.NodeUnstageVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) NodePublishVolume(ctx context.Context, req *csi.NodePublishVolumeRequest) (*csi.NodePublishVolumeResponse, error) {
	klog.V(4).Infof("NodePublishVolume: called with args %+v", util.SanitizeRequest(*req))
	mountOptions := []string{}

	target := req.GetTargetPath()
	if len(target) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Target path not provided")
	}

	volCap := req.GetVolumeCapability()
	if volCap == nil {
		return nil, status.Error(codes.InvalidArgument, "Volume capability not provided")
	}

	if err := d.isValidVolumeCapabilities([]*csi.VolumeCapability{volCap}); err != nil {
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("Volume capability not supported: %s", err))
	}

	mountVolume := volCap.GetMount()
	if mountVolume == nil {
		return nil, status.Error(codes.InvalidArgument, "Volume capability access type must be mount")
	}

	if d.inFlightMountTracker != nil {
		if ok := d.inFlightMountTracker.increment(); !ok {
			return nil, status.Errorf(codes.Aborted, maxInflightMountCallsReached, d.inFlightMountTracker.maxCount)
		}

		defer func() {
			klog.V(4).Infof("NodePublishVolume: volume operation finished for volumeId: %s with %d inflight count before decrementing", req.GetVolumeId(), d.inFlightMountTracker.count)
			d.inFlightMountTracker.decrement()
		}()
	}

	// TODO when CreateVolume is implemented, it must use the same key names
	subpath := "/"
	encryptInTransit := true
	crossAccountDNSEnabled := false
	resolvedMountTargetIP := ""
	volContext := req.GetVolumeContext()
	for k, v := range volContext {
		switch strings.ToLower(k) {
		case "storage.kubernetes.io/csiprovisioneridentity":
			continue
		case "encryptintransit":
			var err error
			encryptInTransit, err = strconv.ParseBool(v)
			if err != nil {
				return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("Volume context property %q must be a boolean value: %v", k, err))
			}
		case MountTargetIp:
			if !isValidMountTargetIP(v) {
				return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("Volume context property %q=%q is not a valid IP address", k, v))
			}
			resolvedMountTargetIP = v
			mountOptions = append(mountOptions, MountTargetIp+"="+v)
		case MountTargetIpMap:
			// Parse the AZ→IP map passed from the controller and select the mount target
			// IP for this node's AZ. The controller writes each mount target under its AZ ID
			// and its AZ name; maps created by older driver versions only have AZ name keys.
			// Look up the node's AZ ID first, then its AZ name (nodes without an AZ ID and
			// legacy maps). If no mount target exists in this AZ, fall back to the first AZ
			// in sorted order.
			var ipMap map[string]string
			if err := json.Unmarshal([]byte(v), &ipMap); err != nil {
				return nil, status.Errorf(codes.InvalidArgument, "Failed to parse %s: %v", MountTargetIpMap, err)
			}
			// Validate every entry before selecting one, so the same map is accepted
			// or rejected identically on every node regardless of which AZ each one
			// resolves to.
			for az, ip := range ipMap {
				if !isValidMountTargetIP(ip) {
					return nil, status.Errorf(codes.InvalidArgument, "Volume context property %q has an invalid IP address %q for availability zone %q", k, ip, az)
				}
			}
			if ip := selectMountTargetIPFromMap(ipMap, d.cloud.GetMetadata()); ip != "" {
				resolvedMountTargetIP = ip
				mountOptions = append(mountOptions, MountTargetIp+"="+ip)
			}
		case CrossAccount:
			var err error
			crossAccountDNSEnabled, err = strconv.ParseBool(v)
			if err != nil {
				return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("Volume context property %q must be a boolean value: %v", k, err))
			}
		default:
			return nil, status.Errorf(codes.InvalidArgument, "Volume context property %s not supported.", k)
		}
	}

	volHandle, err := parseVolumeHandle(req.GetVolumeId())
	if err != nil {
		// parseVolumeHandle returns the appropriate error
		return nil, err
	}
	vpath, apid, fsType := volHandle.Subpath, volHandle.ApId, volHandle.FsType
	// The `vpath` takes precedence if specified. If not specified, we'll either use the
	// (deprecated) `path` from the volContext, or default to "/" from above.
	if vpath != "" {
		subpath = vpath
	}
	source := fmt.Sprintf("%s:%s", volHandle.device(), subpath)

	// If an access point was specified, we need to include two things in the mountOptions:
	// - The access point ID, properly prefixed. (Below, we'll check whether an access point was
	//   also specified in the incoming mount options and react appropriately.)
	// - The TLS option. Access point mounts won't work without it. (For ease of use, we won't
	//   require this to be present in the mountOptions already, but we won't complain if it is.)
	if apid != "" {
		mountOptions = append(mountOptions, fmt.Sprintf("accesspoint=%s", apid), "tls")
	}

	if encryptInTransit {
		// The TLS option may have been added above if apid was set
		// TODO: mountOptions should be a set to avoid all this hasOption checking
		if !hasOption(mountOptions, "tls") {
			mountOptions = append(mountOptions, "tls")
		}
	} else {
		if fsType == util.FileSystemTypeS3Files {
			return nil, status.Errorf(codes.InvalidArgument,
				"Encryption in transit cannot be disabled for S3 Files file system. "+
					"Remove 'encryptInTransit: false' from your volume configuration or omit "+
					"the encryptInTransit parameter (encryption is enabled by default).")
		}
	}

	if crossAccountDNSEnabled {
		if fsType == util.FileSystemTypeS3Files {
			return nil, status.Errorf(codes.InvalidArgument,
				"Cross-account mounting is not supported for S3 Files file system. "+
					"Remove 'crossaccount: true' from your volume configuration.")
		} else {
			mountOptions = append(mountOptions, CrossAccount)
		}
	}

	if req.GetReadonly() {
		mountOptions = append(mountOptions, "ro")
	}

	if m := volCap.GetMount(); m != nil {
		for _, f := range m.MountFlags {
			// Reject control characters in user-supplied mount options.
			if i := strings.IndexFunc(f, func(r rune) bool { return unicode.IsControl(r) }); i >= 0 {
				return nil, status.Errorf(codes.InvalidArgument,
					"mountOptions entry contains a disallowed control character at byte %d", i)
			}
			// Special-case check for access point
			// Not sure if `accesspoint` is allowed to have mixed case, but this shouldn't hurt,
			// and it simplifies both matches (HasPrefix, hasOption) below.
			f = strings.ToLower(f)
			if strings.HasPrefix(f, "accesspoint=") {
				// The MountOptions Access Point ID
				moapid := f[12:]
				// No matter what, warn that this is not the right way to specify an access point
				klog.Warning(fmt.Sprintf(
					"Use of 'accesspoint' under mountOptions is deprecated with this driver. "+
						"Specify the access point in the volumeHandle instead, e.g. 'volumeHandle: %s:%s:%s'",
					volHandle.device(), subpath, moapid))
				// If they specified the same access point in both places, let it slide; otherwise, fail.
				if apid != "" && moapid != apid {
					return nil, status.Errorf(codes.InvalidArgument,
						"Found conflicting access point IDs in mountOptions (%s) and volumeHandle (%s)", moapid, apid)
				}
				// Fall through; the code below will uniq for us.
			}

			if f == "tls" {
				klog.Warning(
					"Use of 'tls' under mountOptions is deprecated with this driver since tls is enabled by default. " +
						"To disable it, set encrypt in transit in the volumeContext, e.g. 'encryptInTransit: true'")
				// If they set tls and encryptInTransit is true, let it slide; otherwise, fail.
				if !encryptInTransit {
					return nil, status.Errorf(codes.InvalidArgument,
						"Found tls in mountOptions but encryptInTransit is false")
				}
			}

			if strings.HasPrefix(f, "awscredsuri") {
				klog.Warning("awscredsuri mount option is not supported by efs-csi-driver.")
				continue
			}

			if f == "stunnel" && fsType == util.FileSystemTypeS3Files {
				return nil, status.Errorf(codes.InvalidArgument,
					"stunnel mount option is not supported by S3 Files file system.")
			}

			if !hasOption(mountOptions, f) {
				mountOptions = append(mountOptions, f)
			}
		}
	}
	if fsType == util.FileSystemTypeS3Files {
		memoryLimitInBytes := getCsiNodeEfsPluginContainerMemoryLimitInBytes()
		if memoryLimitInBytes < minMemoryInBytesToEnableS3ReadCache {
			klog.Infof("CSI node memory limit %d bytes is below minimum %d bytes required to enable S3 read cache. Adding nos3readcache into mount option.", memoryLimitInBytes, minMemoryInBytesToEnableS3ReadCache)
			mountOptions = append(mountOptions, "nos3readcache")
		}
	}

	klog.V(5).Infof("NodePublishVolume: creating dir %s", target)
	if err := d.mounter.MakeDir(target); err != nil {
		return nil, status.Errorf(codes.Internal, "Could not create dir %q: %v", target, err)
	}

	klog.V(5).Infof("NodePublishVolume: mounting %s at %s with options %v", source, target, mountOptions)
	if err := d.mounter.Mount(source, target, fsType.String(), mountOptions); err != nil {
		os.Remove(target)
		return nil, status.Errorf(codes.Internal, "Could not mount %q at %q: %v", source, target, err)
	}
	klog.V(5).Infof("NodePublishVolume: %s was mounted", target)

	d.writeEfsMeta(target, efsVolumeMeta{
		SchemaVersion: 1,
		Target:        target,
		FsType:        fsType.String(),
		VolumeHandle: efsVolumeHandleMeta{
			// The mount device: the ARN for an ARN volume ID, so the record remounts
			// the same file system.
			FileSystemID:  volHandle.device(),
			ExportPath:    subpath,
			AccessPointID: apid,
		},
		VolumeContext: efsVolumeContextMeta{
			EncryptInTransit: encryptInTransit,
			MountTargetIP:    resolvedMountTargetIP,
			CrossAccount:     crossAccountDNSEnabled,
		},
		MountFlags: mountOptions,
		ReadOnly:   req.GetReadonly(),
		Iam: hasOption(mountOptions, "iam") ||
			fsType == util.FileSystemTypeS3Files,
	})

	//Increment volume Id counter
	if d.volMetricsOptIn {
		volumeIdCounterMu.Lock()
		if value, ok := volumeIdCounter[req.GetVolumeId()]; ok {
			volumeIdCounter[req.GetVolumeId()] = value + 1
		} else {
			volumeIdCounter[req.GetVolumeId()] = 1
		}
		volumeIdCounterMu.Unlock()
	}

	return &csi.NodePublishVolumeResponse{}, nil
}

func (d *Driver) NodeUnpublishVolume(ctx context.Context, req *csi.NodeUnpublishVolumeRequest) (*csi.NodeUnpublishVolumeResponse, error) {
	klog.V(4).Infof("NodeUnpublishVolume: called with args %+v", util.SanitizeRequest(*req))

	target := req.GetTargetPath()
	if len(target) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Target path not provided")
	}

	// An unmount of an unresponsive mount can outlive kubelet's RPC timeout.
	// Reject a retry for the same target instead of piling up blocked calls.
	key := filepath.Clean(target)
	if _, busy := d.inFlightUnpublish.LoadOrStore(key, struct{}{}); busy {
		return nil, status.Errorf(codes.Aborted, "NodeUnpublishVolume for target %q is already in progress", target)
	}
	defer d.inFlightUnpublish.Delete(key)

	if d.volStatter != nil {
		// The collector can retain a descriptor during a synchronous NFS
		// call. Keep new work blocked across retries if the drain times out.
		drainCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := d.volStatter.drainTarget(drainCtx, key)
		cancel()
		if err != nil {
			if !d.forceUnmountAfterTimeout || ctx.Err() != nil {
				return nil, status.Errorf(codes.Aborted, "Volume stats still active for target %q: %v", target, err)
			}
			// A stuck NFS scan must not block the configured force-unmount fallback.
			klog.Warningf("NodeUnpublishVolume: volume stats still active for target %q (%v), continuing with force unmount enabled", target, err)
		}
	}

	if d.forceUnmountAfterTimeout {
		klog.V(5).Infof("NodeUnpublishVolume: will retry unmount %s with force after timeout %v", target, d.unmountTimeout)
		err := d.mounter.UnmountWithForce(target, d.unmountTimeout)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "Could not unmountWithForce %q: %v", target, err)
		}
	} else {
		// Check if target directory is a mount point. GetDeviceNameFromMount
		// given a mnt point, finds the device from /proc/mounts
		// returns the device name, reference count, and error code
		_, refCount, err := d.mounter.GetDeviceName(target)
		if err != nil {
			format := "failed to check if volume is mounted: %v"
			return nil, status.Errorf(codes.Internal, format, err)
		}

		// From the spec: If the volume corresponding to the volume_id
		// is not staged to the staging_target_path, the Plugin MUST
		// reply 0 OK.
		if refCount == 0 {
			klog.V(5).Infof("NodeUnpublishVolume: %s target not mounted", target)
			d.removeEfsMeta(target)
			if d.volStatter != nil {
				d.volStatter.forgetTarget(key)
			}
			return &csi.NodeUnpublishVolumeResponse{}, nil
		}

		klog.V(5).Infof("NodeUnpublishVolume: unmounting %s", target)
		err = d.mounter.Unmount(target)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "Could not unmount %q: %v", target, err)
		}
	}

	klog.V(5).Infof("NodeUnpublishVolume: %s unmounted", target)

	volID := req.GetVolumeId()
	d.removeEfsMeta(target)
	if d.volStatter != nil {
		d.volStatter.forgetTarget(target)
	}
	if d.volMetricsOptIn {
		volumeIdCounterMu.Lock()
		defer volumeIdCounterMu.Unlock()
		if value, ok := volumeIdCounter[volID]; ok {
			if value <= 1 {
				if d.volStatter != nil {
					d.volStatter.removeFromCache(volID)
				}
				delete(volumeIdCounter, volID)
			} else {
				volumeIdCounter[volID] = value - 1
			}
		}
	}
	return &csi.NodeUnpublishVolumeResponse{}, nil
}

func (d *Driver) NodeGetVolumeStats(ctx context.Context, req *csi.NodeGetVolumeStatsRequest) (*csi.NodeGetVolumeStatsResponse, error) {
	klog.V(4).Infof("NodeGetVolumeStats: called with args %+v", util.SanitizeRequest(*req))

	volId := req.GetVolumeId()
	if volId == "" {
		return nil, status.Error(codes.InvalidArgument, "Volume ID not provided")
	}

	target := req.GetVolumePath()
	if target == "" {
		return nil, status.Error(codes.InvalidArgument, "Volume Path not provided")
	}

	volMetrics, err := d.volStatter.computeVolumeMetrics(volId, target, d.volMetricsRefreshPeriod, d.volMetricsFsRateLimit, func(verified bool) error {
		if _, err := os.Stat(target); err != nil {
			if os.IsNotExist(err) {
				return status.Errorf(codes.NotFound, "Volume Path %s does not exist", target)
			}
			return status.Errorf(codes.Internal, "Failed to invoke stat on volume path %s: %v", target, err)
		}
		if !verified {
			// A stale stats RPC can arrive after successful unmount but before
			// kubelet removes the directory. Never scan the underlying path.
			_, refs, err := d.mounter.GetDeviceName(target)
			if err != nil {
				return status.Errorf(codes.Internal, "Could not check stats mount %q: %v", target, err)
			}
			if refs == 0 {
				return status.Errorf(codes.NotFound, "Volume Path %s is not mounted", target)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &csi.NodeGetVolumeStatsResponse{
		Usage: volMetrics.volUsage,
	}, nil
}

func (d *Driver) NodeExpandVolume(ctx context.Context, req *csi.NodeExpandVolumeRequest) (*csi.NodeExpandVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) NodeGetCapabilities(ctx context.Context, req *csi.NodeGetCapabilitiesRequest) (*csi.NodeGetCapabilitiesResponse, error) {
	klog.V(4).Infof("NodeGetCapabilities: called with args %+v", util.SanitizeRequest(*req))
	var caps []*csi.NodeServiceCapability
	for _, cap := range d.nodeCaps {
		c := &csi.NodeServiceCapability{
			Type: &csi.NodeServiceCapability_Rpc{
				Rpc: &csi.NodeServiceCapability_RPC{
					Type: cap,
				},
			},
		}
		caps = append(caps, c)
	}
	return &csi.NodeGetCapabilitiesResponse{Capabilities: caps}, nil
}

func (d *Driver) NodeGetInfo(ctx context.Context, req *csi.NodeGetInfoRequest) (*csi.NodeGetInfoResponse, error) {
	klog.V(4).Infof("NodeGetInfo: called with args %+v", util.SanitizeRequest(*req))

	maxVolumesPerNode := d.volumeAttachLimit
	klog.V(4).Infof("NodeGetInfo: maxVolumesPerNode=%d", maxVolumesPerNode)

	availabilityZone := d.cloud.GetMetadata().GetAvailabilityZone()
	klog.V(4).Infof("NodeGetInfo: availabilityZone=%s", availabilityZone)

	topology := util.BuildTopology(availabilityZone)

	return &csi.NodeGetInfoResponse{
		NodeId:             d.nodeID,
		MaxVolumesPerNode:  maxVolumesPerNode,
		AccessibleTopology: topology,
	}, nil
}

func (d *Driver) isValidVolumeCapabilities(volCaps []*csi.VolumeCapability) error {
	if err := d.validateAccessMode(volCaps); err != nil {
		return err
	}

	if err := d.validateAccessType(volCaps); err != nil {
		return err
	}

	if err := d.validateMountOptions(volCaps); err != nil {
		return err
	}

	return nil
}

func (d *Driver) validateAccessMode(volCaps []*csi.VolumeCapability) error {
	isSupportedAccessMode := func(cap *csi.VolumeCapability) bool {
		for _, m := range volumeCapAccessModes {
			if m == cap.AccessMode.GetMode() {
				return true
			}
		}
		return false
	}

	var invalidModes []string
	for _, c := range volCaps {
		if !isSupportedAccessMode(c) {
			invalidModes = append(invalidModes, c.AccessMode.GetMode().String())
		}
	}
	if len(invalidModes) != 0 {
		return fmt.Errorf("invalid access mode: %s", strings.Join(invalidModes, ","))
	}
	return nil
}

func (d *Driver) validateAccessType(volCaps []*csi.VolumeCapability) error {
	for _, c := range volCaps {
		if c.GetMount() == nil {
			return fmt.Errorf("only filesystem volumes are supported")
		}
	}
	return nil
}

func (d *Driver) validateMountOptions(volCaps []*csi.VolumeCapability) error {
	for _, volCap := range volCaps {
		if mount := volCap.GetMount(); mount != nil {
			mountOptions := mount.GetMountFlags()
			if hasOption(mountOptions, "crossaccount") {
				return fmt.Errorf("mount option 'crossaccount' cannot be set manually. The CSI driver automatically configures this based on Kubernetes secrets. See: https://github.com/kubernetes-sigs/aws-efs-csi-driver/tree/master/examples/kubernetes/efs/cross_account_mount")
			}
		}
	}
	return nil
}

func (d *Driver) validateFStype(volCaps []*csi.VolumeCapability) error {
	isSupportedFStype := func(cap *csi.VolumeCapability) bool {
		for _, m := range supportedFSTypes {
			if m == cap.GetMount().FsType {
				return true
			}
		}
		return false
	}

	var invalidFStypes []string
	for _, c := range volCaps {
		if !isSupportedFStype(c) {
			invalidFStypes = append(invalidFStypes, c.GetMount().FsType)
		}
	}
	if len(invalidFStypes) != 0 {
		return fmt.Errorf("invalid fstype: %s", strings.Join(invalidFStypes, ","))
	}
	return nil
}

// volumeHandle is a parsed CSI volume ID.
type volumeHandle struct {
	// FsId is the file system as named in the volume ID: the bare ID
	// (fs-...) or a mount-target DNS name. For an ARN volume ID it is the
	// bare ID taken from the ARN.
	FsId string
	// FsArn is set when the volume ID names the file system by ARN. It is
	// passed to efs-utils as the mount device so that a file system in
	// another account can be mounted through an endpoint.
	FsArn string
	// FsRegion is the Region named by FsArn, and empty for a volume ID
	// without an ARN.
	FsRegion string
	Subpath  string
	ApId     string
	FsType   util.FileSystemType
}

// device returns the efs-utils mount device for the volume: the ARN when the
// volume ID has one, otherwise the file system ID or DNS name as given.
func (h volumeHandle) device() string {
	if h.FsArn != "" {
		return h.FsArn
	}
	return h.FsId
}

// parseVolumeId accepts a NodePublishVolumeRequest.VolumeId as a colon-delimited string in one of two formats:
//
// NEW FORMAT: `{fsType}:{fileSystemID}:{mountPath}:{accessPointID}`
//   - The `{fsType}` indicates the filesystem type ("efs" or "s3files")
//   - Examples: `efs:fs-abcd1234:::`, `s3files:fs-abcd1234::`, `efs:fs-abcd1234`, `s3files:fs-abcd1234:/path:fsap-xyz123`
//
// OLD FORMAT (backward compatibility): `{fileSystemID}:{mountPath}:{accessPointID}`
//   - Same as the new format, treated as EFS filesystem type
//   - Examples: `fs-abcd1234::`, `fs-abcd1234:`, `fs-abcd1234`, `fs-abcd1234:/path:fsap-xyz123`
//
// COMMON RULES:
//   - The `{fileSystemID}` is required. It may be the bare id `fs-[0-9a-f]{8,40}`,
//     the mount-target DNS name form (e.g. `fs-abcd1234.efs.<region>.amazonaws.com`,
//     optionally with a leading AZ label such as `us-east-1a.fs-abcd1234.efs.<region>.amazonaws.com`),
//     or a file system ARN (`arn:<partition>:elasticfilesystem|s3files:<region>:<account>:file-system/fs-...`),
//     which efs-utils needs to mount a file system in another account. The ARN names the type, so
//     it needs no type prefix; a prefix that matches the ARN is accepted, one that does not is rejected.
//   - Examples: `arn:aws:elasticfilesystem:us-east-1:111122223333:file-system/fs-abcd1234::fsap-xyz123`,
//     `arn:aws:s3files:us-east-1:111122223333:file-system/fs-abcd1234:/path`
//   - The `{mountPath}` and `{accessPointID}` are optional -- they may be empty or omitted entirely
//   - The `{mountPath}`, if specified, is not required to be absolute
//   - The `{accessPointID}` is expected to be of the form `fsap-...`
//
// parseVolumeId returns the filesystem type, parsed values (where `subpath` and `apid` may be empty),
// and an error. The error will be a `status.Error` with `codes.InvalidArgument`, or `nil` if the
// `volumeId` was parsed successfully. For old format volume IDs, `fsType` will be set to EFS.
//
// See the following issues for some background:
// - https://github.com/kubernetes-sigs/aws-efs-csi-driver/issues/100
// - https://github.com/kubernetes-sigs/aws-efs-csi-driver/issues/167
func parseVolumeId(volumeId string) (fsid, subpath, apid string, fsType util.FileSystemType, err error) {
	h, err := parseVolumeHandle(volumeId)
	return h.FsId, h.Subpath, h.ApId, h.FsType, err
}

// parseVolumeHandle parses a volume ID of the form
//
//	[fsType:]fileSystem[:mountPath[:accessPointID]]
//
// where fileSystem is a file system ID (fs-...), a mount-target DNS name, or a
// file system ARN (arn:<partition>:elasticfilesystem|s3files:<region>:<account>:file-system/fs-...).
// When the type prefix is omitted the type is EFS, or the type named by the ARN.
func parseVolumeHandle(volumeId string) (volumeHandle, error) {
	invalid := func(reason string) (volumeHandle, error) {
		return volumeHandle{}, status.Errorf(codes.InvalidArgument, "volume ID '%s' is invalid: %s", volumeId, reason)
	}

	// A type prefix selects the new format. Without one (the old format, before
	// S3 Files support was added) the volume is EFS.
	h := volumeHandle{FsType: util.FileSystemTypeEFS}
	rest := volumeId
	prefix, afterPrefix, hasColon := strings.Cut(volumeId, ":")
	parsedFsType, parseErr := util.ParseFileSystemType(prefix)
	typed := parseErr == nil
	if typed {
		if !hasColon {
			return invalid("Missing file system ID")
		}
		h.FsType, rest = parsedFsType, afterPrefix
	}

	// Split the rest into fileSystem, mountPath and accessPointID. An ARN
	// contains ':' itself, so an ARN file system is the first six fields.
	var fields []string
	if strings.HasPrefix(rest, "arn:") {
		parts := strings.SplitN(rest, ":", fileSystemArnFields+1)
		if len(parts) < fileSystemArnFields {
			return invalid(fileSystemArnFormatMessage)
		}
		fields = []string{strings.Join(parts[:fileSystemArnFields], ":")}
		if len(parts) > fileSystemArnFields {
			fields = append(fields, strings.Split(parts[fileSystemArnFields], ":")...)
		}
	} else {
		fields = strings.Split(rest, ":")
	}
	if len(fields) > 3 {
		if typed {
			return invalid("Expected at most four fields separated by ':'")
		}
		return invalid("Expected at most three fields separated by ':'")
	}

	// Validate and extract the file system
	if fs := fields[0]; strings.HasPrefix(fs, "arn:") {
		fsId, region, _, arnFsType, err := parseFileSystemArn(fs)
		if err != nil {
			return invalid(err.Error())
		}
		if typed && arnFsType != h.FsType {
			service := "elasticfilesystem"
			if arnFsType == util.FileSystemTypeS3Files {
				service = s3FilesArnService
			}
			return invalid(fmt.Sprintf("file system type '%s' does not match the ARN service '%s'", h.FsType, service))
		}
		h.FsType, h.FsArn, h.FsId, h.FsRegion = arnFsType, fs, fsId, region
	} else {
		if !isValidFileSystemId(fs) {
			return invalid("Expected a file system ID of the form 'fs-[0-9a-f]{8,40}' or a mount-target DNS name (e.g. 'fs-abcd1234.efs.<region>.amazonaws.com')")
		}
		h.FsId = fs
	}

	// Extract subpath if present
	if len(fields) > 1 && fields[1] != "" {
		h.Subpath = path.Clean(fields[1])
	}

	// Extract apid if present
	if len(fields) > 2 && fields[2] != "" {
		if !isValidAccessPointId(fields[2]) {
			return volumeHandle{}, status.Errorf(codes.InvalidArgument, "volume ID '%s' has an invalid access point ID '%s': Expected it to be of the form 'fsap-[0-9a-f]{8,40}'", volumeId, fields[2])
		}
		h.ApId = fields[2]
	}

	return h, nil
}

// buildVolumeId renders the volume handle returned by CreateVolume, and is the
// inverse of parseVolumeId. EFS keeps the legacy un-prefixed form because
// handles are also read by mounters outside this driver that predate the typed
// format. parseVolumeId reads an un-prefixed handle as EFS, so nothing in this
// driver depends on the prefix being present.
func buildVolumeId(fsType util.FileSystemType, fileSystemId, accessPointId string) string {
	if fsType == util.FileSystemTypeEFS {
		return fileSystemId + "::" + accessPointId
	}
	return fsType.String() + ":" + fileSystemId + "::" + accessPointId
}

// parseFileSystemArn returns the file system ID, Region, account and type that
// a file system ARN names.
func parseFileSystemArn(s string) (fsId, region, account string, fsType util.FileSystemType, err error) {
	m := fileSystemArnRegex.FindStringSubmatch(s)
	if m == nil {
		return "", "", "", "", errors.New(fileSystemArnFormatMessage)
	}
	parsed, err := arn.Parse(s)
	if err != nil {
		return "", "", "", "", err
	}
	fsType = util.FileSystemTypeEFS
	if m[1] == s3FilesArnService {
		fsType = util.FileSystemTypeS3Files
	}
	return m[2], parsed.Region, parsed.AccountID, fsType, nil
}

// Check and avoid adding duplicate mount options
func hasOption(options []string, opt string) bool {
	for _, o := range options {
		if o == opt {
			return true
		}
	}
	return false
}

// efsMetaPath hashes the cleaned target so consumers can derive it from mountinfo.
func (d *Driver) efsMetaPath(target string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(target)))
	return filepath.Join(d.metaDir, hex.EncodeToString(sum[:])+".json")
}

func (d *Driver) removeEfsMeta(target string) {
	metaPath := d.efsMetaPath(target)
	if err := os.Remove(metaPath); err != nil && !os.IsNotExist(err) {
		klog.Warningf("NodeUnpublishVolume: remove %s: %v", metaPath, err)
	}
}

// writeEfsMeta writes metadata atomically without failing a successful mount.
func (d *Driver) writeEfsMeta(target string, meta efsVolumeMeta) {
	metaPath := d.efsMetaPath(target)
	tmpPath := metaPath + ".tmp"

	if err := os.MkdirAll(d.metaDir, 0700); err != nil {
		klog.Warningf("NodePublishVolume: mkdir %s: %v", d.metaDir, err)
		return
	}
	b, err := json.Marshal(meta)
	if err != nil {
		klog.Warningf("NodePublishVolume: marshal %s: %v", metaPath, err)
		return
	}
	if err := os.WriteFile(tmpPath, b, 0600); err != nil {
		klog.Warningf("NodePublishVolume: write %s: %v", tmpPath, err)
		return
	}
	if err := os.Rename(tmpPath, metaPath); err != nil {
		klog.Warningf("NodePublishVolume: rename %s: %v", metaPath, err)
		_ = os.Remove(tmpPath)
	}
}

func isValidFileSystemId(filesystemId string) bool {
	// Accept either the bare id (fs-[0-9a-f]{8,40}) or the DNS-name form used in
	// static PV volumeHandles (EFS bare/AZ-prefixed and S3 Files). The DNS-name
	// form is passed through unchanged to efs-utils. Both forms keep the fs-<hex>
	// id portion strictly validated and constrain the DNS charset to prevent
	// mount-option injection.
	if strings.HasPrefix(filesystemId, "fs-") && hexSuffixRegex.MatchString(filesystemId[3:]) {
		return true
	}
	return dnsFileSystemIdRegex.MatchString(filesystemId)
}

func isValidAccessPointId(accesspointId string) bool {
	return strings.HasPrefix(accesspointId, "fsap-") && hexSuffixRegex.MatchString(accesspointId[5:])
}

// isValidMountTargetIP reports whether value is a bare IPv4 or IPv6 address.
// Mount target IPs are concatenated into the comma-separated list passed to
// mount(8) as -o, so a value carrying a separator would be read as additional
// mount options. This constrains the shape of the address only; it does not
// check that the address belongs to a mount target of the file system.
func isValidMountTargetIP(value string) bool {
	return net.ParseIP(value) != nil
}

// Struct for JSON patch operations
type JSONPatch struct {
	OP    string      `json:"op,omitempty"`
	Path  string      `json:"path,omitempty"`
	Value interface{} `json:"value"`
}

// removeNotReadyTaint removes the taint efs.csi.aws.com/agent-not-ready from the local node
// This taint can be optionally applied by users to prevent startup race conditions such as
// checkDriverRegistration verifies that the driver is registered in the CSINode object
// by checking that the CSINode exists and lists our driver name in Spec.Drivers.
// Returns nil when registered, error otherwise.
func checkDriverRegistration(k8sClient cloud.KubernetesAPIClient, driverName string) error {
	nodeName := os.Getenv("CSI_NODE_NAME")
	if nodeName == "" {
		return fmt.Errorf("CSI_NODE_NAME not set")
	}
	clientset, err := k8sClient()
	if err != nil {
		return fmt.Errorf("failed to create kubernetes client: %w", err)
	}
	csiNode, err := clientset.StorageV1().CSINodes().Get(context.Background(), nodeName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			klog.Warningf("Cannot check CSINode registration due to insufficient RBAC permissions (need 'get' on 'csinodes.storage.k8s.io'). "+
				"The startup taint %s will NOT be removed until permissions are granted. "+
				"Please update the driver's ClusterRole to include this permission.", AgentNotReadyNodeTaintKey)
		}
		return fmt.Errorf("failed to get CSINode: %w", err)
	}
	for _, driver := range csiNode.Spec.Drivers {
		if driver.Name == driverName {
			// Driver is registered with kubelet. Allocatable is intentionally
			// not required here (EFS has no volume attach limit).
			return nil
		}
	}
	return fmt.Errorf("driver %s not yet listed in CSINode", driverName)
}

// https://github.com/kubernetes/kubernetes/issues/95911
func removeNotReadyTaint(k8sClient cloud.KubernetesAPIClient) error {
	if os.Getenv("DISABLE_TAINT_WATCHER") != "" {
		klog.V(4).InfoS("DISABLE_TAINT_WATCHER set, skipping taint removal")
		return nil
	}

	nodeName := os.Getenv("CSI_NODE_NAME")
	if nodeName == "" {
		klog.V(4).InfoS("CSI_NODE_NAME missing, skipping taint removal")
		return nil
	}

	clientset, err := k8sClient()
	if err != nil {
		klog.V(4).InfoS("Failed to communicate with k8s API, skipping taint removal")
		return nil //lint:ignore nilerr Failing to communicate with k8s API is a soft failure
	}

	node, err := clientset.CoreV1().Nodes().Get(context.Background(), nodeName, metav1.GetOptions{})
	if err != nil {
		return err
	}

	var taintsToKeep []corev1.Taint
	for _, taint := range node.Spec.Taints {
		if taint.Key != AgentNotReadyNodeTaintKey {
			taintsToKeep = append(taintsToKeep, taint)
		} else {
			klog.V(4).InfoS("Queued taint for removal", "key", taint.Key, "effect", taint.Effect)
		}
	}

	if len(taintsToKeep) == len(node.Spec.Taints) {
		klog.V(4).InfoS("No taints to remove on node, skipping taint removal")
		return nil
	}

	patchRemoveTaints := []JSONPatch{
		{
			OP:    "test",
			Path:  "/spec/taints",
			Value: node.Spec.Taints,
		},
		{
			OP:    "replace",
			Path:  "/spec/taints",
			Value: taintsToKeep,
		},
	}

	patch, err := json.Marshal(patchRemoveTaints)
	if err != nil {
		return err
	}

	patchedNode, err := clientset.CoreV1().Nodes().Patch(context.Background(), nodeName, k8stypes.JSONPatchType, patch, metav1.PatchOptions{})
	if err != nil {
		return err
	}

	// Verify taint was actually removed from the patched node
	for _, taint := range patchedNode.Spec.Taints {
		if taint.Key == AgentNotReadyNodeTaintKey {
			klog.V(4).InfoS("Taint still present on node, will retry", "key", taint.Key, "effect", taint.Effect)
			return fmt.Errorf("taint %s still present after patch", AgentNotReadyNodeTaintKey)
		}
	}

	klog.InfoS("Removed taint(s) from local node", "node", nodeName)
	return nil
}

// remove taint may fail, this keeps retrying until it succeeds, make sure the taint will eventually be removed
func tryRemoveNotReadyTaintUntilSucceed(initialDelay time.Duration, interval time.Duration, maxInterval time.Duration, registrationCheckFn func() error, removeFn func() error) {
	time.Sleep(initialDelay)
	currentInterval := interval
	for {
		if err := registrationCheckFn(); err != nil {
			klog.V(4).InfoS("Waiting for driver registration before removing taint", "reason", err)
			time.Sleep(currentInterval)
			if currentInterval < maxInterval {
				currentInterval = currentInterval * 2
				if currentInterval > maxInterval {
					currentInterval = maxInterval
				}
			}
			continue
		}
		err := removeFn()
		if err == nil {
			return
		}
		klog.ErrorS(err, "Unexpected failure when attempting to remove node taint(s)")
		time.Sleep(currentInterval)
	}
}

func getMaxInflightMountCalls(maxInflightMountCallsOptIn bool, maxInflightMountCalls int64) int64 {
	if !maxInflightMountCallsOptIn {
		klog.V(4).Infof("MaxInflightMountCallsOptIn is false, setting maxInflightMountCalls to %d and inflight check is disabled", UnsetMaxInflightMountCounts)
		return UnsetMaxInflightMountCounts
	}

	klog.V(4).Infof("MaxInflightMountCalls is manually set to %d", maxInflightMountCalls)
	return maxInflightMountCalls
}

func getCsiNodeEfsPluginContainerMemoryLimitInBytes() int64 {
	if v := os.Getenv("CSI_NODE_MEMORY_LIMIT"); v != "" {
		if memLimit, err := strconv.ParseInt(v, 10, 64); err == nil {
			klog.V(4).Infof("Container memory limit from CSI_NODE_MEMORY_LIMIT: %d bytes", memLimit)
			return memLimit
		}
	}
	klog.Warning("CSI_NODE_MEMORY_LIMIT is not defined.")
	return -1
}

func getVolumeAttachLimit(volumeAttachLimitOptIn bool, volumeAttachLimit int64) int64 {
	if !volumeAttachLimitOptIn {
		klog.V(4).Infof("VolumeAttachLimitOptIn is false, setting maxVolumesPerNode to zero so that container orchestrator will decide the value")
		return 0
	}

	klog.V(4).Infof("VolumeAttachLimit is manually set to %d", volumeAttachLimit)
	return volumeAttachLimit
}

// selectMountTargetIPFromMap returns the mount target IP for the node's AZ from an AZ→IP map.
// Lookup order: node AZ ID, node AZ name (nodes without an AZ ID and maps created by older
// driver versions, which only have AZ name keys), then the first key in sorted order so the
// fallback is deterministic. Returns "" if the map is empty.
func selectMountTargetIPFromMap(ipMap map[string]string, m cloud.MetadataService) string {
	nodeAZId := m.GetAvailabilityZoneId()
	nodeAZ := m.GetAvailabilityZone()
	if ip, ok := ipMap[nodeAZId]; ok && nodeAZId != "" {
		klog.V(2).Infof("Selected mount target IP %s by AZ ID %s", ip, nodeAZId)
		return ip
	}
	if ip, ok := ipMap[nodeAZ]; ok && nodeAZ != "" {
		if nodeAZId != "" {
			// The map has no key for the node's AZ ID. The AZ name can map to a different
			// physical AZ when the mount targets belong to another AWS account.
			klog.Warningf("No mount target IP for node AZ ID %q, falling back to AZ name %s (IP %s), which may be a different physical AZ in a cross-account setup", nodeAZId, nodeAZ, ip)
		}
		klog.V(2).Infof("Selected mount target IP %s by AZ name %s", ip, nodeAZ)
		return ip
	}
	if len(ipMap) == 0 {
		return ""
	}
	keys := make([]string, 0, len(ipMap))
	for k := range ipMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ip := ipMap[keys[0]]
	klog.Warningf("No mount target IP for node AZ ID %q or AZ name %q, falling back to %s (IP %s)", nodeAZId, nodeAZ, keys[0], ip)
	klog.V(2).Infof("Selected mount target IP %s by fallback to %s", ip, keys[0])
	return ip
}
