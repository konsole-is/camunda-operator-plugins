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
	"github.com/aws/aws-sdk-go-v2/service/scheduler"
	schedulertypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"

	"github.com/konsole-is/camunda-operator-plugins/pkg/awskit"
)

const (
	// settleTime is the time in which EBS detaches the volumes of a terminated
	// node, and EKS removes the network interfaces of a deleted cluster.
	settleTime = 5 * time.Minute
	settlePoll = 15 * time.Second

	nodeWait    = 10 * time.Minute
	clusterWait = 20 * time.Minute

	// maxImages is the most images of one BatchDeleteImage call.
	maxImages = 100

	logGroupRoot = "/aws/eks/"
)

// SweepEKS removes what EKS runs of sel left: EC2 instances, EKS clusters, EBS
// volumes, images, log groups, and schedules, and the network interfaces and
// cluster security groups that a deleted cluster left in the VPC. It deletes a
// cluster only when its run tag names a run and the cluster has a cpo-ci-*
// name or runs in the VPC of the runs.
func (p *Pass) SweepEKS(ctx context.Context, sel Selection) {
	clients := p.Clients.In(p.Env.Region)

	// The nodes first, so that no volume stays in use and no pod writes again.
	p.instances(ctx, clients.EC2, sel)
	deleted := p.clusters(ctx, clients.EKS, sel)
	p.volumes(ctx, clients.EC2, sel)
	p.network(ctx, clients, sel, deleted)
	p.images(ctx, clients.ECR, sel)
	p.logGroups(ctx, clients.Logs, sel)
	// The schedules last: they delete the cluster and the node of a run whose
	// cleanup did not finish.
	p.schedules(ctx, clients, sel)
}

func (p *Pass) instances(ctx context.Context, client EC2, sel Selection) {
	instances, err := liveInstances(ctx, client, p.Env.VPC)
	if !p.listed("EC2 instances", "EC2 instances in the VPC", len(instances), err) {
		return
	}

	var ids []string
	for _, instance := range instances {
		run, launched := runTag(instance.Tags, ec2Tag), aws.ToTime(instance.LaunchTime)
		if sel.matchesEKS(run, launched) {
			id := aws.ToString(instance.InstanceId)
			p.Log("remove EC2 instance " + id + ": " + sel.age(run, launched))
			p.removed++
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}

	// EC2 terminates none of the instances when it does not find one of them.
	if _, err := client.TerminateInstances(ctx, &ec2.TerminateInstancesInput{InstanceIds: ids}); err != nil {
		p.fail("terminate "+strings.Join(ids, " "), err)
		return
	}
	if p.Wait {
		err := ec2.NewInstanceTerminatedWaiter(client, func(o *ec2.InstanceTerminatedWaiterOptions) {
			o.MaxDelay = o.MinDelay
		}).Wait(ctx, &ec2.DescribeInstancesInput{InstanceIds: ids}, nodeWait)
		p.step("wait for the end of "+strings.Join(ids, " "), err)
	}
}

// liveInstances returns the instances of the VPC that are not terminated. The
// tag-key filter of EC2 is case-sensitive, and runTag is not, so the listing
// has no tag filter.
func liveInstances(ctx context.Context, client EC2, vpc string) ([]ec2types.Instance, error) {
	return listInstances(ctx, client, ec2types.Filter{
		Name:   aws.String("vpc-id"),
		Values: []string{vpc},
	}, ec2types.Filter{
		Name:   aws.String("instance-state-name"),
		Values: []string{"pending", "running", "shutting-down", "stopping", "stopped"},
	})
}

func listInstances(ctx context.Context, client EC2, filters ...ec2types.Filter) ([]ec2types.Instance, error) {
	return collect(
		ctx,
		ec2.NewDescribeInstancesPaginator(client, &ec2.DescribeInstancesInput{Filters: filters}),
		func(o *ec2.DescribeInstancesOutput) []ec2types.Instance {
			var instances []ec2types.Instance
			for _, reservation := range o.Reservations {
				instances = append(instances, reservation.Instances...)
			}
			return instances
		},
	)
}

// clusters removes the clusters of sel and returns their names. A pass that
// waits also waits for a cluster whose delete failed.
func (p *Pass) clusters(ctx context.Context, client EKS, sel Selection) []string {
	names, err := listClusters(ctx, client)
	if !p.listed("EKS clusters", "EKS clusters", len(names), err) {
		return nil
	}

	var deleted []string
	for _, name := range names {
		out, err := client.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(name)})
		if !p.step("describe cluster "+name, err) {
			continue
		}
		run, created := runTagOfMap(out.Cluster.Tags), aws.ToTime(out.Cluster.CreatedAt)
		if !p.mayDelete(out.Cluster) || !sel.matchesEKS(run, created) {
			continue
		}

		switch status := out.Cluster.Status; {
		case status == ekstypes.ClusterStatusDeleting:
			deleted = append(deleted, name)
			continue
		// A cluster in CREATING cannot be deleted yet.
		case status == ekstypes.ClusterStatusCreating && !p.Wait:
			continue
		case status == ekstypes.ClusterStatusCreating:
			// The delete tells if the cluster cannot be deleted.
			_ = eks.NewClusterActiveWaiter(client, func(o *eks.ClusterActiveWaiterOptions) {
				o.MaxDelay = o.MinDelay
			}).Wait(ctx, &eks.DescribeClusterInput{Name: aws.String(name)}, clusterWait)
		}
		p.remove("EKS cluster", name, sel.age(run, created), func() error {
			_, err := client.DeleteCluster(ctx, &eks.DeleteClusterInput{Name: aws.String(name)})
			// A pass that waits reports that something else deleted the cluster.
			if p.Wait && gone(err) {
				return fmt.Errorf("the cluster is gone since the listing: %s", awskit.ErrorCode(err))
			}
			return err
		})
		deleted = append(deleted, name)
	}

	if p.Wait {
		for _, name := range deleted {
			err := eks.NewClusterDeletedWaiter(client, func(o *eks.ClusterDeletedWaiterOptions) {
				o.MaxDelay = o.MinDelay
			}).Wait(ctx, &eks.DescribeClusterInput{Name: aws.String(name)}, clusterWait)
			p.step("wait for the delete of cluster "+name, err)
		}
	}
	return deleted
}

