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
	"bytes"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	logstypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing/types"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	schedulertypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/stretchr/testify/assert"
)

// leftovers lists what the run oneRun left in c. It returns the lines, what
// failed, and whether the account is clean.
func leftovers(t *testing.T, c *cloud, opts LeftoverOptions) (lines []string, failures string, clean bool) {
	t.Helper()
	var out, errOut bytes.Buffer
	clean = Leftovers(t.Context(), c.clients(), newPass(c).Env, oneRun, opts, &out, &errOut)
	if out.Len() > 0 {
		lines = strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	}
	assert.Empty(t, c.removals(), "the list of leftovers changes nothing")
	return lines, errOut.String(), clean
}

// assertLeft checks that exactly the lines are left and that nothing failed.
func assertLeft(t *testing.T, c *cloud, opts LeftoverOptions, want ...string) {
	t.Helper()
	lines, failures, clean := leftovers(t, c, opts)
	assert.Equal(t, want, lines)
	assert.Empty(t, failures)
	assert.Equal(t, len(want) == 0, clean)
}

func TestLeftovers(t *testing.T) {
	var account LeftoverOptions
	// accountOf is an account with one object of each kind.
	accountOf := func(role, policy, provider, bucket string) *cloud {
		c := newCloud()
		c.roles[role] = &fakeRole{trust: issuerTrust}
		c.policies[policy] = &fakePolicy{}
		c.providers[providerARN(provider)] = &iam.GetOpenIDConnectProviderOutput{}
		c.buckets[bucket] = &fakeBucket{}
		return c
	}
	t.Run("nothing of the run", func(t *testing.T) {
		c := newCloud()
		c.roles["cpo-ci-other-hub-1"] = &fakeRole{trust: issuerTrust}
		c.providers[providerARN("cpo-ci-other")] = &iam.GetOpenIDConnectProviderOutput{}
		assertLeft(t, c, account)
	})
	t.Run("a role and a provider left", func(t *testing.T) {
		c := accountOf("cpo-ci-1-1-1-hub-0123456789abcdef", "cpo-ci-1-1-1-aws-identity", oneRun, "cpo-ci-1-1-1-backup")
		c.roles["cpo-ci-other-hub-1"] = &fakeRole{trust: issuerTrust}
		assertLeft(t, c, account,
			"left: role cpo-ci-1-1-1-hub-0123456789abcdef", "left: policy cpo-ci-1-1-1-aws-identity",
			"left: OIDC provider "+providerARN(oneRun), "left: bucket cpo-ci-1-1-1-backup")
	})
	t.Run("a neighbour run", func(t *testing.T) {
		c := accountOf("cpo-ci-1-1-10-hub-0123456789abcdef", "cpo-ci-1-1-10-aws-identity", "cpo-ci-1-1-10",
			"cpo-ci-1-1-10-backup")
		assertLeft(t, c, account)
	})
	t.Run("a role of another run that trusts another account", func(t *testing.T) {
		c, _ := otherRole(foreignAccountTrust)
		assertLeft(t, c, account, "left: role with a trust of no run cpo-ci-other-hub-1")
	})
	t.Run("a role of the run that trusts another account", func(t *testing.T) {
		c := newCloud()
		c.roles["cpo-ci-1-1-1-hub"] = &fakeRole{trust: foreignAccountTrust}
		assertLeft(t, c, account,
			"left: role cpo-ci-1-1-1-hub", "left: role with a trust of no run cpo-ci-1-1-1-hub")
	})
	t.Run("a role of no run that trusts another account", func(t *testing.T) {
		c := newCloud()
		c.roles["cpo-sandbox-eks"] = &fakeRole{trust: foreignAccountTrust}
		assertLeft(t, c, account)
	})
	t.Run("a role of another run that trusts EKS Pod Identity", func(t *testing.T) {
		c, _ := otherRole(podsTrust)
		assertLeft(t, c, account)
	})
	t.Run("a trust that no one can read", func(t *testing.T) {
		c, _ := otherRole("{")
		lines, failures, clean := leftovers(t, c, account)
		assert.Empty(t, lines)
		assert.Contains(t, failures, "failed to read: the trust of role cpo-ci-other-hub-1")
		assert.False(t, clean)
	})
	t.Run("a listing that fails", func(t *testing.T) {
		for call, kind := range map[string]string{
			"ListRoles": "role", "ListPolicies": "policy", "ListOpenIDConnectProviders": "OIDC provider",
			"ListBuckets": "bucket",
		} {
			c := newCloud()
			c.fail[call] = apiError("ResourceNotFoundException")
			lines, failures, clean := leftovers(t, c, account)
			assert.Empty(t, lines, call)
			assert.Contains(t, failures, "failed to list: "+kind, call)
			assert.False(t, clean, call)
		}
	})
	t.Run("an account that no one can read", func(t *testing.T) {
		c, _ := otherRole(foreignAccountTrust)
		c.fail["GetCallerIdentity"] = apiError("ExpiredToken")
		_, failures, clean := leftovers(t, c, account)
		assert.Contains(t, failures, "failed to read: the account")
		assert.False(t, clean)
	})
	t.Run("without --eks, no EKS kind is read", func(t *testing.T) {
		c := newCloud()
		c.region(home).addRun(oneRun, "i-1", "vol-1", old)
		assertLeft(t, c, account)
		assert.Equal(t, []string{
			"GetCallerIdentity", "ListRoles", "ListPolicies Local", "ListOpenIDConnectProviders", "ListBuckets",
		}, c.calls)
	})
}

