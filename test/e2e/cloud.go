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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/efs"
	efstypes "github.com/aws/aws-sdk-go-v2/service/efs/types"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/s3files"
	s3filestypes "github.com/aws/aws-sdk-go-v2/service/s3files/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/kubernetes-sigs/aws-efs-csi-driver/pkg/util"
)

type cloud struct {
	efsclient     *efs.Client
	ec2client     *ec2.Client
	s3filesclient *s3files.Client
	s3client      *s3.Client
	iamclient     *iam.Client
	eksclient     *eks.Client
	stsclient     *sts.Client
	region        string
}

func NewCloud(region string) *cloud {
	cfg, _ := config.LoadDefaultConfig(context.TODO(), config.WithRegion(region))
	return &cloud{
		efsclient:     efs.NewFromConfig(cfg),
		ec2client:     ec2.NewFromConfig(cfg),
		s3filesclient: s3files.NewFromConfig(cfg),
		s3client:      s3.NewFromConfig(cfg),
		iamclient:     iam.NewFromConfig(cfg),
		eksclient:     eks.NewFromConfig(cfg),
		stsclient:     sts.NewFromConfig(cfg),
		region:        region,
	}
}

type CreateOptions struct {
	Name             string
	ClusterName      string
	SecurityGroupIds []string
	SubnetIds        []string
	// CreationToken makes the file system unique, and for S3 Files names its
	// bucket and role. Empty means ClusterName.
	CreationToken string
	// MountTargets creates a mount target in each of the cluster's subnets.
	// Without them, nodes reach the file system only through an endpoint.
	MountTargets bool
}

func (o CreateOptions) token() string {
	if o.CreationToken != "" {
		return o.CreationToken
	}
	return o.ClusterName
}

type S3FilesResources struct {
	FileSystemId string
	BucketName   string
	RoleName     string
}

func (c *cloud) CreateFileSystem(opts CreateOptions) (string, error) {
	tags := []efstypes.Tag{
		{
			Key:   aws.String("Name"),
			Value: aws.String(opts.Name),
		},
		{
			Key:   aws.String("KubernetesCluster"),
			Value: aws.String(opts.ClusterName),
		},
	}

	request := &efs.CreateFileSystemInput{
		CreationToken: aws.String(opts.token()),
		Tags:          tags,
	}
	ctx := context.TODO()
	var fileSystemId *string
	response, err := c.efsclient.CreateFileSystem(ctx, request)
	if err != nil {
		var FileSystemAlreadyExistsErr *efstypes.FileSystemAlreadyExists
		switch {
		case errors.As(err, &FileSystemAlreadyExistsErr):
			fileSystemId = FileSystemAlreadyExistsErr.FileSystemId
		default:
			return "", err
		}
	} else {
		fileSystemId = response.FileSystemId
	}

	err = c.ensureFileSystemStatus(*fileSystemId, "available")
	if err != nil {
		return "", err
	}
	if !opts.MountTargets {
		return *fileSystemId, nil
	}

	securityGroupIds := opts.SecurityGroupIds
	if len(securityGroupIds) == 0 {
		securityGroupId, err := c.getSecurityGroupId(opts.ClusterName)
		if err != nil {
			return "", err
		}
		securityGroupIds = []string{
			securityGroupId,
		}
	}
	if len(opts.SubnetIds) == 0 {
		matchingSubnetIds, err := c.getSubnetIds(opts.ClusterName)
		if err != nil {
			return "", err
		}
		opts.SubnetIds = append(opts.SubnetIds, matchingSubnetIds...)
	}

	for _, subnetId := range opts.SubnetIds {
		request := &efs.CreateMountTargetInput{
			FileSystemId:   fileSystemId,
			SubnetId:       &subnetId,
			SecurityGroups: securityGroupIds,
		}

		_, err := c.efsclient.CreateMountTarget(ctx, request)
		if err != nil {
			var MountTargetConflictErr *efstypes.MountTargetConflict
			switch {
			case errors.As(err, &MountTargetConflictErr):
				continue
			default:
				return "", err
			}
		}
	}

	err = c.ensureMountTargetStatus(*fileSystemId, "available")
	if err != nil {
		return "", err
	}

	return *fileSystemId, nil
}

func (c *cloud) DeleteFileSystem(fileSystemId string) error {
	err := c.deleteMountTargets(fileSystemId)
	if err != nil {
		return err
	}
	err = c.ensureNoMountTarget(fileSystemId)
	if err != nil {
		return err
	}
	request := &efs.DeleteFileSystemInput{
		FileSystemId: aws.String(fileSystemId),
	}
	ctx := context.TODO()
	_, err = c.efsclient.DeleteFileSystem(ctx, request)
	if err != nil {
		var FileSystemNotFoundErr *efstypes.FileSystemNotFound
		switch {
		case errors.As(err, &FileSystemNotFoundErr):
			return nil
		default:
			return err
		}
	}

	return nil
}

