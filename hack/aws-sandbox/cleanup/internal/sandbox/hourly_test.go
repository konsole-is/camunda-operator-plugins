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
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	schedulertypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hourlyPass runs the hourly pass in c, and returns its log and its error.
func hourlyPass(t *testing.T, c *cloud) ([]string, error) {
	t.Helper()
	var log []string
	err := HourlyPass(t.Context(), c.clients(), newPass(c).Env, now, func(line string) { log = append(log, line) })
	return log, err
}

func TestHourlyPassSweepsTheEKSKinds(t *testing.T) {
	threeHours := now.Add(-3 * time.Hour)
	c := newCloud()
	r := c.region(home)
	r.instances = []ec2types.Instance{
		fakeInstance("i-old", "cpo-ci-1-eks", threeHours, "running"),
		fakeInstance("i-young", "cpo-ci-2-eks", young, "running"),
	}
	// The node is still listed after its terminate, as in AWS.
	r.onDescribe = func(string) { r.instances[0].State.Name = ec2types.InstanceStateNameShuttingDown }
	r.volumes = []ec2types.Volume{
		fakeVolume("v-free", "cpo-ci-1-eks", threeHours, "available"),
		fakeVolume("v-used", "cpo-ci-1-eks", threeHours, "in-use"),
		fakeVolume("v-none", "None", threeHours, "available"),
	}
	r.interfaces = []ec2types.NetworkInterface{fakeInterface("eni-1", "available")}
	r.groups = []ec2types.SecurityGroup{
		fakeGroup("sg-1", "eks-cluster-sg-cpo-ci-1-eks-1", ""),
		fakeGroup("sg-2", "eks-cluster-sg-cpo-ci-2-eks-1", ""),
		fakeGroup("sg-3", "eks-cluster-sg-other-1", "other"),
	}
	r.clusters = []ekstypes.Cluster{
		fakeCluster("cpo-ci-2-eks", "cpo-ci-2-eks", young, ekstypes.ClusterStatusActive, vpc),
	}
	for _, name := range []string{
		"cpo-ci-1-eks-terminate-nodes", "cpo-ci-2-eks-delete-cluster", "cpo-ci-3-eks-delete-cluster",
	} {
		r.schedules = append(r.schedules, schedulertypes.ScheduleSummary{
			Name: aws.String(name), CreationDate: aws.Time(threeHours),
		})
	}
	c.fail["DeleteSecurityGroup sg-3"] = apiError("DependencyViolation")

	log, err := hourlyPass(t, c)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"TerminateInstances i-old",
		"DeleteVolume v-free",
		"DeleteSecurityGroup sg-1",
		// The group of the gone cluster named other goes too. Its interfaces
		// are still there in this pass, which is no failure.
		"DeleteSecurityGroup sg-3",
		"DeleteSchedule cpo-sandbox-eks cpo-ci-3-eks-delete-cluster",
	}, c.removals())
	assert.Contains(t, log, "later pass: remove security group sg-3: DependencyViolation")
}

func TestHourlyPassWaitsForNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.clusters = []ekstypes.Cluster{
			fakeCluster("cpo-ci-1", "cpo-ci-1", old, ekstypes.ClusterStatusCreating, vpc),
			fakeCluster("cpo-ci-2", "cpo-ci-2", old, ekstypes.ClusterStatusDeleting, vpc),
		}
		r.volumes = []ec2types.Volume{
			fakeVolume("vol-1", "cpo-ci-1", old, "in-use"), fakeVolume("vol-2", "cpo-ci-1", old, "error"),
		}
		r.instances = []ec2types.Instance{fakeInstance("i-1", "cpo-ci-1", old, "running")}
		r.onDescribe = func(string) { r.instances[0].State.Name = ec2types.InstanceStateNameShuttingDown }
		start := time.Now()
		_, err := hourlyPass(t, c)
		require.NoError(t, err)
		assert.Equal(t, []string{"TerminateInstances i-1"}, c.removals())
		assert.Zero(t, time.Since(start))
	})
}

