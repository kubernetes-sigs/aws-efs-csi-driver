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
	"encoding/json"
	"fmt"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/google/uuid"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/kubernetes-sigs/aws-efs-csi-driver/pkg/cloud"
	"github.com/kubernetes-sigs/aws-efs-csi-driver/pkg/util"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"
)

const (
	EFSAccessPointMode     = "efs-ap"
	S3FilesAccessPointMode = "s3files-ap"
	AzName                 = "az"
	BasePath               = "basePath"
	AccessPointPerFsLimit  = int64(10000)
	DefaultGidMin          = int64(50000)
	DefaultGidMax          = DefaultGidMin + AccessPointPerFsLimit
	DefaultTagKey          = "efs.csi.aws.com/cluster"
	DefaultTagValue        = "true"
	DirectoryPerms         = "directoryPerms"
	EnableTagging          = "enableTagging"
	EnsureUniqueDirectory  = "ensureUniqueDirectory"
	ExternalId             = "externalId"
	FsId                   = "fileSystemId"
	FileSystemIdConfigRef  = "fileSystemIdConfigRef"
	FileSystemIdSecretRef  = "fileSystemIdSecretRef"
	Gid                    = "gid"
	GidMin                 = "gidRangeStart"
	GidMax                 = "gidRangeEnd"
	MountTargetIp          = "mounttargetip"
	MountTargetIpMap       = "mounttargetipmap"
	ProvisioningMode       = "provisioningMode"
	PvName                 = "csi.storage.k8s.io/pv/name"
	PvcName                = "csi.storage.k8s.io/pvc/name"
	PvcNamespace           = "csi.storage.k8s.io/pvc/namespace"
	RoleArn                = "awsRoleArn"
	SubPathPattern         = "subPathPattern"
	TempMountPathPrefix    = "/var/lib/csi/pv"
	Uid                    = "uid"
	ReuseAccessPointKey    = "reuseAccessPoint"
	PvcNameKey             = "csi.storage.k8s.io/pvc/name"
	CrossAccount           = "crossaccount"
	ApLockWaitTimeSec      = 3
	EnforceZoneAffinity    = "enforceZoneAffinity"
)

var (
	// controllerCaps represents the capability of controller service
	controllerCaps = []csi.ControllerServiceCapability_RPC_Type{
		csi.ControllerServiceCapability_RPC_CREATE_DELETE_VOLUME,
	}
	// subPathPatternComponents shows the elements that we allow to be in the construction of the root directory
	// of the access point, as well as the values we need to extract them from the Volume Parameters.
	subPathPatternComponents = map[string]string{
		".PVC.name":      PvcName,
		".PVC.namespace": PvcNamespace,
		".PV.name":       PvName,
	}
)