func listClusters(ctx context.Context, client EKS) ([]string, error) {
	return collect(
		ctx,
		eks.NewListClustersPaginator(client, &eks.ListClustersInput{}),
		func(o *eks.ListClustersOutput) []string { return o.Clusters },
	)
}

func (p *Pass) mayDelete(cluster *ekstypes.Cluster) bool {
	return strings.HasPrefix(aws.ToString(cluster.Name), rules.RunPrefix) ||
		cluster.ResourcesVpcConfig != nil && aws.ToString(cluster.ResourcesVpcConfig.VpcId) == p.Env.VPC
}

// volumes removes the volumes of sel by their run tag: the role of the EBS CSI
// driver creates no volume without it.
func (p *Pass) volumes(ctx context.Context, client EC2, sel Selection) {
	volumes, err := listVolumes(ctx, client)
	if !p.listed("EBS volumes", "EBS volumes", len(volumes), err) {
		return
	}

	deadline := time.Now().Add(settleTime)
	for _, volume := range volumes {
		id, run, created := aws.ToString(volume.VolumeId), runTag(volume.Tags, ec2Tag), aws.ToTime(volume.CreateTime)
		if !sel.matchesEKS(run, created) {
			continue
		}
		state := volume.State
		if p.Wait {
			state, err = settledVolume(ctx, client, volume, deadline)
			if !p.step("wait for EBS volume "+id, err) {
				continue
			}
		}
		if state == ec2types.VolumeStateDeleting || !p.Wait && state != ec2types.VolumeStateAvailable {
			continue
		}
		p.remove("EBS volume", id, sel.age(run, created), func() error {
			_, err := client.DeleteVolume(ctx, &ec2.DeleteVolumeInput{VolumeId: aws.String(id)})
			return err
		})
	}
}

func listVolumes(ctx context.Context, client EC2) ([]ec2types.Volume, error) {
	return collect(
		ctx,
		ec2.NewDescribeVolumesPaginator(client, &ec2.DescribeVolumesInput{}),
		func(o *ec2.DescribeVolumesOutput) []ec2types.Volume { return o.Volumes },
	)
}

// settledVolume returns the state of the volume when it is no longer in use or
// in its create, or at the deadline.
func settledVolume(
	ctx context.Context,
	client EC2,
	volume ec2types.Volume,
	deadline time.Time,
) (ec2types.VolumeState, error) {
	state := volume.State
	for state == ec2types.VolumeStateInUse || state == ec2types.VolumeStateCreating {
		if !time.Now().Before(deadline) {
			break
		}
		if err := sleep(ctx, settlePoll); err != nil {
			return "", err
		}
		out, err := client.DescribeVolumes(ctx, &ec2.DescribeVolumesInput{VolumeIds: []string{*volume.VolumeId}})
		if err != nil {
			return "", err
		}
		if len(out.Volumes) == 0 {
			return ec2types.VolumeStateDeleting, nil
		}
		state = out.Volumes[0].State
	}
	return state, nil
}

