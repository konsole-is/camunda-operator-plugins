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
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	taggingtypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testPass is a pass in the account c, with the lines of its log.
type testPass struct {
	*Pass
	log []string
}

// newPass returns a pass as the commands sweep and eks-sweep make it, which
// waits.
func newPass(c *cloud) *testPass {
	p := &testPass{}
	p.Pass = &Pass{
		Clients: c.clients(),
		Env: Env{
			Region:        home,
			ReplicaRegion: replica,
			VPC:           vpc,
			Repositories:  []string{"cpo-sandbox-eks/camunda-operator", "cpo-sandbox-eks/aws"},
			ScheduleGroup: "cpo-sandbox-eks",
		},
		Wait: true,
		Log:  func(line string) { p.log = append(p.log, line) },
	}
	return p
}

// sweepAccount runs the account sweep in c and returns its error.
func sweepAccount(t *testing.T, c *cloud, sel Selection) (*testPass, error) {
	t.Helper()
	p := newPass(c)
	p.SweepAccount(t.Context(), sel)
	return p, p.Done()
}

// oneRun selects the run of the cases of one run.
const oneRun = "cpo-ci-1-1-1"

// otherRole is an account with one role of another run, with the trust.
func otherRole(trust string) (*cloud, *fakeRole) {
	c := newCloud()
	role := &fakeRole{trust: trust, created: old, tags: fakeIAMTags("cpo-ci-other")}
	c.roles["cpo-ci-other-hub-1"] = role
	return c, role
}

func TestSweepOfARunRemovesRoles(t *testing.T) {
	t.Run("a role of the run", func(t *testing.T) {
		c := newCloud()
		c.roles["cpo-ci-1-1-1-hub"] = &fakeRole{
			trust: issuerTrust, created: young, tags: fakeIAMTags(oneRun),
			inline: []string{"a", "b", "c"}, attached: []string{"arn:p1", "arn:p2", "arn:p3"},
		}
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		role := "cpo-ci-1-1-1-hub"
		assert.Equal(t, []string{
			"DeleteRolePolicy " + role + " a", "DeleteRolePolicy " + role + " b", "DeleteRolePolicy " + role + " c",
			"DetachRolePolicy " + role + " arn:p1", "DetachRolePolicy " + role + " arn:p2",
			"DetachRolePolicy " + role + " arn:p3", "DeleteRole " + role,
		}, c.removals())
		assert.NotContains(t, c.calls, "ListInstanceProfilesForRole "+role, "the CI role may not make this call")
	})
	t.Run("a role that is gone before the read of its tags", func(t *testing.T) {
		c, _ := otherRole(issuerTrust)
		c.fail["ListRoleTags"] = apiError("NoSuchEntity")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Empty(t, c.removals())
	})
	t.Run("a role of another run that trusts another account", func(t *testing.T) {
		c, _ := otherRole(foreignAccountTrust)
		p, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteRole cpo-ci-other-hub-1"}, c.removals())
		assert.Contains(t, p.log, "remove role cpo-ci-other-hub-1: a trust of no run")
	})
	t.Run("a role with a trust of no run that another sweep deletes first", func(t *testing.T) {
		for _, call := range []string{"ListRoleTags", "ListRolePolicies", "ListAttachedRolePolicies", "DeleteRole"} {
			c, _ := otherRole(foreignAccountTrust)
			c.fail[call] = apiError("NoSuchEntity")
			_, err := sweepAccount(t, c, ofRun(t, oneRun))
			assert.NoError(t, err, call)
		}
	})
	t.Run("a role with a trust of no run whose inline policy another sweep deletes first", func(t *testing.T) {
		c, role := otherRole(foreignAccountTrust)
		role.inline, role.attached = []string{"grant-a"}, []string{"arn:p"}
		c.onCall = func(call string) {
			switch {
			case strings.HasPrefix(call, "DeleteRolePolicy"):
				role.inline = nil
			case strings.HasPrefix(call, "DetachRolePolicy"):
				role.attached = nil
			}
		}
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Contains(t, c.calls, "DeleteRole cpo-ci-other-hub-1")
	})
	t.Run("a role with a trust of no run whose delete fails", func(t *testing.T) {
		for _, call := range []string{"ListRolePolicies", "ListAttachedRolePolicies", "DeleteRole"} {
			c, _ := otherRole(foreignAccountTrust)
			c.fail[call] = apiError("AccessDenied")
			_, err := sweepAccount(t, c, ofRun(t, oneRun))
			assert.ErrorContains(t, err, "1 steps failed: remove role cpo-ci-other-hub-1", call)
		}
	})
	t.Run("a role of another run that trusts its issuer", func(t *testing.T) {
		c, _ := otherRole(issuerTrust)
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Empty(t, c.removals())
	})
	t.Run("a read of the tags that fails", func(t *testing.T) {
		c, _ := otherRole(foreignAccountTrust)
		c.fail["ListRoleTags"] = apiError("AccessDenied")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "read the tags of role cpo-ci-other-hub-1")
		assert.Empty(t, c.removals())
	})
	t.Run("a trust policy that no one can read", func(t *testing.T) {
		c, _ := otherRole("{")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "read the trust of role cpo-ci-other-hub-1")
		assert.Empty(t, c.removals())
	})
	t.Run("a role without the prefix", func(t *testing.T) {
		c := newCloud()
		c.roles["cpo-sandbox-eks"] = &fakeRole{trust: foreignAccountTrust, created: old, tags: fakeIAMTags(oneRun)}
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Empty(t, c.removals())
	})
}

