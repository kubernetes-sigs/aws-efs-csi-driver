/*
Copyright 2026 The Kubernetes Authors.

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

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	ginkgo "github.com/onsi/ginkgo/v2"
	v1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kubernetes/test/e2e/framework"
	"k8s.io/kubernetes/test/e2e/framework/kubectl"
	e2epod "k8s.io/kubernetes/test/e2e/framework/pod"
	e2epv "k8s.io/kubernetes/test/e2e/framework/pv"
	admissionapi "k8s.io/pod-security-admission/api"

	"github.com/kubernetes-sigs/aws-efs-csi-driver/pkg/util"
)

// Endpoint test parameters, set by flags in e2e_test.go.
var (
	// EndpointFileSystemId and EndpointS3FilesFileSystemId name existing file
	// systems with no mount target that the cluster's nodes can reach, and
	// whose policies already let the nodes mount them. When empty and
	// CreateEndpointFileSystems is true, the tests create the file systems
	// without mount targets, set their policies, and delete them at the end.
	EndpointFileSystemId        string
	EndpointS3FilesFileSystemId string
	CreateEndpointFileSystems   bool
	// EndpointIAMServiceSuffix is the suffix of the endpoint IAM services
	// (elasticfilesystem-<suffix>, s3files-<suffix>) in the policies the tests
	// set on the file systems they create.
	EndpointIAMServiceSuffix string
)

const (
	// endpointMountTimeout bounds how long a pod waits for an endpoint mount.
	// It allows more than the pod start timeout for the first mounts of the
	// file systems that the tests create.
	endpointMountTimeout = 10 * time.Minute
	// endpointModeLog is what efs-utils logs when it mounts through an endpoint.
	endpointModeLog = "Using endpoint mode to mount filesystem"
)

// endpointFileSystem is a file system that the nodes can reach only through an
// endpoint.
type endpointFileSystem struct {
	fsType  util.FileSystemType
	id      string
	arn     string
	created bool
	s3Files *S3FilesResources
}

var _ = ginkgo.Describe("[efs-csi] [endpoint]", ginkgo.Ordered, ginkgo.ContinueOnFailure, ginkgo.Label("Endpoint"), func() {
	f := framework.NewDefaultFramework("efs-endpoint")
	f.NamespacePodSecurityEnforceLevel = admissionapi.LevelPrivileged

	fileSystems := map[util.FileSystemType]*endpointFileSystem{}

	ginkgo.BeforeAll(func() {
		ids := map[util.FileSystemType]string{
			util.FileSystemTypeEFS:     EndpointFileSystemId,
			util.FileSystemTypeS3Files: EndpointS3FilesFileSystemId,
		}
		for _, config := range fileSystemTestConfigs {
			fileSystems[config.FSType] = &endpointFileSystem{fsType: config.FSType, id: ids[config.FSType]}
		}
		ginkgo.DeferCleanup(func() {
			framework.ExpectNoError(deleteEndpointFileSystems(fileSystems), "deleting endpoint file systems")
		})
		framework.ExpectNoError(setupEndpointFileSystems(fileSystems), "setting up endpoint file systems")
	})

	for _, config := range fileSystemTestConfigs {
		config := config
		ginkgo.Context(fmt.Sprintf("[%s]", config.FSType), func() {
			var fs *endpointFileSystem
			ginkgo.BeforeEach(func() {
				fs = fileSystems[config.FSType]
			})

			ginkgo.It("should mount a static volume by file system ID through an endpoint", func() {
				testEndpointStaticVolume(f, fs, staticEndpointVolumeHandle(fs.fsType, fs.id))
			})

			ginkgo.It("should mount a static volume by file system ARN through an endpoint", func() {
				testEndpointStaticVolume(f, fs, fs.arn)
			})

			ginkgo.It("should dynamically provision a volume from a file system ID and mount it through an endpoint", func() {
				testEndpointDynamicVolume(f, fs, config, fs.id)
			})

			ginkgo.It("should dynamically provision a volume from a file system ARN and mount it through an endpoint", func() {
				testEndpointDynamicVolume(f, fs, config, fs.arn)
			})
		})
	}
})

// setupEndpointFileSystems creates the file systems that were not given, without
// mount targets, and sets their policies. It checks that every file system,
// given or created, has no mount target, and looks up its ARN.
func setupEndpointFileSystems(fileSystems map[util.FileSystemType]*endpointFileSystem) error {
	c := NewCloud(Region)
	var toCreate []*endpointFileSystem
	for _, fs := range fileSystems {
		if fs.id != "" {
			continue
		}
		if !CreateEndpointFileSystems || Region == "" || ClusterName == "" {
			return fmt.Errorf("no %s file system for the endpoint tests: set --endpoint-%sfile-system-id, or set --region and --cluster-name with --create-endpoint-file-systems", fs.fsType, endpointFlagInfix(fs.fsType))
		}
		toCreate = append(toCreate, fs)
	}

	// Creating a file system takes minutes, so create them concurrently. Each
	// goroutine only records its result, so a file system that was created is
	// deleted at cleanup even if another one failed.
	var wg sync.WaitGroup
	errs := make([]error, len(toCreate))
	for i, fs := range toCreate {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer ginkgo.GinkgoRecover()
			opts := CreateOptions{
				Name:        "efs-csi-e2e-endpoint",
				ClusterName: ClusterName,
				// Part of the S3 bucket name, which can have at most 63 characters.
				CreationToken: ClusterName + "-ep",
			}
			ginkgo.By(fmt.Sprintf("Creating %s file system with no mount targets in region %q", fs.fsType, Region))
			if fs.fsType == util.FileSystemTypeEFS {
				id, err := c.CreateFileSystem(opts)
				if id != "" {
					fs.id, fs.created = id, true
				}
				errs[i] = err
				return
			}
			resources, err := c.CreateS3FilesFileSystem(opts)
			if resources != nil {
				fs.id, fs.created, fs.s3Files = resources.FileSystemId, true, resources
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}

	var account string
	for _, fs := range fileSystems {
		count, err := c.MountTargetCount(fs.fsType, fs.id)
		if err != nil {
			return fmt.Errorf("listing mount targets of %s: %w", fs.id, err)
		}
		if count != 0 {
			return fmt.Errorf("%s file system %s has %d mount targets; the endpoint tests need one with none", fs.fsType, fs.id, count)
		}
		if fs.arn, err = c.FileSystemArn(fs.fsType, fs.id); err != nil {
			return fmt.Errorf("getting the ARN of %s: %w", fs.id, err)
		}
		framework.Logf("Endpoint %s file system: %s (created: %v)", fs.fsType, fs.arn, fs.created)
		if !fs.created {
			continue
		}
		if account == "" {
			if account, err = c.AccountId(); err != nil {
				return fmt.Errorf("getting the account ID: %w", err)
			}
		}
		policy, err := endpointFileSystemPolicy(fs.fsType, fs.arn, account)
		if err != nil {
			return err
		}
		ginkgo.By(fmt.Sprintf("Setting the policy of %s to allow endpoint mounts from account %s", fs.id, account))
		if err := c.PutFileSystemPolicy(fs.fsType, fs.id, policy); err != nil {
			return fmt.Errorf("setting the policy of %s: %w", fs.id, err)
		}
	}
	return nil
}

// deleteEndpointFileSystems deletes the file systems that setupEndpointFileSystems
// created, after the volumes that use them are gone.
func deleteEndpointFileSystems(fileSystems map[util.FileSystemType]*endpointFileSystem) error {
	var created []string
	for _, fs := range fileSystems {
		if fs.created {
			created = append(created, fs.id)
		}
	}
	if len(created) == 0 {
		return nil
	}
	var errs []error
	// Deleting a file system under a mounted volume hangs the mount.
	if err := waitForFileSystemVolumesDeleted(created, "", volumeReleaseTimeout); err != nil {
		framework.Logf("Deleting endpoint file systems anyway: %v", err)
		errs = append(errs, err)
	}
	c := NewCloud(Region)
	for _, fs := range fileSystems {
		if !fs.created {
			continue
		}
		ginkgo.By(fmt.Sprintf("Deleting endpoint %s file system %s", fs.fsType, fs.id))
		var err error
		if fs.fsType == util.FileSystemTypeEFS {
			err = c.DeleteFileSystem(fs.id)
		} else {
			err = c.DeleteS3FilesFileSystem(fs.s3Files)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("deleting %s: %w", fs.id, err))
		}
	}
	return errors.Join(errs...)
}

// endpointFileSystemPolicy allows principals in the account to mount, write and
// root-access the file system through an endpoint, which needs both the base
// action and the same action in the endpoint service, plus CreateMountSession.
// A file system policy, rather than the node's role, grants this so that the
// tests need no change to the cluster's IAM.
func endpointFileSystemPolicy(fsType util.FileSystemType, arn, account string) (string, error) {
	base := "elasticfilesystem"
	if fsType == util.FileSystemTypeS3Files {
		base = "s3files"
	}
	endpointService := base + "-" + EndpointIAMServiceSuffix
	var actions []string
	for _, action := range []string{"ClientMount", "ClientWrite", "ClientRootAccess"} {
		actions = append(actions, base+":"+action, endpointService+":"+action)
	}
	actions = append(actions, base+":CreateMountSession")
	policy := map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{{
			"Sid":       "EndpointE2E",
			"Effect":    "Allow",
			"Principal": map[string]string{"AWS": "*"},
			"Action":    actions,
			"Resource":  arn,
			"Condition": map[string]any{
				"StringEquals": map[string]string{"aws:PrincipalAccount": account},
			},
		}},
	}
	out, err := json.Marshal(policy)
	return string(out), err
}

func endpointFlagInfix(fsType util.FileSystemType) string {
	if fsType == util.FileSystemTypeS3Files {
		return "s3files-"
	}
	return ""
}

// staticEndpointVolumeHandle is the volume handle of a static PV for a bare
// file system ID. S3 Files keeps its prefix, since an un-prefixed ID is EFS.
func staticEndpointVolumeHandle(fsType util.FileSystemType, id string) string {
	if fsType == util.FileSystemTypeEFS {
		return id
	}
	return fsType.String() + ":" + id
}

// testEndpointStaticVolume mounts a static PV with the volume handle, writes a
// file from one pod and reads it from another.
func testEndpointStaticVolume(f *framework.Framework, fs *endpointFileSystem, volumeHandle string) {
	name := "endpoint-static-" + generateRandomString(4)
	ginkgo.By(fmt.Sprintf("Creating a static PV with volume handle %q and mount options tls,iam", volumeHandle))
	pv := &v1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: f.Namespace.Name + "-" + name},
		Spec: v1.PersistentVolumeSpec{
			PersistentVolumeReclaimPolicy: v1.PersistentVolumeReclaimRetain,
			Capacity:                      v1.ResourceList{v1.ResourceStorage: resource.MustParse("1Gi")},
			PersistentVolumeSource: v1.PersistentVolumeSource{
				CSI: &v1.CSIPersistentVolumeSource{Driver: "efs.csi.aws.com", VolumeHandle: volumeHandle},
			},
			MountOptions: []string{"tls", "iam"},
			AccessModes:  []v1.PersistentVolumeAccessMode{v1.ReadWriteMany},
		},
	}
	pvc := makeEFSPVC(f.Namespace.Name, name)
	pvc.Spec.VolumeName = pv.Name
	pv.Spec.ClaimRef = &v1.ObjectReference{Namespace: pvc.Namespace, Name: pvc.Name}

	pv, err := f.ClientSet.CoreV1().PersistentVolumes().Create(context.TODO(), pv, metav1.CreateOptions{})
	framework.ExpectNoError(err, "creating PV")
	ginkgo.DeferCleanup(func() {
		_ = f.ClientSet.CoreV1().PersistentVolumes().Delete(context.TODO(), pv.Name, metav1.DeleteOptions{})
	})
	pvc, err = f.ClientSet.CoreV1().PersistentVolumeClaims(f.Namespace.Name).Create(context.TODO(), pvc, metav1.CreateOptions{})
	framework.ExpectNoError(err, "creating PVC")
	ginkgo.DeferCleanup(func() {
		_ = f.ClientSet.CoreV1().PersistentVolumeClaims(pvc.Namespace).Delete(context.TODO(), pvc.Name, metav1.DeleteOptions{})
	})

	writeAndReadThroughEndpoint(f, fs, pvc)
}

// testEndpointDynamicVolume provisions a volume from a StorageClass whose
// fileSystemId is the given ID or ARN, checks the PV names the file system the
// same way, and writes and reads a file.
func testEndpointDynamicVolume(f *framework.Framework, fs *endpointFileSystem, config FileSystemTestConfig, fileSystemId string) {
	ginkgo.By(fmt.Sprintf("Creating a StorageClass with fileSystemId %q and mount options tls,iam", fileSystemId))
	bindingMode := storagev1.VolumeBindingImmediate
	sc := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: "efs-csi-endpoint-sc-" + generateRandomString(6)},
		Provisioner: "efs.csi.aws.com",
		Parameters: map[string]string{
			"provisioningMode": config.ProvisioningMode,
			"fileSystemId":     fileSystemId,
			"directoryPerms":   "700",
			"basePath":         "/endpoint_dynamic_provisioning",
		},
		MountOptions:      []string{"tls", "iam"},
		VolumeBindingMode: &bindingMode,
	}
	sc, err := f.ClientSet.StorageV1().StorageClasses().Create(context.TODO(), sc, metav1.CreateOptions{})
	framework.ExpectNoError(err, "creating StorageClass")
	ginkgo.DeferCleanup(func() {
		_ = f.ClientSet.StorageV1().StorageClasses().Delete(context.TODO(), sc.Name, metav1.DeleteOptions{})
	})

	pvc, err := createEFSPVCPVDynamicProvisioning(f.ClientSet, f.Namespace.Name, "endpoint-dynamic-"+generateRandomString(4), sc.Name)
	framework.ExpectNoError(err, "creating PVC")
	ginkgo.DeferCleanup(func() {
		_ = f.ClientSet.CoreV1().PersistentVolumeClaims(pvc.Namespace).Delete(context.TODO(), pvc.Name, metav1.DeleteOptions{})
	})
	framework.ExpectNoError(e2epv.WaitForPersistentVolumeClaimPhase(context.TODO(), v1.ClaimBound, f.ClientSet, f.Namespace.Name, pvc.Name, framework.Poll, framework.ClaimProvisionTimeout), "waiting for PVC to be bound")

	pvc, err = f.ClientSet.CoreV1().PersistentVolumeClaims(f.Namespace.Name).Get(context.TODO(), pvc.Name, metav1.GetOptions{})
	framework.ExpectNoError(err, "getting PVC")
	pv, err := f.ClientSet.CoreV1().PersistentVolumes().Get(context.TODO(), pvc.Spec.VolumeName, metav1.GetOptions{})
	framework.ExpectNoError(err, "getting PV")
	volumeHandle := pv.Spec.CSI.VolumeHandle
	framework.Logf("Provisioned PV %s with volume handle %q", pv.Name, volumeHandle)
	if !strings.Contains(volumeHandle, fileSystemId+"::fsap-") {
		ginkgo.Fail(fmt.Sprintf("volume handle %q does not name %q with an access point", volumeHandle, fileSystemId))
	}

	writeAndReadThroughEndpoint(f, fs, pvc)
}

// writeAndReadThroughEndpoint writes a file to the volume from one pod and reads
// it from a second, then checks that efs-utils mounted the file system through
// an endpoint on the second pod's node.
func writeAndReadThroughEndpoint(f *framework.Framework, fs *endpointFileSystem, pvc *v1.PersistentVolumeClaim) {
	data := "endpoint-" + generateRandomString(8)
	file := "/mnt/volume1/" + data

	ginkgo.By("Writing a file through the endpoint mount")
	runPodToCompletion(f, pvc, fmt.Sprintf("echo %s > %s && sync", data, file))

	ginkgo.By("Reading the file from a second pod")
	reader := runPodToCompletion(f, pvc, fmt.Sprintf("grep -qx %s %s", data, file))

	ginkgo.By(fmt.Sprintf("Checking that efs-utils mounted %s through an endpoint", fs.id))
	expectEndpointModeLogged(f, reader.Spec.NodeName, fs.id)
}

func runPodToCompletion(f *framework.Framework, pvc *v1.PersistentVolumeClaim, command string) *v1.Pod {
	pod := e2epod.MakePod(f.Namespace.Name, nil, []*v1.PersistentVolumeClaim{pvc}, admissionapi.LevelBaseline, command)
	pod, err := f.ClientSet.CoreV1().Pods(f.Namespace.Name).Create(context.TODO(), pod, metav1.CreateOptions{})
	framework.ExpectNoError(err, "creating pod")
	ginkgo.DeferCleanup(func() {
		_ = f.ClientSet.CoreV1().Pods(pod.Namespace).Delete(context.TODO(), pod.Name, metav1.DeleteOptions{})
	})
	framework.ExpectNoError(e2epod.WaitForPodSuccessInNamespaceTimeout(context.TODO(), f.ClientSet, pod.Name, f.Namespace.Name, endpointMountTimeout), "waiting for pod %s to succeed", pod.Name)
	pod, err = f.ClientSet.CoreV1().Pods(f.Namespace.Name).Get(context.TODO(), pod.Name, metav1.GetOptions{})
	framework.ExpectNoError(err, "getting pod")
	return pod
}

// expectEndpointModeLogged checks the efs-utils mount log of the node plugin on
// the node for an endpoint mount of the file system.
func expectEndpointModeLogged(f *framework.Framework, nodeName, fsId string) {
	driverPods, err := f.ClientSet.CoreV1().Pods(EfsDriverNamespace).List(context.TODO(), metav1.ListOptions{
		LabelSelector: buildLabelSelector(EfsDriverLabelSelectors),
		FieldSelector: "spec.nodeName=" + nodeName,
	})
	framework.ExpectNoError(err, "listing efs-csi-node pods")
	if len(driverPods.Items) == 0 {
		ginkgo.Fail(fmt.Sprintf("no efs-csi-node pod on node %q", nodeName))
	}
	command := fmt.Sprintf("cat /var/log/amazon/efs/mount.log* 2>/dev/null | grep -F '%s' | grep -c -F '%s' || true", endpointModeLog, fsId)
	output := strings.TrimSpace(kubectl.RunKubectlOrDie(EfsDriverNamespace, "exec", driverPods.Items[0].Name, "-c", "efs-plugin", "--", "/bin/sh", "-c", command))
	framework.Logf("Endpoint mode log lines for %s on %s: %s", fsId, nodeName, output)
	if output == "" || output == "0" {
		ginkgo.Fail(fmt.Sprintf("efs-utils on node %q did not log %q for %s", nodeName, endpointModeLog, fsId))
	}
}