func TestLeftoversOfAnEKSRun(t *testing.T) {
	eksRun := LeftoverOptions{EKS: true}
	t.Run("nothing of the run", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.addRun("cpo-ci-1-1-10", "i-9", "vol-9", old)
		r.instances = append(r.instances, fakeInstance("i-8", oneRun, old, "terminated"))
		r.volumes = append(r.volumes, fakeVolume("vol-8", oneRun, old, "deleting"))
		r.logs = []logstypes.LogGroup{logGroup("/aws/eks/cpo-ci-1-1-10/cluster", old)}
		assertLeft(t, c, eksRun)
	})
	t.Run("a cluster, a node, a volume, an image, and a schedule left", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.addRun(oneRun, "i-1", "vol-1", old)
		r.images["cpo-sandbox-eks/camunda-operator"] = []ecrtypes.ImageDetail{{ImageTags: []string{"x", oneRun}}}
		r.logs = []logstypes.LogGroup{logGroup("/aws/eks/cpo-ci-1-1-1/cluster", old)}
		r.schedules = append(r.schedules, schedulertypes.ScheduleSummary{Name: aws.String("cpo-ci-1-1-1-other")})
		assertLeft(
			t,
			c,
			eksRun,
			"left: EKS cluster cpo-ci-1-1-1",
			"left: EC2 instance i-1",
			"left: EBS volume vol-1",
			"left: log group /aws/eks/cpo-ci-1-1-1/cluster",
			"left: image cpo-sandbox-eks/camunda-operator:cpo-ci-1-1-1",
			"left: image cpo-sandbox-eks/aws:cpo-ci-1-1-1",
			"left: schedule cpo-ci-1-1-1-delete-cluster",
			"left: schedule cpo-ci-1-1-1-terminate-nodes",
		)
		assert.NotContains(t, c.calls, "DescribeCluster cpo-ci-1-1-1", "its name is the run")
	})
	t.Run("a node outside the VPC", func(t *testing.T) {
		c := newCloud()
		instance := fakeInstance("i-1", oneRun, old, "stopped")
		instance.VpcId = aws.String("vpc-9")
		c.region(home).instances = []ec2types.Instance{instance}
		assertLeft(t, c, eksRun, "left: EC2 instance i-1")
	})
	t.Run("a cluster of the run with another name", func(t *testing.T) {
		c := newCloud()
		c.region(home).clusters = []ekstypes.Cluster{
			fakeCluster("other", oneRun, old, ekstypes.ClusterStatusActive, vpc),
			fakeCluster("cpo-ci-1-1-10", "cpo-ci-1-1-10", old, ekstypes.ClusterStatusActive, vpc),
		}
		assertLeft(t, c, eksRun, "left: EKS cluster other")
	})
	t.Run("a cluster of the run with the run tag in upper case", func(t *testing.T) {
		c := newCloud()
		cluster := fakeCluster("other", "", old, ekstypes.ClusterStatusActive, vpc)
		cluster.Tags = map[string]string{"CPO-CI-RUN": oneRun}
		c.region(home).clusters = []ekstypes.Cluster{cluster}
		assertLeft(t, c, eksRun, "left: EKS cluster other")
	})
	t.Run("a cluster that is gone since the listing, and a read that fails", func(t *testing.T) {
		c := newCloud()
		c.region(home).clusters = []ekstypes.Cluster{
			fakeCluster("other", oneRun, old, ekstypes.ClusterStatusActive, vpc),
		}
		c.fail["DescribeCluster"] = &ekstypes.ResourceNotFoundException{}
		assertLeft(t, c, eksRun)
		c.fail["DescribeCluster"] = apiError("AccessDeniedException")
		_, failures, clean := leftovers(t, c, eksRun)
		assert.Contains(t, failures, "failed to read: EKS cluster other")
		assert.False(t, clean)
	})
	t.Run("the security group of a gone cluster with another name", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.clusters = []ekstypes.Cluster{fakeCluster("live", "", old, ekstypes.ClusterStatusActive, vpc)}
		r.groups = []ec2types.SecurityGroup{
			fakeGroup(
				"sg-7",
				"eks-cluster-sg-other-123",
				"other",
			),
			fakeGroup("sg-8", "eks-cluster-sg-live-456", "live"),
			fakeGroup("sg-9", "default", ""),
		}
		assertLeft(t, c, eksRun, "left: security group sg-7")
	})
	t.Run("a volume of the driver without the run tag", func(t *testing.T) {
		c := newCloud()
		volume := fakeVolume("vol-2", "", old, "available")
		volume.Tags = []ec2types.Tag{{Key: aws.String("ebs.csi.aws.com/cluster"), Value: aws.String("true")}}
		c.region(home).volumes = []ec2types.Volume{volume}
		assertLeft(t, c, eksRun)
	})
	t.Run("a key listing that fails", func(t *testing.T) {
		c := newCloud()
		c.region(home).addKey("k-1", oneRun, kmstypes.KeyStateEnabled, old)
		c.fail["GetResources"] = apiError("AccessDeniedException")
		_, failures, clean := leftovers(t, c, eksRun)
		assert.Contains(t, failures, "failed to list: KMS key")
		assert.False(t, clean, "a failed read is no empty list")
	})
	t.Run("a NAT gateway or an Elastic IP in the region", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.nats = []ec2types.NatGateway{
			{NatGatewayId: aws.String("nat-1"), State: ec2types.NatGatewayStateFailed},
			{NatGatewayId: aws.String("nat-2"), State: ec2types.NatGatewayStateDeleted},
		}
		r.addresses = []ec2types.Address{
			{
				AllocationId: aws.String("eipalloc-1"),
				PublicIp:     aws.String("192.0.2.1"),
			},
			{PublicIp: aws.String("192.0.2.2")},
		}
		assertLeft(t, c, eksRun,
			"left: NAT gateway nat-1", "left: Elastic IP eipalloc-1", "left: Elastic IP 192.0.2.2")
	})
	t.Run("a network interface or a load balancer in the VPC", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.interfaces = []ec2types.NetworkInterface{fakeInterface("eni-1", "in-use")}
		r.elbs = []elbtypes.LoadBalancerDescription{
			{LoadBalancerName: aws.String("lb-0"), VPCId: aws.String(vpc)},
			{LoadBalancerName: aws.String("lb-3"), VPCId: aws.String("vpc-2")},
		}
		r.elbv2s = []elbv2types.LoadBalancer{
			{LoadBalancerName: aws.String("lb-1"), VpcId: aws.String(vpc)},
			{LoadBalancerName: aws.String("lb-2"), VpcId: aws.String("vpc-2")},
		}
		assertLeft(t, c, eksRun,
			"left: network interface eni-1", "left: load balancer lb-0", "left: load balancer lb-1")
	})
	t.Run("a key of the run that is not pending deletion", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.addKey("k-1", oneRun, kmstypes.KeyStateEnabled, old)
		r.addKey("k-2", "cpo-ci-1-1-10", kmstypes.KeyStateEnabled, old)
		r.aliases["k-1"] = []string{"alias/cpo-ci-1-1-1/eks/orders"}
		r.aliases["k-2"] = []string{"alias/cpo-ci-1-1-10/eks/orders"}
		assertLeft(t, c, eksRun, "left: KMS key k-1", "left: KMS alias alias/cpo-ci-1-1-1/eks/orders")
		assert.NotContains(t, c.calls, "DescribeKey eu-west-1 k-2")
	})
	t.Run("a key of the run that is pending deletion", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.addKey("k-1", oneRun, kmstypes.KeyStatePendingDeletion, old)
		r.addKey("k-2", oneRun, kmstypes.KeyStatePendingReplicaDeletion, old)
		r.addKey("k-3", "", kmstypes.KeyStateEnabled, old)
		assertLeft(t, c, eksRun)
	})
	t.Run("a key that KMS deleted, which the tagging API still lists", func(t *testing.T) {
		c := newCloud()
		c.region(home).addKey("k-1", oneRun, kmstypes.KeyStateEnabled, old)
		c.fail["DescribeKey"] = apiError("NotFoundException")
		assertLeft(t, c, eksRun)
	})
	t.Run("a read of a key that fails", func(t *testing.T) {
		c := newCloud()
		c.region(home).addKey("k-1", oneRun, kmstypes.KeyStateEnabled, old)
		c.fail["DescribeKey"] = apiError("AccessDeniedException")
		_, failures, clean := leftovers(t, c, eksRun)
		assert.Contains(t, failures, "failed to read: KMS key k-1")
		assert.False(t, clean)
	})
	t.Run("a listing that fails", func(t *testing.T) {
		for call, kind := range map[string]string{
			"ListClusters": "EKS cluster", "DescribeInstances": "EC2 instance", "DescribeVolumes": "EBS volume",
			"DescribeNetworkInterfaces": "network interface", "DescribeSecurityGroups": "security group",
			"DescribeNatGateways": "NAT gateway", "DescribeAddresses": "Elastic IP",
			"DescribeLoadBalancers classic": "load balancer", "DescribeLoadBalancers v2": "load balancer",
			"DescribeLogGroups": "log group", "DescribeImages": "image", "ListSchedules": "schedule",
			"ListAliases": "KMS alias",
		} {
			c := newCloud()
			c.fail[call] = apiError("ResourceNotFoundException")
			lines, failures, clean := leftovers(t, c, eksRun)
			assert.Empty(t, lines, call)
			assert.Contains(t, failures, "failed to list: "+kind, call)
			assert.False(t, clean, call)
		}
	})
	t.Run("no group is known to be left when the listing of the clusters fails", func(t *testing.T) {
		c := newCloud()
		c.region(home).groups = []ec2types.SecurityGroup{fakeGroup("sg-1", "eks-cluster-sg-other-1", "other")}
		c.fail["ListClusters"] = apiError("ServerException")
		lines, _, clean := leftovers(t, c, eksRun)
		assert.Empty(t, lines)
		assert.False(t, clean)
	})
	t.Run("the listings that AWS filters", func(t *testing.T) {
		c := newCloud()
		assertLeft(t, c, eksRun)
		for _, call := range []string{
			"DescribeNetworkInterfaces eu-west-1 vpc-id=vpc-1", "DescribeLogGroups /aws/eks/cpo-ci-1-1-1/",
			"DescribeNatGateways eu-west-1 state=pending,available,deleting,failed",
			"ListSchedules cpo-sandbox-eks cpo-ci-1-1-1-", "DescribeInstances eu-west-1",
		} {
			assert.Contains(t, c.calls, call)
		}
	})
}

