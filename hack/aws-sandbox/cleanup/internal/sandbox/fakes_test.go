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
	"cmp"
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	logstypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing/types"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	taggingtypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/scheduler"
	schedulertypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

// pageSize is the most items that a listing of the fakes gives in one page.
const pageSize = 2

const (
	home    = "eu-west-1"
	replica = "eu-central-1"
	vpc     = "vpc-1"
)

// cloud is an in-memory AWS account. Its clients change it as AWS would.
type cloud struct {
	mu sync.Mutex
	// calls holds each call as "<operation> <what it names>".
	calls []string
	// onDelete runs after each DeleteObjects, with the bucket.
	onDelete func(bucket string)
	// readTime is how long one DescribeKey takes.
	readTime time.Duration
	// fail maps "<operation>" or "<operation> <what it names>" to an error.
	fail map[string]error
	// failLater maps "<operation>" to the error of each page after the first.
	failLater map[string]error
	// onCall runs before each call.
	onCall func(call string)
	// visited holds each region that gave clients.
	visited []string

	account   string
	roles     map[string]*fakeRole
	policies  map[string]*fakePolicy
	providers map[string]*iam.GetOpenIDConnectProviderOutput
	buckets   map[string]*fakeBucket
	regions   map[string]*fakeRegion
}

type fakeRole struct {
	trust            string
	created          time.Time
	tags             []iamtypes.Tag
	inline, attached []string
	profiles         []string
}

type fakePolicy struct {
	created  time.Time
	tags     []iamtypes.Tag
	versions []iamtypes.PolicyVersion
}

type fakeBucket struct {
	created time.Time
	// region is the region of the bucket. Empty is home.
	region string
	// unnamed makes the listing leave out the region.
	unnamed bool
	tags    []s3types.Tag
	// objects maps a version ID to a key. A version ID that starts with m is
	// a delete marker.
	objects map[string]string
	// stuck is an object key that S3 refuses to delete.
	stuck string
}

type fakeRegion struct {
	name       string
	tagged     []taggingtypes.ResourceTagMapping
	keys       map[string]*kmstypes.KeyMetadata
	aliases    map[string][]string
	instances  []ec2types.Instance
	volumes    []ec2types.Volume
	interfaces []ec2types.NetworkInterface
	groups     []ec2types.SecurityGroup
	nats       []ec2types.NatGateway
	addresses  []ec2types.Address
	clusters   []ekstypes.Cluster
	images     map[string][]ecrtypes.ImageDetail
	logs       []logstypes.LogGroup
	schedules  []schedulertypes.ScheduleSummary
	elbs       []elbtypes.LoadBalancerDescription
	elbv2s     []elbv2types.LoadBalancer

	// onDescribe runs before each call, so that a test can change the region
	// while the cleanup waits.
	onDescribe func(call string)
	// imageFailures are the failures of BatchDeleteImage.
	imageFailures []ecrtypes.ImageFailure
}

func newCloud() *cloud {
	c := &cloud{
		fail:      map[string]error{},
		account:   account,
		failLater: map[string]error{},
		roles:     map[string]*fakeRole{},
		policies:  map[string]*fakePolicy{},
		providers: map[string]*iam.GetOpenIDConnectProviderOutput{},
		buckets:   map[string]*fakeBucket{},
		regions:   map[string]*fakeRegion{},
	}
	c.region(home)
	return c
}

// region returns a region of the account, and adds it when it is new.
func (c *cloud) region(name string) *fakeRegion {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.regions[name] == nil {
		c.regions[name] = &fakeRegion{
			name:    name,
			keys:    map[string]*kmstypes.KeyMetadata{},
			aliases: map[string][]string{},
			images: map[string][]ecrtypes.ImageDetail{
				"cpo-sandbox-eks/camunda-operator": nil,
				"cpo-sandbox-eks/aws":              nil,
			},
		}
	}
	return c.regions[name]
}

func (c *cloud) clients() Clients {
	return Clients{IAM: fakeIAM{c}, STS: fakeSTS{c}, In: func(region string) Regional {
		c.visited = append(c.visited, region)
		r := c.region(region)
		return Regional{
			S3: fakeS3{c, r}, Tagging: fakeTagging{c, r}, KMS: fakeKMS{c, r}, EC2: fakeEC2{c, r}, EKS: fakeEKS{c, r},
			ECR: fakeECR{c, r}, Logs: fakeLogs{c, r}, Scheduler: fakeScheduler{c, r},
			ELB: fakeELB{c, r}, ELBV2: fakeELBV2{c, r},
		}
	}}
}

