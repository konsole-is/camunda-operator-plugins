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
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	logstypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing/types"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	schedulertypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
)

// LeftoverOptions widen the list of leftovers.
type LeftoverOptions struct {
	// EKS also lists the kinds of an EKS run in the region of the sandbox.
	EKS bool
	// AllRegions also lists the EKS clusters, EC2 instances, EBS volumes, and
	// KMS keys of the run in each other region. It needs EKS.
	AllRegions bool
}

// report is the list of what one run left.
type report struct {
	run      string
	out, err io.Writer
	failed   bool
}

// Leftovers writes to out one line "left: <kind> <name>" for each resource
// that the run left, and to errOut what it cannot list or read. It reports
// whether both stay empty. It reads the names of roles, policies, providers,
// and buckets, not their tags, so it finds also one that lost its tag. It also
// lists each cpo-ci-* role of any run that trusts a principal that no run
// trusts. run is a run ID that OfRun accepts.
func Leftovers(
	ctx context.Context,
	clients Clients,
	env Env,
	run string,
	opts LeftoverOptions,
	out, errOut io.Writer,
) bool {
	r := &report{run: run, out: out, err: errOut}
	account, err := accountID(ctx, clients.STS)
	if err != nil {
		r.unread("the account", err)
		return false
	}

	r.account(ctx, clients, env, account)
	if opts.EKS {
		r.eks(ctx, clients.In(env.Region), env)
	}
	if opts.AllRegions {
		r.otherRegions(ctx, clients, env)
	}
	return !r.failed
}

func (r *report) account(ctx context.Context, clients Clients, env Env, account string) {
	// The dash after the run ID keeps cpo-ci-1-1-10 out of the run cpo-ci-1-1-1.
	ofRun := func(name string) bool { return strings.HasPrefix(name, r.run+"-") }

	roles, err := listRoles(ctx, clients.IAM)
	r.left("role", filter(namesOf(roles, func(r iamtypes.Role) *string { return r.RoleName }), ofRun), err)

	var foreign []string
	for _, role := range roles {
		name := aws.ToString(role.RoleName)
		isForeign, err := foreignTrust(aws.ToString(role.AssumeRolePolicyDocument), account)
		if err != nil {
			r.unread("the trust of role "+name, err)
		}
		if isForeign {
			foreign = append(foreign, name)
		}
	}
	r.left("role with a trust of no run", foreign, nil)

	policies, err := listPolicies(ctx, clients.IAM)
	r.left("policy", filter(namesOf(policies, func(p iamtypes.Policy) *string { return p.PolicyName }), ofRun), err)

	providers, err := listProviders(ctx, clients.IAM)
	r.left("OIDC provider", filter(providers, func(arn string) bool {
		return strings.HasSuffix(arn, "/"+r.run)
	}), err)

	buckets, err := listBuckets(ctx, clients.In(env.Region).S3)
	r.left("bucket", filter(namesOf(buckets, func(b s3types.Bucket) *string { return b.Name }), ofRun), err)
}

