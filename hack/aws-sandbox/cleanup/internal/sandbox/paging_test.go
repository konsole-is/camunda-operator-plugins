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
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	logstypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing/types"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	schedulertypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fullCloud is an account in which each listing of oneRun has three items, one
// more than a page holds.
func fullCloud() *cloud {
	c := newCloud()
	r := c.region(home)
	three := []string{"a", "b", "c"}
	tags := append([]iamtypes.Tag{
		{Key: aws.String("x"), Value: aws.String("x")}, {Key: aws.String("y"), Value: aws.String("y")},
	}, fakeIAMTags(oneRun)...)
	for _, x := range three {
		c.roles["cpo-ci-1-1-1-"+x] = &fakeRole{
			trust: issuerTrust, created: old, tags: tags, inline: three, attached: three, profiles: three,
		}
		c.policies["cpo-ci-1-1-1-"+x] = &fakePolicy{created: old, tags: tags, versions: []iamtypes.PolicyVersion{
			{
				VersionId:        aws.String("v1"),
				IsDefaultVersion: true,
			},
			{VersionId: aws.String("v2")},
			{VersionId: aws.String("v3")},
		}}
		c.buckets["cpo-ci-1-1-1-"+x] = &fakeBucket{created: old, tags: []s3types.Tag{{
			Key: aws.String("cpo-ci-run"), Value: aws.String(oneRun),
		}}}
		r.addKey("k-"+x, oneRun, kmstypes.KeyStateEnabled, old)
		r.aliases["k-"+x] = []string{"alias/1" + x, "alias/2" + x, "alias/3" + x}
		r.instances = append(r.instances, fakeInstance("i-"+x, oneRun, old, "running"))
		r.volumes = append(r.volumes, fakeVolume("vol-"+x, oneRun, old, "available"))
		r.interfaces = append(r.interfaces, fakeInterface("eni-"+x, "available"))
		r.groups = append(r.groups, fakeGroup("sg-"+x, "eks-cluster-sg-"+oneRun+"-"+x, ""))
		r.clusters = append(r.clusters, fakeCluster("cpo-ci-"+x, oneRun, old, ekstypes.ClusterStatusActive, vpc))
		r.images["cpo-sandbox-eks/aws"] = append(r.images["cpo-sandbox-eks/aws"], ecrtypes.ImageDetail{
			ImageTags: []string{oneRun}, ImagePushedAt: aws.Time(old),
		})
		r.logs = append(r.logs, logGroup("/aws/eks/cpo-ci-1-1-1/"+x, old))
		r.schedules = append(r.schedules, schedulertypes.ScheduleSummary{
			Name: aws.String("cpo-ci-1-1-1-delete-cluster"), CreationDate: aws.Time(old),
		})
		r.nats = append(r.nats, ec2types.NatGateway{NatGatewayId: aws.String("nat-" + x), State: "available"})
		r.elbs = append(r.elbs, elbtypes.LoadBalancerDescription{
			LoadBalancerName: aws.String("elb-" + x), VPCId: aws.String(vpc),
		})
		r.elbv2s = append(r.elbv2s, elbv2types.LoadBalancer{
			LoadBalancerName: aws.String("alb-" + x), VpcId: aws.String(vpc),
		})
	}
	return c
}

func TestAFailedSecondPageFailsTheSweepAndRemovesNothingThatDependsOnIt(t *testing.T) {
	for op, want := range map[string]struct {
		eks bool
		// part is in the error, and no removal starts with one of kept.
		part string
		kept []string
	}{
		"ListRoles":                   {part: "sweep roles", kept: []string{"DeleteRole", "DetachRolePolicy"}},
		"ListRoleTags":                {part: "read the tags of role", kept: []string{"DeleteRole", "DetachRolePolicy"}},
		"ListRolePolicies":            {part: "remove role", kept: []string{"DeleteRole", "DetachRolePolicy"}},
		"ListAttachedRolePolicies":    {part: "remove role", kept: []string{"DetachRolePolicy", "DeleteRole "}},
		"ListInstanceProfilesForRole": {part: "remove role", kept: []string{"RemoveRoleFromInstanceProfile"}},
		"ListPolicies":                {part: "sweep policies", kept: []string{"DeletePolicy"}},
		"ListPolicyTags":              {part: "read the tags of policy", kept: []string{"DeletePolicy"}},
		"ListPolicyVersions":          {part: "remove policy", kept: []string{"DeletePolicy"}},
		"ListBuckets":                 {part: "sweep buckets", kept: []string{"DeleteBucket"}},
		"GetResources":                {part: "sweep KMS keys", kept: []string{"ScheduleKeyDeletion", "DeleteAlias"}},
		"ListAliases":                 {part: "remove KMS key", kept: []string{"ScheduleKeyDeletion", "DeleteAlias"}},
		"DescribeInstances": {
			eks: true, part: "sweep EC2 instances", kept: []string{"TerminateInstances", "DeleteSchedule"},
		},
		"ListClusters": {
			eks: true, part: "sweep EKS clusters",
			kept: []string{"DeleteCluster", "DeleteNetworkInterface", "DeleteSecurityGroup", "DeleteSchedule"},
		},
		"DescribeVolumes":           {eks: true, part: "sweep EBS volumes", kept: []string{"DeleteVolume"}},
		"DescribeNetworkInterfaces": {eks: true, part: "sweep network", kept: []string{"DeleteNetworkInterface"}},
		"DescribeSecurityGroups":    {eks: true, part: "sweep network", kept: []string{"DeleteSecurityGroup"}},
		"DescribeImages":            {eks: true, part: "sweep images", kept: []string{"BatchDeleteImage"}},
		"DescribeLogGroups":         {eks: true, part: "sweep log groups", kept: []string{"DeleteLogGroup"}},
		"ListSchedules":             {eks: true, part: "sweep schedules", kept: []string{"DeleteSchedule"}},
	} {
		t.Run(op, func(t *testing.T) {
			run := sweepAccount
			if want.eks {
				run = sweepEKS
			}
			// Without a failure, the sweep removes what the test keeps.
			c := fullCloud()
			_, err := run(t, c, ofRun(t, oneRun))
			require.NoError(t, err)
			for _, verb := range want.kept {
				assert.Contains(t, strings.Join(c.removals(), "\n"), verb)
			}

			c = fullCloud()
			c.failLater[op] = apiError("InternalError")
			_, err = run(t, c, ofRun(t, oneRun))
			require.ErrorContains(t, err, want.part)
			for _, call := range c.removals() {
				for _, verb := range want.kept {
					assert.False(t, strings.HasPrefix(call, verb), call)
				}
			}
		})
	}
}