func (d *Driver) CreateVolume(ctx context.Context, req *csi.CreateVolumeRequest) (*csi.CreateVolumeResponse, error) {
	klog.V(4).Infof("CreateVolume: called with args %+v", util.SanitizeRequest(*req))

	var reuseAccessPoint bool
	var err error
	volumeParams := req.GetParameters()
	volName := req.GetName()
	clientToken := volName

	// if true, then use sha256 hash of pvcName as clientToken instead of PVC Id
	// This allows users to reconnect to the same AP from different k8s cluster
	if reuseAccessPointStr, ok := volumeParams[ReuseAccessPointKey]; ok {
		reuseAccessPoint, err = strconv.ParseBool(reuseAccessPointStr)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "Invalid value for reuseAccessPoint parameter")
		}
		if reuseAccessPoint {
			clientToken = get64LenHash(volumeParams[PvcNameKey])
			klog.V(5).Infof("Client token : %s", clientToken)
		}
	}

	var enforceZoneAffinity bool
	if enforceZoneAffinityStr, ok := volumeParams[EnforceZoneAffinity]; ok {
		enforceZoneAffinity, err = strconv.ParseBool(enforceZoneAffinityStr)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "Invalid value for enforceZoneAffinity parameter")
		}
	}

	// enableTagging defaults to true to preserve backward compatibility: the
	// default efs.csi.aws.com/cluster tag is used by customers in IAM condition
	// keys, so existing StorageClasses must keep tagging access points. Setting it
	// to false skips access point tagging entirely, letting customers avoid the
	// throughput limits of tagging every access point.
	enableTagging := true
	if enableTaggingStr, ok := volumeParams[EnableTagging]; ok {
		enableTagging, err = strconv.ParseBool(enableTaggingStr)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "Invalid value for enableTagging parameter")
		}
	}

	if !enableTagging && len(d.tags) != 0 {
		return nil, status.Error(codes.InvalidArgument, "enableTagging is false but the driver is configured with --tags or --extra-tags; set enableTagging=true or remove those flags")
	}

	// With --cluster-name and --cluster-tag-key set, every access point must
	// carry the cluster tag, so a StorageClass cannot opt out of tagging.
	clusterTag := d.clusterTagFor(req.GetSecrets())
	if !enableTagging && clusterTag.enabled() {
		return nil, status.Errorf(codes.InvalidArgument, "enableTagging is false but the driver is configured with --cluster-name and --cluster-tag-key, which require the %s tag on every access point; set enableTagging=true", clusterTag.tagKey)
	}

	if volName == "" {
		return nil, status.Error(codes.InvalidArgument, "Volume name not provided")
	}

	// Volume size is required to match PV to PVC by k8s.
	// Volume size is not consumed by EFS for any purposes.
	volSize := req.GetCapacityRange().GetRequiredBytes()

	volCaps := req.GetVolumeCapabilities()
	if len(volCaps) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Volume capabilities not provided")
	}

	if err := d.isValidVolumeCapabilities(volCaps); err != nil {
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("Volume capabilities not supported: %s", err))
	}
	if err := d.validateFStype(volCaps); err != nil {
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("Volume fstype not supported: %s", err))
	}

	var (
		azName                 string
		basePath               string
		gid                    int64
		gidSpecified           bool
		gidMin                 int64
		gidMax                 int64
		localCloud             cloud.Cloud
		provisioningMode       string
		roleArn                string
		uid                    int64
		uidSpecified           bool
		crossAccountDNSEnabled bool
		fsType                 util.FileSystemType
	)

	//Parse parameters
	accessPointsOptions := &cloud.AccessPointOptions{
		CapacityGiB: volSize,
	}

	value, err := findFileSystemId(ctx, volumeParams)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "Failed to resolve filesystem Id %v", err)
	}

	accessPointsOptions.FileSystemId = value

	if value, ok := volumeParams[ProvisioningMode]; ok {
		provisioningMode = value
		//TODO: Add FS provisioning mode check when implemented
		switch provisioningMode {
		case EFSAccessPointMode:
			fsType = util.FileSystemTypeEFS
		case S3FilesAccessPointMode:
			fsType = util.FileSystemTypeS3Files
		default:
			errStr := "Provisioning mode " + provisioningMode + " is not supported. Only Access point provisioning 'efs-ap' or 's3files-ap' are supported"
			return nil, status.Error(codes.InvalidArgument, errStr)
		}
	} else {
		return nil, status.Errorf(codes.InvalidArgument, "Missing %v parameter", ProvisioningMode)
	}

	// if true, then use sha256 hash of pvcName as clientToken instead of PVC Id
	// This allows users to reconnect to the same AP from different k8s cluster
	if reuseAccessPointStr, ok := volumeParams[ReuseAccessPointKey]; ok {
		if fsType == util.FileSystemTypeS3Files {
			return nil, status.Errorf(codes.InvalidArgument, "Parameter %v is only supported for EFS file systems, not supported for %v file systems", ReuseAccessPointKey, fsType)
		}

		reuseAccessPoint, err = strconv.ParseBool(reuseAccessPointStr)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "Invalid value for reuseAccessPoint parameter")
		}
		if reuseAccessPoint {
			// The reuse client-token is derived from the PVC name only. When the
			// external-provisioner runs without --extra-create-metadata the PVC name
			// is not passed to the driver, so hashing it would collapse every
			// reuse-enabled volume onto the sha256("") token and a single shared
			// access point. Reject an empty identity instead of silently colliding.
			pvcName := volumeParams[PvcNameKey]
			if pvcName == "" {
				return nil, status.Error(codes.InvalidArgument,
					"reuseAccessPoint requires a non-empty PVC name; enable the external-provisioner --extra-create-metadata flag so the PVC name is passed to the driver")
			}
			clientToken = get64LenHash(pvcName)
			klog.V(5).Infof("Client token : %s", clientToken)
		}
	}

	// A file system ARN names the file system's account and Region. The access
	// point is created there, and the volume ID names the file system by ARN, so
	// nodes mount it by ARN and efs-utils chooses the path at each mount.
	var fsArn, fsRegion string
	if strings.HasPrefix(accessPointsOptions.FileSystemId, "arn:") {
		fsArn = accessPointsOptions.FileSystemId
		fsId, region, account, arnFsType, err := parseFileSystemArn(fsArn)
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "Invalid %v %q: %v", FsId, fsArn, err)
		}
		if arnFsType != fsType {
			return nil, status.Errorf(codes.InvalidArgument, "%v %q names an %v file system, but %v is %q", FsId, fsArn, arnFsType, ProvisioningMode, provisioningMode)
		}
		if _, ok := volumeParams[AzName]; ok {
			return nil, status.Errorf(codes.InvalidArgument, "Parameter %v is not supported with a file system ARN: nodes choose the mount path at mount time", AzName)
		}
		// Zone affinity pins pods to the file system's Availability Zone name,
		// which is not a zone of this cluster for a file system in another Region,
		// and can be a different physical zone in another account.
		if enforceZoneAffinity {
			return nil, status.Errorf(codes.InvalidArgument, "Parameter %v is not supported with a file system ARN: use the file system ID for zone affinity in this cluster's account and Region", EnforceZoneAffinity)
		}
		if role := req.GetSecrets()[RoleArn]; role != "" {
			if parsed, err := arn.Parse(role); err != nil || parsed.AccountID != account {
				return nil, status.Errorf(codes.InvalidArgument, "%v must be a role in the file system's account %v, got %q", RoleArn, account, role)
			}
		}
		accessPointsOptions.FileSystemId, fsRegion = fsId, region
	}

	localCloud, roleArn, crossAccountDNSEnabled, err = getCloud(req.GetSecrets(), d, fsRegion)
	if err != nil {
		return nil, err
	}
	if fsArn != "" && crossAccountDNSEnabled {
		return nil, status.Errorf(codes.InvalidArgument, "Secret key %v is not supported with a file system ARN: nodes choose the mount path at mount time", CrossAccount)
	}

	// Parse the StorageClass-driven access point constraints (base path, POSIX
	// uid/gid and gid range).
	basePath, uid, uidSpecified, gid, gidSpecified, gidMin, gidMax, err = parseAccessPointConstraints(volumeParams)
	if err != nil {
		return nil, err
	}

	var accessPoint *cloud.AccessPoint
	//if reuseAccessPoint is true, check for AP with same Root Directory exists in efs
	// if found reuse that AP
	if reuseAccessPoint {
		existingAP, err := localCloud.FindAccessPointByClientToken(ctx, clientToken, accessPointsOptions.FileSystemId, fsType)
		if err != nil {
			return nil, fmt.Errorf("failed to find access point: %v", err)
		}
		if existingAP != nil {
			//AP path already exists
			klog.V(2).Infof("Existing AccessPoint found : %+v", existingAP)

			if err := d.checkClusterTag(clusterTag, existingAP); err != nil {
				return nil, err
			}

			// Enforce the same validation that the CreateAccessPoint ErrAlreadyExists path applies before reusing it.
			if err = validateExistingAccessPoint(existingAP, basePath, gid, gidSpecified, uid, uidSpecified, gidMin, gidMax); err != nil {
				return nil, status.Errorf(codes.AlreadyExists, "Invalid existing access point: %v", err)
			}

			accessPoint = &cloud.AccessPoint{
				AccessPointId: existingAP.AccessPointId,
				FileSystemId:  existingAP.FileSystemId,
				CapacityGiB:   accessPointsOptions.CapacityGiB,
			}

			// Take the lock to prevent this access point from being deleted while creating volume
			if d.lockManager.lockMutex(accessPoint.AccessPointId, ApLockWaitTimeSec*time.Second) {
				defer d.lockManager.unlockMutex(accessPoint.AccessPointId)
			} else {
				return nil, status.Errorf(codes.Internal, "Could not take the lock for existing access point: %v", accessPoint.AccessPointId)
			}
		}
	}

	if accessPoint == nil {
		if enableTagging {
			accessPointsOptions.Tags = d.buildAccessPointTags(clusterTag)
		} else {
			klog.V(4).Infof("enableTagging=false: skipping access point tagging for volume %s", volName)
		}

		if value, ok := volumeParams[DirectoryPerms]; ok {
			accessPointsOptions.DirectoryPerms = value
		}

		// Storage class parameter `az` selects a specific AZ's mount target for cross-account mount
		if value, ok := volumeParams[AzName]; ok {
			if fsType != util.FileSystemTypeEFS {
				return nil, status.Errorf(codes.InvalidArgument, "Parameter %v is only supported for EFS file systems, not supported for %v file systems", AzName, fsType)
			}
			azName = value
		}

		// With dynamic uid/gid provisioning we can save a call to describe FS, as list APs fails if FS ID does not exist
		var accessPoints []*cloud.AccessPoint
		if uid == -1 || gid == -1 {
			accessPoints, err = localCloud.ListAccessPoints(ctx, accessPointsOptions.FileSystemId, fsType)
		}
		if err != nil {
			if err == cloud.ErrAccessDenied {
				return nil, status.Errorf(codes.Unauthenticated, "Access Denied. Please ensure you have the right AWS permissions: %v", err)
			}
			if err == cloud.ErrNotFound {
				return nil, status.Errorf(codes.InvalidArgument, "File System does not exist: %v", err)
			}
			return nil, status.Errorf(codes.Internal, "Failed to fetch Access Points or Describe File System: %v", err)
		}

		var allocatedGid int64
		if uid == -1 || gid == -1 {
			allocatedGid, err = d.gidAllocator.getNextGid(accessPointsOptions.FileSystemId, accessPoints, gidMin, gidMax)
			if err != nil {
				return nil, err
			}
		}
		if uid == -1 {
			uid = allocatedGid
		}
		if gid == -1 {
			gid = allocatedGid
		}

		rootDirName := volName
		// Check if a custom structure should be imposed on the access point directory
		if value, ok := volumeParams[SubPathPattern]; ok {
			// Try and construct the root directory and check it only contains supported components
			val, err := interpolateRootDirectoryName(value, volumeParams)
			if err == nil {
				klog.Infof("Using user-specified structure for access point directory.")
				rootDirName = val
				if value, ok := volumeParams[EnsureUniqueDirectory]; ok {
					if ensureUniqueDirectory, err := strconv.ParseBool(value); !ensureUniqueDirectory && err == nil {
						klog.Infof("Not appending PVC UID to path.")
					} else {
						klog.Infof("Appending PVC UID to path.")
						rootDirName = fmt.Sprintf("%s-%s", val, uuid.New().String())
					}
				} else {
					klog.Infof("Appending PVC UID to path.")
					rootDirName = fmt.Sprintf("%s-%s", val, uuid.New().String())
				}
			} else {
				return nil, err
			}
		} else {
			klog.Infof("Using PV name for access point directory.")
		}

		rootDir := path.Join("/", basePath, rootDirName)
		if ok, err := validatePathRequirements(rootDir); !ok {
			return nil, err
		}

		klog.Infof("Using %v as the access point directory.", rootDir)

		accessPointsOptions.Uid = uid
		accessPointsOptions.Gid = gid
		accessPointsOptions.DirectoryPath = rootDir

		accessPoint, err = localCloud.CreateAccessPoint(ctx, clientToken, accessPointsOptions, fsType)
		if err != nil {
			if err == cloud.ErrAccessDenied {
				return nil, status.Errorf(codes.Unauthenticated, "Access Denied. Please ensure you have the right AWS permissions: %v", err)
			} else if err == cloud.ErrAlreadyExists {
				klog.V(4).Infof("Access point already exists for client token %s. Retrieving existing access point details.", clientToken)
				existingAccessPoint, err := localCloud.FindAccessPointByClientToken(ctx, clientToken, accessPointsOptions.FileSystemId, fsType)
				if err != nil {
					return nil, fmt.Errorf("Error attempting to retrieve existing access point for client token %s: %v", clientToken, err)
				}
				if existingAccessPoint == nil {
					return nil, fmt.Errorf("No access point for client token %s was returned: %v", clientToken, err)
				}
				if err := d.checkClusterTag(clusterTag, existingAccessPoint); err != nil {
					return nil, err
				}
				err = validateExistingAccessPoint(existingAccessPoint, basePath, gid, gidSpecified, uid, uidSpecified, gidMin, gidMax)
				if err != nil {
					return nil, status.Errorf(codes.AlreadyExists, "Invalid existing access point: %v", err)
				}
				accessPoint = existingAccessPoint
			} else {
				return nil, status.Errorf(codes.Internal, "Failed to create Access point in File System %v : %v", accessPointsOptions.FileSystemId, err)
			}
		}

		// Lock on the new access point to prevent accidental deletion before creation is done
		if d.lockManager.lockMutex(accessPoint.AccessPointId, ApLockWaitTimeSec*time.Second) {
			defer d.lockManager.unlockMutex(accessPoint.AccessPointId)
		} else {
			return nil, status.Errorf(codes.Internal, "Could not take the lock after creating access point: %v", accessPoint.AccessPointId)
		}
	}

	volContext := map[string]string{}

	// Mount target addresses are only resolved for a bare file system ID; a
	// volume that names its file system by ARN leaves the path to efs-utils.
	if fsType == util.FileSystemTypeEFS && fsArn == "" {
		// Enable cross-account dns resolution or fetch mount target Ip for cross-account mount
		if roleArn != "" {
			if crossAccountDNSEnabled {
				// This option indicates the customer would like to use DNS to resolve
				// the cross-account mount target ip address (in order to mount to
				// the same AZ-ID as the client instance); mounttargetip should
				// not be used as a mount option in this case.
				volContext[CrossAccount] = strconv.FormatBool(true)
			} else if azName != "" {
				// Use the specified AZ's mount target.
				mountTarget, err := localCloud.DescribeMountTargets(ctx, accessPointsOptions.FileSystemId, azName, fsType)
				if err != nil {
					return nil, status.Errorf(codes.Internal, "Failed to describe mount targets for file system %v in AZ %v: %v", accessPointsOptions.FileSystemId, azName, err)
				}
				volContext[MountTargetIp] = mountTarget.IPAddress
			} else {
				// No az specified and crossaccount DNS disabled: fetch all mount targets
				// and pass the AZ→IP map, keyed by both AZ ID and AZ name, so each node can
				// pick its own AZ's mount target.
				ipMapJSON, err := buildMountTargetIPMap(ctx, localCloud, accessPointsOptions.FileSystemId)
				if err != nil {
					return nil, status.Errorf(codes.Internal, "Failed to build mount target IP map for file system %v: %v", accessPointsOptions.FileSystemId, err)
				}
				volContext[MountTargetIpMap] = ipMapJSON
			}

		}
	}

	// Build topology constraints for One Zone EFS filesystems when enforceZoneAffinity is set
	var topology []*csi.Topology
	var fsInfo *cloud.FileSystem

	if enforceZoneAffinity {
		fsInfo, err = localCloud.DescribeFileSystem(ctx, accessPointsOptions.FileSystemId, fsType)
		if err != nil {
			klog.Errorf("Failed to describe file system %v: %v", accessPointsOptions.FileSystemId, err)
			if err == cloud.ErrAccessDenied {
				return nil, status.Errorf(codes.Unauthenticated, "Access Denied. Please ensure you have the right AWS permissions: %v", err)
			}
			if err == cloud.ErrNotFound {
				return nil, status.Errorf(codes.InvalidArgument, "File System does not exist: %v", err)
			}
			return nil, status.Errorf(codes.Internal, "Failed to describe file system for one zone AZ discovery: %v", err)
		}
		top := util.BuildTopology(fsInfo.AvailabilityZoneName)
		if top != nil {
			topology = []*csi.Topology{top}
		}
	}

	return &csi.CreateVolumeResponse{
		Volume: &csi.Volume{
			CapacityBytes:      volSize,
			VolumeId:           buildVolumeId(fsType, volumeFileSystem(accessPointsOptions.FileSystemId, fsArn), accessPoint.AccessPointId),
			VolumeContext:      volContext,
			AccessibleTopology: topology,
		},
	}, nil
}

