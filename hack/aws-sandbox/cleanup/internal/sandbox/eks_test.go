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
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	logstypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	schedulertypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sweepEKS runs the EKS sweep in c and returns its error.
func sweepEKS(t *testing.T, c *cloud, sel Selection) (*testPass, error) {
	t.Helper()
	p := newPass(c)
	p.SweepEKS(t.Context(), sel)
	return p, p.Done()
}

func logGroup(name string, created time.Time) logstypes.LogGroup {
	return logstypes.LogGroup{LogGroupName: aws.String(name), CreationTime: aws.Int64(created.UnixMilli())}
}

// apiLatency is the time of a call. A waiter of the SDK does not end when its
// calls take no time.
func apiLatency(string) {
	time.Sleep(time.Millisecond)
}

func TestSweepEKSRemovesAnOldRun(t *testing.T) {
	c := newCloud()
	c.region(home).addRun(oneRun, "i-1", "vol-1", old)
	p, err := sweepEKS(t, c, OlderThan(2, now))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"TerminateInstances i-1",
		"DeleteCluster cpo-ci-1-1-1",
		"DeleteVolume vol-1",
		"BatchDeleteImage cpo-sandbox-eks/aws cpo-ci-1-1-1",
		"DeleteSchedule cpo-sandbox-eks cpo-ci-1-1-1-delete-cluster",
		"DeleteSchedule cpo-sandbox-eks cpo-ci-1-1-1-terminate-nodes",
	}, c.removals(), "the node goes before the cluster, and the schedules last")
	assert.Equal(t, "pass done: 6 removals, 0 failures", p.log[len(p.log)-1])
}

func TestSweepEKSKeepsAYoungRun(t *testing.T) {
	c := newCloud()
	c.region(home).addRun(oneRun, "i-1", "vol-1", young)
	_, err := sweepEKS(t, c, OlderThan(2, now))
	require.NoError(t, err)
	assert.Empty(t, c.removals())
}

func TestSweepEKSOfARunKeepsItsNeighbour(t *testing.T) {
	c := newCloud()
	r := c.region(home)
	r.addRun(oneRun, "i-1", "vol-1", young)
	r.addRun("cpo-ci-1-1-10", "i-10", "vol-10", young)
	r.interfaces = []ec2types.NetworkInterface{fakeInterface("eni-1", "available")}
	r.logs = []logstypes.LogGroup{
		logGroup("/aws/eks/cpo-ci-1-1-1/cluster", young), logGroup("/aws/eks/cpo-ci-1-1-10/cluster", old),
	}
	_, err := sweepEKS(t, c, ofRun(t, oneRun))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"TerminateInstances i-1",
		"DeleteCluster cpo-ci-1-1-1",
		"DeleteVolume vol-1",
		"BatchDeleteImage cpo-sandbox-eks/aws cpo-ci-1-1-1",
		"DeleteLogGroup /aws/eks/cpo-ci-1-1-1/cluster",
		"DeleteSchedule cpo-sandbox-eks cpo-ci-1-1-1-delete-cluster",
		"DeleteSchedule cpo-sandbox-eks cpo-ci-1-1-1-terminate-nodes",
	}, c.removals(), "and no network interface while the cluster of the neighbour is up")
}

func TestSweepEKSInstances(t *testing.T) {
	t.Run("only the instances of the VPC that are not terminated", func(t *testing.T) {
		c := newCloud()
		elsewhere := fakeInstance("i-2", oneRun, old, "running")
		elsewhere.VpcId = aws.String("vpc-9")
		c.region(home).instances = []ec2types.Instance{
			fakeInstance("i-1", oneRun, old, "stopped"), elsewhere, fakeInstance("i-3", oneRun, old, "terminated"),
			fakeInstance("i-4", "", old, "running"), fakeInstance("i-5", "prod", old, "running"),
		}
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Equal(t, []string{"TerminateInstances i-1"}, c.removals())
		assert.Contains(t, c.calls, "DescribeInstances eu-west-1 vpc-id=vpc-1 "+
			"instance-state-name=pending,running,shutting-down,stopping,stopped")
	})
	t.Run("a terminate that fails, also for an instance that EC2 does not find", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.instances = []ec2types.Instance{fakeInstance("i-1", oneRun, old, "running")}
		c.onCall = func(call string) {
			if call == "TerminateInstances i-1" {
				r.instances = nil
			}
		}
		_, err := sweepEKS(t, c, OlderThan(2, now))
		assert.ErrorContains(t, err, "1 steps failed: terminate i-1")
	})
	t.Run("a node that does not end", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			r := c.region(home)
			r.instances = []ec2types.Instance{fakeInstance("i-1", oneRun, old, "running")}
			r.onDescribe = func(call string) {
				apiLatency(call)
				r.instances[0].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameShuttingDown}
			}
			_, err := sweepEKS(t, c, OlderThan(2, now))
			assert.ErrorContains(t, err, "wait for the end of i-1")
		})
	})
}