// network removes the network interfaces and the cluster security groups that
// the deleted clusters of the region left in the VPC. The VPC holds only runs.
func (p *Pass) network(ctx context.Context, clients Regional, sel Selection, deleted []string) {
	clusters, err := listClusters(ctx, clients.EKS)
	if err != nil {
		p.fail("sweep network", err)
		return
	}

	// An available interface is a leftover once no cluster runs.
	if len(clusters) == 0 {
		for _, networkInterface := range p.settledInterfaces(ctx, clients.EC2, len(deleted) > 0) {
			if networkInterface.Status != ec2types.NetworkInterfaceStatusAvailable {
				continue
			}
			id := aws.ToString(networkInterface.NetworkInterfaceId)
			p.remove("network interface", id, "available, and no cluster runs", func() error {
				_, err := clients.EC2.DeleteNetworkInterface(
					ctx,
					&ec2.DeleteNetworkInterfaceInput{NetworkInterfaceId: aws.String(id)},
				)
				return err
			})
		}
	}

	groups, err := listGroups(ctx, clients.EC2, p.Env.VPC)
	if !p.listed("network", "EKS cluster security groups in the VPC", len(groups), err) {
		return
	}
	for _, group := range groups {
		cluster := groupCluster(group)
		// A cluster of a run can have another name than the run.
		if slices.Contains(clusters, cluster) ||
			sel.run != "" && cluster != sel.run && !slices.Contains(deleted, cluster) {
			continue
		}
		id := aws.ToString(group.GroupId)
		p.remove("security group", id, "its cluster "+cluster+" is gone", func() error {
			_, err := clients.EC2.DeleteSecurityGroup(ctx, &ec2.DeleteSecurityGroupInput{GroupId: aws.String(id)})
			return err
		})
	}
}

// settledInterfaces lists the interfaces of the VPC. After the delete of a
// cluster, a pass that waits gives EKS time to remove its interfaces.
func (p *Pass) settledInterfaces(ctx context.Context, client EC2, settle bool) []ec2types.NetworkInterface {
	deadline := time.Now().Add(settleTime)
	for {
		interfaces, err := listInterfaces(ctx, client, p.Env.VPC)
		if !p.listed("network", "network interfaces in the VPC", len(interfaces), err) {
			return nil
		}
		inUse := slices.ContainsFunc(interfaces, func(i ec2types.NetworkInterface) bool {
			return i.Status != ec2types.NetworkInterfaceStatusAvailable
		})
		if !p.Wait || !settle || !inUse || !time.Now().Before(deadline) {
			return interfaces
		}
		if err := sleep(ctx, settlePoll); err != nil {
			p.fail("wait for the network interfaces", err)
			return nil
		}
	}
}

func listInterfaces(ctx context.Context, client EC2, vpc string) ([]ec2types.NetworkInterface, error) {
	return collect(
		ctx,
		ec2.NewDescribeNetworkInterfacesPaginator(client, &ec2.DescribeNetworkInterfacesInput{
			Filters: []ec2types.Filter{{Name: aws.String("vpc-id"), Values: []string{vpc}}},
		}),
		func(o *ec2.DescribeNetworkInterfacesOutput) []ec2types.NetworkInterface { return o.NetworkInterfaces },
	)
}

// listGroups returns the cluster security groups of EKS in the VPC.
func listGroups(ctx context.Context, client EC2, vpc string) ([]ec2types.SecurityGroup, error) {
	return collect(
		ctx,
		ec2.NewDescribeSecurityGroupsPaginator(client, &ec2.DescribeSecurityGroupsInput{Filters: []ec2types.Filter{
			{Name: aws.String("vpc-id"), Values: []string{vpc}},
			{Name: aws.String("group-name"), Values: []string{groupPrefix + "*"}},
		}}),
		func(o *ec2.DescribeSecurityGroupsOutput) []ec2types.SecurityGroup { return o.SecurityGroups },
	)
}

func (p *Pass) images(ctx context.Context, client ECR, sel Selection) {
	for _, repository := range p.Env.Repositories {
		images, err := listImages(ctx, client, repository)
		if !p.listed("images", "images of "+repository, len(images), err) {
			continue
		}

		var ids []ecrtypes.ImageIdentifier
		for _, image := range images {
			for _, tag := range image.ImageTags {
				if pushed := aws.ToTime(image.ImagePushedAt); sel.matchesEKS(tag, pushed) {
					p.Log("remove image " + repository + ":" + tag + ": " + sel.age(tag, pushed))
					p.removed++
					ids = append(ids, ecrtypes.ImageIdentifier{ImageTag: aws.String(tag)})
				}
			}
		}
		for batch := range slices.Chunk(ids, maxImages) {
			out, err := client.BatchDeleteImage(ctx, &ecr.BatchDeleteImageInput{
				RepositoryName: aws.String(repository),
				ImageIds:       batch,
			})
			if err != nil {
				p.fail("remove images of "+repository, err)
				continue
			}
			for _, failure := range out.Failures {
				p.fail("remove image of "+repository, imageError(failure))
			}
		}
	}
}