// call records a call and returns its error. token is the token of a page.
func (c *cloud) call(ctx context.Context, op, what string, token ...*string) error {
	call := strings.TrimSpace(op + " " + what)
	if c.onCall != nil {
		c.onCall(call)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c.calls = append(c.calls, call)
	if len(token) > 0 && aws.ToString(token[0]) != "" && c.failLater[op] != nil {
		return c.failLater[op]
	}
	if err, ok := c.fail[call]; ok {
		return err
	}
	return c.fail[op]
}

// removals are the calls that change the account, in their order.
func (c *cloud) removals() []string {
	return slices.DeleteFunc(slices.Clone(c.calls), func(call string) bool {
		return !slices.ContainsFunc([]string{"Delete", "Detach", "Remove", "Terminate", "Schedule", "BatchDelete"},
			func(verb string) bool { return strings.HasPrefix(call, verb) })
	})
}

// addKey adds a KMS key of a run to the region and to its tagging index.
func (r *fakeRegion) addKey(id, run string, state kmstypes.KeyState, created time.Time) {
	r.keys[id] = &kmstypes.KeyMetadata{KeyId: aws.String(id), KeyState: state, CreationDate: aws.Time(created)}
	r.tagged = append(r.tagged, taggingtypes.ResourceTagMapping{
		ResourceARN: aws.String("arn:aws:kms:" + r.name + ":" + account + ":key/" + id),
		Tags:        []taggingtypes.Tag{{Key: aws.String("cpo-ci-run"), Value: aws.String(run)}},
	})
}

// addRun adds the cluster, the node, a volume of the driver, an image, and
// the two schedules of an EKS run.
func (r *fakeRegion) addRun(run, instance, volume string, created time.Time) {
	r.instances = append(r.instances, fakeInstance(instance, run, created, "running"))
	r.clusters = append(r.clusters, fakeCluster(run, run, created, ekstypes.ClusterStatusActive, vpc))
	r.volumes = append(r.volumes, fakeVolume(volume, run, created, "available"))
	r.images["cpo-sandbox-eks/aws"] = append(r.images["cpo-sandbox-eks/aws"], ecrtypes.ImageDetail{
		ImageTags: []string{run}, ImagePushedAt: aws.Time(created),
	})
	for _, end := range []string{"-delete-cluster", "-terminate-nodes"} {
		r.schedules = append(r.schedules, schedulertypes.ScheduleSummary{
			Name: aws.String(run + end), CreationDate: aws.Time(created),
		})
	}
}

// fakeTags is the run tag with the value run, or no tag for an empty run.
func fakeTags(run string) []ec2types.Tag {
	if run == "" {
		return nil
	}
	return []ec2types.Tag{{Key: aws.String("cpo-ci-run"), Value: aws.String(run)}}
}

func fakeIAMTags(run string) []iamtypes.Tag {
	if run == "" {
		return nil
	}
	return []iamtypes.Tag{{Key: aws.String("cpo-ci-run"), Value: aws.String(run)}}
}

func fakeInstance(id, run string, created time.Time, state string) ec2types.Instance {
	return ec2types.Instance{
		InstanceId: aws.String(id), LaunchTime: aws.Time(created), VpcId: aws.String(vpc), Tags: fakeTags(run),
		State: &ec2types.InstanceState{Name: ec2types.InstanceStateName(state)},
	}
}

func fakeVolume(id, run string, created time.Time, state string) ec2types.Volume {
	return ec2types.Volume{
		VolumeId: aws.String(
			id,
		),
		CreateTime: aws.Time(created),
		State:      ec2types.VolumeState(state),
		Tags:       fakeTags(run),
	}
}

func fakeCluster(
	name, run string,
	created time.Time,
	status ekstypes.ClusterStatus,
	clusterVPC string,
) ekstypes.Cluster {
	cluster := ekstypes.Cluster{
		Name: aws.String(name), CreatedAt: aws.Time(created), Status: status,
		ResourcesVpcConfig: &ekstypes.VpcConfigResponse{VpcId: aws.String(clusterVPC)},
	}
	if run != "" {
		cluster.Tags = map[string]string{"cpo-ci-run": run}
	}
	return cluster
}

func fakeGroup(id, name, cluster string) ec2types.SecurityGroup {
	group := ec2types.SecurityGroup{
		GroupId: aws.String(id), GroupName: aws.String(name), VpcId: aws.String(vpc),
	}
	if cluster != "" {
		group.Tags = []ec2types.Tag{{Key: aws.String("aws:eks:cluster-name"), Value: aws.String(cluster)}}
	}
	return group
}

func fakeInterface(id, status string) ec2types.NetworkInterface {
	return ec2types.NetworkInterface{
		NetworkInterfaceId: aws.String(id), Status: ec2types.NetworkInterfaceStatus(status), VpcId: aws.String(vpc),
	}
}

func apiError(code string) error {
	return &smithy.GenericAPIError{Code: code, Message: "refused by the test"}
}

// page returns the page of items that token names and the token of the next
// page, or nil after the last page.
func page[T any](items []T, token *string) ([]T, *string) {
	start, _ := strconv.Atoi(aws.ToString(token))
	end := min(start+pageSize, len(items))
	if end == len(items) {
		return items[start:end], nil
	}
	return items[start:end], aws.String(strconv.Itoa(end))
}

func without(list []string, item string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(i string) bool { return i == item })
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

type fakeSTS struct{ c *cloud }

func (f fakeSTS) GetCallerIdentity(
	ctx context.Context, _ *sts.GetCallerIdentityInput, _ ...func(*sts.Options),
) (*sts.GetCallerIdentityOutput, error) {
	if err := f.c.call(ctx, "GetCallerIdentity", ""); err != nil {
		return nil, err
	}
	return &sts.GetCallerIdentityOutput{Account: aws.String(f.c.account)}, nil
}

type fakeIAM struct{ c *cloud }

func (f fakeIAM) ListRoles(
	ctx context.Context, in *iam.ListRolesInput, _ ...func(*iam.Options),
) (*iam.ListRolesOutput, error) {
	if err := f.c.call(ctx, "ListRoles", "", in.Marker); err != nil {
		return nil, err
	}
	names, next := page(sortedKeys(f.c.roles), in.Marker)
	out := &iam.ListRolesOutput{Marker: next, IsTruncated: next != nil}
	for _, name := range names {
		role := f.c.roles[name]
		out.Roles = append(out.Roles, iamtypes.Role{
			RoleName: aws.String(
				name,
			),
			CreateDate:               aws.Time(role.created),
			AssumeRolePolicyDocument: aws.String(role.trust),
		})
	}
	return out, nil
}

func (f fakeIAM) ListRoleTags(
	ctx context.Context, in *iam.ListRoleTagsInput, _ ...func(*iam.Options),
) (*iam.ListRoleTagsOutput, error) {
	if err := f.c.call(ctx, "ListRoleTags", *in.RoleName, in.Marker); err != nil {
		return nil, err
	}
	tags, next := page(f.c.roles[*in.RoleName].tags, in.Marker)
	return &iam.ListRoleTagsOutput{Tags: tags, Marker: next, IsTruncated: next != nil}, nil
}

func (f fakeIAM) ListRolePolicies(
	ctx context.Context, in *iam.ListRolePoliciesInput, _ ...func(*iam.Options),
) (*iam.ListRolePoliciesOutput, error) {
	if err := f.c.call(ctx, "ListRolePolicies", *in.RoleName, in.Marker); err != nil {
		return nil, err
	}
	names, next := page(f.c.roles[*in.RoleName].inline, in.Marker)
	return &iam.ListRolePoliciesOutput{PolicyNames: names, Marker: next, IsTruncated: next != nil}, nil
}

func (f fakeIAM) DeleteRolePolicy(
	ctx context.Context, in *iam.DeleteRolePolicyInput, _ ...func(*iam.Options),
) (*iam.DeleteRolePolicyOutput, error) {
	if err := f.c.call(ctx, "DeleteRolePolicy", *in.RoleName+" "+*in.PolicyName); err != nil {
		return nil, err
	}
	role := f.c.roles[*in.RoleName]
	if !slices.Contains(role.inline, *in.PolicyName) {
		return nil, apiError("NoSuchEntity")
	}
	role.inline = without(role.inline, *in.PolicyName)
	return &iam.DeleteRolePolicyOutput{}, nil
}

func (f fakeIAM) ListAttachedRolePolicies(
	ctx context.Context, in *iam.ListAttachedRolePoliciesInput, _ ...func(*iam.Options),
) (*iam.ListAttachedRolePoliciesOutput, error) {
	if err := f.c.call(ctx, "ListAttachedRolePolicies", *in.RoleName, in.Marker); err != nil {
		return nil, err
	}
	arns, next := page(f.c.roles[*in.RoleName].attached, in.Marker)
	out := &iam.ListAttachedRolePoliciesOutput{Marker: next, IsTruncated: next != nil}
	for _, arn := range arns {
		out.AttachedPolicies = append(out.AttachedPolicies, iamtypes.AttachedPolicy{PolicyArn: aws.String(arn)})
	}
	return out, nil
}

func (f fakeIAM) DetachRolePolicy(
	ctx context.Context, in *iam.DetachRolePolicyInput, _ ...func(*iam.Options),
) (*iam.DetachRolePolicyOutput, error) {
	if err := f.c.call(ctx, "DetachRolePolicy", *in.RoleName+" "+*in.PolicyArn); err != nil {
		return nil, err
	}
	role := f.c.roles[*in.RoleName]
	if !slices.Contains(role.attached, *in.PolicyArn) {
		return nil, apiError("NoSuchEntity")
	}
	role.attached = without(role.attached, *in.PolicyArn)
	return &iam.DetachRolePolicyOutput{}, nil
}

func (f fakeIAM) ListInstanceProfilesForRole(
	ctx context.Context, in *iam.ListInstanceProfilesForRoleInput, _ ...func(*iam.Options),
) (*iam.ListInstanceProfilesForRoleOutput, error) {
	if err := f.c.call(ctx, "ListInstanceProfilesForRole", *in.RoleName, in.Marker); err != nil {
		return nil, err
	}
	names, next := page(f.c.roles[*in.RoleName].profiles, in.Marker)
	out := &iam.ListInstanceProfilesForRoleOutput{Marker: next, IsTruncated: next != nil}
	for _, name := range names {
		out.InstanceProfiles = append(
			out.InstanceProfiles, iamtypes.InstanceProfile{InstanceProfileName: aws.String(name)},
		)
	}
	return out, nil
}

func (f fakeIAM) RemoveRoleFromInstanceProfile(
	ctx context.Context, in *iam.RemoveRoleFromInstanceProfileInput, _ ...func(*iam.Options),
) (*iam.RemoveRoleFromInstanceProfileOutput, error) {
	if err := f.c.call(ctx, "RemoveRoleFromInstanceProfile", *in.RoleName+" "+*in.InstanceProfileName); err != nil {
		return nil, err
	}
	role := f.c.roles[*in.RoleName]
	role.profiles = without(role.profiles, *in.InstanceProfileName)
	return &iam.RemoveRoleFromInstanceProfileOutput{}, nil
}

func (f fakeIAM) DeleteRole(
	ctx context.Context, in *iam.DeleteRoleInput, _ ...func(*iam.Options),
) (*iam.DeleteRoleOutput, error) {
	if err := f.c.call(ctx, "DeleteRole", *in.RoleName); err != nil {
		return nil, err
	}
	if role := f.c.roles[*in.RoleName]; len(role.inline)+len(role.attached)+len(role.profiles) > 0 {
		return nil, apiError("DeleteConflict")
	}
	delete(f.c.roles, *in.RoleName)
	return &iam.DeleteRoleOutput{}, nil
}

func (f fakeIAM) ListPolicies(
	ctx context.Context, in *iam.ListPoliciesInput, _ ...func(*iam.Options),
) (*iam.ListPoliciesOutput, error) {
	if err := f.c.call(ctx, "ListPolicies", string(in.Scope), in.Marker); err != nil {
		return nil, err
	}
	names, next := page(sortedKeys(f.c.policies), in.Marker)
	out := &iam.ListPoliciesOutput{Marker: next, IsTruncated: next != nil}
	for _, name := range names {
		out.Policies = append(out.Policies, iamtypes.Policy{
			Arn: aws.String(
				policyARN(name),
			),
			PolicyName: aws.String(name),
			CreateDate: aws.Time(f.c.policies[name].created),
		})
	}
	return out, nil
}

func (f fakeIAM) ListPolicyTags(
	ctx context.Context, in *iam.ListPolicyTagsInput, _ ...func(*iam.Options),
) (*iam.ListPolicyTagsOutput, error) {
	if err := f.c.call(ctx, "ListPolicyTags", path.Base(*in.PolicyArn), in.Marker); err != nil {
		return nil, err
	}
	tags, next := page(f.c.policies[path.Base(*in.PolicyArn)].tags, in.Marker)
	return &iam.ListPolicyTagsOutput{Tags: tags, Marker: next, IsTruncated: next != nil}, nil
}

func (f fakeIAM) ListPolicyVersions(
	ctx context.Context, in *iam.ListPolicyVersionsInput, _ ...func(*iam.Options),
) (*iam.ListPolicyVersionsOutput, error) {
	if err := f.c.call(ctx, "ListPolicyVersions", path.Base(*in.PolicyArn), in.Marker); err != nil {
		return nil, err
	}
	versions, next := page(f.c.policies[path.Base(*in.PolicyArn)].versions, in.Marker)
	return &iam.ListPolicyVersionsOutput{Versions: versions, Marker: next, IsTruncated: next != nil}, nil
}

func (f fakeIAM) DeletePolicyVersion(
	ctx context.Context, in *iam.DeletePolicyVersionInput, _ ...func(*iam.Options),
) (*iam.DeletePolicyVersionOutput, error) {
	if err := f.c.call(ctx, "DeletePolicyVersion", path.Base(*in.PolicyArn)+" "+*in.VersionId); err != nil {
		return nil, err
	}
	policy := f.c.policies[path.Base(*in.PolicyArn)]
	i := slices.IndexFunc(policy.versions, func(v iamtypes.PolicyVersion) bool { return *v.VersionId == *in.VersionId })
	if i < 0 {
		return nil, apiError("NoSuchEntity")
	}
	if policy.versions[i].IsDefaultVersion {
		return nil, apiError("DeleteConflict")
	}
	policy.versions = slices.Delete(slices.Clone(policy.versions), i, i+1)
	return &iam.DeletePolicyVersionOutput{}, nil
}

func (f fakeIAM) DeletePolicy(
	ctx context.Context, in *iam.DeletePolicyInput, _ ...func(*iam.Options),
) (*iam.DeletePolicyOutput, error) {
	if err := f.c.call(ctx, "DeletePolicy", path.Base(*in.PolicyArn)); err != nil {
		return nil, err
	}
	if len(f.c.policies[path.Base(*in.PolicyArn)].versions) > 1 {
		return nil, apiError("DeleteConflict")
	}
	return &iam.DeletePolicyOutput{}, nil
}

func (f fakeIAM) ListOpenIDConnectProviders(
	ctx context.Context, _ *iam.ListOpenIDConnectProvidersInput, _ ...func(*iam.Options),
) (*iam.ListOpenIDConnectProvidersOutput, error) {
	if err := f.c.call(ctx, "ListOpenIDConnectProviders", ""); err != nil {
		return nil, err
	}
	out := &iam.ListOpenIDConnectProvidersOutput{}
	for _, arn := range sortedKeys(f.c.providers) {
		out.OpenIDConnectProviderList = append(
			out.OpenIDConnectProviderList, iamtypes.OpenIDConnectProviderListEntry{Arn: aws.String(arn)},
		)
	}
	return out, nil
}

func (f fakeIAM) GetOpenIDConnectProvider(
	ctx context.Context, in *iam.GetOpenIDConnectProviderInput, _ ...func(*iam.Options),
) (*iam.GetOpenIDConnectProviderOutput, error) {
	if err := f.c.call(ctx, "GetOpenIDConnectProvider", path.Base(*in.OpenIDConnectProviderArn)); err != nil {
		return nil, err
	}
	return f.c.providers[*in.OpenIDConnectProviderArn], nil
}

func (f fakeIAM) DeleteOpenIDConnectProvider(
	ctx context.Context, in *iam.DeleteOpenIDConnectProviderInput, _ ...func(*iam.Options),
) (*iam.DeleteOpenIDConnectProviderOutput, error) {
	return &iam.DeleteOpenIDConnectProviderOutput{}, f.c.call(ctx,
		"DeleteOpenIDConnectProvider", path.Base(*in.OpenIDConnectProviderArn),
	)
}

func policyARN(name string) string {
	return "arn:aws:iam::" + account + ":policy/" + name
}

func providerARN(run string) string {
	return "arn:aws:iam::" + account + ":oidc-provider/b.s3.eu-west-1.amazonaws.com/" + run
}

type fakeS3 struct {
	c *cloud
	r *fakeRegion
}

// call is the call of one bucket. S3 redirects a call to a wrong region.
func (f fakeS3) call(ctx context.Context, op, bucket string) error {
	if err := f.c.call(ctx, op, bucket); err != nil {
		return err
	}
	if cmp.Or(f.c.buckets[bucket].region, home) != f.r.name {
		return apiError("PermanentRedirect")
	}
	return nil
}

func (f fakeS3) ListBuckets(
	ctx context.Context, in *s3.ListBucketsInput, _ ...func(*s3.Options),
) (*s3.ListBucketsOutput, error) {
	if err := f.c.call(ctx, "ListBuckets", "", in.ContinuationToken); err != nil {
		return nil, err
	}
	found := slices.DeleteFunc(sortedKeys(f.c.buckets), func(name string) bool {
		return !strings.HasPrefix(name, aws.ToString(in.Prefix))
	})
	names, next := page(found, in.ContinuationToken)
	out := &s3.ListBucketsOutput{ContinuationToken: next}
	for _, name := range names {
		bucket := f.c.buckets[name]
		listed := s3types.Bucket{Name: aws.String(name), CreationDate: aws.Time(bucket.created)}
		// S3 names the region only in the answer to a request with a parameter.
		if !bucket.unnamed && (in.Prefix != nil || in.MaxBuckets != nil || in.ContinuationToken != nil) {
			listed.BucketRegion = aws.String(cmp.Or(bucket.region, home))
		}
		out.Buckets = append(out.Buckets, listed)
	}
	return out, nil
}

func (f fakeS3) GetBucketTagging(
	ctx context.Context, in *s3.GetBucketTaggingInput, _ ...func(*s3.Options),
) (*s3.GetBucketTaggingOutput, error) {
	if err := f.call(ctx, "GetBucketTagging", *in.Bucket); err != nil {
		return nil, err
	}
	tags := f.c.buckets[*in.Bucket].tags
	if len(tags) == 0 {
		return nil, apiError("NoSuchTagSet")
	}
	return &s3.GetBucketTaggingOutput{TagSet: tags}, nil
}

func (f fakeS3) ListObjectVersions(
	ctx context.Context, in *s3.ListObjectVersionsInput, _ ...func(*s3.Options),
) (*s3.ListObjectVersionsOutput, error) {
	if err := f.call(ctx, "ListObjectVersions", *in.Bucket); err != nil {
		return nil, err
	}
	out := &s3.ListObjectVersionsOutput{}
	objects := f.c.buckets[*in.Bucket].objects
	versions, next := page(sortedKeys(objects), in.KeyMarker)
	for _, version := range versions {
		key := aws.String(objects[version])
		if in.EncodingType == s3types.EncodingTypeUrl {
			key = aws.String(url.QueryEscape(objects[version]))
		} else if strings.ContainsAny(objects[version], "\x01\r") {
			return nil, apiError("the XML of the answer cannot hold the key")
		}
		if strings.HasPrefix(version, "m") {
			out.DeleteMarkers = append(out.DeleteMarkers, s3types.DeleteMarkerEntry{
				Key: key, VersionId: aws.String(version),
			})
		} else {
			out.Versions = append(out.Versions, s3types.ObjectVersion{Key: key, VersionId: aws.String(version)})
		}
	}
	out.IsTruncated = aws.Bool(next != nil)
	return out, nil
}

func (f fakeS3) DeleteObjects(
	ctx context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options),
) (*s3.DeleteObjectsOutput, error) {
	if err := f.call(ctx, "DeleteObjects", *in.Bucket); err != nil {
		return nil, err
	}
	bucket := f.c.buckets[*in.Bucket]
	out := &s3.DeleteObjectsOutput{}
	for _, object := range in.Delete.Objects {
		if *object.Key == bucket.stuck {
			out.Errors = append(out.Errors, s3types.Error{
				Key: object.Key, Code: aws.String("AccessDenied"), Message: aws.String("stuck"),
			})
			continue
		}
		// S3 deletes no version for another key.
		if bucket.objects[*object.VersionId] == *object.Key {
			delete(bucket.objects, *object.VersionId)
		}
	}
	if f.c.onDelete != nil {
		f.c.onDelete(*in.Bucket)
	}
	return out, nil
}

