## FIPS support
The Federal Information Processing Standard (FIPS) Publication 140-3 is a US and Canadian government standard that specifies the security requirements for cryptographic modules that protect sensitive information. 

The AWS SDK will be instructed to use FIPS endpoints [via the `AWS_USE_FIPS_ENDPOINT` environment variable](https://docs.aws.amazon.com/sdkref/latest/guide/feature-endpoints.html) by setting helm parameter `useFIPS` to true (Both control plane communication in AWS SDK and mount operation will be in FIPS mode). FIPS endpoints are only supported in US and Canada regions, and thus the option will only work in regions that have both an STS and EC2 FIPS endpoint available. For a full list of current regions with FIPS endpoints available, see [the FIPS section of the AWS documentation](https://aws.amazon.com/compliance/fips/). 

> **Note:** Enabling FIPS (`useFIPS: true`) is not supported in regions without FIPS endpoints, and no workaround is supported. The CSI driver enters a crash loop at startup if `AWS_USE_FIPS_ENDPOINT` is set to true in non-US/Canada regions. Please only enable `useFIPS` in regions that support FIPS endpoints.

### Go Cryptographic Module
The driver image is built with the [Go Cryptographic Module](https://go.dev/doc/security/fips140) v1.26.0 (`GOFIPS140=v1.26.0`), which is covered by [CMVP Certificate #5581](https://csrc.nist.gov/projects/cryptographic-module-validation-program/certificate/5581). The certified iteration of v1.26.0 ships in Go 1.26.12 and later. The image sets `GODEBUG=fips140=off`, so FIPS mode is off by default.

When `useFIPS` is true, the Helm chart also sets `GODEBUG=fips140=on` on the driver container and on every sidecar container. In FIPS mode, the Go Cryptographic Module runs its self-tests at startup and Go's TLS stack accepts only FIPS-approved algorithms. The driver logs whether FIPS mode is on at startup (`"Go Cryptographic Module" fips140Enabled=true`).