func TestSweepEKSClusters(t *testing.T) {
	// oneCluster is an account with one cluster of the run.
	oneCluster := func(status ekstypes.ClusterStatus, created time.Time) *cloud {
		c := newCloud()
		c.region(home).clusters = []ekstypes.Cluster{fakeCluster(oneRun, oneRun, created, status, vpc)}
		return c
	}
	t.Run("a cluster that is deleting is only waited for", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := oneCluster(ekstypes.ClusterStatusDeleting, old)
			r := c.region(home)
			start := time.Now()
			r.onDescribe = func(string) {
				if time.Since(start) > 2*time.Minute {
					r.removeCluster(oneRun)
				}
			}
			r.groups = []ec2types.SecurityGroup{fakeGroup("sg-1", "eks-cluster-sg-cpo-ci-1-1-1-1", "")}
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.NoError(t, err)
			assert.Greater(t, time.Since(start), 2*time.Minute)
			assert.Equal(t, []string{"DeleteSecurityGroup sg-1"}, c.removals())
		})
	})
	t.Run("a cluster that failed to create", func(t *testing.T) {
		c := oneCluster(ekstypes.ClusterStatusFailed, old)
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteCluster cpo-ci-1-1-1"}, c.removals())
	})
	t.Run("a cluster that is still creating is waited for before its delete", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := oneCluster(ekstypes.ClusterStatusCreating, young)
			r := c.region(home)
			start := time.Now()
			r.onDescribe = func(string) {
				if time.Since(start) > 2*time.Minute && len(r.clusters) > 0 {
					r.clusters[0].Status = ekstypes.ClusterStatusActive
				}
			}
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.NoError(t, err)
			assert.Greater(t, time.Since(start), 2*time.Minute)
			assert.Equal(t, []string{"DeleteCluster cpo-ci-1-1-1"}, c.removals())
		})
	})
	t.Run("a cluster that never gets active fails the sweep", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := oneCluster(ekstypes.ClusterStatusCreating, young)
			r := c.region(home)
			r.onDescribe = apiLatency
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.ErrorContains(t, err, "remove EKS cluster cpo-ci-1-1-1")
			assert.Equal(t, []string{"DeleteCluster cpo-ci-1-1-1"}, c.removals())
		})
	})
	t.Run("a delete that does not end", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := oneCluster(ekstypes.ClusterStatusDeleting, old)
			r := c.region(home)
			r.onDescribe = apiLatency
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.ErrorContains(t, err, "wait for the delete of cluster cpo-ci-1-1-1")
			assert.Len(t, r.clusters, 1)
		})
	})
	t.Run("a cluster whose delete fails is waited for too", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := oneCluster(ekstypes.ClusterStatusDeleting, old)
			r := c.region(home)
			r.clusters[0].Status = ekstypes.ClusterStatusUpdating
			c.fail["DeleteCluster"] = &ekstypes.ResourceInUseException{}
			start := time.Now()
			r.onDescribe = func(string) {
				if time.Since(start) > 2*time.Minute {
					r.removeCluster(oneRun)
				}
			}
			r.interfaces = []ec2types.NetworkInterface{fakeInterface("eni-1", "available")}
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.ErrorContains(t, err, "1 steps failed: remove EKS cluster cpo-ci-1-1-1")
			assert.Greater(t, time.Since(start), 2*time.Minute)
			assert.Contains(t, c.calls, "DeleteNetworkInterface eni-1")
		})
	})
	t.Run("a cluster that is gone before its delete fails the sweep, which settles its interfaces", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := oneCluster(ekstypes.ClusterStatusActive, old)
			r := c.region(home)
			c.onCall = func(call string) {
				if call == "DeleteCluster cpo-ci-1-1-1" {
					r.removeCluster(oneRun)
				}
			}
			start := time.Now()
			r.interfaces = []ec2types.NetworkInterface{fakeInterface("eni-1", "in-use")}
			r.onDescribe = func(string) {
				if time.Since(start) > 40*time.Second {
					r.interfaces[0].Status = ec2types.NetworkInterfaceStatusAvailable
				}
			}
			r.groups = []ec2types.SecurityGroup{fakeGroup("sg-1", "eks-cluster-sg-cpo-ci-1-1-1-1", "")}
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.ErrorContains(t, err, "1 steps failed: remove EKS cluster cpo-ci-1-1-1")
			assert.Equal(t, 45*time.Second, time.Since(start))
			assert.Equal(t, []string{
				"DeleteCluster cpo-ci-1-1-1", "DeleteNetworkInterface eni-1", "DeleteSecurityGroup sg-1",
			}, c.removals())
		})
	})
	t.Run("a cluster of the run with another name", func(t *testing.T) {
		c := newCloud()
		c.region(home).clusters = []ekstypes.Cluster{
			fakeCluster("in-vpc", oneRun, young, ekstypes.ClusterStatusActive, vpc),
			fakeCluster("elsewhere", oneRun, young, ekstypes.ClusterStatusActive, "vpc-9"),
			fakeCluster("kept", "", young, ekstypes.ClusterStatusActive, vpc),
			fakeCluster("cpo-ci-elsewhere", oneRun, young, ekstypes.ClusterStatusActive, "vpc-9"),
		}
		_, err := sweepEKS(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteCluster in-vpc", "DeleteCluster cpo-ci-elsewhere"}, c.removals())
	})
	t.Run("a cluster whose run tag does not start with cpo-ci-", func(t *testing.T) {
		for _, run := range []string{"prod", "None", "cpo-ci-", ""} {
			c := newCloud()
			c.region(home).clusters = []ekstypes.Cluster{
				fakeCluster("cpo-ci-9", run, old, ekstypes.ClusterStatusActive, vpc),
			}
			_, err := sweepEKS(t, c, OlderThan(2, now))
			require.NoError(t, err, run)
			assert.Empty(t, c.removals(), run)
		}
	})
	t.Run("a cluster that is gone since the listing", func(t *testing.T) {
		c := oneCluster(ekstypes.ClusterStatusActive, old)
		c.fail["DescribeCluster"] = &ekstypes.ResourceNotFoundException{}
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Empty(t, c.removals())
	})
	t.Run("a read of a cluster that fails", func(t *testing.T) {
		c := oneCluster(ekstypes.ClusterStatusActive, old)
		c.fail["DescribeCluster"] = apiError("AccessDeniedException")
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.ErrorContains(t, err, "describe cluster cpo-ci-1-1-1")
		assert.Empty(t, c.removals())
	})
}