func (c *cloud) CreateAccessPoint(fileSystemId, clusterName string) (string, error) {
	tags := []efstypes.Tag{
		{
			Key:   aws.String("efs.csi.aws.com/cluster"),
			Value: aws.String("true"),
		},
	}

	request := &efs.CreateAccessPointInput{
		ClientToken:  &clusterName,
		FileSystemId: &fileSystemId,
		PosixUser: &efstypes.PosixUser{
			Gid: aws.Int64(1000),
			Uid: aws.Int64(1000),
		},
		RootDirectory: &efstypes.RootDirectory{
			CreationInfo: &efstypes.CreationInfo{
				OwnerGid:    aws.Int64(1000),
				OwnerUid:    aws.Int64(1000),
				Permissions: aws.String("0777"),
			},
			Path: aws.String("/integ-test"),
		},
		Tags: tags,
	}

	ctx := context.TODO()
	var accessPointId *string
	response, err := c.efsclient.CreateAccessPoint(ctx, request)
	if err != nil {
		return "", err
	}

	accessPointId = response.AccessPointId
	err = c.ensureAccessPointStatus(*accessPointId, "available")
	if err != nil {
		return "", err
	}

	return *accessPointId, nil
}

func (c *cloud) DeleteAccessPoint(accessPointId string) error {
	request := &efs.DeleteAccessPointInput{
		AccessPointId: &accessPointId,
	}

	ctx := context.TODO()
	_, err := c.efsclient.DeleteAccessPoint(ctx, request)
	if err != nil {
		return err
	}
	return nil
}

// getSecurityGroupId returns the node security group ID given cluster name
func (c *cloud) getSecurityGroupId(clusterName string) (string, error) {
	// First assume the cluster was installed by kops then fallback to EKS
	groupId, err := c.getKopsSecurityGroupId(clusterName)
	if err != nil {
		fmt.Printf("error getting kops node security group id: %v\n", err)
	} else {
		return groupId, nil
	}

	groupId, err = c.getEksSecurityGroupId(clusterName)
	if err != nil {
		return "", fmt.Errorf("error getting eks node security group id: %v", err)
	}
	return groupId, nil
}

func (c *cloud) getSubnetIds(clusterName string) ([]string, error) {
	// First assume the cluster was installed by kops then fallback to EKS
	subnetIds, err := c.getKopsSubnetIds(clusterName)
	if err != nil {
		fmt.Printf("error getting kops node subnet ids: %v\n", err)
	} else {
		return subnetIds, nil
	}

	subnetIds, err = c.getEksSubnetIds(clusterName)
	if err != nil {
		return nil, fmt.Errorf("error getting eks node subnet ids: %v", err)
	}
	return subnetIds, nil
}

// kops names the node security group nodes.$clustername and tags it
// Name=nodes.$clustername. As opposed to masters.$clustername and
// api.$clustername
func (c *cloud) getKopsSecurityGroupId(clusterName string) (string, error) {
	securityGroups, err := c.getFilteredSecurityGroups(
		[]ec2types.Filter{
			{
				Name: aws.String("tag:Name"),
				Values: []string{
					fmt.Sprintf("nodes.%s", clusterName),
				},
			},
		},
	)
	if err != nil {
		return "", err
	}

	return *securityGroups[0].GroupId, nil
}

// EKS unmanaged node groups:
// The node cloudformation template provided by EKS names the node security
// group *NodeSecurityGroup* and tags it
// aws:cloudformation:logical-id=NodeSecurityGroup
//
// EKS managed node groups:
// EKS doesn't create a separate node security group and instead reuses the
// cluster one: "EKS created security group applied to ENI that is attached to
// EKS Control Plane master nodes, as well as any managed workloads"
//
// In any case the security group is tagged kubernetes.io/cluster/$clustername
// so filter using that and try to find a security group with "node" in it. If
// no such group exists, use the first one in the response
func (c *cloud) getEksSecurityGroupId(clusterName string) (string, error) {
	securityGroups, err := c.getFilteredSecurityGroups(
		[]ec2types.Filter{
			{
				Name: aws.String("tag-key"),
				Values: []string{
					fmt.Sprintf("kubernetes.io/cluster/%s", clusterName),
				},
			},
		},
	)
	if err != nil {
		return "", err
	}

	securityGroupId := *securityGroups[0].GroupId
	for _, securityGroup := range securityGroups {
		if strings.Contains(strings.ToLower(*securityGroup.GroupName), "node") {
			securityGroupId = *securityGroup.GroupId
		}
	}

	return securityGroupId, nil
}

func (c *cloud) getKopsSubnetIds(clusterName string) ([]string, error) {
	return c.getFilteredSubnetIds(
		[]ec2types.Filter{
			{
				Name: aws.String("tag-key"),
				Values: []string{
					fmt.Sprintf("kubernetes.io/cluster/%s", clusterName),
				},
			},
		},
	)
}

func (c *cloud) getEksSubnetIds(clusterName string) ([]string, error) {
	subnetIds, err := c.getEksctlSubnetIds(clusterName)
	if err != nil {
		return nil, err
	} else if len(subnetIds) > 0 {
		return subnetIds, nil
	}
	return c.getEksCloudFormationSubnetIds(clusterName)
}

func (c *cloud) getEksctlSubnetIds(clusterName string) ([]string, error) {
	return c.getFilteredSubnetIds(
		[]ec2types.Filter{
			{
				Name: aws.String("tag:alpha.eksctl.io/cluster-name"),
				Values: []string{
					fmt.Sprintf("%s", clusterName),
				},
			},
		},
	)
}