func listImages(ctx context.Context, client ECR, repository string) ([]ecrtypes.ImageDetail, error) {
	return collect(
		ctx,
		ecr.NewDescribeImagesPaginator(client, &ecr.DescribeImagesInput{RepositoryName: aws.String(repository)}),
		func(o *ecr.DescribeImagesOutput) []ecrtypes.ImageDetail { return o.ImageDetails },
	)
}

func imageError(failure ecrtypes.ImageFailure) error {
	var tag string
	if failure.ImageId != nil {
		tag = aws.ToString(failure.ImageId.ImageTag)
	}
	return fmt.Errorf("%s: %s %s", tag, failure.FailureCode, aws.ToString(failure.FailureReason))
}

// logGroups removes the control plane log groups, /aws/eks/<cluster>/cluster.
// A run turns no logs on, so a group here comes from a change by hand.
func (p *Pass) logGroups(ctx context.Context, client Logs, sel Selection) {
	groups, err := listLogGroups(ctx, client, logGroupRoot+rules.RunPrefix)
	if !p.listed("log groups", "EKS log groups", len(groups), err) {
		return
	}

	for _, group := range groups {
		name := aws.ToString(group.LogGroupName)
		var created time.Time
		if group.CreationTime != nil {
			created = time.UnixMilli(*group.CreationTime)
		}
		run, _, _ := strings.Cut(strings.TrimPrefix(name, logGroupRoot), "/")
		if sel.matchesEKS(run, created) {
			p.remove("log group", name, sel.age(run, created), func() error {
				_, err := client.DeleteLogGroup(
					ctx,
					&cloudwatchlogs.DeleteLogGroupInput{LogGroupName: aws.String(name)},
				)
				return err
			})
		}
	}
}

func listLogGroups(ctx context.Context, client Logs, prefix string) ([]logstypes.LogGroup, error) {
	return collect(
		ctx,
		cloudwatchlogs.NewDescribeLogGroupsPaginator(client, &cloudwatchlogs.DescribeLogGroupsInput{
			LogGroupNamePrefix: aws.String(prefix),
		}),
		func(o *cloudwatchlogs.DescribeLogGroupsOutput) []logstypes.LogGroup { return o.LogGroups },
	)
}

// schedules removes the schedules of sel whose run has no cluster and no node.
func (p *Pass) schedules(ctx context.Context, clients Regional, sel Selection) {
	clusters, err := listClusters(ctx, clients.EKS)
	if err != nil {
		p.fail("sweep schedules", err)
		return
	}
	instances, err := liveInstances(ctx, clients.EC2, p.Env.VPC)
	if err != nil {
		p.fail("sweep schedules", err)
		return
	}
	live := clusters
	for _, instance := range instances {
		live = append(live, runTag(instance.Tags, ec2Tag))
	}

	schedules, err := listSchedules(ctx, clients.Scheduler, p.Env.ScheduleGroup, rules.RunPrefix)
	if !p.listed("schedules", "schedules of runs", len(schedules), err) {
		return
	}
	for _, schedule := range schedules {
		name, created := aws.ToString(schedule.Name), aws.ToTime(schedule.CreationDate)
		run := scheduleOwner(name)
		if slices.Contains(live, run) || !sel.matchesEKS(run, created) {
			continue
		}
		p.remove("schedule", name, sel.age(run, created)+", no cluster", func() error {
			_, err := clients.Scheduler.DeleteSchedule(ctx, &scheduler.DeleteScheduleInput{
				GroupName: aws.String(p.Env.ScheduleGroup),
				Name:      aws.String(name),
			})
			return err
		})
	}
}

func listSchedules(
	ctx context.Context,
	client Scheduler,
	group, prefix string,
) ([]schedulertypes.ScheduleSummary, error) {
	return collect(
		ctx,
		scheduler.NewListSchedulesPaginator(client, &scheduler.ListSchedulesInput{
			GroupName:  aws.String(group),
			NamePrefix: aws.String(prefix),
		}),
		func(o *scheduler.ListSchedulesOutput) []schedulertypes.ScheduleSummary { return o.Schedules },
	)
}