func (d *Driver) DeleteVolume(ctx context.Context, req *csi.DeleteVolumeRequest) (*csi.DeleteVolumeResponse, error) {
	var (
		localCloud             cloud.Cloud
		roleArn                string
		crossAccountDNSEnabled bool
		err                    error
	)

	klog.V(4).Infof("DeleteVolume: called with args %+v", util.SanitizeRequest(*req))
	volId := req.GetVolumeId()
	if volId == "" {
		return nil, status.Error(codes.InvalidArgument, "Volume ID not provided")
	}

	volHandle, err := parseVolumeHandle(volId)
	if err != nil {
		//Returning success for an invalid volume ID. See here - https://github.com/kubernetes-csi/csi-test/blame/5deb83d58fea909b2895731d43e32400380aae3c/pkg/sanity/controller.go#L733
		klog.V(5).Infof("DeleteVolume: Failed to parse volumeID: %v, err: %v, returning success", volId, err)
		return &csi.DeleteVolumeResponse{}, nil
	}
	fileSystemId, accessPointId, fsType := volHandle.FsId, volHandle.ApId, volHandle.FsType

	// CreateVolume created the access point in the Region of a file system ARN;
	// delete it there, with the same provisioner Secret. parseVolumeHandle has
	// already parsed the ARN, so its Region is known or the ID was rejected.
	localCloud, roleArn, crossAccountDNSEnabled, err = getCloud(req.GetSecrets(), d, volHandle.FsRegion)
	if err != nil {
		return nil, err
	}

	if accessPointId == "" {
		klog.V(5).Infof("DeleteVolume: No Access Point for volume %v, returning success", volId)
		return &csi.DeleteVolumeResponse{}, nil
	}

	// Lock on the access point ID to ensure a retry won't race with the in-progress deletion
	if d.lockManager.lockMutex(accessPointId, ApLockWaitTimeSec*time.Second) {
		defer d.lockManager.unlockMutex(accessPointId)
	} else {
		return nil, status.Errorf(codes.Internal, "Could not take the lock to delete access point: %v", accessPointId)
	}

	//TODO: Add Delete File System when FS provisioning is implemented
	// Delete access point root directory if delete-access-point-root-dir is set.
	if d.deleteAccessPointRootDir {
		fsRoot := TempMountPathPrefix + "/" + accessPointId
		deleteCompleted := false

		// Ensure the volume is cleaned up properly in case of an incomplete deletion
		defer func() {
			if !deleteCompleted {
				// Check if the FS is still mounted
				isNotMounted, err := d.mounter.IsLikelyNotMountPoint(fsRoot)
				if err != nil {
					return // Skip cleanup, we can't verify mount status
				}

				if !isNotMounted {
					if err := d.mounter.Unmount(fsRoot); err != nil {
						klog.Warningf("Failed to unmount %v: %v", fsRoot, err)
						return // Don't remove any data if the unmount fails
					}
				}

				// Only try folder removal if the unmount succeeded or wasn't mounted
				// If the directory already doesn't exist it will be treated as success
				if err := os.Remove(fsRoot); err != nil && !os.IsNotExist(err) {
					klog.Warningf("Failed to remove %v: %v", fsRoot, err)
				}
			}
		}()

		// Check if Access point exists.
		// If access point exists, retrieve its root directory and delete it/
		accessPoint, err := localCloud.DescribeAccessPoint(ctx, accessPointId, fileSystemId, fsType)
		if err != nil {
			if err == cloud.ErrAccessDenied {
				return nil, status.Errorf(codes.Unauthenticated, "Access Denied. Please ensure you have the right AWS permissions: %v", err)
			}
			if err == cloud.ErrNotFound {
				klog.V(5).Infof("DeleteVolume: Access Point %v not found, returning success", accessPointId)
				return &csi.DeleteVolumeResponse{}, nil
			}
			return nil, status.Errorf(codes.Internal, "Could not get describe Access Point: %v , error: %v", accessPointId, err)
		}

		// Never remove the root directory of an access point that is not tagged
		// for this cluster.
		if clusterTag := d.clusterTagFor(req.GetSecrets()); clusterTag.enforce() {
			if accessPoint.Tags == nil {
				tags, err := localCloud.GetAccessPointTags(ctx, accessPointId, fsType)
				if err != nil {
					return nil, status.Errorf(codes.Internal, "Could not read tags of Access Point %v: %v", accessPointId, err)
				}
				accessPoint.Tags = tags
			}
			if err := d.checkClusterTag(clusterTag, accessPoint); err != nil {
				return nil, err
			}
		}

		//Mount File System at it root and delete access point root directory
		mountOptions := []string{"tls", "iam"}
		// An ARN volume is mounted by ARN, and efs-utils chooses the path.
		if fsType == util.FileSystemTypeEFS && volHandle.FsArn == "" {
			if roleArn != "" {
				if crossAccountDNSEnabled {
					// Connect via dns rather than mounttargetip
					mountOptions = append(mountOptions, CrossAccount)
				} else {
					// Resolve mount target IP for cross-account cleanup mount.
					mountTargets, err := localCloud.DescribeAvailableMountTargets(ctx, fileSystemId)
					if err != nil {
						klog.Warningf("DeleteVolume: failed to describe mount targets for %v: %v", fileSystemId, err)
					} else if ip := selectMountTargetIP(mountTargets, d.cloud.GetMetadata().GetAvailabilityZoneId(), d.cloud.GetMetadata().GetAvailabilityZone()); ip != "" {
						mountOptions = append(mountOptions, MountTargetIp+"="+ip)
					}
				}
			}
		}

		// Create the target directory, This won't fail if it already exists
		if err := d.mounter.MakeDir(fsRoot); err != nil {
			return nil, status.Errorf(codes.Internal, "Could not create dir %q: %v", fsRoot, err)
		}

		// Only attempt to mount the target filesystem if its not already mounted
		isNotMounted, err := d.mounter.IsLikelyNotMountPoint(fsRoot)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "Could not check if %q is mounted: %v", fsRoot, err)
		}
		if isNotMounted {
			// Mount the file system as the volume ID names it: the ARN for an ARN volume ID.
			if err := d.mounter.Mount(volHandle.device(), fsRoot, fsType.String(), mountOptions); err != nil {
				return nil, status.Errorf(codes.Internal, "Could not mount %q at %q: %v", volHandle.device(), fsRoot, err)
			}
		}

		// Before removing, ensure the removal path exists and is a directory
		apRootPath := fsRoot + accessPoint.AccessPointRootDir
		if pathInfo, err := d.mounter.Stat(apRootPath); err == nil && !os.IsNotExist(err) && pathInfo.IsDir() {
			klog.Infof("DeleteVolume: DELETING root directory for access point %s on filesystem %s", accessPointId, fileSystemId)
			err = os.RemoveAll(apRootPath)
			if err != nil {
				klog.Errorf("DeleteVolume: RemoveAll for access point %s FAILED: %v", accessPointId, err)
			} else {
				klog.Infof("DeleteVolume: RemoveAll for access point %s SUCCEEDED - directory deleted from filesystem %s", accessPointId, fileSystemId)
			}
		}
		if err != nil {
			return nil, status.Errorf(codes.Internal, "Could not delete access point root directory %q: %v", accessPoint.AccessPointRootDir, err)
		}
		err = d.mounter.Unmount(fsRoot)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "Could not unmount %q: %v", fsRoot, err)
		}
		err = os.Remove(fsRoot)
		if err != nil && !os.IsNotExist(err) {
			return nil, status.Errorf(codes.Internal, "Could not delete %q: %v", fsRoot, err)
		}

		//Mark the delete as complete, Nothing needs cleanup in the deferred function
		deleteCompleted = true
	}

	// Delete access point
	if err = localCloud.DeleteAccessPoint(ctx, accessPointId, fsType); err != nil {
		if err == cloud.ErrAccessDenied {
			return nil, status.Errorf(codes.Unauthenticated, "Access Denied. Please ensure you have the right AWS permissions: %v", err)
		}
		if err == cloud.ErrNotFound {
			klog.V(5).Infof("DeleteVolume: Access Point not found, returning success")
			return &csi.DeleteVolumeResponse{}, nil
		}
		return nil, status.Errorf(codes.Internal, "Failed to Delete volume %v: %v", volId, err)
	}

	return &csi.DeleteVolumeResponse{}, nil
}