func TestHourlyPassTakesAClusterThatIsGoneAsDeleted(t *testing.T) {
	c := newCloud()
	c.region(home).clusters = []ekstypes.Cluster{
		fakeCluster("cpo-ci-1", "cpo-ci-1", old, ekstypes.ClusterStatusActive, vpc),
	}
	c.fail["DeleteCluster"] = &ekstypes.ResourceNotFoundException{}
	_, err := hourlyPass(t, c)
	assert.NoError(t, err)
}

func TestHourlyPassDoesNotWaitForTheInterfacesOfADeletedCluster(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.clusters = []ekstypes.Cluster{fakeCluster("cpo-ci-1", "cpo-ci-1", old, ekstypes.ClusterStatusActive, vpc)}
		r.interfaces = []ec2types.NetworkInterface{fakeInterface("eni-1", "in-use")}
		start := time.Now()
		_, err := hourlyPass(t, c)
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteCluster cpo-ci-1"}, c.removals())
		assert.Zero(t, time.Since(start))
	})
}

func TestHourlyPassLeavesABigBucketToALaterPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCloud()
		c.buckets["cpo-ci-1-backup"] = &fakeBucket{created: old, objects: map[string]string{"v1": "a"}}
		// Each page takes a minute, and the bucket never gets empty.
		c.onDelete = func(bucket string) {
			time.Sleep(time.Minute)
			c.buckets[bucket].objects["v2"] = "b"
		}
		log, err := hourlyPass(t, c)
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteObjects cpo-ci-1-backup"}, c.removals())
		assert.Contains(t, log, "later pass: bucket cpo-ci-1-backup still has objects")
	})
}

func TestHourlyPassUsesTheAgesOfTheRules(t *testing.T) {
	created := now.Add(-3 * time.Hour)
	c := newCloud()
	c.region(home).volumes = []ec2types.Volume{fakeVolume("vol-1", "cpo-ci-1", created, "available")}
	c.roles["cpo-ci-1-hub"] = &fakeRole{trust: issuerTrust, created: created, tags: fakeIAMTags("cpo-ci-1")}
	c.roles["cpo-ci-1-hub-old"] = &fakeRole{trust: issuerTrust, created: old, tags: fakeIAMTags("cpo-ci-1")}
	_, err := hourlyPass(t, c)
	require.NoError(t, err)
	assert.Equal(t, []string{"DeleteVolume vol-1", "DeleteRole cpo-ci-1-hub-old"}, c.removals())
}

func TestHourlyPassLogsEachListing(t *testing.T) {
	log, err := hourlyPass(t, newCloud())
	require.NoError(t, err)
	assert.Equal(t, []string{
		"listed 0 EC2 instances in the VPC",
		"listed 0 EKS clusters",
		"listed 0 EBS volumes",
		"listed 0 network interfaces in the VPC",
		"listed 0 EKS cluster security groups in the VPC",
		"listed 0 images of cpo-sandbox-eks/camunda-operator",
		"listed 0 images of cpo-sandbox-eks/aws",
		"listed 0 EKS log groups",
		"listed 0 schedules of runs",
		"listed 0 roles of runs",
		"listed 0 policies of runs",
		"listed 0 OIDC providers",
		"listed 0 buckets of runs",
		"listed 0 KMS keys with tags in eu-west-1",
		"listed 0 KMS keys with tags in eu-central-1",
		"pass done: 0 removals, 0 failures",
	}, log)
}

func TestHourlyPassFailsOnAFailedDelete(t *testing.T) {
	c := newCloud()
	c.roles["cpo-ci-1-hub-old"] = &fakeRole{trust: issuerTrust, created: old, tags: fakeIAMTags("cpo-ci-1")}
	c.region(home).addKey("k-1", "cpo-ci-1", kmstypes.KeyStateEnabled, old)
	c.fail["DeleteRole"] = apiError("AccessDenied")
	_, err := hourlyPass(t, c)
	require.ErrorContains(t, err, "1 steps failed: remove role cpo-ci-1-hub-old: ")
	assert.True(t, slices.Contains(c.calls, "ScheduleKeyDeletion eu-west-1 k-1 7"), "the pass goes on")
}