// eks lists what an EKS run left in the region of the sandbox. No run creates
// a NAT gateway or an Elastic IP, and the VPC holds only runs, so each one of
// the region, and each network interface and load balancer of the VPC, is a
// leftover.
func (r *report) eks(ctx context.Context, clients Regional, env Env) {
	clusters, err := listClusters(ctx, clients.EKS)
	r.clusters(ctx, clients.EKS, "EKS cluster", clusters, err)
	r.instances(ctx, clients.EC2, "EC2 instance")
	r.volumes(ctx, clients.EC2, "EBS volume")

	interfaces, interfacesErr := listInterfaces(ctx, clients.EC2, env.VPC)
	r.left("network interface", namesOf(interfaces, func(i ec2types.NetworkInterface) *string {
		return i.NetworkInterfaceId
	}), interfacesErr)

	// Without the clusters of the region, no group is known to be left.
	if err == nil {
		r.groups(ctx, clients.EC2, env.VPC, clusters)
	}

	r.addresses(ctx, clients.EC2)
	r.loadBalancers(ctx, clients, env.VPC)

	logGroups, err := listLogGroups(ctx, clients.Logs, logGroupRoot+r.run+"/")
	r.left("log group", namesOf(logGroups, func(g logstypes.LogGroup) *string { return g.LogGroupName }), err)

	for _, repository := range env.Repositories {
		var left []string
		images, err := listImages(ctx, clients.ECR, repository)
		for _, image := range images {
			if slices.Contains(image.ImageTags, r.run) {
				left = append(left, repository+":"+r.run)
			}
		}
		r.left("image", left, err)
	}

	schedules, err := listSchedules(ctx, clients.Scheduler, env.ScheduleGroup, r.run+"-")
	scheduleNames := namesOf(schedules, func(s schedulertypes.ScheduleSummary) *string { return s.Name })
	r.left("schedule", filter(scheduleNames, func(name string) bool {
		return name == r.run+deleteClusterEnd || name == r.run+terminateEnd
	}), err)

	r.keys(ctx, clients, "KMS key")
	aliases, err := listAliases(ctx, clients.KMS, nil)
	r.left("KMS alias", filter(aliases, func(alias string) bool {
		return strings.HasPrefix(alias, "alias/"+r.run+"/")
	}), err)
}

// clusters lists each cluster of the run: the one with the name of the run,
// and each one with its run tag.
func (r *report) clusters(ctx context.Context, client EKS, kind string, names []string, err error) {
	var left []string
	for _, name := range names {
		if name != r.run {
			out, err := client.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(name)})
			if gone(err) {
				continue
			}
			if err != nil {
				r.unread(kind+" "+name, err)
				continue
			}
			if runTagOfMap(out.Cluster.Tags) != r.run {
				continue
			}
		}
		left = append(left, name)
	}
	r.left(kind, left, err)
}

func (r *report) instances(ctx context.Context, client EC2, kind string) {
	instances, err := listInstances(ctx, client)
	var left []string
	for _, instance := range instances {
		terminated := instance.State != nil && instance.State.Name == ec2types.InstanceStateNameTerminated
		if !terminated && runTag(instance.Tags, ec2Tag) == r.run {
			left = append(left, aws.ToString(instance.InstanceId))
		}
	}
	r.left(kind, left, err)
}

func (r *report) volumes(ctx context.Context, client EC2, kind string) {
	volumes, err := listVolumes(ctx, client)
	var left []string
	for _, volume := range volumes {
		if volume.State != ec2types.VolumeStateDeleting && runTag(volume.Tags, ec2Tag) == r.run {
			left = append(left, aws.ToString(volume.VolumeId))
		}
	}
	r.left(kind, left, err)
}

// groups lists each cluster security group of the VPC whose cluster is gone.
func (r *report) groups(ctx context.Context, client EC2, vpc string, clusters []string) {
	groups, err := listGroups(ctx, client, vpc)
	var left []string
	for _, group := range groups {
		if !slices.Contains(clusters, groupCluster(group)) {
			left = append(left, aws.ToString(group.GroupId))
		}
	}
	r.left("security group", left, err)
}

func (r *report) addresses(ctx context.Context, client EC2) {
	gateways, err := collect(
		ctx,
		ec2.NewDescribeNatGatewaysPaginator(client, &ec2.DescribeNatGatewaysInput{Filter: []ec2types.Filter{{
			Name:   aws.String("state"),
			Values: []string{"pending", "available", "deleting", "failed"},
		}}}),
		func(o *ec2.DescribeNatGatewaysOutput) []ec2types.NatGateway { return o.NatGateways },
	)
	r.left("NAT gateway", namesOf(gateways, func(g ec2types.NatGateway) *string { return g.NatGatewayId }), err)

	var left []string
	addresses, err := client.DescribeAddresses(ctx, &ec2.DescribeAddressesInput{})
	if err == nil {
		for _, address := range addresses.Addresses {
			id := address.AllocationId
			if id == nil {
				id = address.PublicIp
			}
			left = append(left, aws.ToString(id))
		}
	}
	r.left("Elastic IP", left, err)
}