func TestSweepByAgeRemovesRoles(t *testing.T) {
	c := newCloud()
	c.roles["cpo-ci-1-hub-young"] = &fakeRole{trust: issuerTrust, created: young, tags: fakeIAMTags("cpo-ci-1")}
	c.roles["cpo-ci-1-hub-foreign"] = &fakeRole{
		trust:   foreignAccountTrust,
		created: young,
		tags:    fakeIAMTags("cpo-ci-1"),
	}
	c.roles["cpo-ci-1-hub-untagged"] = &fakeRole{trust: foreignAccountTrust, created: young}
	c.roles["cpo-ci-1-hub-old"] = &fakeRole{trust: podsTrust, created: old, tags: fakeIAMTags("cpo-ci-1")}
	c.roles["cpo-ci-1-hub-none"] = &fakeRole{trust: issuerTrust, created: old, tags: fakeIAMTags("None")}
	c.roles["cpo-ci-1-hub-empty"] = &fakeRole{trust: issuerTrust, created: old}
	c.roles["cpo-sandbox-eks"] = &fakeRole{trust: foreignAccountTrust, created: old, tags: fakeIAMTags("cpo-ci-1")}
	p, err := sweepAccount(t, c, OlderThan(6, now))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"DeleteRole cpo-ci-1-hub-foreign", "DeleteRole cpo-ci-1-hub-old", "DeleteRole cpo-ci-1-hub-untagged",
	}, c.removals())
	assert.Contains(t, p.log, "remove role cpo-ci-1-hub-old: run cpo-ci-1, 7.0 h old")
	assert.Contains(t, p.log, "listed 6 roles of runs")
}

func TestSweepTakesARoleOutOfItsInstanceProfiles(t *testing.T) {
	t.Run("an untagged role with a trust of no run is removed from its profiles", func(t *testing.T) {
		c := newCloud()
		c.roles["cpo-ci-1-hub-x"] = &fakeRole{
			trust: foreignAccountTrust, created: young, profiles: []string{"p1", "p2", "p3"},
		}
		_, err := sweepAccount(t, c, OlderThan(6, now))
		require.NoError(t, err)
		assert.Equal(t, []string{
			"DeleteRole cpo-ci-1-hub-x",
			"RemoveRoleFromInstanceProfile cpo-ci-1-hub-x p1",
			"RemoveRoleFromInstanceProfile cpo-ci-1-hub-x p2",
			"RemoveRoleFromInstanceProfile cpo-ci-1-hub-x p3",
			"DeleteRole cpo-ci-1-hub-x",
		}, c.removals())
		assert.NotContains(t, c.roles, "cpo-ci-1-hub-x")
	})
	t.Run("a role that may not list its profiles", func(t *testing.T) {
		c := newCloud()
		c.roles["cpo-ci-1-hub-x"] = &fakeRole{trust: foreignAccountTrust, created: young, profiles: []string{"p1"}}
		c.fail["ListInstanceProfilesForRole"] = apiError("AccessDenied")
		_, err := sweepAccount(t, c, OlderThan(6, now))
		require.ErrorContains(t, err, "1 steps failed: remove role cpo-ci-1-hub-x")
		assert.ErrorContains(t, err, "DeleteConflict", "the refused listing does not hide why the delete failed")
		assert.ErrorContains(t, err, "AccessDenied")
	})
	t.Run("a role that is gone before the listing of its profiles", func(t *testing.T) {
		c := newCloud()
		c.roles["cpo-ci-1-hub-x"] = &fakeRole{trust: foreignAccountTrust, created: young, profiles: []string{"p1"}}
		c.fail["ListInstanceProfilesForRole"] = apiError("NoSuchEntity")
		_, err := sweepAccount(t, c, OlderThan(6, now))
		assert.NoError(t, err)
	})
}

