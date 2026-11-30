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
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	taggingtypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	groupPrefix      = "eks-cluster-sg-"
	clusterNameTag   = "aws:eks:cluster-name"
	deleteClusterEnd = "-delete-cluster"
	terminateEnd     = "-terminate-nodes"
)

// ruleSet is sweep-rules.json.
type ruleSet struct {
	TagKey         string   `json:"tag_key"`
	RunPrefix      string   `json:"run_prefix"`
	IgnoredValues  []string `json:"ignored_values"`
	OlderThanHours struct {
		Sweep    uint16 `json:"sweep"`
		EKSSweep uint16 `json:"eks_sweep"`
	} `json:"older_than_hours"`
	TrustedServices        []string `json:"trusted_services"`
	UntrustedProviderHosts []string `json:"untrusted_provider_hosts"`
}

//go:embed sweep-rules.json
var rulesFile []byte

var rules = mustLoadRules(rulesFile)

// runID is the form of a run ID. issuer.sh, plugin-role.sh, eks-cluster.sh,
// and eks-teardown.sh check the same form.
var runID = regexp.MustCompile("^" + regexp.QuoteMeta(rules.RunPrefix) + "[a-z0-9-]{1,40}$")

func mustLoadRules(data []byte) ruleSet {
	r, err := loadRules(data)
	if err != nil {
		panic(err)
	}
	return r
}

func loadRules(data []byte) (ruleSet, error) {
	var r ruleSet
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&r); err != nil {
		return ruleSet{}, fmt.Errorf("reading sweep-rules.json: %w", err)
	}

	// An empty rule matches each resource or trusts each principal.
	var missing []string
	for name, empty := range map[string]bool{
		"tag_key":                    r.TagKey == "",
		"run_prefix":                 r.RunPrefix == "",
		"ignored_values":             len(r.IgnoredValues) == 0,
		"older_than_hours.sweep":     r.OlderThanHours.Sweep == 0,
		"older_than_hours.eks_sweep": r.OlderThanHours.EKSSweep == 0,
		"trusted_services":           len(r.TrustedServices) == 0,
		"untrusted_provider_hosts":   len(r.UntrustedProviderHosts) == 0,
	} {
		if empty {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return ruleSet{}, fmt.Errorf("sweep-rules.json has no value for %s", strings.Join(missing, ", "))
	}
	return r, nil
}

// Selection is what a sweep removes: the resources of one run at any age, or
// those of any run that are older than an age. The zero Selection selects
// nothing.
type Selection struct {
	run         string
	now, cutoff time.Time
}

// OfRun selects the resources of one run. It refuses a run ID that does not
// match cpo-ci-[a-z0-9-]{1,40}.
func OfRun(run string, now time.Time) (Selection, error) {
	if !runID.MatchString(run) {
		return Selection{}, fmt.Errorf("the run ID must match %s[a-z0-9-]{1,40}: %q", rules.RunPrefix, run)
	}
	return Selection{run: run, now: now}, nil
}

// OlderThan selects the resources of any run that are older than hours.
func OlderThan(hours uint16, now time.Time) Selection {
	return Selection{now: now, cutoff: now.Add(-time.Duration(hours) * time.Hour)}
}

// matches reports whether the selection holds a resource with the run tag
// value.
func (s Selection) matches(value string, created time.Time) bool {
	if !hasRun(value) {
		return false
	}
	if s.run != "" {
		return value == s.run
	}
	return s.older(created)
}

// matchesEKS is matches for the EKS kinds. They are listed in the whole VPC or
// region, so the value must name a run.
func (s Selection) matchesEKS(value string, created time.Time) bool {
	return namesRun(value) && s.matches(value, created)
}

// older reports whether the selection is by age and created is old enough. A
// resource without a creation date is never old.
func (s Selection) older(created time.Time) bool {
	return s.run == "" && !created.IsZero() && created.Before(s.cutoff)
}

// age says in the log of a sweep why a resource goes. run is empty for a
// resource without a run tag.
func (s Selection) age(run string, created time.Time) string {
	text := fmt.Sprintf("%.1f h old", s.now.Sub(created).Hours())
	if run == "" {
		return text
	}
	return "run " + run + ", " + text
}

func hasRun(value string) bool {
	return value != "" && !slices.Contains(rules.IgnoredValues, value)
}

func namesRun(value string) bool {
	return strings.HasPrefix(value, rules.RunPrefix) && value != rules.RunPrefix
}

// runTag returns the value of the first run tag, in any case of its key: a
// run can write the key in any case. It returns "" without one.
func runTag[T any](tags []T, pair func(T) (key, value string)) string {
	for _, tag := range tags {
		if key, value := pair(tag); strings.EqualFold(key, rules.TagKey) {
			return value
		}
	}
	return ""
}

// runTagOfMap is runTag for tags as a map. The exact key comes first.
func runTagOfMap(tags map[string]string) string {
	if value, ok := tags[rules.TagKey]; ok {
		return value
	}
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		if strings.EqualFold(key, rules.TagKey) {
			return tags[key]
		}
	}
	return ""
}

func iamTag(t iamtypes.Tag) (string, string) {
	return aws.ToString(t.Key), aws.ToString(t.Value)
}

func ec2Tag(t ec2types.Tag) (string, string) {
	return aws.ToString(t.Key), aws.ToString(t.Value)
}

func s3Tag(t s3types.Tag) (string, string) {
	return aws.ToString(t.Key), aws.ToString(t.Value)
}

func taggingTag(t taggingtypes.Tag) (string, string) {
	return aws.ToString(t.Key), aws.ToString(t.Value)
}

// scheduleOwner returns the run of a schedule <run>-delete-cluster or
// <run>-terminate-nodes.
func scheduleOwner(name string) string {
	if run, ok := strings.CutSuffix(name, deleteClusterEnd); ok {
		return run
	}
	return strings.TrimSuffix(name, terminateEnd)
}

// groupCluster returns the cluster of an EKS cluster security group, whose
// name is eks-cluster-sg-<cluster>-<number>.
func groupCluster(group ec2types.SecurityGroup) string {
	for _, tag := range group.Tags {
		if aws.ToString(tag.Key) == clusterNameTag {
			return aws.ToString(tag.Value)
		}
	}
	name := strings.TrimPrefix(aws.ToString(group.GroupName), groupPrefix)
	cluster, _, _ := strings.CutLast(name, "-")
	return cluster
}
