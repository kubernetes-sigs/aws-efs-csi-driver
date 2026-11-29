# Amazon EFS CSI Driver
[![GitHub release (latest SemVer)](https://img.shields.io/github/v/release/kubernetes-sigs/aws-efs-csi-driver?filter=!*chart*)](https://github.com/kubernetes-sigs/aws-efs-csi-driver/releases)
[![Go Report Card](https://goreportcard.com/badge/github.com/kubernetes-sigs/aws-efs-csi-driver)](https://goreportcard.com/report/github.com/kubernetes-sigs/aws-efs-csi-driver)


## Overview

[Amazon Elastic File System](https://docs.aws.amazon.com/efs/latest/ug/whatisefs.html) (Amazon EFS) provides serverless, fully elastic file storage so that you can share file data without provisioning or managing storage capacity and performance.

[S3 Files](https://docs.aws.amazon.com/AmazonS3/latest/userguide/s3-files.html) is a shared file system that connects any AWS compute directly with your data in Amazon S3. It provides fast, direct access to all of your S3 data as files with full file system semantics and low-latency performance, without your data ever leaving S3. That means file-based applications, agents, and teams can access and work with S3 data as a file system using the tools they already depend on.

The Amazon EFS Container Storage Interface (CSI) driver allows Kubernetes clusters running on AWS to mount [Amazon EFS](https://aws.amazon.com/efs/) and [Amazon S3 file systems](https://aws.amazon.com/s3/features/files/) starting with version `3.0.0` or above as persistent volumes. The client includes a mount helper program that simplifies mounting Amazon EFS and Amazon S3 file systems and enables Amazon CloudWatch metrics to monitor your file system's mount status.

> **Note:** The latest release version may not include the most recent code changes in master branch. Please check the [changelog](../CHANGELOG-3.x.md) for updates included in the corresponding release versions.

## Features
Amazon EFS CSI driver supports dynamic provisioning and static provisioning.
* Static provisioning - Amazon EFS file system or Amazon S3 file system needs to be created manually first, then it can be mounted inside a container as a persistent volume (PV) using the driver.
* Dynamic provisioning - Uses a persistent volume claim (PVC) to dynamically provision a persistent volume (PV). On creating a PVC, Kubernetes requests an Amazon EFS or Amazon S3 file system to create an access point in a file system which will be used to mount the PV.
* Mount options - Mount options can be specified in the persistent volume (PV) or storage class for dynamic provisioning to define how the volume should be mounted.
* Encryption of data in transit - Amazon EFS and Amazon S3 file systems are mounted with encryption in transit enabled by default in the master branch version of the driver.
* Cross account mount (Amazon EFS only) - Amazon EFS file systems from different AWS accounts can be mounted from an Amazon EKS cluster, with three provisioning modes: efs-utils DNS resolution (`crossaccount=true`), pinned-AZ mount target (`az` parameter), and a per-node AZ→IP map for AZ resilience without DNS prerequisites. See the [cross-account mount example](../examples/kubernetes/efs/cross_account_mount/README.md) and [parameters reference](parameters.md#cross-account-provisioning).
* Endpoints - With an efs-utils version that supports them, a file system without a reachable mount target is mounted through an endpoint with TLS and IAM. A `volumeHandle` can name the file system by ARN to mount it from another account in the same Region. Mounting through an endpoint from outside of the AWS Region of the file system is unsupported. See the [FAQ](faq.md#mounting-through-an-endpoint-file-systems-without-mount-targets).
* Multiarch - Amazon EFS CSI driver image is now multiarch on ECR

The following CSI interfaces are implemented:
* Controller Service: CreateVolume, DeleteVolume, ControllerGetCapabilities, ValidateVolumeCapabilities
* Node Service: NodePublishVolume, NodeUnpublishVolume, NodeGetCapabilities, NodeGetInfo, NodeGetId, NodeGetVolumeStats
* Identity Service: GetPluginInfo, GetPluginCapabilities, Probe

> **Note** When using static provisioning with an Amazon S3 file system, the `volumeHandle` in your PersistentVolume must include the `s3files:` prefix (e.g., `s3files:fs-01234567890abcdef0`).

> **Note** Amazon EFS `volumeHandle`s do not need a filesystem-type prefix. The driver accepts both `fs-01234567890abcdef0` and `efs:fs-01234567890abcdef0`, and emits the un-prefixed form for dynamically provisioned volumes so that handles stay usable by consumers predating the typed format. Driver versions `v3.0.0` through `v3.4.2` emitted `efs:`-prefixed handles instead. Because `spec.csi.volumeHandle` is immutable, a PersistentVolume provisioned by one of those versions keeps its prefix and has to be recreated to take the un-prefixed form.

> **Note** Do not install `amazon-efs-utils` directly on EKS worker nodes. The EFS CSI driver already packages `efs-utils` within its containers and manages the mount process. Installing `efs-utils` at the node level can cause unexpected mount behavior.

> **Note** Amazon EFS and S3 Files are fully elastic and scalable file systems which automatically scale up or down based on usage, so there is no need to manage capacity. The actual storage capacity value in persistent volume and persistent volume claim is a placeholder value that must be specified (required by Kubernetes) but is not actually used. You can specify any valid value for the capacity.

For detailed parameter explanations, see the [parameters documentation](parameters.md).

## Releases
The EFS CSI Driver follows semantic versioning. The version `MAJOR.MINOR.PATCH` will be bumped following the rules below after `v2.2.0`:
- Significant breaking changes will be released as a `MAJOR` update.
- New features will be released as a `MINOR` update.
- Bug or vulnerability fixes will be released as a `PATCH` update.

Only the latest version of EFS CSI Driver will continue to receive new features, fixes, and security patches. Please
update to the latest version to receive continued support.

### CVE Patching SLA
The driver images are regularly scanned for known vulnerabilities (CVEs). Fixes for CVEs affecting the driver are released within the following timelines, measured from the CVE's published date:

| Severity | SLA      |
|----------|----------|
| Critical | 15 days  |
| High     | 30 days  |
| Medium   | 100 days |
| Low      | 100 days |

CVE fixes are only included in future releases; previously released versions are not patched. To pick up a fix, upgrade to the latest release.

### Latest ECR Image
| Tag    | Registry | Image                                                                     |
|--------|----------|---------------------------------------------------------------------------|
| v3.6.0 | [Public ECR](https://gallery.ecr.aws/efs-csi-driver/amazon/aws-efs-csi-driver) | public.ecr.aws/efs-csi-driver/amazon/aws-efs-csi-driver:v3.6.0            |
| v3.6.0 | [EKS Private ECR](https://docs.aws.amazon.com/eks/latest/userguide/add-ons-images.html) | {account-id}.dkr.ecr.{region}.amazonaws.com/eks/aws-efs-csi-driver:v3.6.0 |

**Note**  
You can find previous efs-csi-driver versions' images from [here](https://gallery.ecr.aws/efs-csi-driver/amazon/aws-efs-csi-driver)

## Documentation
- [Parameters/Features](parameters.md)
- [Cluster tag isolation (tag-based IAM policy)](cluster-tag-isolation.md)
- [Driver Installation](install.md)
- [Driver Upgrade](install.md#upgrading-the-amazon-efs-csi-driver)
- [Driver Uninstallation](install.md#uninstalling-the-amazon-efs-csi-driver)
- [Kubernetes Examples](../examples/kubernetes)
- [Fips Support](fips.md)
- [Compatibility Matrix](compatibility.md)
- [Frequently Asked Questions](faq.md)
- [Design Doc](design.md)
- [Development and Contributing](CONTRIBUTING.md)