func TestSweepEKSSecurityGroups(t *testing.T) {
	t.Run("the security group of a cluster of the run with another name", func(t *testing.T) {
		groups := func() *cloud {
			c := newCloud()
			r := c.region(home)
			r.clusters = []ekstypes.Cluster{
				fakeCluster("other", oneRun, young, ekstypes.ClusterStatusActive, vpc),
				fakeCluster("live", "", young, ekstypes.ClusterStatusActive, vpc),
			}
			r.groups = []ec2types.SecurityGroup{
				fakeGroup("sg-7", "eks-cluster-sg-other-123", "other"),
				fakeGroup("sg-8", "eks-cluster-sg-live-456", "live"),
				fakeGroup("sg-9", "eks-cluster-sg-gone-789", "gone"),
				fakeGroup("sg-10", "default", ""),
			}
			return c
		}
		c := groups()
		_, err := sweepEKS(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteCluster other", "DeleteSecurityGroup sg-7"}, c.removals())

		c = groups()
		c.region(home).removeCluster("other")
		_, err = sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteSecurityGroup sg-7", "DeleteSecurityGroup sg-9"}, c.removals())
	})
	t.Run("the security group of a cluster that is gone", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.clusters = []ekstypes.Cluster{
			fakeCluster("cpo-ci-2-1-1", "cpo-ci-2-1-1", young, ekstypes.ClusterStatusActive, vpc),
		}
		r.groups = []ec2types.SecurityGroup{
			fakeGroup("sg-1", "eks-cluster-sg-cpo-ci-1-1-1-123456", ""),
			fakeGroup("sg-2", "eks-cluster-sg-cpo-ci-2-1-1-654321", ""),
		}
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteSecurityGroup sg-1"}, c.removals())
	})
	t.Run("a group in use fails a pass that waits", func(t *testing.T) {
		c := newCloud()
		c.region(home).groups = []ec2types.SecurityGroup{fakeGroup("sg-1", "eks-cluster-sg-cpo-ci-1-1-1-1", "")}
		c.fail["DeleteSecurityGroup"] = apiError("DependencyViolation")
		_, err := sweepEKS(t, c, OlderThan(2, now))
		assert.ErrorContains(t, err, "remove security group sg-1")
	})
	t.Run("a group that is gone", func(t *testing.T) {
		c := newCloud()
		c.region(home).groups = []ec2types.SecurityGroup{fakeGroup("sg-1", "eks-cluster-sg-cpo-ci-1-1-1-1", "")}
		c.fail["DeleteSecurityGroup"] = apiError("InvalidGroup.NotFound")
		_, err := sweepEKS(t, c, OlderThan(2, now))
		assert.NoError(t, err)
	})
}