func (c *cloud) getEksCloudFormationSubnetIds(clusterName string) ([]string, error) {
	// There are no guarantees about subnets created using the template
	// https://docs.aws.amazon.com/eks/latest/userguide/creating-a-vpc.html
	// because the subnet names are derived from the stack name which is
	// user-supplied. Assume that they are prefixed by cluster name and a dash.
	return c.getFilteredSubnetIds(
		[]ec2types.Filter{
			{
				Name: aws.String("tag:Name"),
				Values: []string{
					fmt.Sprintf("%s-*", clusterName),
				},
			},
		},
	)
}

func (c *cloud) getFilteredSecurityGroups(filters []ec2types.Filter) ([]ec2types.SecurityGroup, error) {
	request := &ec2.DescribeSecurityGroupsInput{
		Filters: filters,
	}

	ctx := context.TODO()
	response, err := c.ec2client.DescribeSecurityGroups(ctx, request)
	if err != nil {
		return nil, err
	}

	if len(response.SecurityGroups) == 0 {
		return nil, fmt.Errorf("no security groups found with filters %s", MarshalToString(filters))
	}

	return response.SecurityGroups, nil
}

func (c *cloud) getFilteredSubnetIds(filters []ec2types.Filter) ([]string, error) {
	request := &ec2.DescribeSubnetsInput{
		Filters: filters,
	}

	ctx := context.TODO()
	subnetIds := []string{}
	response, err := c.ec2client.DescribeSubnets(ctx, request)
	if err != nil {
		return subnetIds, err
	}

	if len(response.Subnets) == 0 {
		return []string{}, fmt.Errorf("no subnets found with filters %s", MarshalToString(filters))
	}

	for _, subnet := range response.Subnets {
		subnetIds = append(subnetIds, *subnet.SubnetId)
	}

	return subnetIds, nil
}

func (c *cloud) ensureFileSystemStatus(fileSystemId, status string) error {
	request := &efs.DescribeFileSystemsInput{
		FileSystemId: aws.String(fileSystemId),
	}
	ctx := context.TODO()

	for {
		response, err := c.efsclient.DescribeFileSystems(ctx, request)
		if err != nil {
			return err
		}

		if len(response.FileSystems) == 0 {
			return errors.New("no filesystem found")
		}

		if string(response.FileSystems[0].LifeCycleState) == status {
			return nil
		}
		time.Sleep(time.Second)
	}
}

func (c *cloud) ensureAccessPointStatus(accessPointId, status string) error {
	request := &efs.DescribeAccessPointsInput{
		AccessPointId: aws.String(accessPointId),
	}
	ctx := context.TODO()

	for {
		response, err := c.efsclient.DescribeAccessPoints(ctx, request)
		if err != nil {
			return err
		}

		if len(response.AccessPoints) == 0 {
			return errors.New("no access point found")
		}

		if string(response.AccessPoints[0].LifeCycleState) == status {
			return nil
		}
		time.Sleep(time.Second)
	}
}

func (c *cloud) ensureNoMountTarget(fileSystemId string) error {
	request := &efs.DescribeFileSystemsInput{
		FileSystemId: aws.String(fileSystemId),
	}
	ctx := context.TODO()

	for {
		response, err := c.efsclient.DescribeFileSystems(ctx, request)
		if err != nil {
			return err
		}

		if len(response.FileSystems) == 0 {
			return errors.New("no filesystem found")
		}

		if int32(response.FileSystems[0].NumberOfMountTargets) == 0 {
			return nil
		}
		time.Sleep(time.Second)
	}
}

func (c *cloud) ensureMountTargetStatus(fileSystemId, status string) error {
	request := &efs.DescribeMountTargetsInput{
		FileSystemId: aws.String(fileSystemId),
	}

	ctx := context.TODO()
	for {
		response, err := c.efsclient.DescribeMountTargets(ctx, request)
		if err != nil {
			return err
		}

		done := true
		for _, target := range response.MountTargets {
			if string(target.LifeCycleState) != status {
				done = false
				break
			}
		}
		if done {
			return nil
		}
		time.Sleep(10 * time.Second)
	}
}

func (c *cloud) deleteMountTargets(fileSystemId string) error {
	request := &efs.DescribeMountTargetsInput{
		FileSystemId: aws.String(fileSystemId),
	}
	ctx := context.TODO()

	response, err := c.efsclient.DescribeMountTargets(ctx, request)
	if err != nil {
		return err
	}

	for _, target := range response.MountTargets {
		request := &efs.DeleteMountTargetInput{
			MountTargetId: target.MountTargetId,
		}

		_, err := c.efsclient.DeleteMountTarget(ctx, request)
		if err != nil {
			var MountTargetNotFoundErr *efstypes.MountTargetNotFound
			switch {
			case errors.As(err, &MountTargetNotFoundErr):
				return nil
			default:
				return err
			}
		}
	}

	return nil
}