func TestTheLogOfAPass(t *testing.T) {
	c := newCloud()
	c.roles["cpo-ci-1-hub-old"] = &fakeRole{trust: issuerTrust, created: old, tags: fakeIAMTags("cpo-ci-1")}
	c.fail["DeleteRole"] = apiError("AccessDenied")
	p, err := sweepAccount(t, c, OlderThan(6, now))
	require.ErrorContains(t, err, "1 steps failed: remove role cpo-ci-1-hub-old: ")
	assert.Contains(t, p.log, "listed 1 roles of runs")
	assert.Contains(t, p.log, "remove role cpo-ci-1-hub-old: run cpo-ci-1, 7.0 h old")
	assert.True(t, slices.ContainsFunc(p.log, func(line string) bool {
		return strings.HasPrefix(line, "failed: remove role cpo-ci-1-hub-old: ")
	}), p.log)
	assert.Equal(t, "pass done: 1 removals, 1 failures", p.log[len(p.log)-1])
}

func TestDoneNamesTheFirstTenFailures(t *testing.T) {
	p := newPass(newCloud())
	for range 12 {
		p.step("step", apiError("Failed"))
	}
	err := p.Done()
	require.ErrorContains(t, err, "12 steps failed: ")
	assert.Equal(t, 10, strings.Count(err.Error(), "step: "))
}

func TestSweepPolicies(t *testing.T) {
	policies := func() *cloud {
		c := newCloud()
		c.policies["cpo-ci-1-1-1-aws"] = &fakePolicy{
			created: young, tags: fakeIAMTags(oneRun),
			versions: []iamtypes.PolicyVersion{
				{VersionId: aws.String("v3"), IsDefaultVersion: true},
				{VersionId: aws.String("v2")}, {VersionId: aws.String("v1")},
			},
		}
		c.policies["cpo-ci-1-1-10-aws"] = &fakePolicy{created: old, tags: fakeIAMTags("cpo-ci-1-1-10")}
		c.policies["cpo-ci-1-1-1-untagged"] = &fakePolicy{created: old}
		c.policies["cpo-sandbox-boundary"] = &fakePolicy{created: old, tags: fakeIAMTags(oneRun)}
		return c
	}
	t.Run("of a run", func(t *testing.T) {
		c := policies()
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Equal(t, []string{
			"DeletePolicyVersion cpo-ci-1-1-1-aws v2", "DeletePolicyVersion cpo-ci-1-1-1-aws v1",
			"DeletePolicy cpo-ci-1-1-1-aws",
		}, c.removals())
		assert.Contains(t, c.calls, "ListPolicies Local")
	})
	t.Run("by age", func(t *testing.T) {
		c := policies()
		_, err := sweepAccount(t, c, OlderThan(6, now))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeletePolicy cpo-ci-1-1-10-aws"}, c.removals())
	})
	t.Run("a read of the tags that fails", func(t *testing.T) {
		c := policies()
		c.fail["ListPolicyTags cpo-ci-1-1-1-aws"] = apiError("AccessDenied")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "read the tags of policy")
		assert.Empty(t, c.removals())
	})
	t.Run("a policy that another sweep deletes first", func(t *testing.T) {
		c := policies()
		c.fail["DeletePolicy"] = apiError("NoSuchEntity")
		_, err := sweepAccount(t, c, OlderThan(6, now))
		assert.NoError(t, err)
	})
	t.Run("a version that another sweep deletes first", func(t *testing.T) {
		c := policies()
		c.onCall = func(call string) {
			if call == "DeletePolicyVersion cpo-ci-1-1-1-aws v2" {
				c.policies["cpo-ci-1-1-1-aws"].versions = c.policies["cpo-ci-1-1-1-aws"].versions[:1]
			}
		}
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Contains(t, c.calls, "DeletePolicy cpo-ci-1-1-1-aws")
	})
	t.Run("a delete that fails", func(t *testing.T) {
		c := policies()
		c.fail["DeletePolicyVersion"] = apiError("AccessDenied")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "remove policy")
		assert.NotContains(t, c.calls, "DeletePolicy cpo-ci-1-1-1-aws")
	})
}

