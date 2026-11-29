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
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// now is the time of each test pass.
var now = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

// old and young are creation times on both sides of each age limit.
var (
	old   = now.Add(-7 * time.Hour)
	young = now.Add(-time.Hour)
)

// ofRun selects run, with the time of the tests.
func ofRun(t *testing.T, run string) Selection {
	t.Helper()
	sel, err := OfRun(run, now)
	require.NoError(t, err)
	return sel
}

func TestRules(t *testing.T) {
	assert.Equal(t, "cpo-ci-run", rules.TagKey)
	assert.Equal(t, "cpo-ci-", rules.RunPrefix)
	assert.ElementsMatch(t, []string{"", "None"}, rules.IgnoredValues)
	assert.EqualValues(t, 6, rules.OlderThanHours.Sweep)
	assert.EqualValues(t, 2, rules.OlderThanHours.EKSSweep)
	assert.Equal(t, []string{"pods.eks.amazonaws.com"}, rules.TrustedServices)
	assert.Equal(t, []string{"token.actions.githubusercontent.com"}, rules.UntrustedProviderHosts)
}

func TestLoadRulesRefusesAnUnknownField(t *testing.T) {
	_, err := loadRules([]byte(`{"tag_key": "cpo-ci-run", "run_prefx": "cpo-ci-"}`))
	assert.ErrorContains(t, err, "run_prefx")
}

func TestLoadRulesRefusesAMissingOrEmptyField(t *testing.T) {
	var fields map[string]any
	require.NoError(t, json.Unmarshal(rulesFile, &fields))
	require.Len(t, fields, 6)
	load := func(name string, value any) error {
		changed := maps.Clone(fields)
		changed[name] = value
		if value == nil {
			delete(changed, name)
		}
		data, err := json.Marshal(changed)
		require.NoError(t, err)
		_, err = loadRules(data)
		return err
	}
	require.NoError(t, load("run_prefix", "cpo-ci-"))

	for name := range fields {
		assert.ErrorContains(t, load(name, nil), name, "without the field")
	}
	for _, name := range []string{"tag_key", "run_prefix"} {
		assert.ErrorContains(t, load(name, ""), name)
	}
	for _, name := range []string{"ignored_values", "trusted_services", "untrusted_provider_hosts"} {
		assert.ErrorContains(t, load(name, []string{}), name)
	}
	for _, age := range []string{"sweep", "eks_sweep"} {
		for _, hours := range []any{0, -1, nil} {
			ages := map[string]any{"sweep": 6, "eks_sweep": 2}
			ages[age] = hours
			if hours == nil {
				delete(ages, age)
			}
			assert.ErrorContains(t, load("older_than_hours", ages), "older_than_hours."+age, hours)
		}
	}
}

func TestAnEmptyValueIsNoRunWithoutTheRules(t *testing.T) {
	saved := rules
	t.Cleanup(func() { rules = saved })
	rules.IgnoredValues = nil
	assert.False(t, hasRun(""))
	assert.False(t, OlderThan(6, now).matches("", old))
}

func TestOfRun(t *testing.T) {
	for _, run := range []string{"cpo-ci-1", "cpo-ci-46297346994-1-eks", "cpo-ci-" + strings.Repeat("a", 40)} {
		_, err := OfRun(run, now)
		assert.NoError(t, err, run)
	}
	for _, run := range []string{"", "BAD", "cpo-ci-", "cpo-ci-A", "x-cpo-ci-1", "cpo-ci-1\n", "cpo-ci-" + strings.Repeat("a", 40) + "0"} {
		_, err := OfRun(run, now)
		assert.ErrorContains(t, err, "cpo-ci-[a-z0-9-]{1,40}", run)
	}
}

func TestRunTag(t *testing.T) {
	assert.Equal(t, "cpo-ci-1", runTag([]iamtypes.Tag{
		{Key: aws.String("team"), Value: aws.String("a")},
		{Key: aws.String("CPO-CI-RUN"), Value: aws.String("cpo-ci-1")},
	}, iamTag))
	assert.Equal(t, "cpo-ci-2", runTag([]ec2types.Tag{
		{Key: aws.String("cpo-ci-run"), Value: aws.String("cpo-ci-2")},
		{Key: aws.String("CPO-CI-RUN"), Value: aws.String("cpo-ci-3")},
	}, ec2Tag), "the first tag counts")
	assert.Empty(t, runTag([]iamtypes.Tag{{Key: aws.String("team"), Value: aws.String("a")}}, iamTag))
	assert.Empty(t, runTag([]iamtypes.Tag{}, iamTag))
}

