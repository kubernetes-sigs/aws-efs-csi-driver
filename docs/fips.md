## FIPS support
The Federal Information Processing Standard (FIPS) Publication 140-3 is a US and Canadian government standard that specifies the security requirements for cryptographic modules that protect sensitive information. 

The AWS SDK will be instructed to use FIPS endpoints [via the `AWS_USE_FIPS_ENDPOINT` environment variable](https://docs.aws.amazon.com/sdkref/latest/guide/feature-endpoints.html) by setting helm parameter `useFIPS` to true (Both control plane communication in AWS SDK and mount operation will be in FIPS mode). FIPS endpoints are only supported in US and Canada regions, and thus the option will only work in regions that have both an STS and EC2 FIPS endpoint available. For a full list of current regions with FIPS endpoints available, see [the FIPS section of the AWS documentation](https://aws.amazon.com/compliance/fips/). 

> **Note:** Enabling FIPS (`useFIPS: true`) is not supported in regions without FIPS endpoints, and no workaround is supported. The CSI driver enters a crash loop at startup if `AWS_USE_FIPS_ENDPOINT` is set to true in non-US/Canada regions. Please only enable `useFIPS` in regions that support FIPS endpoints.