func TestAFailedSecondPageFailsTheLeftovers(t *testing.T) {
	for op, kind := range map[string]string{
		"ListRoles": "role", "ListPolicies": "policy", "ListBuckets": "bucket", "ListClusters": "EKS cluster",
		"DescribeInstances": "EC2 instance", "DescribeVolumes": "EBS volume",
		"DescribeNetworkInterfaces": "network interface", "DescribeSecurityGroups": "security group",
		"DescribeNatGateways": "NAT gateway", "DescribeLoadBalancers": "load balancer", "DescribeLogGroups": "log group",
		"DescribeImages": "image", "ListSchedules": "schedule", "GetResources": "KMS key", "ListAliases": "KMS alias",
	} {
		c := fullCloud()
		c.failLater[op] = apiError("InternalError")
		_, failures, clean := leftovers(t, c, LeftoverOptions{EKS: true})
		assert.Contains(t, failures, "failed to list: "+kind+":", op)
		assert.False(t, clean, op)
	}
}

func TestACanceledSweepRemovesNothingMore(t *testing.T) {
	// sweepFor runs the EKS sweep of c with a deadline after d.
	sweepFor := func(t *testing.T, c *cloud, d time.Duration) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), d)
		defer cancel()
		p := newPass(c)
		p.SweepEKS(ctx, ofRun(t, oneRun))
		require.ErrorContains(t, p.Done(), "context deadline exceeded")
		return strings.Join(p.log, "\n")
	}
	t.Run("while it waits for a volume", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			c.region(home).volumes = []ec2types.Volume{fakeVolume("vol-1", oneRun, old, "in-use")}
			start := time.Now()
			log := sweepFor(t, c, 20*time.Second)
			assert.Contains(t, log, "failed: wait for EBS volume vol-1: context deadline exceeded")
			assert.Equal(t, 20*time.Second, time.Since(start))
			assert.Empty(t, c.removals())
		})
	})
	t.Run("while it waits for the network interfaces", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			r := c.region(home)
			r.clusters = []ekstypes.Cluster{fakeCluster(oneRun, oneRun, old, ekstypes.ClusterStatusActive, vpc)}
			r.interfaces = []ec2types.NetworkInterface{
				fakeInterface("eni-1", "in-use"), fakeInterface("eni-2", "available"),
			}
			start := time.Now()
			log := sweepFor(t, c, 20*time.Second)
			assert.Contains(t, log, "failed: wait for the network interfaces: context deadline exceeded")
			assert.Equal(t, 20*time.Second, time.Since(start))
			assert.Equal(t, []string{"DeleteCluster cpo-ci-1-1-1"}, c.removals())
		})
	})
	t.Run("while it waits for a cluster", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			r := c.region(home)
			r.clusters = []ekstypes.Cluster{fakeCluster(oneRun, oneRun, old, ekstypes.ClusterStatusDeleting, vpc)}
			r.logs = []logstypes.LogGroup{logGroup("/aws/eks/cpo-ci-1-1-1/cluster", old)}
			log := sweepFor(t, c, 45*time.Second)
			assert.Contains(t, log, "failed: wait for the delete of cluster cpo-ci-1-1-1")
			assert.Empty(t, c.removals())
		})
	})
	t.Run("while it reads keys", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			c.readTime = time.Second
			for i := range 25 {
				c.region(home).addKey(fmt.Sprintf("k-%02d", i), oneRun, kmstypes.KeyStateEnabled, young)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
			defer cancel()
			p := newPass(c)
			p.SweepAccount(ctx, ofRun(t, oneRun))
			require.Error(t, p.Done())
			assert.Contains(t, p.log, "failed: describe key k-24: context deadline exceeded")
			assert.Empty(t, c.removals())
		})
	})
	t.Run("before the first call of the hourly pass", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		c := fullCloud()
		err := HourlyPass(ctx, c.clients(), newPass(c).Env, now, func(string) {})
		require.ErrorContains(t, err, "context canceled")
		assert.Empty(t, c.removals())
	})
}

func TestAnEKSRunReadsOnlyTheRegionOfTheSandbox(t *testing.T) {
	for name, run := range map[string]func(c *cloud, p *testPass){
		"eks-sweep":       func(_ *cloud, p *testPass) { p.SweepEKS(t.Context(), ofRun(t, oneRun)) },
		"leftovers --eks": func(c *cloud, _ *testPass) { leftovers(t, c, LeftoverOptions{EKS: true}) },
	} {
		c := fullCloud()
		p := newPass(c)
		require.Equal(t, replica, p.Env.ReplicaRegion, "AWS_KMS_REPLICA_REGION is set")
		run(c, p)
		assert.Equal(t, []string{home}, slices.Compact(c.visited), name)
	}
}
