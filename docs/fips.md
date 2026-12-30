## FIPS support
The Federal Information Processing Standard (FIPS) Publication 140-3 is a US and Canadian government standard that specifies the security requirements for cryptographic modules that protect sensitive information. 

The AWS SDK will be instructed to use FIPS endpoints [via the `AWS_USE_FIPS_ENDPOINT` environment variable](https://docs.aws.amazon.com/sdkref/latest/guide/feature-endpoints.html) by setting helm parameter `useFIPS` to true (Both control plane communication in AWS SDK and mount operation will be in FIPS mode). FIPS endpoints are only supported in US and Canada regions, and thus the option will only work in regions that have both an STS and EC2 FIPS endpoint available. For a full list of current regions with FIPS endpoints available, see [the FIPS section of the AWS documentation](https://aws.amazon.com/compliance/fips/). 

> **Note:** Enabling FIPS (`useFIPS: true`) is not supported in regions without FIPS endpoints, and no workaround is supported. The CSI driver enters a crash loop at startup if `AWS_USE_FIPS_ENDPOINT` is set to true in non-US/Canada regions. Please only enable `useFIPS` in regions that support FIPS endpoints.

### Go Cryptographic Module
The driver image is built with `GOFIPS140=certified`, which links the latest version of the [Go Cryptographic Module](https://go.dev/doc/security/fips140) that has a CMVP certificate and is known to the Go release used for the build. The version can change when the driver moves to a new Go release. See [the Go documentation](https://go.dev/doc/security/fips140#module-versions-validations-and-compatibility) for the module versions and their certificates. The image sets `GODEBUG=fips140=off`, so FIPS mode is off by default.

When `useFIPS` is true, the Helm chart also sets `GODEBUG=fips140=on` on the driver container and on every sidecar container. In FIPS mode, the Go Cryptographic Module runs its self-tests and Go's TLS stack accepts only FIPS-approved algorithms. At startup, the driver logs the module version and whether FIPS mode is on (`"Go Cryptographic Module" fips140Enabled=true version=...`).

If you also set `GODEBUG` in `controller.env`, `node.env` or `sidecars.csiProvisioner.env`, the chart keeps your value and adds `fips140=on` to it (or `fips140=only`, if your value sets that). For example, `tlsmlkem=0` becomes `tlsmlkem=0,fips140=on`. When `useFIPS` is true, `GODEBUG` must be set with `value`, not `valueFrom`.