func (f fakeS3) DeleteBucket(
	ctx context.Context, in *s3.DeleteBucketInput, _ ...func(*s3.Options),
) (*s3.DeleteBucketOutput, error) {
	if err := f.call(ctx, "DeleteBucket", *in.Bucket); err != nil {
		return nil, err
	}
	if len(f.c.buckets[*in.Bucket].objects) > 0 {
		return nil, apiError("BucketNotEmpty")
	}
	delete(f.c.buckets, *in.Bucket)
	return &s3.DeleteBucketOutput{}, nil
}

type fakeTagging struct {
	c *cloud
	r *fakeRegion
}

func (f fakeTagging) GetResources(
	ctx context.Context,
	in *resourcegroupstaggingapi.GetResourcesInput,
	_ ...func(*resourcegroupstaggingapi.Options),
) (*resourcegroupstaggingapi.GetResourcesOutput, error) {
	if err := f.c.call(
		ctx,
		"GetResources",
		f.r.name+" "+strings.Join(in.ResourceTypeFilters, ","),
		in.PaginationToken,
	); err != nil {
		return nil, err
	}
	mappings, next := page(f.r.tagged, in.PaginationToken)
	return &resourcegroupstaggingapi.GetResourcesOutput{
		ResourceTagMappingList: mappings,
		// The API answers an empty token, not none, after the last page.
		PaginationToken: aws.String(aws.ToString(next)),
	}, nil
}

