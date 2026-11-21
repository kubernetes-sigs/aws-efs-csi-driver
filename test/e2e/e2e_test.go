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

package e2e

import (
	"flag"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"k8s.io/kubernetes/test/e2e/framework"
	frameworkconfig "k8s.io/kubernetes/test/e2e/framework/config"
	"k8s.io/kubernetes/test/e2e/framework/testfiles"
)

const kubeconfigEnvVar = "KUBECONFIG"

// Flag values supplied by users.
var (
	// Combined security group IDs in the form sg-0,sg-1,sg-2.
	combinedMountTargetSecurityGroupIds string
	// Combined subnet IDs in the form subnet-0,subnet-1,subnet-2.
	combinedMountTargetSubnetIds string
	// Combined label selectors in the form of key1=value1,key2=value2.
	combinedEfsDriverLabelSelectors string

	// Upgrade test flags
	upgradeNewImageTag  string
	upgradeNewImageRepo string

	workloadIAMAllowedRoleARN string
	workloadIAMDeniedRoleARN  string
)

func init() {
	testing.Init()
	// k8s.io/kubernetes/test/e2e/framework requires env KUBECONFIG to be set
	// it does not fall back to defaults
	if os.Getenv(kubeconfigEnvVar) == "" {
		kubeconfig := filepath.Join(os.Getenv("HOME"), ".kube", "config")
		os.Setenv(kubeconfigEnvVar, kubeconfig)
	}

	framework.AfterReadingAllFlags(&framework.TestContext)
	// PWD is test/e2e inside the git repo
	testfiles.AddFileSource(testfiles.RootFileSource{Root: "../.."})

	frameworkconfig.CopyFlags(frameworkconfig.Flags, flag.CommandLine)
	framework.RegisterCommonFlags(flag.CommandLine)
	framework.RegisterClusterFlags(flag.CommandLine)

	flag.StringVar(&ClusterName, "cluster-name", "", "the cluster name")
	flag.StringVar(&Region, "region", "us-west-2", "the region")
	flag.StringVar(&FileSystemId, "file-system-id", "", "the ID of an existing EFS file system")
	flag.StringVar(&FileSystemName, "file-system-name", "", "name to use for provisioned EFS file system, only used if -file-system-id is not set")
	flag.BoolVar(&CreateFileSystem, "create-file-system", true, "provision a file system for the test with name -file-system-name. Requires -cluster-name and -region. Either this should be true or file-system-id should be set to an existing file system, otherwise tests will fail")
	flag.StringVar(&S3FilesFileSystemId, "s3files-file-system-id", "", "the ID of an existing S3Files file system")
	flag.StringVar(&S3FilesFileSystemName, "s3files-file-system-name", "", "name to use for provisioned S3Files file system, only used if -s3files-file-system-id is not set")
	flag.BoolVar(&CreateS3FilesFileSystem, "create-s3files-file-system", true, "provision an S3Files file system for the test with name -s3files-file-system-name. Requires -cluster-name and -region. Either this should be true or s3files-file-system-id should be set to an existing S3Files file system to run S3Files tests")
	flag.BoolVar(&DeployDriver, "deploy-driver", false, "deploy a driver. Either this should be true or a driver should already be deployed, otherwise the tests will fail")
	flag.StringVar(&combinedMountTargetSecurityGroupIds, "mount-target-security-group-ids", "", "comma-separated list of security group IDs to use for mount targets of provisioned EFS file system, only used if -file-system-id is not set")
	flag.StringVar(&combinedMountTargetSubnetIds, "mount-target-subnet-ids", "", "comma-separated list of subnet IDs to use for mount targets of provisioned EFS file system, only used if -file-system-id is not set")
	flag.StringVar(&EfsDriverNamespace, "efs-driver-namespace", "kube-system", "namespace of EFS driver pods")
	flag.StringVar(&combinedEfsDriverLabelSelectors, "efs-driver-label-selectors", "app=efs-csi-node", "comma-separated label selectors for EFS driver pods, follows the form key1=value1,key2=value2")
	flag.StringVar(&CrossAccountSecretName, "cross-account-secret-name", "", "name of a pre-existing K8s secret in kube-system with awsRoleArn for cross-account EFS access")
	flag.StringVar(&CrossAccountAZ, "cross-account-az", "", "availability zone for cross-account mount target selection")
	flag.StringVar(&CrossAccountMountTargetIP, "cross-account-mount-target-ip", "", "mount target IP for static PV tests; used when testing cross-account static provisioning without crossaccount=true")
	flag.StringVar(&CrossAccountSecretCrossaccountMode, "cross-account-secret-crossaccount-mode", "", "value of the crossaccount field in the pre-configured cross-account secret ('true' or unset). When 'true', static PV tests use crossaccount=true (requires Route 53 AZ-specific zones); otherwise, tests use mounttargetip")
	flag.StringVar(&EndpointFileSystemId, "endpoint-file-system-id", "", "the ID of an existing EFS file system for the endpoint tests. It must have no mount target that the nodes can reach, and its policy must let the nodes mount it through an endpoint")
	flag.StringVar(&EndpointS3FilesFileSystemId, "endpoint-s3files-file-system-id", "", "the ID of an existing S3Files file system for the endpoint tests, with the same requirements as -endpoint-file-system-id")
	flag.BoolVar(&CreateEndpointFileSystems, "create-endpoint-file-systems", true, "for the endpoint tests, create EFS and S3Files file systems without mount targets, with policies that let principals in the account mount them through an endpoint, and delete them afterwards. Only used for file systems not set by -endpoint-file-system-id or -endpoint-s3files-file-system-id. Requires -cluster-name and -region")
	flag.StringVar(&EndpointIAMServiceSuffix, "endpoint-iam-service-suffix", "endpoint", "suffix of the endpoint IAM services (elasticfilesystem-<suffix>, s3files-<suffix>) in the policies of the file systems the endpoint tests create")
	flag.StringVar(&upgradeNewImageTag, "upgrade-new-image-tag", "", "image tag of the new driver version for upgrade tests")
	flag.StringVar(&upgradeNewImageRepo, "upgrade-new-image-repo", "", "image repository of the new driver version for upgrade tests (defaults to upgrade-old-image-repo)")
	flag.StringVar(&workloadIAMAllowedRoleARN, "workload-iam-allowed-role-arn", "", "role that trusts the test service account and can mount the EFS file system")
	flag.StringVar(&workloadIAMDeniedRoleARN, "workload-iam-denied-role-arn", "", "role that trusts the test service account and is denied by the EFS file system policy")
	flag.Parse()

	var err error
	EfsDriverLabelSelectors, err = parseCommaSeparatedKVPairs(combinedEfsDriverLabelSelectors)
	if err != nil {
		log.Fatalln(err)
	}
	MountTargetSecurityGroupIds = parseCommaSeparatedStrings(combinedMountTargetSecurityGroupIds)
	MountTargetSubnetIds = parseCommaSeparatedStrings(combinedMountTargetSubnetIds)

	validateFlags()
}

