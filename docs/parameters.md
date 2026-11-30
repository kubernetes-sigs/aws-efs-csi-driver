# Storage Class Parameters for Dynamic Provisioning
| Parameters            | Values | Default         | Optional | Description                                                                                                                                                                                                                                                                                                                                                                                   |
|-----------------------|--------|-----------------|----------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| provisioningMode      | efs-ap |                 | false    | Type of volume provisioned by efs. Currently, Access Points are supported.                                                                                                                                                                                                                                                                                                                    |
| fileSystemId          |        |                 | true*    | File System under which access points are created: a file system ID, or a file system ARN to provision from another account. An ARN changes which other parameters are allowed; see [File system ARN](#file-system-arn). See footnote for usage details.                                                                                                                                                                                                                                             |
| fileSystemIdConfigRef |        |                 | true*    | Reference to a ConfigMap containing the filesystem ID in format `namespace/name/key`. See footnote for usage details.                                                                                                                                                                                                           |
| fileSystemIdSecretRef |        |                 | true*    | Reference to a Secret containing the filesystem ID in format `namespace/name/key`. See footnote for usage details.                                                                                                                                                                                                                |
| directoryPerms        |        |                 | false    | Directory permissions for [Access Point root directory](https://docs.aws.amazon.com/efs/latest/ug/efs-access-points.html#enforce-root-directory-access-point) creation.                                                                                                                                                                                                                       |
| uid                   |        |                 | true     | POSIX user Id to be applied for [Access Point root directory](https://docs.aws.amazon.com/efs/latest/ug/efs-access-points.html#enforce-root-directory-access-point) creation.                                                                                                                                                                                                                 |
| gid                   |        |                 | true     | POSIX group Id to be applied for [Access Point root directory](https://docs.aws.amazon.com/efs/latest/ug/efs-access-points.html#enforce-root-directory-access-point) creation.                                                                                                                                                                                                                |
| gidRangeStart         |        | 50000           | true     | Start range of the POSIX group Id to be applied for [Access Point root directory](https://docs.aws.amazon.com/efs/latest/ug/efs-access-points.html#enforce-root-directory-access-point) creation. Not used if uid/gid is set.                                                                                                                                                                 |
| gidRangeEnd           |        | 7000000         | true     | End range of the POSIX group Id. Not used if uid/gid is set.                                                                                                                                                                                                                                                                                                                                  |
| basePath              |        |                 | true     | Path under which access points for dynamic provisioning is created. If this parameter is not specified, access points are created under the root directory of the file system. **`basePath` is a placement parameter, not a tenant-isolation boundary** — see [Access point reuse and tenant isolation](#access-point-reuse-and-tenant-isolation).                                                                                                                                                           |
| subPathPattern        |        | `/${.PV.name}`  | true     | The template used to construct the subPath under which each of the access points created under Dynamic Provisioning. Can be made up of fixed strings and limited variables, is akin to the 'subPathPattern' variable on the [nfs-subdir-external-provisioner](https://github.com/kubernetes-sigs/nfs-subdir-external-provisioner) chart. Supports `.PVC.name`,`.PVC.namespace` and `.PV.name` |
| ensureUniqueDirectory |        | true            | true     | **NOTE: Only set this to false if you're sure this is the behaviour you want**.<br/> Used when dynamic provisioning is enabled, if set to true, appends the a UID to the pattern specified in `subPathPattern` to ensure that access points will not accidentally point at the same directory.                                                                                                |
| az                    |        | ""              | true     | Not allowed with a file system ARN ([File system ARN](#file-system-arn)). Used for cross-account dynamic provisioning. When set, the controller prefers the mount target in this Availability Zone; if none exists in that AZ, it falls back to a random available mount target. When unset, the controller resolves all available mount targets and each CSI node selects the mount target in its own AZ at mount time, with fallback to any available mount target if the node's AZ has none. See [Cross-account provisioning](#cross-account-provisioning) for the full behavior matrix. |
| enforceZoneAffinity | true/false | false       | true     | When set to `true`, queries the availability zone of the EFS filesystem and returns CSI topology constraints. For One Zone EFS filesystems, this ensures pods are scheduled only in the zone where the filesystem is located. Regional EFS filesystems (multi-AZ) will have no topology constraints. Supports both `volumeBindingMode` values: `Immediate` and `WaitForFirstConsumer`. Not allowed with a file system ARN ([File system ARN](#file-system-arn)). |
| reuseAccessPoint      |        | false           | true     | When set to true, it creates the Access Point client-token from the provided PVC name. So that the AccessPoint can be replicated from a different cluster if same PVC name and storageclass configuration are used. This feature is currently only supported for a single filesystem per account/region. If attempting to reuse access points across multiple clusters and filesystems within the same region, volume provisioning will fail. If you wish to use the same EFS accesspoint across different clusters for multiple filesystems in a single region, we recommend manually creating the access points and [statically provisioning](https://github.com/kubernetes-sigs/aws-efs-csi-driver/tree/master/examples/kubernetes/access_points) those volumes.<br/><br/>**WARNING — cross-namespace data sharing:** The reuse client-token is derived from the **PVC name only**; the PVC namespace is not part of it. Two PVCs that share the same name in different namespaces of the same cluster resolve to the **same** access point and therefore mount the **same** root directory and data. This is intentional (it also enables cross-cluster reconnection), but it means Kubernetes namespaces do **not** act as a data-isolation boundary for reuse-enabled volumes. Deleting one such PVC can also remove the shared access point and root directory out from under the other. Do **not** enable `reuseAccessPoint` on a StorageClass shared across mutually-distrusting tenants; use a dedicated StorageClass (and ideally a dedicated filesystem) per trust boundary. `reuseAccessPoint` also requires the external-provisioner `--extra-create-metadata` flag so the PVC name is available; without it the driver rejects the request rather than collapsing all reuse-enabled volumes onto one access point. See [Access point reuse and tenant isolation](#access-point-reuse-and-tenant-isolation) for the full isolation contract, including how `basePath` relates to reuse. |
| enableTagging         | true/false | true        | true     | **NOTE: Only set this to false if you're sure this is the behaviour you want**.<br/> When true, the driver tags each access point it creates with the default `efs.csi.aws.com/cluster` tag (plus any tags from the controller's `--tags` flag). Set to false to create access points without any tags, which avoids the throughput limits of tagging every access point. Setting `enableTagging: "false"` while the controller is also configured with `--tags` or `--extra-tags`, or with both `--cluster-name` and `--cluster-tag-key`, is rejected with an `InvalidArgument` error. |

**Note**
* **Filesystem ID Source (marked with \*)**: Exactly one of `fileSystemId`, `fileSystemIdConfigRef`, or `fileSystemIdSecretRef` must be specified to provide the EFS filesystem ID. For detailed usage guide, see the [ConfigMap and Secret Resolution Guide](./filesystem-id-resolution.md).
* Custom Posix group Id range for Access Point root directory must include both `gidRangeStart` and `gidRangeEnd` parameters. These parameters are optional only if both are omitted. If you specify one, the other becomes mandatory.
* When using a custom Posix group ID range, there is a possibility for the driver to run out of available POSIX group Ids. We suggest ensuring custom group ID range is large enough or create a new storage class with a new file system to provision additional volumes. 
* The StorageClass `az` parameter (cross-account dynamic provisioning) is distinct from the efs-utils `az` mount option. The mount option is consumed by efs-utils on the node for cross-AZ or EFS One Zone mounts and can be passed via `mountOptions` on the PV/StorageClass; the StorageClass `az` parameter only influences which mount target the controller selects at provisioning time when the secret carries `awsRoleArn`.
* Using dynamic provisioning, [user identity enforcement]((https://docs.aws.amazon.com/efs/latest/ug/efs-access-points.html#enforce-identity-access-points)) is always applied.
 * When user enforcement is enabled, Amazon EFS replaces the NFS client's user and group IDs with the identity configured on the access point for all file system operations.
 * The uid/gid configured on the access point is either the uid/gid specified in the storage class, a value in the gidRangeStart-gidRangeEnd (used as both uid/gid) specified in the storage class, or is a value selected by the driver is no uid/gid or gidRange is specified.
 * We suggest using [static provisioning](https://github.com/kubernetes-sigs/aws-efs-csi-driver/blob/master/examples/kubernetes/static_provisioning/README.md) if you do not wish to use user identity enforcement.

### Access point reuse and tenant isolation

**Use a dedicated EFS file system for each trust boundary.** The file system is the
enforceable boundary between workloads that must not read or write each other's
data. Access points, `basePath`, and `subPathPattern` organize and scope access
*within* a file system; they are not a substitute for separate file systems
between mutually-distrusting tenants.

**The reuse client token is derived from the PVC name only.** When
`reuseAccessPoint: true`, the driver sets the access point creation (client)
token to a hash of the PVC name — the PVC's namespace is **not** part of it.
Two PVCs with the same name (in different namespaces, or in different clusters)
therefore resolve to the **same** access point, root directory, and data by
design. This is what enables cross-cluster reconnection: recreate a PVC with the
same name and StorageClass and it reattaches to the existing access point.

Two consequences follow from this that matter for isolation:

* **Do not enable `reuseAccessPoint: true` on a StorageClass shared across
  mutually-distrusting tenants.** A tenant that can choose its PVC name can land
  on another tenant's access point and data simply by reusing the name. Scope
  reuse-enabled StorageClasses to a single trust boundary, and give each trust
  boundary its own file system.
* **Deleting a shared PVC can remove the access point out from under the other
  user.** Because both PVCs point at the same access point, deleting one can
  delete the access point the other still relies on.

**`basePath` is a placement parameter, not a tenant-isolation boundary.** It
controls where a *newly created* access point's root directory is placed. On
reuse it does not select the access point: the client token (the PVC-name hash)
resolves the access point first, and `basePath` is then only a consistency
sanity-check — the driver verifies the resolved access point's root directory
sits under the configured `basePath` and otherwise fails provisioning. A
matching `basePath` does not make a reused access point belong to a different
tenant, and it grants no additional separation.

### File system ARN

`fileSystemId` (or the value that `fileSystemIdConfigRef` / `fileSystemIdSecretRef` points to) can be a file system ARN, `arn:<partition>:elasticfilesystem|s3files:<region>:<account>:file-system/fs-...`, instead of a file system ID. The controller then creates each access point in the ARN's account and Region and returns a volume ID with the ARN and no mount target addresses; nodes mount it by ARN, and efs-utils chooses between a mount target and an endpoint at each mount. Deleting the volume deletes the access point in the same account and Region. See the [FAQ](faq.md#mounting-through-an-endpoint-file-systems-without-mount-targets).

The driver does not check the ARN's Region, but efs-utils mounts through an endpoint only from the file system's Region, so the nodes must run in that Region.

An ARN changes which other parameters are allowed. A StorageClass that breaks these rules fails `CreateVolume` with `InvalidArgument`, before any access point is created:

| Parameter | With a file system ARN |
|-----------|------------------------|
| `provisioningMode` | Must match the ARN's service: `efs-ap` for `elasticfilesystem`, `s3files-ap` for `s3files`. |
| `awsRoleArn` (provisioner secret) | Optional. If set, it must be a role in the ARN's account. Without it, the controller uses its own identity, which works for a file system in its own account. |
| `az` | Rejected. It selects a mount target at provisioning time; with an ARN, nodes choose the path at mount time. |
| `crossaccount` (provisioner secret) | Rejected, for the same reason. |
| `enforceZoneAffinity` | Rejected. In another account, the file system's Availability Zone name can be a different physical zone. For zone affinity, use the file system ID. |

All other parameters behave as with a file system ID.

### Cross-account provisioning

Cross-account provisioning lets an EKS cluster in account `A` use file systems owned by another account `B`. There are two ways to name the file system:

- **By file system ARN** (recommended when the cluster cannot reach a mount target in account `B`). Set `fileSystemId` to the ARN; see [File system ARN](#file-system-arn). The controller writes no mount target addresses, so the cluster needs no VPC peering. Nodes mount by ARN, and efs-utils uses an endpoint (`tls` and `iam` mount options, outbound TCP 443). The file system policy in account `B` must grant the node identity the mount actions; see the [FAQ](faq.md#mounting-through-an-endpoint-file-systems-without-mount-targets).
- **By file system ID.** The controller resolves mount targets in account `B` and writes their addresses into the PV, so nodes need a network path to those mount targets (for example VPC peering). For the IAM and VPC prerequisites and a full walk-through, see [examples/kubernetes/efs/cross_account_mount/README.md](../examples/kubernetes/efs/cross_account_mount/README.md).

Both use the provisioner secret keys below.

**Provisioner secret keys**

| Key | Required | Description |
|-----|----------|-------------|
| `awsRoleArn` | yes (for cross-account) | IAM role in account `B` that the controller assumes via STS to call EFS and S3 Files APIs. With a file system ARN, it must be a role in the ARN's account. |
| `externalId` | no | External ID required by the role's trust policy, if configured. |
| `crossaccount` | no | Set to `"true"` to use efs-utils DNS-based cross-account resolution at the node and skip baking a mount target IP into the PV. Defaults to `false`. Has [efs-utils prerequisites](https://github.com/aws/efs-utils?tab=readme-ov-file#crossaccount-option-prerequisites). File system ID only: rejected with a file system ARN. |

**Dynamic provisioning behavior** (when the provisioner secret has `awsRoleArn`)

With a file system ARN, the PV gets no `volumeAttributes`: its volume ID names the file system by ARN, and nodes choose the path at mount time. A cross-account ARN volume uses an endpoint, because efs-utils cannot look up mount targets in another account. With a file system ID:

| Trigger | PV `volumeAttributes` written | Mount-time behavior |
|---------|-------------------------------|---------------------|
| Secret has `crossaccount=true` | `crossaccount: "true"` | Each node uses efs-utils DNS to resolve a mount target in its own AZ. No mount target IP is baked into the PV. |
| StorageClass has `az=<zone>` (and `crossaccount` is unset/`false`) | `mounttargetip: <ip>` | Every node uses the single mount target IP baked into the PV. If no mount target exists in the specified AZ, the controller falls back to a random available mount target. |
| Neither set (default) | (internal AZ→IP mapping) | Each node selects the mount target in its own AZ; if absent, falls back to any available mount target (with a warning). |

**Static provisioning `volumeAttributes` accepted on the PV** (see [`pkg/driver/node.go`](../pkg/driver/node.go))

| Key | Description |
|-----|-------------|
| `encryptInTransit` | `"true"` (default) or `"false"` to disable TLS. |
| `mounttargetip` | Explicit mount target IPv4/IPv6 address. Use when you have already chosen the target — for example a same-VPC peer or a single-AZ workload. |
| `crossaccount` | `"true"` to mount via efs-utils DNS resolution (cross-account). Requires the [efs-utils crossaccount prerequisites](https://github.com/aws/efs-utils?tab=readme-ov-file#crossaccount-option-prerequisites) on each node. Not supported for S3 Files file systems. |

The static PV does not accept an `az` key — to pin a static cross-account PV to a specific AZ, set `mounttargetip` directly. Instead of these keys, a static PV can name the file system by ARN in its `volumeHandle` and mount through an endpoint; see the [FAQ](faq.md#mounting-through-an-endpoint-file-systems-without-mount-targets).

**Cleanup behavior** — When `delete-access-point-root-dir=true`, `DeleteVolume` mounts the file system from the controller to remove the access point's root directory. For cross-account PVs without `crossaccount=true`, the cleanup mount selects the mount target in the controller node's own AZ when one exists, falling back to any available target. For a volume whose file system is named by ARN, the cleanup mount uses the ARN and pins no mount target.

---
If you want to pass any other mountOptions to Amazon EFS CSI driver while mounting, they can be passed in through the Persistent Volume or the Storage Class objects, depending on whether static or dynamic provisioning is used. The following are examples of some mountOptions that can be passed:
* **lookupcache**: Specifies how the kernel manages its cache of directory entries for a given mount point. Mode can be one of all, none, pos, or positive. Each mode has different functions and for more information you can refer to this [link](https://linux.die.net/man/5/nfs).
* **iam**: Use the CSI Node Pod's IAM identity to authenticate with Amazon EFS.
* **workloadiam**: Use the IAM role associated with the service account of the pod mounting the EFS volume. See [Mount with the workload's IAM role](#mount-with-the-workloads-iam-role).

### Mount with the workload's IAM role

Enable `node.workloadIdentity.enabled` in Helm on Kubernetes 1.35 or newer with `CSIServiceAccountTokenSecrets` enabled. The chart configures kubelet to pass a pod-bound AWS STS token in the CSI secrets field and periodically send a fresh token. The node plugin reads the role ARN from the workload's `eks.amazonaws.com/role-arn` service account annotation.

Configure the role to trust your cluster's OIDC provider. Scope the role's trust policy to audience `sts.amazonaws.com` and subject `system:serviceaccount:<namespace>:<service-account>`. Allow the role to mount the file system with `elasticfilesystem:ClientMount`, and grant `elasticfilesystem:ClientWrite` if the workload needs write access. For cross-account mounts, grant access in both the role's permissions policy and the EFS file system policy. Configure the file system policy to require IAM authorization if the workload role is an access boundary.

Set `mountOptions: [workloadiam]` on a static PersistentVolume or on the StorageClass for a dynamically provisioned volume. This option enables IAM authentication and requires encryption in transit and a reachable EFS mount target. The driver fails the mount if it cannot use the workload role. For existing volumes, unmount and remount to change the IAM role. Unmount all volumes using `workloadiam` before disabling the feature so kubelet can continue to deliver tokens while those mounts are active.

Use a driver image built with the strict web-identity support in the bundled `efs-utils`. The Helm chart grants the node plugin `get` access to service accounts so it can look up their role annotations. Control which workloads may use an annotated service account through your Kubernetes admission policy.

### Default Mount Options
When using the EFS CSI driver, be aware that the `noresvport` mount option is enabled by default. This means the client can use any available source port for communication, not just the reserved ports.

### Encryption In Transit
One of the advantages of using Amazon EFS is that it provides [encryption in transit](https://aws.amazon.com/blogs/aws/new-encryption-of-data-in-transit-for-amazon-efs/) support using TLS. Using encryption in transit, data will be encrypted during its transition over the network to the Amazon EFS service. This provides an extra layer of defence-in-depth for applications that requires strict security compliance.

Encryption in transit is enabled by default in the master branch version of the driver. To disable it and mount volumes using plain NFSv4, set the `volumeAttributes` field `encryptInTransit` to `"false"` in your persistent volume manifest. For an example manifest, see the [encryption in transit example](../examples/kubernetes/encryption_in_transit/specs/pv.yaml).

**Note**  
Kubernetes version 1.13 or later is required if you are using this feature in Kubernetes.

-----

# Container Arguments for efs-plugin of efs-csi-node daemonset
| Parameters                  | Values | Default | Optional | Description                                                                                                                                                                                                                             |
|-----------------------------|--------|---------|----------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| vol-metrics-opt-in          |        | false   | true     | Opt in to emit volume metrics.                                                                                                                                                                                                          |
| vol-metrics-refresh-period  |        | 240     | true     | Refresh period for volume metrics in minutes.                                                                                                                                                                                           |
| debug-logs                  |        | false   | true     | Set klog verbosity to level 5 and enable debug logging in efs-utils.                                                                                                                                                                    |
| max-inflight-mount-calls-opt-in   |        | false       | true     | Opt in to use max inflight mount calls limit.                                                                                                                                                                                   |
| max-inflight-mount-calls   |        | -1       | true     | New NodePublishVolume operation will be blocked if maximum number of inflight calls is reached. If maxInflightMountCallsOptIn is true, it has to be set to a positive value.                                                                                                                                                                                  |
| volume-attach-limit-opt-in   |        | false       | true     | Opt in to use volume attach limit.                                                                                                                                                                                   |
| volume-attach-limit   |        |  -1      | true     | Maximum number of volumes that can be attached to a node. If volumeAttachLimitOptIn is true, it has to be set to a positive value.                                                                                                                                                                 |
| force-unmount-after-timeout   |        |  false      | true     | Enable force unmount if normal unmount times out during NodeUnpublishVolume                                                                                                                                                                 |
| unmount-timeout   |        |  30s      | true     | Timeout for unmounting a volume during NodePublishVolume when forceUnmountAfterTimeout is true. If the timeout is reached, the volume will be forcibly unmounted. The default value is 30 seconds.                                                                                                                                                                 |
| efs-cloudwatch-log-enabled   |        |  false      | true     | Enable CloudWatch logging for EFS in efs-utils.conf.                                                                                                                                                                 |
| s3files-cloudwatch-log-enabled   |        |  true      | true     | Enable CloudWatch logging for S3Files in s3files-utils.conf.                                                                                                                                                                 |
| s3files-cloudwatch-metrics-enabled   |        |  true      | true     | Enable CloudWatch metrics emission for S3 files in s3files-utils.conf.                                                                                                                                                                 |
| efs-utils-conf-overrides             |        |  ""        | true     | Comma-separated `section:key=value` pairs to override settings in `efs-utils.conf`. For example, `--efs-utils-conf-overrides=mount-watchdog:stunnel_health_check_interval_min=1`. The key is updated in place, and a key that efs-utils ships commented out is uncommented. These overrides take precedence over other flags that control the same config (e.g., `efs-cloudwatch-log-enabled`). Invalid entries (missing `:` or `=`), an unknown section, and a key that section does not have all cause the driver to return an error on startup. For security, the transport-security keys `dns_name_suffix`, `dns_name_format`, `stunnel_cafile`, `stunnel_check_cert_hostname`, and `stunnel_check_cert_validity` are denied (case-insensitive) and cause the driver to return an error on startup. |
| s3files-utils-conf-overrides         |        |  ""        | true     | Comma-separated `section:key=value` pairs to override settings in `s3files-utils.conf`. Follows the same format and validation rules as `efs-utils-conf-overrides`. These overrides take precedence over other flags that control the same config (e.g., `s3files-cloudwatch-log-enabled`, `s3files-cloudwatch-metrics-enabled`). For security, the transport-security keys `dns_name_suffix`, `dns_name_format`, `stunnel_cafile`, `stunnel_check_cert_hostname`, and `stunnel_check_cert_validity` are denied (case-insensitive) and cause the driver to return an error on startup. |

## Force Unmount After Timeout
The `force-unmount-after-timeout` feature addresses issues when `NodeUnpublishVolume` gets called infinite times and hangs indefinitely due to broken NFS connections. When enabled, if a normal unmount operation exceeds the configured timeout, the driver will forcibly unmount the volume to prevent indefinite hanging and allow the operation to complete.

## Suggestion for setting max-inflight-mount-calls and volume-attach-limit

To prevent out-of-memory (OOM) issues in the efs-plugin container, configure these parameters based on your container's memory limit:

- Each EFS volume consumes **~12 MiB** of memory (for the efs-proxy process)
- Each concurrent mount operation consumes **~30 MiB** of memory during peak usage
  - A single mount operation typically takes **~100 milliseconds** to complete
  - For example, concurrent mount operations can occur when multiple pods are being scheduled simultaneously and need to mount EFS volumes

### Recommended formula
```
Container Memory Limit = ((volume-attach-limit × 12) + (max-inflight-mount-calls × 30)) × 1.5 MiB
```

### Example calculation
- For 50 volumes and 10 concurrent mounts: `((50 × 12) + (10 × 30)) × 1.5 = 1,350 MiB`
- Set container memory limit to at least 1.4 GiB

> **Note:** The 1.5x multiplier provides a safety buffer for other container processes and memory fluctuations.


### Understanding the Impact of vol-metrics-opt-in:
Enabling the vol-metrics-opt-in parameter activates the gathering of inode and disk usage data. This functionality, particularly in scenarios with larger file systems, may result in an uptick in memory usage due to the detailed aggregation of file system information. We advise users with large-scale file systems to consider this aspect when utilizing this feature.


# Container Arguments for deployment(controller) 
| Parameters                  | Values | Default | Optional | Description                                                                                                                                                                                                                                                   |
|-----------------------------|--------|---------|----------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| delete-access-point-root-dir|        | false  | true     | Opt in to delete access point root directory by DeleteVolume. By default, DeleteVolume will delete the access point behind Persistent Volume and deleting access point will not delete the access point root directory or its contents.                       |
| adaptive-retry-mode         |        | true   | true     | Opt out to use standard sdk retry mode for EFS API calls. By default, Driver will use adaptive mode for the sdk retry configuration which heavily rate limits EFS API requests to reduce throttling if throttling is observed.                                |
| debug-logs                  |        | false  | true     | Set klog verbosity to level 5 and enable debug logging in efs-utils.                                                                                                                                                                    |
| tags                         |       |         | true     | **Deprecated: use `extra-tags`.** Overrides the default `efs.csi.aws.com/cluster` tag, and is merged with `extra-tags` (the same key with different values fails at startup). Space separated key:value pairs which will be added as tags for Amazon EFS resources. For example, '--tags=name:efs-tag-test date:Jan24'. To include a ':' or ' ' in the tag name or value, use \ as an escape character, for example '--tags="tag\:name:tag\:value". **NOTE:** Custom tags require the controller's IAM policy to allow those tag keys on `elasticfilesystem:CreateAccessPoint`. The AWS-managed `AmazonEFSCSIDriverPolicy` only permits the default `efs.csi.aws.com/cluster` tag key, so custom tags fail access point creation (PVCs stuck in `Pending`) unless a custom policy is attached. See [Custom tags require additional IAM permissions](./install.md#custom-tags-require-additional-iam-permissions). |
| extra-tags                   |       |         | true     | Tags (`k1=v1,k2=v2`) added to every AWS resource the controller creates. Not used to find, filter or isolate resources, and not the cluster tag. Overrides no other tag source and is not overridden: it is merged with the deprecated `tags`, and a key that `tags` sets to a different value, or that equals `efs.csi.aws.com/cluster` or `cluster-tag-key`, fails at startup. Helm: `controller.extraTags` (map). The same IAM note as for `tags` applies. |
| cluster-name                 |       |         | true     | Name of the Kubernetes cluster. With `cluster-tag-key`, every access point the controller creates is tagged `<cluster-tag-key>=<cluster-name>`, except [cross-account](./cluster-tag-isolation.md#cross-account-volumes) ones. Helm: `controller.clusterName`. See [Cluster tag isolation](./cluster-tag-isolation.md). |
| cluster-tag-key              |       |         | true     | Tag key whose value is `cluster-name`. With `cluster-name`, it is added to every access point the controller creates (except cross-account ones), in every `cluster-tag-isolation` state. Empty by default (no cluster tag). Helm: `controller.clusterTagKey`. See [Cluster tag isolation](./cluster-tag-isolation.md). |
| cluster-tag-isolation        | disable, backfill, enforce | disable | true | Set to match the IAM policy attached to the controller. `disable`: no isolation (the default), plus the cluster tag on new access points. `backfill`: requires `cluster-name` and `cluster-tag-key`; tags existing access points this cluster owns, at startup and every hour; does not filter discovery. `enforce`: requires `cluster-name` and `cluster-tag-key`; ignores discovered access points that lack this cluster's tag value; does not backfill. Helm: `controller.clusterTagIsolation`. See [Cluster tag isolation](./cluster-tag-isolation.md). |