type fakeKMS struct {
	c *cloud
	r *fakeRegion
}

func (f fakeKMS) DescribeKey(
	ctx context.Context, in *kms.DescribeKeyInput, _ ...func(*kms.Options),
) (*kms.DescribeKeyOutput, error) {
	time.Sleep(f.c.readTime)
	if err := f.c.call(ctx, "DescribeKey", f.r.name+" "+*in.KeyId); err != nil {
		return nil, err
	}
	if f.r.keys[*in.KeyId] == nil {
		return nil, apiError("NotFoundException")
	}
	return &kms.DescribeKeyOutput{KeyMetadata: f.r.keys[*in.KeyId]}, nil
}

func (f fakeKMS) ListAliases(
	ctx context.Context, in *kms.ListAliasesInput, _ ...func(*kms.Options),
) (*kms.ListAliasesOutput, error) {
	if err := f.c.call(
		ctx,
		"ListAliases",
		strings.TrimSpace(f.r.name+" "+aws.ToString(in.KeyId)),
		in.Marker,
	); err != nil {
		return nil, err
	}
	var names []string
	for _, key := range sortedKeys(f.r.aliases) {
		if in.KeyId == nil || *in.KeyId == key {
			names = append(names, f.r.aliases[key]...)
		}
	}
	names, next := page(names, in.Marker)
	out := &kms.ListAliasesOutput{NextMarker: next, Truncated: next != nil}
	for _, name := range names {
		out.Aliases = append(out.Aliases, kmstypes.AliasListEntry{AliasName: aws.String(name)})
	}
	return out, nil
}