func (c *cloud) CreateS3FilesFileSystem(opts CreateOptions) (_ *S3FilesResources, err error) {
	ctx := context.TODO()

	// Track resources for cleanup
	var bucketName string
	var roleName string
	var fileSystemId *string

	// If creation fails, delete what was created, file system first: the bucket
	// can't be deleted while a file system uses it, and a file system whose role
	// is gone can't recover. Cleanup failures are returned with the original error.
	defer func() {
		if err == nil {
			return
		}
		resources := &S3FilesResources{BucketName: bucketName, RoleName: roleName}
		if fileSystemId != nil {
			resources.FileSystemId = *fileSystemId
		}
		fmt.Printf("Cleaning up S3Files resources after failure: %+v\n", *resources)
		if cleanupErr := c.DeleteS3FilesFileSystem(resources); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("cleaning up after failed S3Files setup: %w", cleanupErr))
		}
	}()

	// Step 1: Create S3 bucket
	bucketName = fmt.Sprintf("s3files-csi-e2e-%s", strings.ToLower(opts.token()))
	fmt.Printf("Creating S3 bucket: %s\n", bucketName)

	createBucket := &s3.CreateBucketInput{Bucket: aws.String(bucketName)}
	// us-east-1 is the default location, and S3 rejects it as a constraint.
	if c.region != "us-east-1" {
		createBucket.CreateBucketConfiguration = &s3types.CreateBucketConfiguration{
			LocationConstraint: s3types.BucketLocationConstraint(c.region),
		}
	}
	_, err = c.s3client.CreateBucket(ctx, createBucket)
	if err != nil {
		var bucketAlreadyExists *s3types.BucketAlreadyExists
		var bucketAlreadyOwnedByYou *s3types.BucketAlreadyOwnedByYou
		switch {
		case errors.As(err, &bucketAlreadyExists):
			fmt.Printf("Bucket %s already exists\n", bucketName)
		case errors.As(err, &bucketAlreadyOwnedByYou):
			fmt.Printf("Bucket %s already owned by you\n", bucketName)
		default:
			return nil, fmt.Errorf("failed to create S3 bucket: %v", err)
		}
	}

	// Enable versioning on the bucket (required for S3 Files)
	fmt.Printf("Enabling versioning on S3 bucket: %s\n", bucketName)
	_, err = c.s3client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket: aws.String(bucketName),
		VersioningConfiguration: &s3types.VersioningConfiguration{
			Status: s3types.BucketVersioningStatusEnabled,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to enable versioning on S3 bucket: %v", err)
	}

	// Step 2: Create IAM role
	roleName = bucketName
	fmt.Printf("Creating IAM role: %s\n", roleName)

	// Trust policy for the role
	trustPolicy := `{
		"Version": "2012-10-17",
		"Statement": [
			{
				"Effect": "Allow",
				"Principal": {
					"Service": "elasticfilesystem.amazonaws.com"
				},
				"Action": "sts:AssumeRole"
			}
		]
	}`

	createRoleInput := &iam.CreateRoleInput{
		RoleName:                 aws.String(roleName),
		AssumeRolePolicyDocument: aws.String(trustPolicy),
		Description:              aws.String("Role for S3 Files access"),
		Tags: []iamtypes.Tag{
			{
				Key:   aws.String("Name"),
				Value: aws.String(roleName),
			},
			{
				Key:   aws.String("KubernetesCluster"),
				Value: aws.String(opts.ClusterName),
			},
		},
	}

	roleResponse, err := c.iamclient.CreateRole(ctx, createRoleInput)
	if err != nil {
		var entityAlreadyExists *iamtypes.EntityAlreadyExistsException
		if errors.As(err, &entityAlreadyExists) {
			fmt.Printf("IAM role %s already exists\n", roleName)
			getRoleInput := &iam.GetRoleInput{
				RoleName: aws.String(roleName),
			}
			getRoleResponse, getRoleErr := c.iamclient.GetRole(ctx, getRoleInput)
			if getRoleErr != nil {
				return nil, fmt.Errorf("failed to get existing IAM role: %v", getRoleErr)
			}
			roleResponse = &iam.CreateRoleOutput{
				Role: getRoleResponse.Role,
			}
		} else {
			return nil, fmt.Errorf("failed to create IAM role: %v", err)
		}
	}

	// Step 3: Attach policy to role for S3 access
	policyDocument := fmt.Sprintf(`{
		"Version": "2012-10-17",
		"Statement": [
			{
				"Effect": "Allow",
				"Action": [
					"s3:PutObject",
					"s3:Get*",
					"s3:DeleteObject",
					"s3:List*",
					"s3:AbortMultipartUpload"
				],
				"Resource": [
					"arn:aws:s3:::%s/*",
					"arn:aws:s3:::%s"
				]
			}
		]
	}`, bucketName, bucketName)

	policyName := fmt.Sprintf("S3FilesPolicy-%s", opts.ClusterName)
	_, err = c.iamclient.PutRolePolicy(ctx, &iam.PutRolePolicyInput{
		RoleName:       aws.String(roleName),
		PolicyName:     aws.String(policyName),
		PolicyDocument: aws.String(policyDocument),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to attach policy to IAM role: %v", err)
	}

	// Wait for IAM role to propagate
	fmt.Printf("Waiting 30 seconds for IAM role to propagate...\n")
	time.Sleep(30 * time.Second)

	// Step 4: Create S3 Files with bucket and role
	tags := []s3filestypes.Tag{
		{
			Key:   aws.String("Name"),
			Value: aws.String(opts.Name),
		},
		{
			Key:   aws.String("KubernetesCluster"),
			Value: aws.String(opts.ClusterName),
		},
	}

	request := &s3files.CreateFileSystemInput{
		Bucket:      aws.String("arn:aws:s3:::" + bucketName),
		ClientToken: aws.String(opts.token()),
		RoleArn:     roleResponse.Role.Arn,
		Tags:        tags,
	}

	response, err := c.s3filesclient.CreateFileSystem(ctx, request)
	if err != nil {
		var S3FilesAlreadyExistsErr *s3filestypes.ConflictException
		switch {
		case errors.As(err, &S3FilesAlreadyExistsErr):
			fileSystemId = S3FilesAlreadyExistsErr.ResourceId
		default:
			return nil, err
		}
	} else {
		fileSystemId = response.FileSystemId
	}
	fmt.Printf("Created S3Files filesystem: %s\n", *fileSystemId)

	err = c.ensureS3FilesFileSystemStatus(*fileSystemId, s3filestypes.LifeCycleStateAvailable)
	if err != nil {
		return nil, err
	}
	if !opts.MountTargets {
		return &S3FilesResources{
			FileSystemId: *fileSystemId,
			BucketName:   bucketName,
			RoleName:     roleName,
		}, nil
	}

	// Step 5: Create mount targets
	securityGroupIds := opts.SecurityGroupIds
	if len(securityGroupIds) == 0 {
		securityGroupId, err := c.getSecurityGroupId(opts.ClusterName)
		if err != nil {
			return nil, err
		}
		securityGroupIds = []string{
			securityGroupId,
		}
	}
	if len(opts.SubnetIds) == 0 {
		matchingSubnetIds, err := c.getSubnetIds(opts.ClusterName)
		if err != nil {
			return nil, err
		}
		opts.SubnetIds = append(opts.SubnetIds, matchingSubnetIds...)
	}

	for _, subnetId := range opts.SubnetIds {
		request := &s3files.CreateMountTargetInput{
			FileSystemId:   fileSystemId,
			SubnetId:       &subnetId,
			SecurityGroups: securityGroupIds,
		}

		_, err := c.s3filesclient.CreateMountTarget(ctx, request)
		if err != nil {
			var MountTargetConflictErr *s3filestypes.ConflictException
			switch {
			case errors.As(err, &MountTargetConflictErr):
				continue
			default:
				return nil, err
			}
		}
		fmt.Printf("Created mount target for subnet %s\n", subnetId)
	}

	err = c.ensureS3FilesMountTargetStatus(*fileSystemId, s3filestypes.LifeCycleStateAvailable)
	if err != nil {
		return nil, err
	}

	fmt.Printf("Successfully created S3Files filesystem %s with bucket %s and role %s\n",
		*fileSystemId, bucketName, roleName)

	return &S3FilesResources{
		FileSystemId: *fileSystemId,
		BucketName:   bucketName,
		RoleName:     roleName,
	}, nil
}