func TestRunTagOfMap(t *testing.T) {
	assert.Equal(t, "cpo-ci-1", runTagOfMap(map[string]string{"cpo-ci-run": "cpo-ci-1", "team": "a"}))
	assert.Equal(t, "cpo-ci-1", runTagOfMap(map[string]string{"CPO-CI-RUN": "cpo-ci-1"}))
	assert.Equal(t, "cpo-ci-1", runTagOfMap(map[string]string{"CPO-CI-RUN": "cpo-ci-2", "cpo-ci-run": "cpo-ci-1"}))
	assert.Empty(t, runTagOfMap(map[string]string{"team": "a"}))
}

func TestSelectionByAge(t *testing.T) {
	sel := OlderThan(6, now)
	assert.True(t, sel.matches("foo", old))
	assert.False(t, sel.matches("cpo-ci-1", young), "a young resource")
	assert.False(t, sel.matches("cpo-ci-1", now.Add(-6*time.Hour)), "a resource of exactly six hours")
	assert.True(t, sel.matches("cpo-ci-1", now.Add(-6*time.Hour-time.Second)))
	assert.False(t, sel.matches("cpo-ci-1", time.Time{}), "a resource without a creation date")
	for _, value := range []string{"", "None"} {
		assert.False(t, sel.matches(value, old), "the run value %q", value)
	}
}

func TestSelectionOfARun(t *testing.T) {
	sel := ofRun(t, "cpo-ci-1-1-1")
	assert.True(t, sel.matches("cpo-ci-1-1-1", young))
	assert.True(t, sel.matches("cpo-ci-1-1-1", time.Time{}))
	assert.False(t, sel.matches("cpo-ci-1-1-10", old))
	assert.False(t, sel.matches("", old))
	assert.False(t, sel.older(old), "the age never selects for one run")
}

func TestSelectionOfEKSKinds(t *testing.T) {
	sel := OlderThan(2, now)
	assert.True(t, sel.matchesEKS("cpo-ci-1-eks", now.Add(-3*time.Hour)))
	assert.False(t, sel.matchesEKS("cpo-ci-1-eks", young))
	for _, value := range []string{"prod", "cpo-ci-", "None", ""} {
		assert.False(t, sel.matchesEKS(value, old), "the run value %q", value)
	}
	run := ofRun(t, "cpo-ci-1-eks")
	assert.True(t, run.matchesEKS("cpo-ci-1-eks", young))
	assert.False(t, run.matchesEKS("cpo-ci-1-eks-2", young))
}

func TestZeroSelectionMatchesNothing(t *testing.T) {
	assert.False(t, Selection{}.matches("cpo-ci-1", old))
	assert.False(t, Selection{}.matchesEKS("cpo-ci-1", old))
	assert.False(t, Selection{}.older(old))
}

func TestAge(t *testing.T) {
	sel := OlderThan(6, now)
	assert.Equal(t, "run cpo-ci-1, 7.0 h old", sel.age("cpo-ci-1", old))
	assert.Equal(t, "7.0 h old", sel.age("", old))
}

func TestScheduleOwner(t *testing.T) {
	assert.Equal(t, "cpo-ci-1-eks", scheduleOwner("cpo-ci-1-eks-delete-cluster"))
	assert.Equal(t, "cpo-ci-1-eks", scheduleOwner("cpo-ci-1-eks-terminate-nodes"))
	assert.Equal(t, "cpo-ci-1-eks-other", scheduleOwner("cpo-ci-1-eks-other"))
}

func TestGroupCluster(t *testing.T) {
	assert.Equal(t, "cpo-ci-1-eks", groupCluster(ec2types.SecurityGroup{
		GroupName: aws.String("eks-cluster-sg-cpo-ci-1-eks-123"),
	}))
	assert.Equal(t, "other", groupCluster(ec2types.SecurityGroup{
		GroupName: aws.String("eks-cluster-sg-name-123"),
		Tags:      []ec2types.Tag{{Key: aws.String("aws:eks:cluster-name"), Value: aws.String("other")}},
	}))
}