func (d *Driver) ControllerPublishVolume(ctx context.Context, req *csi.ControllerPublishVolumeRequest) (*csi.ControllerPublishVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) ControllerUnpublishVolume(ctx context.Context, req *csi.ControllerUnpublishVolumeRequest) (*csi.ControllerUnpublishVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) ValidateVolumeCapabilities(ctx context.Context, req *csi.ValidateVolumeCapabilitiesRequest) (*csi.ValidateVolumeCapabilitiesResponse, error) {
	klog.V(4).Infof("ValidateVolumeCapabilities: called with args %+v", util.SanitizeRequest(*req))
	volId := req.GetVolumeId()
	if volId == "" {
		return nil, status.Error(codes.InvalidArgument, "Volume ID not provided")
	}

	volCaps := req.GetVolumeCapabilities()
	if len(volCaps) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Volume capabilities not provided")
	}

	_, _, _, _, err := parseVolumeId(volId)
	if err != nil {
		return nil, status.Errorf(codes.NotFound, "Volume not found, err: %v", err)
	}

	var confirmed *csi.ValidateVolumeCapabilitiesResponse_Confirmed
	if err := d.isValidVolumeCapabilities(volCaps); err == nil {
		confirmed = &csi.ValidateVolumeCapabilitiesResponse_Confirmed{VolumeCapabilities: volCaps}
	}
	return &csi.ValidateVolumeCapabilitiesResponse{
		Confirmed: confirmed,
	}, nil
}