// DeleteS3FilesFileSystem deletes the S3 Files file system with its mount
// targets and access points, then its bucket and IAM role. It tries every step
// and returns all failures, so a leaked resource fails the suite. Empty fields
// are skipped, so it also cleans up after a partly failed CreateS3FilesFileSystem.
func (c *cloud) DeleteS3FilesFileSystem(resources *S3FilesResources) error {
	var errs []error
	if resources.FileSystemId != "" {
		gone, err := c.deleteS3FilesFileSystem(resources.FileSystemId)
		if err != nil {
			errs = append(errs, err)
		}
		// The bucket can't be deleted while a file system uses it, and a file
		// system whose role is gone can't recover, so keep both for a later
		// cleanup to delete the file system.
		if !gone {
			fmt.Printf("Keeping S3 bucket %s and IAM role %s: S3Files file system %s is not confirmed deleted\n", resources.BucketName, resources.RoleName, resources.FileSystemId)
			return errors.Join(errs...)
		}
	}

	// Clean up S3 bucket
	if resources.BucketName != "" {
		fmt.Printf("Cleaning up S3 bucket: %s\n", resources.BucketName)
		if err := c.deleteS3Bucket(resources.BucketName); err != nil {
			errs = append(errs, fmt.Errorf("deleting S3 bucket %s: %w", resources.BucketName, err))
		}
	}

	// Clean up IAM role
	if resources.RoleName != "" {
		fmt.Printf("Cleaning up IAM role: %s\n", resources.RoleName)
		if err := c.deleteIAMRole(resources.RoleName); err != nil {
			errs = append(errs, fmt.Errorf("deleting IAM role %s: %w", resources.RoleName, err))
		}
	}
	return errors.Join(errs...)
}