func (f fakeKMS) DeleteAlias(
	ctx context.Context, in *kms.DeleteAliasInput, _ ...func(*kms.Options),
) (*kms.DeleteAliasOutput, error) {
	return &kms.DeleteAliasOutput{}, f.c.call(ctx, "DeleteAlias", f.r.name+" "+*in.AliasName)
}

func (f fakeKMS) ScheduleKeyDeletion(
	ctx context.Context, in *kms.ScheduleKeyDeletionInput, _ ...func(*kms.Options),
) (*kms.ScheduleKeyDeletionOutput, error) {
	what := fmt.Sprintf("%s %s %d", f.r.name, *in.KeyId, aws.ToInt32(in.PendingWindowInDays))
	return &kms.ScheduleKeyDeletionOutput{}, f.c.call(ctx, "ScheduleKeyDeletion", what)
}

type fakeEC2 struct {
	c *cloud
	r *fakeRegion
}

func (f fakeEC2) call(ctx context.Context, op, what string, filters []ec2types.Filter, token ...*string) error {
	if f.r.onDescribe != nil {
		f.r.onDescribe(op)
	}
	parts := append(make([]string, 0, 2+len(filters)), f.r.name, what)
	for _, filter := range filters {
		parts = append(parts, *filter.Name+"="+strings.Join(filter.Values, ","))
	}
	what = strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), " ")
	return f.c.call(ctx, op, what, token...)
}

