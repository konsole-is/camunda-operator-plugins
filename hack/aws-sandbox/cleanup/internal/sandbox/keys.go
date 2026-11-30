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
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	taggingtypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"
)

// describeWorkers is how many keys are read at once. At a few milliseconds
// for each read, it stays far below the 2,000 DescribeKey calls per second
// that KMS allows an account in a region.
const describeWorkers = 10

// runKey is a KMS key with a run tag.
type runKey struct {
	id, run string
}

// keyState is the answer of DescribeKey for one key.
type keyState struct {
	runKey
	metadata *kmstypes.KeyMetadata
	err      error
}

// deleting reports whether KMS already deletes the key. A primary key waits in
// PendingReplicaDeletion until its replicas are gone.
func (s keyState) deleting() bool {
	return s.metadata.KeyState == kmstypes.KeyStatePendingDeletion ||
		s.metadata.KeyState == kmstypes.KeyStatePendingReplicaDeletion
}

func (p *Pass) keys(ctx context.Context, sel Selection) {
	for _, region := range []string{p.Env.Region, p.Env.ReplicaRegion} {
		if region != "" {
			p.keysIn(ctx, sel, region)
		}
	}
}

func (p *Pass) keysIn(ctx context.Context, sel Selection, region string) {
	clients := p.Clients.In(region)
	tagged, err := listTaggedKeys(ctx, clients.Tagging)
	if !p.listed("KMS keys", "KMS keys with tags in "+region, len(tagged), err) {
		return
	}

	// KMS keeps the keys of older runs for days, so a sweep of one run reads
	// only its own.
	keys := describeKeys(ctx, clients.KMS, runKeys(tagged, func(run string) bool {
		return hasRun(run) && (sel.run == "" || run == sel.run)
	}))
	for _, key := range keys {
		// The tagging index can still list a key that KMS deleted.
		if !p.step("describe key "+key.id, key.err) || key.deleting() {
			continue
		}
		if created := aws.ToTime(key.metadata.CreationDate); sel.matches(key.run, created) {
			p.remove("KMS key in "+region, key.id, sel.age(key.run, created), func() error {
				return deleteKey(ctx, clients.KMS, key.id)
			})
		}
	}
}

// listTaggedKeys returns each KMS key of a region that has a tag, from the tag
// index of the Resource Groups Tagging API. A key of a run carries its run tag
// from its create, and no role of a run can remove it.
func listTaggedKeys(ctx context.Context, client Tagging) ([]taggingtypes.ResourceTagMapping, error) {
	return collect(
		ctx,
		resourcegroupstaggingapi.NewGetResourcesPaginator(client, &resourcegroupstaggingapi.GetResourcesInput{
			ResourceTypeFilters: []string{"kms:key"},
			ResourcesPerPage:    aws.Int32(100),
		}),
		func(o *resourcegroupstaggingapi.GetResourcesOutput) []taggingtypes.ResourceTagMapping {
			return o.ResourceTagMappingList
		},
	)
}

// runKeys returns the keys whose run tag value passes keep.
func runKeys(tagged []taggingtypes.ResourceTagMapping, keep func(run string) bool) []runKey {
	var keys []runKey
	for _, mapping := range tagged {
		if run := runTag(mapping.Tags, taggingTag); keep(run) {
			arn := aws.ToString(mapping.ResourceARN)
			keys = append(keys, runKey{id: arn[strings.LastIndex(arn, "/")+1:], run: run})
		}
	}
	return keys
}

// describeKeys reads the keys, some at once, and returns them in their order.
func describeKeys(ctx context.Context, client KMS, keys []runKey) []keyState {
	states := make([]keyState, len(keys))
	slots := make(chan struct{}, describeWorkers)
	var group sync.WaitGroup
	for i, key := range keys {
		slots <- struct{}{}
		group.Go(func() {
			defer func() { <-slots }()
			states[i].runKey = key
			out, err := client.DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: aws.String(key.id)})
			if err != nil {
				states[i].err = err
				return
			}
			states[i].metadata = out.KeyMetadata
		})
	}
	group.Wait()
	return states
}

func deleteKey(ctx context.Context, client KMS, id string) error {
	aliases, err := listAliases(ctx, client, aws.String(id))
	if err != nil {
		return err
	}
	for _, alias := range aliases {
		_, err := client.DeleteAlias(ctx, &kms.DeleteAliasInput{AliasName: aws.String(alias)})
		if ignoreGone(err) != nil {
			return err
		}
	}
	_, err = client.ScheduleKeyDeletion(ctx, &kms.ScheduleKeyDeletionInput{
		KeyId:               aws.String(id),
		PendingWindowInDays: aws.Int32(7),
	})
	return err
}

// listAliases returns the names of the aliases of a key, or of the region for
// a nil key.
func listAliases(ctx context.Context, client KMS, key *string) ([]string, error) {
	return collect(
		ctx,
		kms.NewListAliasesPaginator(client, &kms.ListAliasesInput{KeyId: key}),
		func(o *kms.ListAliasesOutput) []string {
			return namesOf(o.Aliases, func(a kmstypes.AliasListEntry) *string { return a.AliasName })
		},
	)
}