func TestSweepProviders(t *testing.T) {
	providers := func() *cloud {
		c := newCloud()
		for run, created := range map[string]time.Time{oneRun: young, "cpo-ci-1-1-10": old, "cpo-ci-2": young} {
			c.providers[providerARN(run)] = &iam.GetOpenIDConnectProviderOutput{
				CreateDate: aws.Time(created), Tags: fakeIAMTags(run),
			}
		}
		c.providers[providerARN("no-tag")] = &iam.GetOpenIDConnectProviderOutput{CreateDate: aws.Time(old)}
		return c
	}
	t.Run("of a run", func(t *testing.T) {
		c := providers()
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteOpenIDConnectProvider " + oneRun}, c.removals())
	})
	t.Run("by age", func(t *testing.T) {
		c := providers()
		_, err := sweepAccount(t, c, OlderThan(6, now))
		require.NoError(t, err)
		assert.Equal(t, []string{"DeleteOpenIDConnectProvider cpo-ci-1-1-10"}, c.removals())
	})
	t.Run("a provider that the sweep may not read is no failure and another error is", func(t *testing.T) {
		c := providers()
		c.fail["GetOpenIDConnectProvider "+oneRun] = apiError("AccessDenied")
		c.fail["GetOpenIDConnectProvider cpo-ci-2"] = apiError("ServiceFailure")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "1 steps failed: read OIDC provider "+providerARN("cpo-ci-2"))
		assert.Empty(t, c.removals())
	})
}

func TestSweepBuckets(t *testing.T) {
	runTags := func(run string) []s3types.Tag {
		return []s3types.Tag{{Key: aws.String("CPO-CI-RUN"), Value: aws.String(run)}}
	}
	buckets := func() *cloud {
		c := newCloud()
		c.buckets["cpo-ci-1-1-1-backup"] = &fakeBucket{
			created: young, tags: runTags(oneRun),
			objects: map[string]string{"v1": "a", "v2": "a", "v3": "b", "m1": "a", "m2": "c"},
		}
		c.buckets["cpo-ci-1-1-10-backup"] = &fakeBucket{created: old, tags: runTags("cpo-ci-1-1-10")}
		c.buckets["cpo-ci-1-1-1-untagged"] = &fakeBucket{created: old}
		c.buckets["cpo-ci-3-none"] = &fakeBucket{created: old, tags: runTags("None")}
		c.buckets["cpo-sandbox-issuers-1"] = &fakeBucket{created: old, tags: runTags(oneRun)}
		return c
	}
	t.Run("of a run", func(t *testing.T) {
		c := buckets()
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Equal(t, []string{
			"DeleteObjects cpo-ci-1-1-1-backup", "DeleteObjects cpo-ci-1-1-1-backup",
			"DeleteObjects cpo-ci-1-1-1-backup", "DeleteBucket cpo-ci-1-1-1-backup",
		}, c.removals())
		assert.NotContains(t, c.buckets, "cpo-ci-1-1-1-backup")
	})
	t.Run("by age, with the tag of a run and without one", func(t *testing.T) {
		c := buckets()
		_, err := sweepAccount(t, c, OlderThan(6, now))
		require.NoError(t, err)
		assert.Equal(t, []string{
			"DeleteBucket cpo-ci-1-1-1-untagged", "DeleteBucket cpo-ci-1-1-10-backup", "DeleteBucket cpo-ci-3-none",
		}, c.removals())
		assert.NotContains(t, strings.Join(c.calls, "\n"), "GetBucketTagging", "the sweep role may not make this call")
	})
	t.Run("an object that S3 does not delete", func(t *testing.T) {
		c := buckets()
		c.buckets["cpo-ci-1-1-1-backup"].stuck = "b"
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "b: AccessDenied stuck")
		assert.NotContains(t, c.calls, "DeleteBucket cpo-ci-1-1-1-backup")
	})
	t.Run("a key that XML cannot hold", func(t *testing.T) {
		c := buckets()
		c.buckets["cpo-ci-1-1-1-backup"].objects = map[string]string{"v1": "a\x01b"}
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, `the key "a\x01b" cannot be in a delete request`)
		assert.Empty(t, c.removals())
	})
	t.Run("a key with characters that S3 encodes", func(t *testing.T) {
		c := buckets()
		c.buckets["cpo-ci-1-1-1-backup"].objects = map[string]string{"v1": "a b+c%2F\r\n/é", "m1": "d e"}
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.NotContains(t, c.buckets, "cpo-ci-1-1-1-backup")
	})
	t.Run("tags that the role may not read belong to no run", func(t *testing.T) {
		for _, code := range []string{"AccessDenied", "NoSuchBucket"} {
			c := buckets()
			c.fail["GetBucketTagging"] = apiError(code)
			_, err := sweepAccount(t, c, ofRun(t, oneRun))
			require.NoError(t, err, code)
			assert.Empty(t, c.removals(), code)
		}
	})
	t.Run("a read of the tags that fails", func(t *testing.T) {
		c := buckets()
		c.fail["GetBucketTagging"] = apiError("InternalError")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "read the tags of bucket cpo-ci-1-1-1-backup")
		assert.Empty(t, c.removals())
	})
}