// filterMatches reports whether the value of a resource matches each filter
// with the name.
func filterMatches(filters []ec2types.Filter, name, value string) bool {
	for _, filter := range filters {
		if *filter.Name != name {
			continue
		}
		if !slices.ContainsFunc(filter.Values, func(pattern string) bool {
			ok, err := path.Match(pattern, value)
			return err == nil && ok
		}) {
			return false
		}
	}
	return true
}

func (f fakeEC2) DescribeInstances(
	ctx context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options),
) (*ec2.DescribeInstancesOutput, error) {
	if err := f.call(
		ctx,
		"DescribeInstances",
		strings.Join(in.InstanceIds, ","),
		in.Filters,
		in.NextToken,
	); err != nil {
		return nil, err
	}
	var found []ec2types.Reservation
	for _, instance := range f.r.instances {
		if filterMatches(in.Filters, "vpc-id", aws.ToString(instance.VpcId)) &&
			filterMatches(in.Filters, "instance-state-name", string(instance.State.Name)) &&
			(len(in.InstanceIds) == 0 || slices.Contains(in.InstanceIds, *instance.InstanceId)) {
			found = append(found, ec2types.Reservation{Instances: []ec2types.Instance{instance}})
		}
	}
	reservations, next := page(found, in.NextToken)
	return &ec2.DescribeInstancesOutput{Reservations: reservations, NextToken: next}, nil
}

func (f fakeEC2) TerminateInstances(
	ctx context.Context, in *ec2.TerminateInstancesInput, _ ...func(*ec2.Options),
) (*ec2.TerminateInstancesOutput, error) {
	if err := f.c.call(ctx, "TerminateInstances", strings.Join(in.InstanceIds, ",")); err != nil {
		return nil, err
	}
	for _, id := range in.InstanceIds {
		if !slices.ContainsFunc(f.r.instances, func(i ec2types.Instance) bool { return *i.InstanceId == id }) {
			return nil, apiError("InvalidInstanceID.NotFound")
		}
	}
	for i := range f.r.instances {
		if slices.Contains(in.InstanceIds, *f.r.instances[i].InstanceId) {
			f.r.instances[i].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameTerminated}
		}
	}
	return &ec2.TerminateInstancesOutput{}, nil
}

func (f fakeEC2) DescribeVolumes(
	ctx context.Context, in *ec2.DescribeVolumesInput, _ ...func(*ec2.Options),
) (*ec2.DescribeVolumesOutput, error) {
	if err := f.call(ctx, "DescribeVolumes", strings.Join(in.VolumeIds, ","), in.Filters, in.NextToken); err != nil {
		return nil, err
	}
	var found []ec2types.Volume
	for _, volume := range f.r.volumes {
		if len(in.VolumeIds) == 0 || slices.Contains(in.VolumeIds, *volume.VolumeId) {
			found = append(found, volume)
		}
	}
	if len(in.VolumeIds) > 0 && len(found) == 0 {
		return nil, apiError("InvalidVolume.NotFound")
	}
	volumes, next := page(found, in.NextToken)
	return &ec2.DescribeVolumesOutput{Volumes: volumes, NextToken: next}, nil
}

func (f fakeEC2) DeleteVolume(
	ctx context.Context, in *ec2.DeleteVolumeInput, _ ...func(*ec2.Options),
) (*ec2.DeleteVolumeOutput, error) {
	if err := f.c.call(ctx, "DeleteVolume", *in.VolumeId); err != nil {
		return nil, err
	}
	for _, volume := range f.r.volumes {
		if *volume.VolumeId != *in.VolumeId {
			continue
		}
		switch volume.State {
		case ec2types.VolumeStateInUse:
			return nil, apiError("VolumeInUse")
		case ec2types.VolumeStateCreating:
			return nil, apiError("IncorrectState")
		}
		return &ec2.DeleteVolumeOutput{}, nil
	}
	return nil, apiError("InvalidVolume.NotFound")
}