func (r *report) loadBalancers(ctx context.Context, clients Regional, vpc string) {
	classic, err := collect(
		ctx,
		elasticloadbalancing.NewDescribeLoadBalancersPaginator(
			clients.ELB,
			&elasticloadbalancing.DescribeLoadBalancersInput{},
		),
		func(o *elasticloadbalancing.DescribeLoadBalancersOutput) []elbtypes.LoadBalancerDescription {
			return o.LoadBalancerDescriptions
		},
	)
	var left []string
	for _, balancer := range classic {
		if aws.ToString(balancer.VPCId) == vpc {
			left = append(left, aws.ToString(balancer.LoadBalancerName))
		}
	}
	r.left("load balancer", left, err)

	balancers, err := collect(
		ctx,
		elasticloadbalancingv2.NewDescribeLoadBalancersPaginator(
			clients.ELBV2,
			&elasticloadbalancingv2.DescribeLoadBalancersInput{},
		),
		func(o *elasticloadbalancingv2.DescribeLoadBalancersOutput) []elbv2types.LoadBalancer {
			return o.LoadBalancers
		},
	)
	left = nil
	for _, balancer := range balancers {
		if aws.ToString(balancer.VpcId) == vpc {
			left = append(left, aws.ToString(balancer.LoadBalancerName))
		}
	}
	r.left("load balancer", left, err)
}

// keys lists each KMS key of the run that is not pending deletion.
func (r *report) keys(ctx context.Context, clients Regional, kind string) {
	tagged, err := listTaggedKeys(ctx, clients.Tagging)
	var left []string
	for _, key := range describeKeys(ctx, clients.KMS, runKeys(tagged, func(run string) bool { return run == r.run })) {
		// The tagging index can still list a key that KMS deleted.
		switch {
		case gone(key.err):
		case key.err != nil:
			r.unread(kind+" "+key.id, key.err)
		case !key.deleting():
			left = append(left, key.id)
		}
	}
	r.left(kind, left, err)
}

func (r *report) otherRegions(ctx context.Context, clients Clients, env Env) {
	regions, err := clients.In(env.Region).EC2.DescribeRegions(ctx, &ec2.DescribeRegionsInput{})
	if err != nil {
		r.left("regions", nil, err)
		return
	}
	for _, region := range regions.Regions {
		name := aws.ToString(region.RegionName)
		if name == env.Region {
			continue
		}
		in := clients.In(name)
		clusters, err := listClusters(ctx, in.EKS)
		r.clusters(ctx, in.EKS, "EKS cluster in "+name, clusters, err)
		r.instances(ctx, in.EC2, "EC2 instance in "+name)
		r.volumes(ctx, in.EC2, "EBS volume in "+name)
		r.keys(ctx, in, "KMS key in "+name)
	}
}

// left writes the names of a kind that are left, or that its listing failed.
func (r *report) left(kind string, names []string, err error) {
	if err != nil {
		r.failed = true
		_, _ = fmt.Fprintf(r.err, "failed to list: %s: %v\n", kind, err)
	}
	for _, name := range names {
		r.failed = true
		_, _ = fmt.Fprintf(r.out, "left: %s %s\n", kind, name)
	}
}

// unread writes what the listing cannot read.
func (r *report) unread(what string, err error) {
	r.failed = true
	_, _ = fmt.Fprintf(r.err, "failed to read: %s: %v\n", what, err)
}

func namesOf[T any](items []T, name func(T) *string) []string {
	all := make([]string, 0, len(items))
	for _, item := range items {
		all = append(all, aws.ToString(name(item)))
	}
	return all
}

func filter(all []string, keep func(string) bool) []string {
	return slices.DeleteFunc(all, func(name string) bool { return !keep(name) })
}