// deleteS3FilesFileSystem deletes an S3 Files file system with its mount targets
// and access points, and waits until it is gone. It reports whether the file
// system is confirmed deleted.
func (c *cloud) deleteS3FilesFileSystem(fileSystemId string) (gone bool, _ error) {
	ctx := context.TODO()
	var errs []error

	// Delete mount targets
	err := c.deleteS3FilesMountTargets(fileSystemId)
	if err == nil {
		err = c.ensureNoS3FilesMountTarget(fileSystemId)
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("deleting mount targets of S3Files file system %s: %w", fileSystemId, err))
	}

	// DeleteFileSystem fails while the file system has access points, for
	// example ones left behind by a volume that was never deleted.
	if err := c.deleteS3FilesAccessPoints(fileSystemId); err != nil {
		errs = append(errs, fmt.Errorf("deleting access points of S3Files file system %s: %w", fileSystemId, err))
	}

	// Delete the S3 Files file system
	request := &s3files.DeleteFileSystemInput{
		FileSystemId: aws.String(fileSystemId),
		ForceDelete:  aws.Bool(true),
	}
	_, err = c.s3filesclient.DeleteFileSystem(ctx, request)
	var FileSystemNotFoundErr *s3filestypes.ResourceNotFoundException
	switch {
	case err == nil:
		// Wait for the S3 Files file system to be fully deleted before deleting the bucket
		if err := c.ensureNoS3FilesFileSystem(fileSystemId); err != nil {
			errs = append(errs, fmt.Errorf("confirming deletion of S3Files file system %s: %w", fileSystemId, err))
		} else {
			fmt.Printf("S3Files file system %s is confirmed to be deleted\n", fileSystemId)
			gone = true
		}
	case errors.As(err, &FileSystemNotFoundErr):
		fmt.Printf("S3Files file system %s not found, continuing with cleanup\n", fileSystemId)
		gone = true
	default:
		errs = append(errs, fmt.Errorf("deleting S3Files file system %s: %w", fileSystemId, err))
	}
	return gone, errors.Join(errs...)
}

// deleteS3FilesAccessPoints deletes every access point of an S3 Files file
// system and waits until none are left.
func (c *cloud) deleteS3FilesAccessPoints(fileSystemId string) error {
	ctx := context.TODO()
	deadline := time.Now().Add(s3FilesWaitTimeout)
	for {
		var ids []string
		var nextToken *string
		for {
			response, err := c.s3filesclient.ListAccessPoints(ctx, &s3files.ListAccessPointsInput{
				FileSystemId: aws.String(fileSystemId),
				NextToken:    nextToken,
			})
			if err != nil {
				var notFoundErr *s3filestypes.ResourceNotFoundException
				if errors.As(err, &notFoundErr) {
					return nil
				}
				return err
			}
			for _, ap := range response.AccessPoints {
				ids = append(ids, aws.ToString(ap.AccessPointId))
			}
			if response.NextToken == nil {
				break
			}
			nextToken = response.NextToken
		}
		if len(ids) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for access points %v to be deleted", s3FilesWaitTimeout, ids)
		}
		for _, id := range ids {
			fmt.Printf("Deleting leftover S3Files access point %s of file system %s\n", id, fileSystemId)
			_, err := c.s3filesclient.DeleteAccessPoint(ctx, &s3files.DeleteAccessPointInput{AccessPointId: aws.String(id)})
			var notFoundErr *s3filestypes.ResourceNotFoundException
			if err != nil && !errors.As(err, &notFoundErr) {
				return fmt.Errorf("deleting access point %s: %w", id, err)
			}
		}
		time.Sleep(5 * time.Second)
	}
}

func (c *cloud) ensureS3FilesFileSystemStatus(fileSystemId string, status s3filestypes.LifeCycleState) error {
	ctx := context.TODO()
	deadline := time.Now().Add(s3FilesWaitTimeout)

	for {
		// Look the file system up by ID. ListFileSystems is paginated, so scanning
		// only its first page can miss the file system and wait forever.
		response, err := c.s3filesclient.GetFileSystem(ctx, &s3files.GetFileSystemInput{
			FileSystemId: aws.String(fileSystemId),
		})
		if err != nil {
			return err
		}

		if response.Status == status {
			return nil
		}
		statusMsg := aws.ToString(response.StatusMessage)
		if isTerminalS3FilesState(response.Status, status) {
			return fmt.Errorf("S3Files file system %s entered state %s while waiting for %s: %s", fileSystemId, response.Status, status, statusMsg)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for S3Files file system %s to reach %s (last state %s: %s)", s3FilesWaitTimeout, fileSystemId, status, response.Status, statusMsg)
		}
		fmt.Printf("S3Files file system %s status: %s (waiting for %s) with message %s\n", fileSystemId, response.Status, status, statusMsg)
		time.Sleep(10 * time.Second)
	}
}

func (c *cloud) ensureS3FilesMountTargetStatus(fileSystemId string, status s3filestypes.LifeCycleState) error {
	ctx := context.TODO()
	deadline := time.Now().Add(s3FilesWaitTimeout)

	for {
		request := &s3files.ListMountTargetsInput{
			FileSystemId: aws.String(fileSystemId),
		}
		response, err := c.s3filesclient.ListMountTargets(ctx, request)
		if err != nil {
			return err
		}

		var pending *s3filestypes.ListMountTargetsDescription
		for i := range response.MountTargets {
			if response.MountTargets[i].Status != status {
				pending = &response.MountTargets[i]
				break
			}
		}
		if pending == nil {
			return nil
		}

		mountTargetId := aws.ToString(pending.MountTargetId)
		statusMsg := aws.ToString(pending.StatusMessage)
		if isTerminalS3FilesState(pending.Status, status) {
			return fmt.Errorf("S3Files mount target %s entered state %s while waiting for %s: %s", mountTargetId, pending.Status, status, statusMsg)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for S3Files mount target %s to reach %s (last state %s: %s)", s3FilesWaitTimeout, mountTargetId, status, pending.Status, statusMsg)
		}
		fmt.Printf("S3Files mount target %s status: %s (waiting for %s) with message %s\n", mountTargetId, pending.Status, status, statusMsg)
		time.Sleep(10 * time.Second)
	}
}

