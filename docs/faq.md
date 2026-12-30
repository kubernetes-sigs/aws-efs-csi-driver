# Frequently Asked Questions

## Resource limits
The controller container has different memory / CPU requirements based on the workload scale, concurrency, and configurations. When configuring your controller with `delete-access-point-root-dir=true`, we recommend setting higher resource limits if your workload requires many concurrent volume deletions. For example, for a workload that requires 100 concurrent PVC deletions, we recommend setting a minimum CPU limit of 3000m and a minimum memory limit of 2.5 GiB. 

Alternatively, if you would prefer not to allocate these resources to your controller container, we advise lowering concurrency by lowering the `--worker-threads` argument of the [external-provisioner](https://github.com/kubernetes-csi/external-provisioner).

### Default resource requests for containers
The Helm chart and the manifests in `deploy/kubernetes` set these resource requests:

| Pod | Container | CPU | Memory | Helm value |
|---|---|---|---|---|
| `efs-csi-node` | `efs-plugin` | 10m | 64Mi | `node.resources` |
| `efs-csi-node` | `csi-driver-registrar` | 10m | 32Mi | `sidecars.nodeDriverRegistrar.resources` |
| `efs-csi-node` | `liveness-probe` | 10m | 32Mi | `sidecars.livenessProbe.resources` |
| `efs-csi-controller` | `efs-plugin` | 10m | 40Mi | `controller.resources` |
| `efs-csi-controller` | `csi-provisioner` | 10m | 32Mi | `sidecars.csiProvisioner.resources` |
| `efs-csi-controller` | `liveness-probe` | 10m | 32Mi | `sidecars.livenessProbe.resources` |

A request is the amount that Kubernetes reserves for the container on the node. No limits are set, so a container can use more than it requests.

To change the requests, set the Helm value in a values file, for example `values.yaml`, and pass the file to Helm:
```sh
helm upgrade --install aws-efs-csi-driver aws-efs-csi-driver/aws-efs-csi-driver --namespace kube-system -f values.yaml
```

**Example: nodes with many mounts or heavy traffic.** Set `node.resources` to the usage you measure. The numbers here are only an example:
```yaml
node:
  resources:
    requests:
      cpu: 500m
      memory: 1536Mi
```
The default of 64Mi covers an estimated five idle mounts. Usage grows with the number of mounts and their traffic, and in our test stayed high after heavy traffic until the volumes were unmounted. In a stress test with driver v4.0.1, the container used about 85 MiB with 10 idle mounts, and about 1.1 GiB with 10 mounts that all read and wrote continuously.

**Example: set a memory limit.** Your value replaces the whole default, so set the requests too:
```yaml
node:
  resources:
    requests:
      cpu: 10m
      memory: 64Mi
    limits:
      memory: 2Gi
```
Set the limit well above the usage you measure. A limit that is too low can cause [OOM kills under heavy writes](#efs-proxy-oomkilled-under-heavy-nfs-write-workloads).

**Example: high values for the controller.** `csi-provisioner` and `liveness-probe` in the controller pod use `controller.resources` when you set it and do not set their own values. If you set high values, for example for `delete-access-point-root-dir`, also set the values of these two containers:
```yaml
controller:
  resources:
    requests:
      cpu: 3000m
      memory: 2560Mi
sidecars:
  csiProvisioner:
    resources:
      requests:
        cpu: 10m
        memory: 32Mi
  livenessProbe:
    resources:
      requests:
        cpu: 10m
        memory: 32Mi
```

**Example: remove all default requests.** Set the values to `{}`:
```yaml
controller:
  resources: {}
node:
  resources: {}
sidecars:
  csiProvisioner:
    resources: {}
  livenessProbe:
    resources: {}
  nodeDriverRegistrar:
    resources: {}
```
On the command line, use `--set-json 'node.resources={}'`. `--set node.resources={}` does not work, because Helm reads `{}` there as a list.

**Example: get the default requests when you upgrade from a chart without them.** `--reuse-values` keeps the empty values of the old chart, so the default requests are not set. Use `--reset-then-reuse-values` (Helm 3.14 or later) instead:
```sh
helm upgrade aws-efs-csi-driver aws-efs-csi-driver/aws-efs-csi-driver --namespace kube-system --reset-then-reuse-values
```
This keeps the values that you set yourself, including `{}`. To replace a `{}` with the default request, set it to `null`, for example by adding `--set node.resources=null`.

**Before you upgrade.** Charts without default requests could place the driver on a node with no unreserved CPU or memory. The default requests change the QoS class of the driver pods from BestEffort to Burstable. With requests, the scheduler can evict lower-priority pods to make room, or leave the driver pod `Pending`. While `efs-csi-node` is `Pending`, new EFS mounts on that node fail and existing mounts can hang. Check the unreserved CPU and memory of your nodes:
```sh
kubectl describe nodes | grep -A 5 "Allocated resources"
```
Each node needs 30m of CPU and 128Mi of memory for the `efs-csi-node` pod. Each `efs-csi-controller` pod needs 30m and 104Mi. If there is not enough, set lower requests or `{}`. For `efs-csi-node` only, you can instead use the `OnDelete` [update strategy](#update-strategy).

## Timeouts
For most highly concurrent workloads, we recommend increasing the default timeout argument set in the [external-provisioner](https://github.com/kubernetes-csi/external-provisioner) from 15 seconds to 60 seconds. This will avoid provisioning failures due to throttling and resource contention in the controller container. 

## Update Strategy
* The node DaemonSet uses the `RollingUpdate` strategy by default. Set [rolling update](https://kubernetes.io/docs/tasks/manage-daemon/update-daemon-set/) parameters such as `maxUnavailable` and `maxSurge` with `node.rollingUpdate`.
* To use another strategy, set the full DaemonSet `updateStrategy` with `node.updateStrategy`, for example `type: OnDelete`. `node.updateStrategy` and `node.rollingUpdate` cannot both be set.
* With `OnDelete`, a change to the node pod spec, such as new resource requests or a new image, does not restart running `efs-csi-node` pods. A node gets the new pod only when its `efs-csi-node` pod is deleted, for example when the node is replaced. This keeps existing mounts running, and nodes provisioned afterwards are sized for the new requests. Nodes that are not replaced keep running the old version.
* Chart versions 3.4.1 and older also had `node.updateStrategy`, with the same meaning. Chart 4.0.0 removed it, and chart versions 4.0.0 to 4.6.0 ignore it. If your values file still contains `node.updateStrategy` from an older chart, it takes effect again after an upgrade to this version. Remove it, or check that it is the strategy you want, before you upgrade. If it is set together with `node.rollingUpdate`, the upgrade fails with an error.

## Efs-proxy OOMKilled under heavy NFS write workloads

### Symptom
When the `efs-csi-node` pod's memory limit is configured too low for the workload, the `efs-proxy` container may be OOMKilled under sustained NFS write traffic, particularly when multiple mounts share the same node. 

This is a resource configuration issue. Under high write workloads, the kernel accumulates a write backlog that gets flushed into the proxy after it restarts, which can cause repeated OOMKills if the memory limit is not sized accordingly. Increasing the pod's memory limit to match your workload is the recommended solution in most cases.

### Mitigation
- (Recommended) Increase memory limits for the CSI node container to accommodate your workload
- Force unmount the offending mount via the EKS node
- Reduce `wsize` in mount option (1MiB by default) to lower the size of each NFS WRITE RPC, which reduces per-request memory consumption in the proxy buffer
- Use `soft` mount or `timeo`+`retrans` mount options to limit kernel retry behavior

## Using botocore to retrieve mount target ip address when dns name cannot be resolved (Amazon EFS only)
* Amazon EFS CSI driver supports using botocore to retrieve mount target ip address when dns name cannot be resolved, e.g., when user is mounting a file system in another VPC, botocore comes preinstalled on efs-csi-driver which can solve this DNS issue.
* IAM policy prerequisites to use this feature :  
  Allow ```elasticfilesystem:DescribeMountTargets``` and ```ec2:DescribeAvailabilityZones``` actions in your policy attached to the Amazon EKS service account role, refer to example policy [here](https://github.com/kubernetes-sigs/aws-efs-csi-driver/blob/master/docs/iam-policy-example.json#L9-L10).

## Cross-account: what happens if a mount target's AZ goes down?

It depends on which provisioning mode you used (see the [cross-account mount example](../examples/kubernetes/efs/cross_account_mount/README.md) and [parameters reference](parameters.md#cross-account-provisioning)):

- **DNS mode** (`crossaccount=true` in the secret) — each node resolves a mount target via DNS at mount time, so pods on healthy AZs keep working. Existing pods on the failed AZ lose connectivity until they are rescheduled.
- **Default per-node AZ selection** (no `az`, no `crossaccount`) — the controller resolves all available mount targets at provisioning time. Each node selects its own AZ's mount target; if a node's AZ has no mount target, it falls back to any available one (logged as a warning). Pods running on healthy AZs keep working.
- **Pinned AZ** (StorageClass `az=<zone>`) — every pod uses the mount target in `<zone>`. If that AZ goes down, all pods using this StorageClass lose connectivity.

If you are still on a driver version that baked a single random mount target IP into every PV, upgrade to `v3.1.0` or newer to get the default per-node AZ selection feature.

## fsGroup in securityContext is not respected — UID/GID is set only by the access point

**A pod's `securityContext` does not set the ownership of a dynamically provisioned
(`efs-ap`) volume.** The volume root is owned by the UID/GID on its access point,
which the driver takes from the StorageClass `uid`/`gid` parameters or allocates
from `gidRangeStart`/`gidRangeEnd`. `fsGroup` and `runAsUser` are not consulted.
This is a property of access points, not a bug; see upstream issue
[#1202](https://github.com/kubernetes-sigs/aws-efs-csi-driver/issues/1202).

With this StorageClass and pod:

```yaml
# StorageClass
parameters:
  provisioningMode: efs-ap
  fileSystemId: fs-0123456789abcdef0
  directoryPerms: "700"
  gidRangeStart: "1000"
  gidRangeEnd: "2000"
---
# Pod
securityContext:
  fsGroup: 1035
  runAsUser: 1035
```

the volume root is owned by the GID the driver allocated, not by `1035`:

```
$ ls -ld /var/lib/postgresql/data
drwx------ 2 1000 1000 6144 Jan  1 00:00 /var/lib/postgresql/data
```

This is not a permissions failure:
[user identity enforcement](https://docs.aws.amazon.com/efs/latest/ug/enforce-identity-access-points.html)
replaces the client's UID/GID with the access point's own, so access does not depend
on the UID the pod runs as. What breaks is applications that check directory
ownership before starting. For example, PostgreSQL exits with
`data directory "..." has wrong ownership`.

**To pin ownership, set `uid` and `gid` on the StorageClass:**

```yaml
parameters:
  provisioningMode: efs-ap
  fileSystemId: fs-0123456789abcdef0
  directoryPerms: "700"
  uid: "1035"
  gid: "1035"
```

The access point is then created as `1035:1035`, and a pod running as `1035` sees
the ownership it expects. `uid`/`gid` take precedence over `gidRangeStart`/
`gidRangeEnd`, which the driver does not consult when both are set. EFS applies
this ownership only when it creates the root directory; a directory that already
exists keeps its current owner, so `uid`/`gid` will not change it.

`uid`/`gid` are fixed values on a cluster-scoped object and are not templated, so
workloads that run as different UIDs need one StorageClass per UID. If you need
ownership to vary per pod, use
[static provisioning](../examples/kubernetes/efs/static_provisioning/README.md)
without an access point: nothing then overrides the client identity, so the pod's
own UID reaches EFS and an init container can `chown` the directory. This trades
away isolation — there is no access point to confine clients to a subdirectory or
to enforce an identity. Use it only within a single trust boundary, and see
[Tenant Isolation](#tenant-isolation) below.

## Mounting through an endpoint (file systems without mount targets)

With an efs-utils version that supports endpoints, a node can mount a file system that has no mount target it can reach. efs-utils makes the decision at mount time; the driver passes the volume through unchanged.

- **Default (`connection_mode = auto`).** efs-utils uses a mount target that the node can reach. If the node's VPC has no mount target for the file system, it connects through an endpoint. You do not need to configure the driver. This applies to static and dynamically provisioned volumes in the same account and Region.
- **Same Region only.** Mounting through an endpoint from outside of the AWS Region of the file system is unsupported due to performance reasons, so the node must run in the file system's Region. efs-utils fails such a mount with `Mounting via endpoint from outside of the AWS region of your file system is unsupported due to performance reasons.`
- **Requirements.** The `tls` and `iam` mount options (`tls` is on by default; add `iam` to the PV or StorageClass `mountOptions` for Amazon EFS, Amazon S3 Files always uses IAM), outbound TCP 443 from the node, and IAM permissions for the node identity: `elasticfilesystem:CreateMountSession` plus `ClientMount` (and `ClientWrite`/`ClientRootAccess` as needed) in both the `elasticfilesystem` and `elasticfilesystem-endpoint` services (`s3files` / `s3files-endpoint` for Amazon S3 Files). The node identity (the node IAM role, or the role of the node DaemonSet's service account) authorizes every mount on the node.
- **ARNs and `iam`.** An ARN names the file system; it does not select the path. Over a mount target, an ARN volume mounts with or without `iam`, like a volume with a bare ID. Only the endpoint path needs `tls` and `iam`.
- **Choosing the path.** To force one path for every mount on a node, set `--efs-utils-conf-overrides=mount:connection_mode=endpoint` (or `mount_target`). `mount:endpoint_ip_address_family=ipv4` pins IPv4 when IPv6 is not routable. Use `--s3files-utils-conf-overrides` for Amazon S3 Files.
- **Another account.** Name the file system by ARN: efs-utils looks up a bare file system ID in the node's own account. The file system policy must grant the node identity the actions above.
  - **Static provisioning.** Set the PV `volumeHandle` to the ARN, for example `arn:aws:elasticfilesystem:us-east-1:111122223333:file-system/fs-0123456789abcdef0::fsap-0123456789abcdef0`, or `arn:aws:s3files:us-east-1:111122223333:file-system/fs-0123456789abcdef0` for Amazon S3 Files. The ARN names the file system type, so no `efs:` or `s3files:` prefix is needed; a prefix that matches the ARN is accepted. Do not use the `az` mount option with an ARN; use `azid`.
  - **Dynamic provisioning.** Set the StorageClass `fileSystemId` to the file system ARN (directly, or through `fileSystemIdConfigRef`/`fileSystemIdSecretRef`). The controller creates each access point in the ARN's Region, and returns a volume ID with the ARN and no mount target addresses, so nodes mount it by ARN and efs-utils chooses the path. Deleting the volume deletes the access point in the same Region with the same provisioner Secret. The provisioner Secret's `awsRoleArn`, if set, must be a role in the file system's account (this is checked). The `az` parameter and the `crossaccount` Secret key select mount targets, and `enforceZoneAffinity` uses the owning account's zone names, so all three are rejected with an ARN (see [File system ARN](parameters.md#file-system-arn)). A StorageClass with a bare `fileSystemId` works as before.
  - **Mount target IP addresses.** A volume that has a mount target IP address (`mounttargetip`, including the per-AZ map that cross-account dynamic provisioning creates for a StorageClass with a bare `fileSystemId`) always uses that mount target. If the node cannot reach it, the mount fails; efs-utils does not fall back to an endpoint.

## Tenant Isolation
Refer to the [EKS Best Practices Guide on Tenant Isolation](https://docs.aws.amazon.com/eks/latest/best-practices/tenant-isolation.html).
