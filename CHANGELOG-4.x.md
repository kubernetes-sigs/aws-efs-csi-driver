# V4.0.0
* Helm: add node.updateStrategy to allow OnDelete for the node DaemonSet ([#2030](https://github.com/kubernetes-sigs/aws-efs-csi-driver/pull/2030), [@youwalther65](https://github.com/youwalther65))
* Add liveness probe for node-driver-registrar ([#2031](https://github.com/kubernetes-sigs/aws-efs-csi-driver/pull/2031), [@DavidXU12345](https://github.com/DavidXU12345))
* Support mounting through an endpoint, and file system ARNs ([#2036](https://github.com/kubernetes-sigs/aws-efs-csi-driver/pull/2036), [@ANorwell](https://github.com/ANorwell))

# V4.0.1
* Match cross-account mount targets by AZ ID first, then AZ name ([#2034](https://github.com/kubernetes-sigs/aws-efs-csi-driver/pull/2034), [@rdiazgav](https://github.com/rdiazgav))
* Document that FIPS is not supported in regions without FIPS endpoints ([#2042](https://github.com/kubernetes-sigs/aws-efs-csi-driver/pull/2042), [@DavidXU12345](https://github.com/DavidXU12345))
* Bump Go to 1.26.12, x/net to v0.64.0, and sidecar images to fix CVEs ([#2045](https://github.com/kubernetes-sigs/aws-efs-csi-driver/pull/2045), [#2046](https://github.com/kubernetes-sigs/aws-efs-csi-driver/pull/2046), [@YangjinanHu](https://github.com/YangjinanHu))

# V4.0.2
* Drain volume stats before unmounting a target ([#2043](https://github.com/kubernetes-sigs/aws-efs-csi-driver/pull/2043), [@karthichu](https://github.com/karthichu))
* Set default resource requests on all containers ([#2052](https://github.com/kubernetes-sigs/aws-efs-csi-driver/pull/2052), [@DavidXU12345](https://github.com/DavidXU12345))