func (c *cloud) deleteS3FilesMountTargets(fileSystemId string) error {
	request := &s3files.ListMountTargetsInput{
		FileSystemId: aws.String(fileSystemId),
	}
	ctx := context.TODO()

	response, err := c.s3filesclient.ListMountTargets(ctx, request)
	if err != nil {
		return err
	}

	for _, target := range response.MountTargets {
		request := &s3files.DeleteMountTargetInput{
			MountTargetId: target.MountTargetId,
		}

		_, err := c.s3filesclient.DeleteMountTarget(ctx, request)
		if err != nil {
			var MountTargetNotFoundErr *s3filestypes.ResourceNotFoundException
			switch {
			case errors.As(err, &MountTargetNotFoundErr):
				return nil
			default:
				return err
			}
		}
	}

	return nil
}

func (c *cloud) ensureNoS3FilesMountTarget(fileSystemId string) error {
	ctx := context.TODO()

	for {
		request := &s3files.ListMountTargetsInput{
			FileSystemId: aws.String(fileSystemId),
		}
		response, err := c.s3filesclient.ListMountTargets(ctx, request)
		if err != nil {
			return err
		}

		if len(response.MountTargets) == 0 {
			return nil
		}
		time.Sleep(time.Second)
	}
}

func (c *cloud) ensureNoS3FilesFileSystem(fileSystemId string) error {
	ctx := context.TODO()
	deadline := time.Now().Add(s3FilesWaitTimeout)

	for {
		// Look the file system up by ID rather than scanning the first page of
		// ListFileSystems, which would report a file system that is not on that
		// page as already deleted.
		response, err := c.s3filesclient.GetFileSystem(ctx, &s3files.GetFileSystemInput{
			FileSystemId: aws.String(fileSystemId),
		})
		if err != nil {
			var notFoundErr *s3filestypes.ResourceNotFoundException
			if errors.As(err, &notFoundErr) {
				return nil
			}
			return err
		}
		if response.Status == s3filestypes.LifeCycleStateDeleted {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for S3Files file system %s to be deleted (last state %s)", s3FilesWaitTimeout, fileSystemId, response.Status)
		}
		fmt.Printf("S3Files file system %s status: %s (waiting for deletion)\n", fileSystemId, response.Status)
		time.Sleep(10 * time.Second)
	}
}

// s3FilesWaitTimeout bounds how long the e2e setup and cleanup wait for an
// S3Files file system or mount target to change state, so a resource that
// never settles fails the suite with its last known state instead of hanging.
const s3FilesWaitTimeout = 15 * time.Minute

// isTerminalS3FilesState reports whether state is one the resource cannot
// leave on its own to reach want, so there is no point in waiting further.
func isTerminalS3FilesState(state, want s3filestypes.LifeCycleState) bool {
	if state == want {
		return false
	}
	switch state {
	case s3filestypes.LifeCycleStateError,
		s3filestypes.LifeCycleStateMisconfigured,
		s3filestypes.LifeCycleStateDeleting,
		s3filestypes.LifeCycleStateDeleted:
		return true
	}
	return false
}

// Helper function to delete S3 bucket
func (c *cloud) deleteS3Bucket(bucketName string) error {
	ctx := context.TODO()

	var keyMarker *string
	var versionMarker *string
	totalDeleted := 0

	for {
		// List object versions
		listInput := &s3.ListObjectVersionsInput{
			Bucket:          aws.String(bucketName),
			KeyMarker:       keyMarker,
			VersionIdMarker: versionMarker,
		}

		listOutput, err := c.s3client.ListObjectVersions(ctx, listInput)
		if err != nil {
			return fmt.Errorf("failed to list object versions: %w", err)
		}

		if len(listOutput.Versions) == 0 && len(listOutput.DeleteMarkers) == 0 {
			break
		}

		// Prepare objects to delete
		var objectsToDelete []types.ObjectIdentifier

		// Add all versions
		for _, version := range listOutput.Versions {
			objectsToDelete = append(objectsToDelete, types.ObjectIdentifier{
				Key:       version.Key,
				VersionId: version.VersionId,
			})
		}

		// Add all delete markers
		for _, marker := range listOutput.DeleteMarkers {
			objectsToDelete = append(objectsToDelete, types.ObjectIdentifier{
				Key:       marker.Key,
				VersionId: marker.VersionId,
			})
		}

		if len(objectsToDelete) > 0 {
			// Delete objects in batch
			deleteInput := &s3.DeleteObjectsInput{
				Bucket: aws.String(bucketName),
				Delete: &types.Delete{
					Objects: objectsToDelete,
					Quiet:   new(bool), // false to get detailed response
				},
			}

			deleteOutput, err := c.s3client.DeleteObjects(ctx, deleteInput)
			if err != nil {
				return fmt.Errorf("failed to delete objects: %w", err)
			}

			totalDeleted += len(deleteOutput.Deleted)
			fmt.Printf("Deleted %d objects/versions (total: %d)\n", len(deleteOutput.Deleted), totalDeleted)

			// Check for errors
			if len(deleteOutput.Errors) > 0 {
				for _, delErr := range deleteOutput.Errors {
					fmt.Printf("Error deleting %s (version %s): %s - %s\n",
						*delErr.Key, *delErr.VersionId, *delErr.Code, *delErr.Message)
				}
			}
		}

		// Check if there are more objects to list
		if !*listOutput.IsTruncated {
			break
		}

		// Set markers for next iteration
		keyMarker = listOutput.NextKeyMarker
		versionMarker = listOutput.NextVersionIdMarker
	}

	fmt.Printf("Total objects/versions deleted: %d\n", totalDeleted)

	// Delete the bucket
	_, err := c.s3client.DeleteBucket(ctx, &s3.DeleteBucketInput{
		Bucket: aws.String(bucketName),
	})
	if err != nil {
		fmt.Printf("Warning: failed to delete S3 bucket %s: %v\n", bucketName, err)
		return err
	}

	fmt.Printf("Successfully deleted S3 bucket: %s\n", bucketName)
	return nil
}