func validateFlags() {
	if CrossAccountSecretName != "" && CrossAccountSecretCrossaccountMode != "true" && CrossAccountMountTargetIP == "" {
		log.Fatalln("--cross-account-mount-target-ip is required when --cross-account-secret-name is set and " +
			"--cross-account-secret-crossaccount-mode is not 'true', because static provisioning requires " +
			"mounttargetip when cross-account DNS is not enabled")
	}
}

func TestEFSCSI(t *testing.T) {
	gomega.RegisterFailHandler(ginkgo.Fail)

	// Run tests through the Ginkgo runner with output to console + JUnit for Jenkins
	//var r []ginkgo.Reporter
	//if framework.TestContext.ReportDir != "" {
	//	if err := os.MkdirAll(framework.TestContext.ReportDir, 0755); err != nil {
	//		log.Fatalf("Failed creating report directory: %v", err)
	//	} else {
	//r = append(r, reporters.NewJUnitReporter(path.Join(framework.TestContext.ReportDir, fmt.Sprintf("junit_%v%02d.xml", framework.TestContext.ReportPrefix, config.GinkgoConfig.ParallelNode))))
	//	}
	//}
	suiteConfig, _ := ginkgo.GinkgoConfiguration()
	log.Printf("Starting e2e run %q on Ginkgo node %d", framework.RunID, suiteConfig.ParallelTotal)

	//ginkgo.RunSpecsWithDefaultAndCustomReporters(t, "EFS CSI Suite",r)
	ginkgo.RunSpecs(t, "EFS CSI Suite")
}