func TestSweepEKSNetworkInterfaces(t *testing.T) {
	t.Run("interfaces while another run's cluster is up", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		r.interfaces = []ec2types.NetworkInterface{fakeInterface("eni-1", "available")}
		r.clusters = []ekstypes.Cluster{
			fakeCluster("cpo-ci-2-1-1", "cpo-ci-2-1-1", young, ekstypes.ClusterStatusActive, vpc),
		}
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Empty(t, c.removals())
	})
	t.Run("interfaces when no cluster is left", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		elsewhere := fakeInterface("eni-9", "available")
		elsewhere.VpcId = aws.String("vpc-9")
		r.interfaces = []ec2types.NetworkInterface{
			fakeInterface("eni-1", "available"), fakeInterface("eni-2", "in-use"), elsewhere,
		}
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteNetworkInterface eni-1"}, c.removals())
	})
	t.Run("the interfaces of a deleted cluster are waited for", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			r := c.region(home)
			r.addRun(oneRun, "i-1", "vol-1", old)
			r.interfaces = []ec2types.NetworkInterface{
				fakeInterface("eni-1", "in-use"), fakeInterface("eni-2", "in-use"),
			}
			start := time.Now()
			r.onDescribe = func(string) {
				if time.Since(start) > 40*time.Second {
					r.interfaces = []ec2types.NetworkInterface{fakeInterface("eni-1", "available")}
				}
			}
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.NoError(t, err)
			assert.Contains(t, c.calls, "DeleteNetworkInterface eni-1")
			assert.Equal(t, 45*time.Second, time.Since(start))
		})
	})
	t.Run("an interface that stays in use is left after five minutes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			r := c.region(home)
			r.addRun(oneRun, "i-1", "vol-1", old)
			r.interfaces = []ec2types.NetworkInterface{fakeInterface("eni-1", "in-use")}
			start := time.Now()
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.NoError(t, err)
			assert.NotContains(t, c.calls, "DeleteNetworkInterface eni-1")
			assert.Equal(t, 5*time.Minute, time.Since(start))
		})
	})
}