func (f fakeEC2) DescribeNetworkInterfaces(
	ctx context.Context, in *ec2.DescribeNetworkInterfacesInput, _ ...func(*ec2.Options),
) (*ec2.DescribeNetworkInterfacesOutput, error) {
	if err := f.call(ctx, "DescribeNetworkInterfaces", "", in.Filters, in.NextToken); err != nil {
		return nil, err
	}
	var found []ec2types.NetworkInterface
	for _, i := range f.r.interfaces {
		if filterMatches(in.Filters, "vpc-id", aws.ToString(i.VpcId)) {
			found = append(found, i)
		}
	}
	interfaces, next := page(found, in.NextToken)
	return &ec2.DescribeNetworkInterfacesOutput{NetworkInterfaces: interfaces, NextToken: next}, nil
}

func (f fakeEC2) DeleteNetworkInterface(
	ctx context.Context, in *ec2.DeleteNetworkInterfaceInput, _ ...func(*ec2.Options),
) (*ec2.DeleteNetworkInterfaceOutput, error) {
	return &ec2.DeleteNetworkInterfaceOutput{}, f.c.call(ctx, "DeleteNetworkInterface", *in.NetworkInterfaceId)
}

func (f fakeEC2) DescribeSecurityGroups(
	ctx context.Context, in *ec2.DescribeSecurityGroupsInput, _ ...func(*ec2.Options),
) (*ec2.DescribeSecurityGroupsOutput, error) {
	if err := f.call(ctx, "DescribeSecurityGroups", "", in.Filters, in.NextToken); err != nil {
		return nil, err
	}
	var found []ec2types.SecurityGroup
	for _, group := range f.r.groups {
		if filterMatches(in.Filters, "vpc-id", aws.ToString(group.VpcId)) &&
			filterMatches(in.Filters, "group-name", aws.ToString(group.GroupName)) {
			found = append(found, group)
		}
	}
	groups, next := page(found, in.NextToken)
	return &ec2.DescribeSecurityGroupsOutput{SecurityGroups: groups, NextToken: next}, nil
}

func (f fakeEC2) DeleteSecurityGroup(
	ctx context.Context, in *ec2.DeleteSecurityGroupInput, _ ...func(*ec2.Options),
) (*ec2.DeleteSecurityGroupOutput, error) {
	return &ec2.DeleteSecurityGroupOutput{}, f.c.call(ctx, "DeleteSecurityGroup", *in.GroupId)
}

func (f fakeEC2) DescribeNatGateways(
	ctx context.Context, in *ec2.DescribeNatGatewaysInput, _ ...func(*ec2.Options),
) (*ec2.DescribeNatGatewaysOutput, error) {
	if err := f.call(ctx, "DescribeNatGateways", "", in.Filter, in.NextToken); err != nil {
		return nil, err
	}
	var found []ec2types.NatGateway
	for _, nat := range f.r.nats {
		if filterMatches(in.Filter, "state", string(nat.State)) {
			found = append(found, nat)
		}
	}
	nats, next := page(found, in.NextToken)
	return &ec2.DescribeNatGatewaysOutput{NatGateways: nats, NextToken: next}, nil
}

func (f fakeEC2) DescribeAddresses(
	ctx context.Context, _ *ec2.DescribeAddressesInput, _ ...func(*ec2.Options),
) (*ec2.DescribeAddressesOutput, error) {
	if err := f.call(ctx, "DescribeAddresses", "", nil); err != nil {
		return nil, err
	}
	return &ec2.DescribeAddressesOutput{Addresses: f.r.addresses}, nil
}

func (f fakeEC2) DescribeRegions(
	ctx context.Context, _ *ec2.DescribeRegionsInput, _ ...func(*ec2.Options),
) (*ec2.DescribeRegionsOutput, error) {
	if err := f.call(ctx, "DescribeRegions", "", nil); err != nil {
		return nil, err
	}
	out := &ec2.DescribeRegionsOutput{}
	for _, name := range sortedKeys(f.c.regions) {
		out.Regions = append(out.Regions, ec2types.Region{RegionName: aws.String(name)})
	}
	return out, nil
}

type fakeEKS struct {
	c *cloud
	r *fakeRegion
}

func (f fakeEKS) ListClusters(
	ctx context.Context, in *eks.ListClustersInput, _ ...func(*eks.Options),
) (*eks.ListClustersOutput, error) {
	if err := f.c.call(ctx, "ListClusters", f.r.name, in.NextToken); err != nil {
		return nil, err
	}
	clusters, next := page(f.r.clusters, in.NextToken)
	out := &eks.ListClustersOutput{NextToken: next}
	for _, cluster := range clusters {
		out.Clusters = append(out.Clusters, *cluster.Name)
	}
	return out, nil
}

func (f fakeEKS) DescribeCluster(
	ctx context.Context, in *eks.DescribeClusterInput, _ ...func(*eks.Options),
) (*eks.DescribeClusterOutput, error) {
	if f.r.onDescribe != nil {
		f.r.onDescribe("DescribeCluster")
	}
	if err := f.c.call(ctx, "DescribeCluster", *in.Name); err != nil {
		return nil, err
	}
	for _, cluster := range f.r.clusters {
		if *cluster.Name == *in.Name {
			return &eks.DescribeClusterOutput{Cluster: &cluster}, nil
		}
	}
	return nil, &ekstypes.ResourceNotFoundException{}
}

func (f fakeEKS) DeleteCluster(
	ctx context.Context, in *eks.DeleteClusterInput, _ ...func(*eks.Options),
) (*eks.DeleteClusterOutput, error) {
	if err := f.c.call(ctx, "DeleteCluster", *in.Name); err != nil {
		return nil, err
	}
	for _, cluster := range f.r.clusters {
		if *cluster.Name == *in.Name && cluster.Status == ekstypes.ClusterStatusCreating {
			return nil, &ekstypes.ResourceInUseException{}
		}
	}
	if !slices.ContainsFunc(f.r.clusters, func(c ekstypes.Cluster) bool { return *c.Name == *in.Name }) {
		return nil, &ekstypes.ResourceNotFoundException{}
	}
	f.r.removeCluster(*in.Name)
	return &eks.DeleteClusterOutput{}, nil
}