func (d *Driver) ListVolumes(ctx context.Context, req *csi.ListVolumesRequest) (*csi.ListVolumesResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) GetCapacity(ctx context.Context, req *csi.GetCapacityRequest) (*csi.GetCapacityResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) ControllerGetCapabilities(ctx context.Context, req *csi.ControllerGetCapabilitiesRequest) (*csi.ControllerGetCapabilitiesResponse, error) {
	klog.V(4).Infof("ControllerGetCapabilities: called with args %+v", util.SanitizeRequest(*req))
	var caps []*csi.ControllerServiceCapability
	for _, cap := range controllerCaps {
		c := &csi.ControllerServiceCapability{
			Type: &csi.ControllerServiceCapability_Rpc{
				Rpc: &csi.ControllerServiceCapability_RPC{
					Type: cap,
				},
			},
		}
		caps = append(caps, c)
	}
	return &csi.ControllerGetCapabilitiesResponse{Capabilities: caps}, nil
}

func (d *Driver) CreateSnapshot(ctx context.Context, req *csi.CreateSnapshotRequest) (*csi.CreateSnapshotResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) DeleteSnapshot(ctx context.Context, req *csi.DeleteSnapshotRequest) (*csi.DeleteSnapshotResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) ListSnapshots(ctx context.Context, req *csi.ListSnapshotsRequest) (*csi.ListSnapshotsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) ControllerExpandVolume(ctx context.Context, req *csi.ControllerExpandVolumeRequest) (*csi.ControllerExpandVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) ControllerGetVolume(ctx context.Context, req *csi.ControllerGetVolumeRequest) (*csi.ControllerGetVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) ControllerModifyVolume(ctx context.Context, req *csi.ControllerModifyVolumeRequest) (*csi.ControllerModifyVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

// getCloud returns the AWS clients for a provisioner call: the driver's own, or
// new ones when the Secret names a role (awsRoleArn) or region is not the
// driver's Region. An empty region means the driver's Region.
func getCloud(secrets map[string]string, driver *Driver, region string) (cloud.Cloud, string, bool, error) {

	var localCloud cloud.Cloud
	var roleArn string
	var externalId string
	var crossAccountDNSEnabled bool
	var err error

	// Fetch aws role ARN for cross account mount from CSI secrets. Link to CSI secrets below
	// https://kubernetes-csi.github.io/docs/secrets-and-credentials.html#csi-operation-secrets
	if value, ok := secrets[RoleArn]; ok {
		roleArn = value
	}
	if value, ok := secrets[ExternalId]; ok {
		externalId = value
	}

	if value, ok := secrets[CrossAccount]; ok {
		crossAccountDNSEnabled, err = strconv.ParseBool(value)
		if err != nil {
			return nil, "", false, status.Error(codes.InvalidArgument, "crossaccount parameter must have boolean value.")
		}
	} else {
		crossAccountDNSEnabled = false
	}

	if roleArn != "" || (region != "" && region != driver.cloud.GetMetadata().GetRegion()) {
		newCloud := driver.newCloud
		if newCloud == nil {
			newCloud = cloud.NewCloudInRegion
		}
		localCloud, err = newCloud(roleArn, externalId, region, driver.adaptiveRetryMode)
		if err != nil {
			return nil, "", false, status.Errorf(codes.Unauthenticated, "Unable to initialize aws cloud: %v. Please verify role has the correct AWS permissions for cross account mount", err)
		}
	} else {
		localCloud = driver.cloud
	}

	return localCloud, roleArn, crossAccountDNSEnabled, nil
}

func interpolateRootDirectoryName(rootDirectoryPath string, volumeParams map[string]string) (string, error) {
	r := strings.NewReplacer(createListOfVariableSubstitutions(volumeParams)...)
	result := r.Replace(rootDirectoryPath)

	// Check if any templating characters still exist
	if strings.Contains(result, "${") || strings.Contains(result, "}") {
		return "", status.Errorf(codes.InvalidArgument,
			"Path specified \"%v\" contains invalid elements. Can only contain %v", rootDirectoryPath,
			getSupportedComponentNames())
	}
	return result, nil
}

func createListOfVariableSubstitutions(volumeParams map[string]string) []string {
	variableSubstitutions := make([]string, 2*len(subPathPatternComponents))
	i := 0
	for key, volumeParamsKey := range subPathPatternComponents {
		variableSubstitutions[i] = "${" + key + "}"
		variableSubstitutions[i+1] = volumeParams[volumeParamsKey]
		i += 2
	}
	return variableSubstitutions
}

// buildMountTargetIPMap fetches all available mount targets and returns a JSON-encoded AZ→IP map.
// Each mount target is written under both its AZ ID and its AZ name (the two formats cannot
// collide). Nodes look up their AZ ID first because AZ names map to different physical AZs in
// different AWS accounts, while AZ IDs are consistent across accounts (cross-account mounts).
// The AZ name keys keep nodes without an AZ ID, and nodes running older driver versions that
// only look up by AZ name, on the same behavior as before.
func buildMountTargetIPMap(ctx context.Context, c cloud.Cloud, fileSystemId string) (string, error) {
	mountTargets, err := c.DescribeAvailableMountTargets(ctx, fileSystemId)
	if err != nil {
		return "", err
	}
	ipMap := make(map[string]string, 2*len(mountTargets))
	for _, mt := range mountTargets {
		if mt.AZId != "" {
			ipMap[mt.AZId] = mt.IPAddress
		}
		if mt.AZName != "" {
			ipMap[mt.AZName] = mt.IPAddress
		}
	}
	jsonBytes, err := json.Marshal(ipMap)
	if err != nil {
		return "", fmt.Errorf("failed to marshal mount target IP map: %v", err)
	}
	return string(jsonBytes), nil
}

// selectMountTargetIP picks the mount target IP for the given preferredAZId, then preferredAZ.
// AZ ID is preferred because the mount targets may belong to another AWS account, where the
// same AZ name can map to a different physical AZ.
// If no mount target exists in the preferred AZ, it falls back to any available mount target.
func selectMountTargetIP(mountTargets []*cloud.MountTarget, preferredAZId, preferredAZ string) string {
	if len(mountTargets) == 0 {
		return ""
	}
	if preferredAZId != "" {
		for _, mt := range mountTargets {
			if mt.AZId == preferredAZId {
				return mt.IPAddress
			}
		}
	}
	for _, mt := range mountTargets {
		if mt.AZName == preferredAZ {
			return mt.IPAddress
		}
	}
	// Fall back to first available mount target
	return mountTargets[0].IPAddress
}

func getSupportedComponentNames() []string {
	keys := make([]string, len(subPathPatternComponents))

	i := 0
	for key := range subPathPatternComponents {
		keys[i] = key
		i++
	}
	sort.Strings(keys)
	return keys
}

func validatePathRequirements(proposedPath string) (bool, error) {
	if len(proposedPath) > 100 {
		// Check the proposed path is 100 characters or fewer
		return false, status.Errorf(codes.InvalidArgument, "Proposed path '%s' exceeds file system limit of 100 characters", proposedPath)
	} else if strings.Count(proposedPath, "/") > 5 {
		// Check the proposed path contains at most 4 subdirectories
		return false, status.Errorf(codes.InvalidArgument, "Proposed path '%s' file system limit of 4 subdirectories", proposedPath)
	} else {
		return true, nil
	}
}

// parseAccessPointConstraints parses the StorageClass parameters that define
// the requested access point's base path and POSIX identity.
func parseAccessPointConstraints(volumeParams map[string]string) (basePath string, uid int64, uidSpecified bool, gid int64, gidSpecified bool, gidMin int64, gidMax int64, err error) {
	uid = -1
	if value, ok := volumeParams[Uid]; ok {
		uid, err = strconv.ParseInt(value, 10, 64)
		if err != nil {
			return "", 0, false, 0, false, 0, 0, status.Errorf(codes.InvalidArgument, "Failed to parse invalid %v: %v", Uid, err)
		}
		if uid < 0 {
			return "", 0, false, 0, false, 0, 0, status.Errorf(codes.InvalidArgument, "%v must be greater or equal than 0", Uid)
		}
		uidSpecified = true
	}

	gid = -1
	if value, ok := volumeParams[Gid]; ok {
		gid, err = strconv.ParseInt(value, 10, 64)
		if err != nil {
			return "", 0, false, 0, false, 0, 0, status.Errorf(codes.InvalidArgument, "Failed to parse invalid %v: %v", Gid, err)
		}
		if gid < 0 {
			return "", 0, false, 0, false, 0, 0, status.Errorf(codes.InvalidArgument, "%v must be greater or equal than 0", Gid)
		}
		gidSpecified = true
	}

	if value, ok := volumeParams[GidMin]; ok {
		gidMin, err = strconv.ParseInt(value, 10, 64)
		if err != nil {
			return "", 0, false, 0, false, 0, 0, status.Errorf(codes.InvalidArgument, "Failed to parse invalid %v: %v", GidMin, err)
		}
		if gidMin <= 0 {
			return "", 0, false, 0, false, 0, 0, status.Errorf(codes.InvalidArgument, "%v must be greater than 0", GidMin)
		}
	}

	if value, ok := volumeParams[GidMax]; ok {
		// Ensure GID min is provided with GID max
		if gidMin == 0 {
			return "", 0, false, 0, false, 0, 0, status.Errorf(codes.InvalidArgument, "Missing %v parameter", GidMin)
		}
		gidMax, err = strconv.ParseInt(value, 10, 64)
		if err != nil {
			return "", 0, false, 0, false, 0, 0, status.Errorf(codes.InvalidArgument, "Failed to parse invalid %v: %v", GidMax, err)
		}
		if gidMax <= gidMin {
			return "", 0, false, 0, false, 0, 0, status.Errorf(codes.InvalidArgument, "%v must be greater than %v", GidMax, GidMin)
		}
	} else {
		// Ensure GID max is provided with GID min
		if gidMin != 0 {
			return "", 0, false, 0, false, 0, 0, status.Errorf(codes.InvalidArgument, "Missing %v parameter", GidMax)
		}
	}

	// Assign default GID ranges if not provided
	if gidMin == 0 && gidMax == 0 {
		gidMin = DefaultGidMin
		gidMax = DefaultGidMax
	}

	if value, ok := volumeParams[BasePath]; ok {
		basePath = value
	}

	return basePath, uid, uidSpecified, gid, gidSpecified, gidMin, gidMax, nil
}

func get64LenHash(text string) string {
	h := sha256.New()
	h.Write([]byte(text))
	return fmt.Sprintf("%x", h.Sum(nil))
}

// clusterTagFor returns the cluster tag settings for a request. Requests whose
// secrets set awsRoleArn act in another account as that account's role, so
// isolation there is up to that account's IAM: they get no cluster tag and no
// enforce checks.
func (d *Driver) clusterTagFor(secrets map[string]string) clusterTagConfig {
	if secrets[RoleArn] != "" {
		return clusterTagConfig{isolation: ClusterTagIsolationDisable}
	}
	return d.clusterTag
}

// buildAccessPointTags returns the tags applied to a new access point: the
// default efs.csi.aws.com/cluster tag, then the operator-provided tags from
// --tags and --extra-tags, then the cluster tag when clusterTag is enabled.
// Option validation keeps the operator-provided tags from setting the cluster
// tag key.
func (d *Driver) buildAccessPointTags(clusterTag clusterTagConfig) map[string]string {
	tags := map[string]string{
		DefaultTagKey: DefaultTagValue,
	}
	for k, v := range d.tags {
		tags[k] = v
	}
	for k, v := range clusterTag.tag() {
		tags[k] = v
	}
	return tags
}

// checkClusterTag rejects a discovered access point that does not carry this
// cluster's tag value when clusterTag is in enforce. In every other state it
// accepts the access point.
func (d *Driver) checkClusterTag(clusterTag clusterTagConfig, ap *cloud.AccessPoint) error {
	if !clusterTag.enforce() || clusterTag.matches(ap.Tags) {
		return nil
	}
	klog.InfoS("ignoring resource not tagged for this cluster", "resource", ap.AccessPointId, "tagKey", clusterTag.tagKey, "clusterName", clusterTag.clusterName, "tagValue", ap.Tags[clusterTag.tagKey])
	return status.Errorf(codes.FailedPrecondition, "access point %s is not tagged %s=%s; it is ignored because --cluster-tag-isolation=enforce", ap.AccessPointId, clusterTag.tagKey, clusterTag.clusterName)
}

func validateExistingAccessPoint(existingAccessPoint *cloud.AccessPoint, basePath string, gid int64, gidSpecified bool, uid int64, uidSpecified bool, gidMin int64, gidMax int64) error {
	normalizedBasePath := strings.Trim(basePath, "/")
	normalizedAccessPointPath := strings.Trim(existingAccessPoint.AccessPointRootDir, "/")
	if normalizedBasePath != "" &&
		normalizedAccessPointPath != normalizedBasePath &&
		!strings.HasPrefix(normalizedAccessPointPath, normalizedBasePath+"/") {
		return fmt.Errorf("access point found but has different base path than what's specified in storage class")
	}

	if existingAccessPoint.PosixUser == nil {
		return fmt.Errorf("Access point found but PosixUser is nil")
	}

	if gidSpecified {
		if existingAccessPoint.PosixUser.Gid != gid {
			return fmt.Errorf("Access point found but its GID is incorrect")
		}
	} else {
		if existingAccessPoint.PosixUser.Gid < gidMin || existingAccessPoint.PosixUser.Gid > gidMax {
			return fmt.Errorf("Access point found but its GID is outside the specified range")
		}
	}

	if uidSpecified {
		if existingAccessPoint.PosixUser.Uid != uid {
			return fmt.Errorf("Access point found but its UID is incorrect")
		}
	} else {
		if existingAccessPoint.PosixUser.Uid < gidMin || existingAccessPoint.PosixUser.Uid > gidMax {
			return fmt.Errorf("Access point found but its UID is outside the specified range")
		}
	}

	return nil
}

// volumeFileSystem is the file system part of a volume ID: the ARN when the
// StorageClass names the file system by ARN, otherwise the file system ID.
func volumeFileSystem(fileSystemId, fsArn string) string {
	if fsArn != "" {
		return fsArn
	}
	return fileSystemId
}