func TestSweepBucketsInOtherRegions(t *testing.T) {
	bucket := func(region string) *fakeBucket {
		return &fakeBucket{
			created: old, region: region, objects: map[string]string{"v1": "a"},
			tags: []s3types.Tag{{Key: aws.String("cpo-ci-run"), Value: aws.String(oneRun)}},
		}
	}
	for name, sel := range map[string]Selection{"by age": OlderThan(6, now), "of a run": ofRun(t, oneRun)} {
		t.Run(name+", two buckets in two regions", func(t *testing.T) {
			c := newCloud()
			c.buckets["cpo-ci-1-1-1-a"] = bucket("eu-north-1")
			c.buckets["cpo-ci-1-1-1-b"] = bucket(home)
			c.buckets["cpo-ci-1-1-1-c"] = bucket("eu-north-1")
			_, err := sweepAccount(t, c, sel)
			require.NoError(t, err)
			assert.Empty(t, c.buckets)
		})
		t.Run(name+", a listing without the region", func(t *testing.T) {
			c := newCloud()
			c.buckets["cpo-ci-1-1-1-a"] = bucket("")
			c.buckets["cpo-ci-1-1-1-a"].unnamed = true
			_, err := sweepAccount(t, c, sel)
			require.NoError(t, err)
			assert.Empty(t, c.buckets)
		})
		t.Run(name+", a role that may not act in the region", func(t *testing.T) {
			c := newCloud()
			c.buckets["cpo-ci-1-1-1-a"] = bucket("eu-north-1")
			c.buckets["cpo-ci-1-1-1-b"] = bucket(home)
			for _, op := range []string{"GetBucketTagging", "ListObjectVersions", "DeleteBucket"} {
				c.fail[op+" cpo-ci-1-1-1-a"] = apiError("AccessDenied")
			}
			_, err := sweepAccount(t, c, sel)
			assert.Equal(t, []string{"cpo-ci-1-1-1-a"}, sortedKeys(c.buckets), "the other bucket still goes")
			if name == "by age" {
				require.ErrorContains(t, err, "1 steps failed: remove bucket cpo-ci-1-1-1-a")
			} else {
				require.NoError(t, err, "tags that the role may not read belong to no run")
			}
		})
	}
}

