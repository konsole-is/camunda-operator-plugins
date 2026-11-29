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

// Package sandbox holds the rules of the AWS sandbox account: what a CI run
// leaves there, and what a sweep removes. The command cleanup runs it for CI,
// for a person, and as the function cpo-sandbox-sweep.
package sandbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/konsole-is/camunda-operator-plugins/pkg/awskit"
)

// shownFailures is the most failures that the error of a pass names.
const shownFailures = 10

// Env is where a sweep runs.
type Env struct {
	// Region is the region of the sandbox.
	Region string
	// ReplicaRegion holds the replicas of multi-Region keys. Empty sweeps the
	// keys of Region only.
	ReplicaRegion string
	// VPC is the VPC of the EKS runs.
	VPC string
	// Repositories are the ECR repositories of the images of EKS runs.
	Repositories []string
	// ScheduleGroup is the group of the schedules of EKS runs.
	ScheduleGroup string
}

// Pass is one pass of the sweeps. It goes on after a failure, and Done returns
// the failures. Log gets a line with a count for each listing, one for each
// removal with its reason, and one for each failure.
type Pass struct {
	Clients Clients
	Env     Env
	Log     func(line string)
	// Wait makes the pass wait for what is not ready yet: the end of a node or
	// of a cluster, a volume in use. Without it, such a resource goes in a
	// later pass, and is no failure.
	Wait bool

	removed  int
	failures []string
}

// Done logs the counts of the pass, and returns an error when a listing or a
// removal failed.
func (p *Pass) Done() error {
	p.Log(fmt.Sprintf("pass done: %d removals, %d failures", p.removed, len(p.failures)))
	if len(p.failures) == 0 {
		return nil
	}
	shown := p.failures[:min(shownFailures, len(p.failures))]
	return fmt.Errorf("%d steps failed: %s", len(p.failures), strings.Join(shown, "; "))
}

// listed logs the count of a listing, or records its failure and returns
// false. part is the part of the sweep that ends there.
func (p *Pass) listed(part, kind string, count int, err error) bool {
	if err != nil {
		p.fail("sweep "+part, err)
		return false
	}
	p.Log(fmt.Sprintf("listed %d %s", count, kind))
	return true
}

// remove logs and runs one removal, and reports whether the resource is on its
// way out.
func (p *Pass) remove(kind, name, reason string, call func() error) bool {
	p.Log("remove " + kind + " " + name + ": " + reason)
	p.removed++
	return p.step("remove "+kind+" "+name, call())
}

// step records the failure of one call, and reports whether it succeeded. A
// resource that another sweep deleted since the listing is no failure.
func (p *Pass) step(what string, err error) bool {
	switch {
	case err == nil || gone(err):
		return err == nil
	case !p.Wait && awskit.ErrorCode(err) == "DependencyViolation":
		p.Log("later pass: " + what + ": " + awskit.ErrorCode(err))
	default:
		p.fail(what, err)
	}
	return false
}

func (p *Pass) fail(what string, err error) {
	text := what + ": " + err.Error()
	p.failures = append(p.failures, text)
	p.Log("failed: " + text)
}

func gone(err error) bool {
	return awskit.IsNotFound(err) || slices.Contains(
		[]string{"InvalidGroup.NotFound", "InvalidNetworkInterfaceID.NotFound", "InvalidVolume.NotFound"},
		awskit.ErrorCode(err),
	)
}

func ignoreGone(err error) error {
	if gone(err) {
		return nil
	}
	return err
}

// pager is a paginator of the SDK with the output O and the options P.
type pager[O, P any] interface {
	HasMorePages() bool
	NextPage(ctx context.Context, opts ...func(*P)) (*O, error)
}

// collect returns the items of each page. A page that fails is an error, so a
// failed listing is never a short one.
func collect[T, O, P any](ctx context.Context, pages pager[O, P], items func(*O) []T) ([]T, error) {
	var all []T
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		all = append(all, items(page)...)
	}
	return all, nil
}

// sleep waits for d, and returns the error of ctx when ctx ends first.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