func TestSweepEKSVolumes(t *testing.T) {
	t.Run("a volume of the driver without the run tag", func(t *testing.T) {
		c := newCloud()
		volume := fakeVolume("vol-2", "", old, "available")
		volume.Tags = []ec2types.Tag{{Key: aws.String("ebs.csi.aws.com/cluster"), Value: aws.String("true")}}
		c.region(home).volumes = []ec2types.Volume{volume}
		_, err := sweepEKS(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Empty(t, c.removals())
	})
	t.Run("an old volume whose run tag names no run", func(t *testing.T) {
		c := newCloud()
		c.region(home).volumes = []ec2types.Volume{fakeVolume("vol-3", "prod", old, "available")}
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Empty(t, c.removals())
	})
	t.Run("an old volume and cluster with the run tag in upper case", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		volume := fakeVolume("vol-4", "", old, "available")
		volume.Tags = []ec2types.Tag{{Key: aws.String("CPO-CI-RUN"), Value: aws.String(oneRun)}}
		r.volumes = []ec2types.Volume{volume}
		cluster := fakeCluster(oneRun, "", old, ekstypes.ClusterStatusActive, vpc)
		cluster.Tags = map[string]string{"CPO-CI-RUN": oneRun}
		r.clusters = []ekstypes.Cluster{cluster}
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteCluster cpo-ci-1-1-1", "DeleteVolume vol-4"}, c.removals())
		assert.NotContains(t, strings.Join(c.calls, "\n"), "tag-key", "the tag-key filter of EC2 is case-sensitive")
	})
	t.Run("a volume in use is waited for", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			r := c.region(home)
			r.volumes = []ec2types.Volume{
				fakeVolume("vol-1", oneRun, young, "in-use"), fakeVolume("vol-2", oneRun, young, "creating"),
			}
			start := time.Now()
			r.onDescribe = func(string) {
				if time.Since(start) > 40*time.Second {
					r.volumes[0].State, r.volumes[1].State = "available", "available"
				}
			}
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.NoError(t, err)
			assert.Equal(t, []string{"DeleteVolume vol-1", "DeleteVolume vol-2"}, c.removals())
		})
	})
	t.Run("a volume that stays in use fails after five minutes for all volumes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			c.region(home).volumes = []ec2types.Volume{
				fakeVolume("vol-1", oneRun, young, "in-use"), fakeVolume("vol-2", oneRun, young, "in-use"),
			}
			start := time.Now()
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.ErrorContains(t, err, "2 steps failed: remove EBS volume vol-1")
			assert.Equal(t, 5*time.Minute, time.Since(start))
		})
	})
	t.Run("a volume that EC2 deletes or that is gone while the sweep waits", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			r := c.region(home)
			r.volumes = []ec2types.Volume{
				fakeVolume("vol-1", oneRun, young, "deleting"), fakeVolume("vol-2", oneRun, young, "in-use"),
			}
			reads := 0
			r.onDescribe = func(call string) {
				if call == "DescribeVolumes" {
					if reads++; reads > 1 {
						r.volumes = r.volumes[:1]
					}
				}
			}
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.NoError(t, err)
			assert.Empty(t, c.removals())
		})
	})
	t.Run("a read of a volume that fails while the sweep waits", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newCloud()
			c.region(home).volumes = []ec2types.Volume{fakeVolume("vol-1", oneRun, young, "in-use")}
			c.fail["DescribeVolumes eu-west-1 vol-1"] = apiError("InternalError")
			_, err := sweepEKS(t, c, ofRun(t, oneRun))
			require.ErrorContains(t, err, "wait for EBS volume vol-1")
			assert.Empty(t, c.removals())
		})
	})
}

func TestSweepEKSImages(t *testing.T) {
	images := func() *cloud {
		c := newCloud()
		c.region(home).images["cpo-sandbox-eks/camunda-operator"] = []ecrtypes.ImageDetail{
			{ImageTags: []string{oneRun, "latest"}, ImagePushedAt: aws.Time(old)},
			{ImageTags: []string{"cpo-ci-2"}, ImagePushedAt: aws.Time(young)},
			{ImagePushedAt: aws.Time(old)},
		}
		return c
	}
	t.Run("by age", func(t *testing.T) {
		c := images()
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Equal(t, []string{"BatchDeleteImage cpo-sandbox-eks/camunda-operator cpo-ci-1-1-1"}, c.removals())
	})
	t.Run("an image that ECR does not delete", func(t *testing.T) {
		c := images()
		c.region(home).imageFailures = []ecrtypes.ImageFailure{{
			ImageId:       &ecrtypes.ImageIdentifier{ImageTag: aws.String(oneRun)},
			FailureCode:   ecrtypes.ImageFailureCodeImageReferencedByManifestList,
			FailureReason: aws.String("a reason"),
		}}
		_, err := sweepEKS(t, c, OlderThan(2, now))
		assert.ErrorContains(
			t,
			err,
			"remove image of cpo-sandbox-eks/camunda-operator: cpo-ci-1-1-1: ImageReferencedByManifestList a reason",
		)
	})
	t.Run("more images than one call takes", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		for i := range 101 {
			r.images["cpo-sandbox-eks/aws"] = append(r.images["cpo-sandbox-eks/aws"], ecrtypes.ImageDetail{
				ImageTags: []string{"cpo-ci-" + strings.Repeat("1", i+1)}, ImagePushedAt: aws.Time(old),
			})
		}
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Len(t, c.removals(), 2)
	})
	t.Run("a listing that fails leaves the next repository", func(t *testing.T) {
		c := images()
		c.region(home).images["cpo-sandbox-eks/aws"] = []ecrtypes.ImageDetail{
			{ImageTags: []string{oneRun}, ImagePushedAt: aws.Time(old)},
		}
		c.fail["DescribeImages cpo-sandbox-eks/camunda-operator"] = apiError("ServerException")
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.ErrorContains(t, err, "1 steps failed: sweep images")
		assert.Equal(t, []string{"BatchDeleteImage cpo-sandbox-eks/aws cpo-ci-1-1-1"}, c.removals())
	})
}