// Helper function to delete IAM role and its policies
func (c *cloud) deleteIAMRole(roleName string) error {
	ctx := context.TODO()

	// First, delete all inline policies attached to the role
	listRolePoliciesInput := &iam.ListRolePoliciesInput{
		RoleName: aws.String(roleName),
	}

	listRolePoliciesOutput, err := c.iamclient.ListRolePolicies(ctx, listRolePoliciesInput)
	if err != nil {
		fmt.Printf("Warning: failed to list policies for role %s: %v\n", roleName, err)
	} else {
		for _, policyName := range listRolePoliciesOutput.PolicyNames {
			deleteRolePolicyInput := &iam.DeleteRolePolicyInput{
				RoleName:   aws.String(roleName),
				PolicyName: aws.String(policyName),
			}

			_, err = c.iamclient.DeleteRolePolicy(ctx, deleteRolePolicyInput)
			if err != nil {
				fmt.Printf("Warning: failed to delete policy %s from role %s: %v\n", policyName, roleName, err)
			}
		}
	}

	// Delete the role
	deleteRoleInput := &iam.DeleteRoleInput{
		RoleName: aws.String(roleName),
	}

	_, err = c.iamclient.DeleteRole(ctx, deleteRoleInput)
	if err != nil {
		fmt.Printf("Warning: failed to delete IAM role %s: %v\n", roleName, err)
		return err
	}

	fmt.Printf("Successfully deleted IAM role: %s\n", roleName)
	return nil
}

func MarshalToString(data interface{}) string {
	jsonBytes, _ := json.MarshalIndent(data, "", "  ")
	return string(jsonBytes)
}

// AccountId returns the account of the caller's credentials.
func (c *cloud) AccountId() (string, error) {
	out, err := c.stsclient.GetCallerIdentity(context.TODO(), &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.Account), nil
}

// FileSystemArn returns the ARN of an EFS or S3 Files file system.
func (c *cloud) FileSystemArn(fsType util.FileSystemType, fileSystemId string) (string, error) {
	ctx := context.TODO()
	if fsType == util.FileSystemTypeEFS {
		out, err := c.efsclient.DescribeFileSystems(ctx, &efs.DescribeFileSystemsInput{FileSystemId: aws.String(fileSystemId)})
		if err != nil {
			return "", err
		}
		if len(out.FileSystems) != 1 {
			return "", fmt.Errorf("DescribeFileSystems %s returned %d file systems", fileSystemId, len(out.FileSystems))
		}
		return aws.ToString(out.FileSystems[0].FileSystemArn), nil
	}
	out, err := c.s3filesclient.GetFileSystem(ctx, &s3files.GetFileSystemInput{FileSystemId: aws.String(fileSystemId)})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.FileSystemArn), nil
}

// MountTargetCount returns the number of mount targets of an EFS or S3 Files
// file system, in any state.
func (c *cloud) MountTargetCount(fsType util.FileSystemType, fileSystemId string) (int, error) {
	ctx := context.TODO()
	if fsType == util.FileSystemTypeEFS {
		out, err := c.efsclient.DescribeMountTargets(ctx, &efs.DescribeMountTargetsInput{FileSystemId: aws.String(fileSystemId)})
		if err != nil {
			return 0, err
		}
		return len(out.MountTargets), nil
	}
	out, err := c.s3filesclient.ListMountTargets(ctx, &s3files.ListMountTargetsInput{FileSystemId: aws.String(fileSystemId)})
	if err != nil {
		return 0, err
	}
	return len(out.MountTargets), nil
}

// PutFileSystemPolicy sets the file system policy of an EFS or S3 Files
// file system.
func (c *cloud) PutFileSystemPolicy(fsType util.FileSystemType, fileSystemId, policy string) error {
	ctx := context.TODO()
	if fsType == util.FileSystemTypeEFS {
		_, err := c.efsclient.PutFileSystemPolicy(ctx, &efs.PutFileSystemPolicyInput{
			FileSystemId: aws.String(fileSystemId),
			Policy:       aws.String(policy),
		})
		return err
	}
	_, err := c.s3filesclient.PutFileSystemPolicy(ctx, &s3files.PutFileSystemPolicyInput{
		FileSystemId: aws.String(fileSystemId),
		Policy:       aws.String(policy),
	})
	return err
}
