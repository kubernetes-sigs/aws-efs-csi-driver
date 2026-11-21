## E2E Testing
E2E tests verify the functionality of the EFS CSI driver in the context of Kubernetes.

### Prerequisites
- Kubernetes cluster (v1.30+) whose nodes can reach the EFS/S3Files mount targets
- `KUBECONFIG` set, or `~/.kube/config` present
- Golang v1.25+

### Presubmit Prow Jobs
Prow jobs are defined in the Kubernetes test infrastructure repo and trigger on PRs.
See [aws-efs-csi-driver-presubmits.yaml](https://github.com/kubernetes/test-infra/blob/master/config/jobs/kubernetes-sigs/aws-efs-csi-driver/aws-efs-csi-driver-presubmits.yaml).

### Trigger E2E Tests on a Local Cluster
If you have a v1.30 Kubernetes cluster, you can configure the E2E tests to execute against your cluster.

See the following example command which will build and deploy the csi driver to the cluster configured in your kube config,
and then will execute E2E tests against your existing filesystem.

```sh
export KUBECONFIG=$HOME/.kube/config
go test -v -timeout 0 ./... -report-dir=$ARTIFACTS -ginkgo.focus="\[efs-csi\]" -ginkgo.skip="\[Disruptive\]" \
  --file-system-id=$FS_ID --create-file-system=false --deploy-driver=true --region=$REGION
```

The E2E flags that you can pass to `go test` are defined in [e2e_test.go](https://github.com/kubernetes-sigs/aws-efs-csi-driver/blob/master/test/e2e/e2e_test.go#L62-L78).


### Running Cross-Account E2E Tests
Cross-account tests verify EFS behaviors when the filesystem is in a different AWS account than the EKS cluster. The same standard e2e test suite runs against a cluster pre-configured with cross-account Secret and StorageClass.

### Running Endpoint E2E Tests

The `[efs-csi] [endpoint]` tests (label `Endpoint`) mount EFS and S3 Files file systems that have no mount target, so
efs-utils mounts them through an endpoint. For each file system type they mount a static PV by file system ID and by
ARN, and dynamically provision a volume from a StorageClass whose `fileSystemId` is the ID and the ARN. Each test
writes a file from one pod, reads it from another, and checks that efs-utils logged an endpoint mount on the node.

By default the tests create the two file systems without mount targets and delete them at the end. Each gets a file
system policy that lets principals in the account mount it through an endpoint (the base `ClientMount`,
`ClientWrite`, `ClientRootAccess` and `CreateMountSession` actions, and the same `Client*` actions in the endpoint
service), so the cluster's IAM needs no change. To use existing file systems instead, set
`--endpoint-file-system-id` and `--endpoint-s3files-file-system-id`. They must have no mount target that the nodes can
reach, and the nodes must already be allowed to mount them through an endpoint.

Requirements: a driver image with an efs-utils that supports endpoints (4.0.0 or later), outbound TCP 443 from the
nodes, and nodes in the file systems' Region.

```sh
export KUBECONFIG=$HOME/.kube/config
go test -v -timeout 0 ./test/e2e/... \
  -ginkgo.focus="\[endpoint\]" \
  --cluster-name=$CLUSTER_NAME --region=$REGION \
  --create-file-system=false --create-s3files-file-system=false
```

`--create-file-system=false --create-s3files-file-system=false` skips the file systems with mount targets that only
the other tests use.

### Running the workload IAM test

Install the local chart on a test cluster with workload IAM enabled. Use a test EFS file system that the cluster's nodes can reach. Configure two IAM roles to trust the cluster's OIDC provider for audience `sts.amazonaws.com`. The test creates service accounts named `workload-iam-allowed` and `workload-iam-denied` in a namespace named `efs-<suffix>`. In the test roles' trust policies, use `StringLike` subject conditions scoped to `system:serviceaccount:efs-*:workload-iam-allowed` and `system:serviceaccount:efs-*:workload-iam-denied`, respectively.

Allow the first role to use `elasticfilesystem:ClientMount` and list the root directory. Configure the file system policy to deny `elasticfilesystem:ClientMount` to the second role. Both roles must be assumable so that the test can distinguish an EFS denial from an STS failure.

```sh
go test -v -timeout 90m ./test/e2e/... \
  -ginkgo.focus='should authorize EFS mounts by workload role' \
  --file-system-id="$FS_ID" --region="$REGION" \
  --create-file-system=false --create-s3files-file-system=false \
  --workload-iam-allowed-role-arn="$ALLOWED_ROLE_ARN" \
  --workload-iam-denied-role-arn="$DENIED_ROLE_ARN"
```

The test checks that the second pod receives an EFS mount denial. It waits for kubelet to replace the authorized pod's token and then checks that the same mount is still readable. The wait follows the token lifetime configured in the installed `CSIDriver`.

### Running Upgrade Test

The upgrade test verifies that existing mounts survive a driver upgrade and that new mounts work after upgrading. It installs the latest released driver from the public Helm chart, writes data to a volume, upgrades to the new version using the local chart, then confirms that pre-upgrade data is still readable, writes to the existing mount still work, and new mounts can be created and used.

Both EFS and S3Files upgrade paths are tested sequentially.

#### Prerequisites
- EFS filesystem (`--file-system-id`) and/or S3Files filesystem (`--s3files-file-system-id`)
- EFS CSI controller/node service accounts already deployed on the cluster (the test manages the driver itself via Helm)
- `helm` installed and on your `$PATH`

#### Run

```sh
export KUBECONFIG=$HOME/.kube/config
go test -v -timeout 0 ./test/e2e/... \
  -ginkgo.focus="\[efs-csi\]" --label-filter="Disruptive" \
  --file-system-id=$FS_ID \
  --upgrade-new-image-tag=$NEW_TAG \
  --region=$REGION
```

The old driver version is always the latest public release, installed automatically from the public Helm chart. The new version is installed from the local chart at `charts/aws-efs-csi-driver`. The test cleans up by uninstalling the driver at the end.