func (r *fakeRegion) removeCluster(name string) {
	r.clusters = slices.DeleteFunc(r.clusters, func(c ekstypes.Cluster) bool { return *c.Name == name })
}

type fakeECR struct {
	c *cloud
	r *fakeRegion
}

func (f fakeECR) DescribeImages(
	ctx context.Context, in *ecr.DescribeImagesInput, _ ...func(*ecr.Options),
) (*ecr.DescribeImagesOutput, error) {
	if err := f.c.call(ctx, "DescribeImages", *in.RepositoryName, in.NextToken); err != nil {
		return nil, err
	}
	images, ok := f.r.images[*in.RepositoryName]
	if !ok {
		return nil, apiError("RepositoryNotFoundException")
	}
	images, next := page(images, in.NextToken)
	return &ecr.DescribeImagesOutput{ImageDetails: images, NextToken: next}, nil
}

func (f fakeECR) BatchDeleteImage(
	ctx context.Context, in *ecr.BatchDeleteImageInput, _ ...func(*ecr.Options),
) (*ecr.BatchDeleteImageOutput, error) {
	tags := make([]string, 0, len(in.ImageIds))
	for _, id := range in.ImageIds {
		tags = append(tags, *id.ImageTag)
	}
	if err := f.c.call(ctx, "BatchDeleteImage", *in.RepositoryName+" "+strings.Join(tags, ",")); err != nil {
		return nil, err
	}
	if len(tags) > 100 {
		return nil, apiError("InvalidParameterException")
	}
	return &ecr.BatchDeleteImageOutput{Failures: f.r.imageFailures}, nil
}

type fakeLogs struct {
	c *cloud
	r *fakeRegion
}

func (f fakeLogs) DescribeLogGroups(
	ctx context.Context, in *cloudwatchlogs.DescribeLogGroupsInput, _ ...func(*cloudwatchlogs.Options),
) (*cloudwatchlogs.DescribeLogGroupsOutput, error) {
	if err := f.c.call(ctx, "DescribeLogGroups", aws.ToString(in.LogGroupNamePrefix), in.NextToken); err != nil {
		return nil, err
	}
	var found []logstypes.LogGroup
	for _, group := range f.r.logs {
		if strings.HasPrefix(*group.LogGroupName, aws.ToString(in.LogGroupNamePrefix)) {
			found = append(found, group)
		}
	}
	groups, next := page(found, in.NextToken)
	return &cloudwatchlogs.DescribeLogGroupsOutput{LogGroups: groups, NextToken: next}, nil
}

func (f fakeLogs) DeleteLogGroup(
	ctx context.Context, in *cloudwatchlogs.DeleteLogGroupInput, _ ...func(*cloudwatchlogs.Options),
) (*cloudwatchlogs.DeleteLogGroupOutput, error) {
	return &cloudwatchlogs.DeleteLogGroupOutput{}, f.c.call(ctx, "DeleteLogGroup", *in.LogGroupName)
}

type fakeScheduler struct {
	c *cloud
	r *fakeRegion
}

func (f fakeScheduler) ListSchedules(
	ctx context.Context, in *scheduler.ListSchedulesInput, _ ...func(*scheduler.Options),
) (*scheduler.ListSchedulesOutput, error) {
	if err := f.c.call(ctx, "ListSchedules", *in.GroupName+" "+aws.ToString(in.NamePrefix), in.NextToken); err != nil {
		return nil, err
	}
	var found []schedulertypes.ScheduleSummary
	for _, schedule := range f.r.schedules {
		if strings.HasPrefix(*schedule.Name, aws.ToString(in.NamePrefix)) {
			found = append(found, schedule)
		}
	}
	schedules, next := page(found, in.NextToken)
	return &scheduler.ListSchedulesOutput{Schedules: schedules, NextToken: next}, nil
}

func (f fakeScheduler) DeleteSchedule(
	ctx context.Context, in *scheduler.DeleteScheduleInput, _ ...func(*scheduler.Options),
) (*scheduler.DeleteScheduleOutput, error) {
	return &scheduler.DeleteScheduleOutput{}, f.c.call(ctx, "DeleteSchedule", *in.GroupName+" "+*in.Name)
}

type fakeELB struct {
	c *cloud
	r *fakeRegion
}

func (f fakeELB) DescribeLoadBalancers(
	ctx context.Context,
	in *elasticloadbalancing.DescribeLoadBalancersInput,
	_ ...func(*elasticloadbalancing.Options),
) (*elasticloadbalancing.DescribeLoadBalancersOutput, error) {
	if err := f.c.call(ctx, "DescribeLoadBalancers", "classic", in.Marker); err != nil {
		return nil, err
	}
	balancers, next := page(f.r.elbs, in.Marker)
	return &elasticloadbalancing.DescribeLoadBalancersOutput{
		LoadBalancerDescriptions: balancers, NextMarker: next,
	}, nil
}

type fakeELBV2 struct {
	c *cloud
	r *fakeRegion
}

func (f fakeELBV2) DescribeLoadBalancers(
	ctx context.Context,
	in *elasticloadbalancingv2.DescribeLoadBalancersInput,
	_ ...func(*elasticloadbalancingv2.Options),
) (*elasticloadbalancingv2.DescribeLoadBalancersOutput, error) {
	if err := f.c.call(ctx, "DescribeLoadBalancers", "v2", in.Marker); err != nil {
		return nil, err
	}
	balancers, next := page(f.r.elbv2s, in.Marker)
	return &elasticloadbalancingv2.DescribeLoadBalancersOutput{LoadBalancers: balancers, NextMarker: next}, nil
}
