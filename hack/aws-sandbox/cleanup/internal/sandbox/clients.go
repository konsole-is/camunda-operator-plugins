/*
Copyright 2026.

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

package sandbox

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/scheduler"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// IAM is the part of the API of iam that the cleanup calls. Each method
// behaves as the method of the same name of *iam.Client.
type IAM interface {
	ListRoles(ctx context.Context, in *iam.ListRolesInput, opts ...func(*iam.Options)) (*iam.ListRolesOutput, error)
	ListRoleTags(
		ctx context.Context,
		in *iam.ListRoleTagsInput,
		opts ...func(*iam.Options),
	) (*iam.ListRoleTagsOutput, error)
	ListRolePolicies(
		ctx context.Context,
		in *iam.ListRolePoliciesInput,
		opts ...func(*iam.Options),
	) (*iam.ListRolePoliciesOutput, error)
	DeleteRolePolicy(
		ctx context.Context,
		in *iam.DeleteRolePolicyInput,
		opts ...func(*iam.Options),
	) (*iam.DeleteRolePolicyOutput, error)
	ListAttachedRolePolicies(
		ctx context.Context,
		in *iam.ListAttachedRolePoliciesInput,
		opts ...func(*iam.Options),
	) (*iam.ListAttachedRolePoliciesOutput, error)
	DetachRolePolicy(
		ctx context.Context,
		in *iam.DetachRolePolicyInput,
		opts ...func(*iam.Options),
	) (*iam.DetachRolePolicyOutput, error)
	ListInstanceProfilesForRole(
		ctx context.Context,
		in *iam.ListInstanceProfilesForRoleInput,
		opts ...func(*iam.Options),
	) (*iam.ListInstanceProfilesForRoleOutput, error)
	RemoveRoleFromInstanceProfile(
		ctx context.Context,
		in *iam.RemoveRoleFromInstanceProfileInput,
		opts ...func(*iam.Options),
	) (*iam.RemoveRoleFromInstanceProfileOutput, error)
	DeleteRole(ctx context.Context, in *iam.DeleteRoleInput, opts ...func(*iam.Options)) (*iam.DeleteRoleOutput, error)
	ListPolicies(
		ctx context.Context,
		in *iam.ListPoliciesInput,
		opts ...func(*iam.Options),
	) (*iam.ListPoliciesOutput, error)
	ListPolicyTags(
		ctx context.Context,
		in *iam.ListPolicyTagsInput,
		opts ...func(*iam.Options),
	) (*iam.ListPolicyTagsOutput, error)
	ListPolicyVersions(
		ctx context.Context,
		in *iam.ListPolicyVersionsInput,
		opts ...func(*iam.Options),
	) (*iam.ListPolicyVersionsOutput, error)
	DeletePolicyVersion(
		ctx context.Context,
		in *iam.DeletePolicyVersionInput,
		opts ...func(*iam.Options),
	) (*iam.DeletePolicyVersionOutput, error)
	DeletePolicy(
		ctx context.Context,
		in *iam.DeletePolicyInput,
		opts ...func(*iam.Options),
	) (*iam.DeletePolicyOutput, error)
	ListOpenIDConnectProviders(
		ctx context.Context,
		in *iam.ListOpenIDConnectProvidersInput,
		opts ...func(*iam.Options),
	) (*iam.ListOpenIDConnectProvidersOutput, error)
	GetOpenIDConnectProvider(
		ctx context.Context,
		in *iam.GetOpenIDConnectProviderInput,
		opts ...func(*iam.Options),
	) (*iam.GetOpenIDConnectProviderOutput, error)
	DeleteOpenIDConnectProvider(
		ctx context.Context,
		in *iam.DeleteOpenIDConnectProviderInput,
		opts ...func(*iam.Options),
	) (*iam.DeleteOpenIDConnectProviderOutput, error)
}

// S3 is the part of the API of s3 that the cleanup calls. Each method
// behaves as the method of the same name of *s3.Client.
type S3 interface {
	ListBuckets(ctx context.Context, in *s3.ListBucketsInput, opts ...func(*s3.Options)) (*s3.ListBucketsOutput, error)
	GetBucketTagging(
		ctx context.Context,
		in *s3.GetBucketTaggingInput,
		opts ...func(*s3.Options),
	) (*s3.GetBucketTaggingOutput, error)
	ListObjectVersions(
		ctx context.Context,
		in *s3.ListObjectVersionsInput,
		opts ...func(*s3.Options),
	) (*s3.ListObjectVersionsOutput, error)
	DeleteObjects(
		ctx context.Context,
		in *s3.DeleteObjectsInput,
		opts ...func(*s3.Options),
	) (*s3.DeleteObjectsOutput, error)
	DeleteBucket(
		ctx context.Context,
		in *s3.DeleteBucketInput,
		opts ...func(*s3.Options),
	) (*s3.DeleteBucketOutput, error)
}

// STS is the part of the API of sts that the cleanup calls. Each method
// behaves as the method of the same name of *sts.Client.
type STS interface {
	GetCallerIdentity(
		ctx context.Context,
		in *sts.GetCallerIdentityInput,
		opts ...func(*sts.Options),
	) (*sts.GetCallerIdentityOutput, error)
}

// Tagging is the part of the API of resourcegroupstaggingapi that the cleanup calls. Each method
// behaves as the method of the same name of *resourcegroupstaggingapi.Client.
type Tagging interface {
	GetResources(
		ctx context.Context,
		in *resourcegroupstaggingapi.GetResourcesInput,
		opts ...func(*resourcegroupstaggingapi.Options),
	) (*resourcegroupstaggingapi.GetResourcesOutput, error)
}

// KMS is the part of the API of kms that the cleanup calls. Each method
// behaves as the method of the same name of *kms.Client.
type KMS interface {
	DescribeKey(
		ctx context.Context,
		in *kms.DescribeKeyInput,
		opts ...func(*kms.Options),
	) (*kms.DescribeKeyOutput, error)
	ListAliases(
		ctx context.Context,
		in *kms.ListAliasesInput,
		opts ...func(*kms.Options),
	) (*kms.ListAliasesOutput, error)
	DeleteAlias(
		ctx context.Context,
		in *kms.DeleteAliasInput,
		opts ...func(*kms.Options),
	) (*kms.DeleteAliasOutput, error)
	ScheduleKeyDeletion(
		ctx context.Context,
		in *kms.ScheduleKeyDeletionInput,
		opts ...func(*kms.Options),
	) (*kms.ScheduleKeyDeletionOutput, error)
}

// EC2 is the part of the API of ec2 that the cleanup calls. Each method
// behaves as the method of the same name of *ec2.Client.
type EC2 interface {
	DescribeInstances(
		ctx context.Context,
		in *ec2.DescribeInstancesInput,
		opts ...func(*ec2.Options),
	) (*ec2.DescribeInstancesOutput, error)
	TerminateInstances(
		ctx context.Context,
		in *ec2.TerminateInstancesInput,
		opts ...func(*ec2.Options),
	) (*ec2.TerminateInstancesOutput, error)
	DescribeVolumes(
		ctx context.Context,
		in *ec2.DescribeVolumesInput,
		opts ...func(*ec2.Options),
	) (*ec2.DescribeVolumesOutput, error)
	DeleteVolume(
		ctx context.Context,
		in *ec2.DeleteVolumeInput,
		opts ...func(*ec2.Options),
	) (*ec2.DeleteVolumeOutput, error)
	DescribeNetworkInterfaces(
		ctx context.Context,
		in *ec2.DescribeNetworkInterfacesInput,
		opts ...func(*ec2.Options),
	) (*ec2.DescribeNetworkInterfacesOutput, error)
	DeleteNetworkInterface(
		ctx context.Context,
		in *ec2.DeleteNetworkInterfaceInput,
		opts ...func(*ec2.Options),
	) (*ec2.DeleteNetworkInterfaceOutput, error)
	DescribeSecurityGroups(
		ctx context.Context,
		in *ec2.DescribeSecurityGroupsInput,
		opts ...func(*ec2.Options),
	) (*ec2.DescribeSecurityGroupsOutput, error)
	DeleteSecurityGroup(
		ctx context.Context,
		in *ec2.DeleteSecurityGroupInput,
		opts ...func(*ec2.Options),
	) (*ec2.DeleteSecurityGroupOutput, error)
	DescribeNatGateways(
		ctx context.Context,
		in *ec2.DescribeNatGatewaysInput,
		opts ...func(*ec2.Options),
	) (*ec2.DescribeNatGatewaysOutput, error)
	DescribeAddresses(
		ctx context.Context,
		in *ec2.DescribeAddressesInput,
		opts ...func(*ec2.Options),
	) (*ec2.DescribeAddressesOutput, error)
	DescribeRegions(
		ctx context.Context,
		in *ec2.DescribeRegionsInput,
		opts ...func(*ec2.Options),
	) (*ec2.DescribeRegionsOutput, error)
}

// EKS is the part of the API of eks that the cleanup calls. Each method
// behaves as the method of the same name of *eks.Client.
type EKS interface {
	ListClusters(
		ctx context.Context,
		in *eks.ListClustersInput,
		opts ...func(*eks.Options),
	) (*eks.ListClustersOutput, error)
	DescribeCluster(
		ctx context.Context,
		in *eks.DescribeClusterInput,
		opts ...func(*eks.Options),
	) (*eks.DescribeClusterOutput, error)
	DeleteCluster(
		ctx context.Context,
		in *eks.DeleteClusterInput,
		opts ...func(*eks.Options),
	) (*eks.DeleteClusterOutput, error)
}

// ECR is the part of the API of ecr that the cleanup calls. Each method
// behaves as the method of the same name of *ecr.Client.
type ECR interface {
	DescribeImages(
		ctx context.Context,
		in *ecr.DescribeImagesInput,
		opts ...func(*ecr.Options),
	) (*ecr.DescribeImagesOutput, error)
	BatchDeleteImage(
		ctx context.Context,
		in *ecr.BatchDeleteImageInput,
		opts ...func(*ecr.Options),
	) (*ecr.BatchDeleteImageOutput, error)
}

// Logs is the part of the API of cloudwatchlogs that the cleanup calls. Each method
// behaves as the method of the same name of *cloudwatchlogs.Client.
type Logs interface {
	DescribeLogGroups(
		ctx context.Context,
		in *cloudwatchlogs.DescribeLogGroupsInput,
		opts ...func(*cloudwatchlogs.Options),
	) (*cloudwatchlogs.DescribeLogGroupsOutput, error)
	DeleteLogGroup(
		ctx context.Context,
		in *cloudwatchlogs.DeleteLogGroupInput,
		opts ...func(*cloudwatchlogs.Options),
	) (*cloudwatchlogs.DeleteLogGroupOutput, error)
}

// Scheduler is the part of the API of scheduler that the cleanup calls. Each method
// behaves as the method of the same name of *scheduler.Client.
type Scheduler interface {
	ListSchedules(
		ctx context.Context,
		in *scheduler.ListSchedulesInput,
		opts ...func(*scheduler.Options),
	) (*scheduler.ListSchedulesOutput, error)
	DeleteSchedule(
		ctx context.Context,
		in *scheduler.DeleteScheduleInput,
		opts ...func(*scheduler.Options),
	) (*scheduler.DeleteScheduleOutput, error)
}

// ELB is the part of the API of elasticloadbalancing that the cleanup calls. Each method
// behaves as the method of the same name of *elasticloadbalancing.Client.
type ELB interface {
	DescribeLoadBalancers(
		ctx context.Context,
		in *elasticloadbalancing.DescribeLoadBalancersInput,
		opts ...func(*elasticloadbalancing.Options),
	) (*elasticloadbalancing.DescribeLoadBalancersOutput, error)
}

// ELBV2 is the part of the API of elasticloadbalancingv2 that the cleanup calls. Each method
// behaves as the method of the same name of *elasticloadbalancingv2.Client.
type ELBV2 interface {
	DescribeLoadBalancers(
		ctx context.Context,
		in *elasticloadbalancingv2.DescribeLoadBalancersInput,
		opts ...func(*elasticloadbalancingv2.Options),
	) (*elasticloadbalancingv2.DescribeLoadBalancersOutput, error)
}

// Clients are the AWS clients of the cleanup.
type Clients struct {
	IAM IAM
	STS STS
	// In gives the clients of the services of one region.
	In func(region string) Regional
}

// Regional are the clients of the services that the cleanup reads in more
// than one region, or only in AWS_REGION.
type Regional struct {
	S3        S3
	Tagging   Tagging
	KMS       KMS
	EC2       EC2
	EKS       EKS
	ECR       ECR
	Logs      Logs
	Scheduler Scheduler
	ELB       ELB
	ELBV2     ELBV2
}

// NewClients returns the clients of cfg.
func NewClients(cfg aws.Config) Clients {
	return Clients{
		IAM: iam.NewFromConfig(cfg),
		STS: sts.NewFromConfig(cfg),
		In: func(region string) Regional {
			in := cfg.Copy()
			in.Region = region
			return Regional{
				S3:        s3.NewFromConfig(in),
				Tagging:   resourcegroupstaggingapi.NewFromConfig(in),
				KMS:       kms.NewFromConfig(in),
				EC2:       ec2.NewFromConfig(in),
				EKS:       eks.NewFromConfig(in),
				ECR:       ecr.NewFromConfig(in),
				Logs:      cloudwatchlogs.NewFromConfig(in),
				Scheduler: scheduler.NewFromConfig(in),
				ELB:       elasticloadbalancing.NewFromConfig(in),
				ELBV2:     elasticloadbalancingv2.NewFromConfig(in),
			}
		},
	}
}