func TestSweepKeysOfARun(t *testing.T) {
	t.Run("a key of the run that the tagging API lists", func(t *testing.T) {
		c := newCloud()
		c.region(home).addKey("k-1", oneRun, kmstypes.KeyStateEnabled, young)
		c.region(home).aliases["k-1"] = []string{"alias/a", "alias/b", "alias/c"}
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Equal(t, []string{
			"DeleteAlias eu-west-1 alias/a", "DeleteAlias eu-west-1 alias/b", "DeleteAlias eu-west-1 alias/c",
			"ScheduleKeyDeletion eu-west-1 k-1 7",
		}, c.removals())
		assert.Contains(t, c.calls, "GetResources eu-west-1 kms:key")
	})
	t.Run("a key of another run", func(t *testing.T) {
		c := newCloud()
		c.region(home).addKey("k-1", "cpo-ci-1-1-10", kmstypes.KeyStateEnabled, old)
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Empty(t, c.removals())
		assert.NotContains(t, c.calls, "DescribeKey eu-west-1 k-1", "a sweep of one run reads no key of another run")
	})
	t.Run("a key of another run that the sweep cannot read", func(t *testing.T) {
		c := newCloud()
		c.region(home).addKey("k-1", "cpo-ci-1-1-10", kmstypes.KeyStateEnabled, old)
		c.fail["DescribeKey"] = apiError("AccessDeniedException")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		assert.NoError(t, err)
	})
	t.Run("a key that KMS deleted, which the tagging API still lists", func(t *testing.T) {
		c := newCloud()
		c.region(home).addKey("k-1", oneRun, kmstypes.KeyStateEnabled, young)
		c.fail["DescribeKey"] = apiError("NotFoundException")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Empty(t, c.removals())
	})
	t.Run("a read of a key that fails", func(t *testing.T) {
		c := newCloud()
		c.region(home).addKey("k-1", oneRun, kmstypes.KeyStateEnabled, young)
		c.region(home).addKey("k-2", oneRun, kmstypes.KeyStateEnabled, young)
		c.fail["DescribeKey eu-west-1 k-1"] = apiError("AccessDeniedException")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "1 steps failed: describe key k-1")
		assert.Equal(t, []string{"ScheduleKeyDeletion eu-west-1 k-2 7"}, c.removals())
	})
	t.Run("the tags of keys", func(t *testing.T) {
		c := newCloud()
		r := c.region(home)
		for _, id := range []string{"k-1", "k-2", "k-3", "k-4"} {
			r.addKey(id, oneRun, kmstypes.KeyStateEnabled, young)
		}
		r.tagged[1].Tags = []taggingtypes.Tag{{Key: aws.String("CPO-CI-RUN"), Value: aws.String(oneRun)}}
		r.tagged[2].Tags = []taggingtypes.Tag{{Key: aws.String("team"), Value: aws.String("x")}}
		r.tagged[3].Tags = nil
		p, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Equal(t, []string{
			"ScheduleKeyDeletion eu-west-1 k-1 7", "ScheduleKeyDeletion eu-west-1 k-2 7",
		}, c.removals())
		assert.Contains(t, p.log, "listed 4 KMS keys with tags in eu-west-1")
	})
	t.Run("an alias that another sweep deletes first", func(t *testing.T) {
		c := newCloud()
		c.region(home).addKey("k-1", oneRun, kmstypes.KeyStateEnabled, young)
		c.region(home).aliases["k-1"] = []string{"alias/a"}
		c.fail["DeleteAlias"] = apiError("NotFoundException")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Contains(t, c.calls, "ScheduleKeyDeletion eu-west-1 k-1 7")
	})
	t.Run("an alias that stays keeps its key", func(t *testing.T) {
		c := newCloud()
		c.region(home).addKey("k-1", oneRun, kmstypes.KeyStateEnabled, young)
		c.region(home).aliases["k-1"] = []string{"alias/a"}
		c.fail["DeleteAlias"] = apiError("AccessDeniedException")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "remove KMS key in eu-west-1 k-1")
		assert.NotContains(t, c.calls, "ScheduleKeyDeletion eu-west-1 k-1 7")
	})
	t.Run("a listing that fails", func(t *testing.T) {
		c := newCloud()
		c.region(replica).addKey("k-1", oneRun, kmstypes.KeyStateEnabled, young)
		c.fail["GetResources eu-west-1 kms:key"] = apiError("AccessDeniedException")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "1 steps failed: sweep KMS keys")
		assert.Equal(t, []string{"ScheduleKeyDeletion eu-central-1 k-1 7"}, c.removals(), "the other region goes on")
	})
	t.Run("without a replica region", func(t *testing.T) {
		c := newCloud()
		p := newPass(c)
		p.Env.ReplicaRegion = ""
		p.SweepAccount(t.Context(), ofRun(t, oneRun))
		require.NoError(t, p.Done())
		assert.NotContains(t, strings.Join(c.calls, "\n"), "GetResources eu-central-1")
	})
}

