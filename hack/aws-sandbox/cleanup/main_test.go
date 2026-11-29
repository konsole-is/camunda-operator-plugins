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

package main

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/konsole-is/camunda-operator-plugins/hack/aws-sandbox/cleanup/internal/sandbox"
)

const usageCode = 2

// runCommand runs the command with the environment and the clients, and
// returns its exit code, what it prints, and whether it made clients.
func runCommand(
	t *testing.T,
	env map[string]string,
	clients sandbox.Clients,
	args ...string,
) (code int, stdout, stderr string, called bool) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(t.Context(), args, func(name string) string { return env[name] },
		func(context.Context, string) (sandbox.Clients, error) {
			called = true
			return clients, nil
		}, &out, &errOut)
	return code, out.String(), errOut.String(), called
}

func fullEnv() map[string]string {
	return map[string]string{"AWS_REGION": "eu-west-1", "AWS_EKS_VPC_ID": "vpc-1"}
}

func TestWrongArgumentsExitTwoBeforeAnyCall(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"other"},
		{"sweep"},
		{"sweep", "--run", ""},
		{"sweep", "--run", "BAD"},
		{"sweep", "--run", "cpo-ci-"},
		{"sweep", "--older-than", ""},
		{"sweep", "--older-than", "-1"},
		{"sweep", "--older-than", "six"},
		{"sweep", "--older-than", "1.5"},
		{"sweep", "--older-than", "99999999"},
		{"sweep", "--run", "cpo-ci-1", "--older-than", "6"},
		{"sweep", "--older-than", "6", "more"},
		{"sweep", "--other"},
		{"eks-sweep"},
		{"eks-sweep", "--run", "BAD"},
		{"eks-sweep", "--older-than", "two"},
		{"leftovers"},
		{"leftovers", "BAD"},
		{"leftovers", "cpo-ci-1", "cpo-ci-2"},
		{"leftovers", "--all-regions", "cpo-ci-1"},
		{"leftovers", "--eks", "BAD"},
	} {
		code, stdout, stderr, called := runCommand(t, fullEnv(), sandbox.Clients{}, args...)
		assert.Equal(t, usageCode, code, args)
		assert.Empty(t, stdout, args)
		assert.Contains(t, stderr, "usage: cleanup", args)
		assert.False(t, called, args)
	}
}

func TestAMissingInputExitsTwoBeforeAnyCall(t *testing.T) {
	for name, commands := range map[string][][]string{
		"AWS_REGION": {
			{"sweep", "--older-than", "6"}, {"eks-sweep", "--older-than", "2"}, {"leftovers", "cpo-ci-1"},
		},
		"AWS_EKS_VPC_ID": {
			{"eks-sweep", "--run", "cpo-ci-1"}, {"leftovers", "--eks", "cpo-ci-1"},
			{"leftovers", "--eks", "--all-regions", "cpo-ci-1"},
		},
	} {
		for _, args := range commands {
			env := fullEnv()
			delete(env, name)
			code, _, stderr, called := runCommand(t, env, sandbox.Clients{}, args...)
			assert.Equal(t, usageCode, code, args)
			assert.Contains(t, stderr, name+" is not set", args)
			assert.False(t, called, args)
		}
	}
}

// fakeSTS answers GetCallerIdentity with err.
type fakeSTS struct{ err error }

func (f fakeSTS) GetCallerIdentity(
	context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options),
) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Account: aws.String("111122223333")}, f.err
}

// refusedClients are the clients of a caller whose session AWS refuses.
func refusedClients() sandbox.Clients {
	return sandbox.Clients{STS: fakeSTS{err: errors.New("refused")}}
}

func TestAFailureExitsOne(t *testing.T) {
	code, stdout, stderr, called := runCommand(t, fullEnv(), refusedClients(), "sweep", "--older-than", "6")
	assert.Equal(t, 1, code)
	assert.Contains(t, stdout, "failed: read the account: refused")
	assert.Contains(t, stdout, "pass done: 0 removals, 1 failures")
	assert.Contains(t, stderr, "1 steps failed")
	assert.True(t, called)

	code, stdout, stderr, _ = runCommand(t, fullEnv(), refusedClients(), "leftovers", "cpo-ci-1")
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "failed to read: the account: refused")
}

func TestClientsThatCannotBeMadeExitOne(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run(t.Context(), []string{"sweep", "--older-than", "6"}, func(string) string { return "eu-west-1" },
		func(context.Context, string) (sandbox.Clients, error) {
			return sandbox.Clients{}, errors.New("no credentials")
		}, &out, &errOut)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut.String(), "no credentials")
}

func TestReadEnv(t *testing.T) {
	assert.Equal(t, sandbox.Env{
		Region:        "eu-west-1",
		VPC:           "vpc-1",
		Repositories:  []string{"cpo-sandbox-eks/camunda-operator", "cpo-sandbox-eks/aws"},
		ScheduleGroup: "cpo-sandbox-eks",
	}, readEnv(func(name string) string { return fullEnv()[name] }), "the names of terraform/aws-sandbox")

	env := map[string]string{
		"AWS_REGION": "eu-west-1", "AWS_KMS_REPLICA_REGION": "eu-central-1", "AWS_EKS_VPC_ID": "vpc-1",
		"AWS_EKS_REPOSITORIES": "a,b", "AWS_EKS_SCHEDULE_GROUP": "c",
	}
	assert.Equal(t, sandbox.Env{
		Region: "eu-west-1", ReplicaRegion: "eu-central-1", VPC: "vpc-1", Repositories: []string{"a", "b"},
		ScheduleGroup: "c",
	}, readEnv(func(name string) string { return env[name] }))
}

func TestFunctionNeedsItsInputs(t *testing.T) {
	for _, name := range []string{"AWS_REGION", "AWS_EKS_VPC_ID"} {
		env := fullEnv()
		delete(env, name)
		var out bytes.Buffer
		_, err := function(t.Context(), func(name string) string { return env[name] }, nil, &out)
		assert.ErrorContains(t, err, name+" is not set")
	}
}

func TestLoadClientsMakesAClientOfEachService(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "a")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "b")
	clients, err := loadClients(t.Context(), "eu-west-1")
	require.NoError(t, err)

	client, ok := clients.IAM.(*iam.Client)
	require.True(t, ok)
	assert.Equal(t, 10, client.Options().RetryMaxAttempts)
	assert.Equal(t, aws.RetryModeAdaptive, client.Options().RetryMode)
	in := clients.In("eu-central-1")
	for _, regional := range []any{
		in.Tagging, in.KMS, in.EC2, in.EKS, in.ECR, in.Logs, in.Scheduler, in.ELB, in.ELBV2, clients.S3, clients.STS,
	} {
		assert.NotNil(t, regional)
	}
}