func TestLeftoversInAllRegions(t *testing.T) {
	allRegions := LeftoverOptions{EKS: true, AllRegions: true}
	t.Run("what the run left in another region", func(t *testing.T) {
		c := newCloud()
		c.region(home).instances = []ec2types.Instance{fakeInstance("i-1", oneRun, old, "running")}
		r := c.region(replica)
		r.instances = []ec2types.Instance{fakeInstance("i-2", oneRun, old, "running")}
		r.clusters = []ekstypes.Cluster{fakeCluster(oneRun, oneRun, old, ekstypes.ClusterStatusActive, "vpc-9")}
		r.volumes = []ec2types.Volume{fakeVolume("vol-2", oneRun, old, "available")}
		r.addKey("k-2", oneRun, kmstypes.KeyStateEnabled, old)
		assertLeft(t, c, allRegions,
			"left: EC2 instance i-1", "left: EKS cluster in eu-central-1 cpo-ci-1-1-1",
			"left: EC2 instance in eu-central-1 i-2", "left: EBS volume in eu-central-1 vol-2",
			"left: KMS key in eu-central-1 k-2")
	})
	t.Run("a listing of the regions that fails", func(t *testing.T) {
		c := newCloud()
		c.fail["DescribeRegions"] = apiError("AccessDenied")
		_, failures, clean := leftovers(t, c, allRegions)
		assert.Contains(t, failures, "failed to list: regions")
		assert.False(t, clean)
	})
}