func TestSweepEKSLogGroups(t *testing.T) {
	c := newCloud()
	c.region(home).logs = []logstypes.LogGroup{
		logGroup("/aws/eks/cpo-ci-1-1-1/cluster", old), logGroup("/aws/eks/cpo-ci-2/cluster", young),
		logGroup("/aws/eks/prod/cluster", old),
		{LogGroupName: aws.String("/aws/eks/cpo-ci-3/cluster")},
	}
	_, err := sweepEKS(t, c, OlderThan(2, now))
	require.NoError(t, err)
	assert.Equal(t, []string{"DeleteLogGroup /aws/eks/cpo-ci-1-1-1/cluster"}, c.removals())
	assert.Contains(t, c.calls, "DescribeLogGroups /aws/eks/cpo-ci-")
}

func TestSweepEKSKeepsTheSchedulesOfALiveRun(t *testing.T) {
	schedules := func() *cloud {
		c := newCloud()
		r := c.region(home)
		for _, name := range []string{
			"cpo-ci-1-terminate-nodes", "cpo-ci-2-delete-cluster", "cpo-ci-3-delete-cluster",
		} {
			r.schedules = append(r.schedules, schedulertypes.ScheduleSummary{
				Name: aws.String(name), CreationDate: aws.Time(old),
			})
		}
		r.instances = []ec2types.Instance{fakeInstance("i-1", "cpo-ci-1", young, "running")}
		r.clusters = []ekstypes.Cluster{fakeCluster("cpo-ci-2", "cpo-ci-2", young, ekstypes.ClusterStatusActive, vpc)}
		return c
	}
	t.Run("a run with a node and a run with a cluster", func(t *testing.T) {
		c := schedules()
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteSchedule cpo-sandbox-eks cpo-ci-3-delete-cluster"}, c.removals())
		assert.Contains(t, c.calls, "ListSchedules cpo-sandbox-eks cpo-ci-")
	})
	t.Run("a listing of the nodes or of the clusters that fails", func(t *testing.T) {
		for _, call := range []string{"ListClusters", "DescribeInstances"} {
			c := schedules()
			c.fail[call] = apiError("InternalError")
			_, err := sweepEKS(t, c, OlderThan(2, now))
			require.Error(t, err, call)
			assert.Empty(t, c.removals(), call)
		}
	})
}

func TestAFailedListingFailsTheEKSSweepAndTheRestGoesOn(t *testing.T) {
	for call, part := range map[string]string{
		"DescribeInstances": "EC2 instances", "ListClusters": "EKS clusters", "DescribeVolumes": "EBS volumes",
		"DescribeNetworkInterfaces": "network", "DescribeSecurityGroups": "network", "DescribeImages": "images",
		"DescribeLogGroups": "log groups", "ListSchedules": "schedules",
	} {
		c := newCloud()
		r := c.region(home)
		r.addRun(oneRun, "i-1", "vol-1", old)
		r.logs = []logstypes.LogGroup{logGroup("/aws/eks/cpo-ci-1-1-1/cluster", old)}
		// A gone code on a listing is not a resource that is gone.
		c.fail[call] = apiError("ResourceNotFoundException")
		_, err := sweepEKS(t, c, OlderThan(2, now))
		require.ErrorContains(t, err, "sweep "+part, call)
		removals := strings.Join(c.removals(), "\n")
		if call != "DescribeLogGroups" {
			assert.Contains(t, removals, "DeleteLogGroup", call)
		}
		if call != "DescribeVolumes" {
			assert.Contains(t, removals, "DeleteVolume", call)
		}
		if !slices.Contains([]string{"DescribeInstances", "ListClusters", "ListSchedules"}, call) {
			assert.Contains(t, removals, "DeleteCluster", call)
			assert.Contains(t, removals, "DeleteSchedule", call)
		}
	}
}