func TestSweepByAgeRemovesKeysInBothRegions(t *testing.T) {
	c := newCloud()
	r := c.region(home)
	r.addKey("k-home", "cpo-ci-1", kmstypes.KeyStateEnabled, old)
	r.addKey("k-young", "cpo-ci-1", kmstypes.KeyStateEnabled, young)
	r.addKey("k-none", "None", kmstypes.KeyStateEnabled, old)
	r.addKey("k-primary", "cpo-ci-1", kmstypes.KeyStatePendingReplicaDeletion, old)
	r.aliases["k-home"] = []string{"alias/cpo-ci-1/a"}
	c.region(replica).addKey("k-replica", "cpo-ci-1", kmstypes.KeyStatePendingDeletion, old)
	c.region(replica).addKey("k-old", "cpo-ci-1", kmstypes.KeyStateDisabled, old)
	_, err := sweepAccount(t, c, OlderThan(6, now))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"DeleteAlias eu-west-1 alias/cpo-ci-1/a", "ScheduleKeyDeletion eu-west-1 k-home 7",
		"ScheduleKeyDeletion eu-central-1 k-old 7",
	}, c.removals())
	assert.NotContains(t, c.calls, "DescribeKey eu-west-1 k-none")
}

func TestSweepReadsTenKeysAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCloud()
		c.readTime = time.Second
		for i := range 25 {
			c.region(home).addKey(fmt.Sprintf("k-%02d", i), oneRun, kmstypes.KeyStateEnabled, young)
		}
		start := time.Now()
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.NoError(t, err)
		assert.Equal(t, 3*time.Second, time.Since(start))
		removals := c.removals()
		assert.Len(t, removals, 25)
		assert.True(t, slices.IsSorted(removals), "the keys go in their order: %v", removals)
	})
}

func TestAFailedListingFailsTheAccountSweepAndTheRestGoesOn(t *testing.T) {
	for call, part := range map[string]string{
		"ListRoles": "roles", "ListPolicies": "policies", "ListOpenIDConnectProviders": "OIDC providers",
		"ListBuckets": "buckets", "GetResources": "KMS keys",
	} {
		c := newCloud()
		c.roles["cpo-ci-1-1-1-hub"] = &fakeRole{trust: issuerTrust, created: young, tags: fakeIAMTags(oneRun)}
		c.buckets["cpo-ci-1-1-1-b"] = &fakeBucket{
			created: young, tags: []s3types.Tag{{Key: aws.String("cpo-ci-run"), Value: aws.String(oneRun)}},
		}
		c.region(home).addKey("k-1", oneRun, kmstypes.KeyStateEnabled, young)
		// A gone code on a listing is not a resource that is gone.
		c.fail[call] = apiError("ResourceNotFoundException")
		_, err := sweepAccount(t, c, ofRun(t, oneRun))
		require.ErrorContains(t, err, "sweep "+part, call)
		assert.Len(t, c.removals(), map[string]int{
			"ListRoles": 2, "ListPolicies": 3, "ListOpenIDConnectProviders": 3, "ListBuckets": 2, "GetResources": 2,
		}[call], call)
	}
}

func TestAnEmptyAccountFailsTheSweep(t *testing.T) {
	c, _ := otherRole(foreignAccountTrust)
	c.account = ""
	_, err := sweepAccount(t, c, OlderThan(6, now))
	require.ErrorContains(t, err, "read the account")
	assert.Empty(t, c.removals())
}

func TestAnAccountThatNoOneCanReadFailsTheSweep(t *testing.T) {
	c, _ := otherRole(foreignAccountTrust)
	c.fail["GetCallerIdentity"] = apiError("ExpiredToken")
	_, err := sweepAccount(t, c, OlderThan(6, now))
	require.ErrorContains(t, err, "read the account")
	assert.Empty(t, c.removals())
}
