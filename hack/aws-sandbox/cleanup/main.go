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

// Command cleanup removes what CI runs left in the AWS sandbox account, and
// lists what they left.
//
//	cleanup sweep --run <run-id> | --older-than <hours>
//	cleanup eks-sweep --run <run-id> | --older-than <hours>
//	cleanup leftovers [--eks] [--all-regions] <run-id>
//
// sweep removes every role, managed policy, OIDC provider, and bucket with the
// run tag, and schedules every such KMS key for deletion in 7 days. eks-sweep
// removes the EC2 instances, EKS clusters, EBS volumes, images, log groups,
// and schedules of EKS runs, and what a deleted cluster left in the VPC. --run
// removes what that run created, at any age. --older-than removes what any run
// created that many hours ago. The package sandbox holds the rules.
//
// leftovers prints each role, managed policy, OIDC provider, and bucket that
// the run left, and each cpo-ci-* role of any run that trusts a principal that
// no run trusts. --eks also prints what an EKS run left in AWS_REGION, and
// --all-regions, which needs --eks and administrator credentials, what it left
// in each other region.
//
// All need AWS_REGION. eks-sweep and leftovers --eks need AWS_EKS_VPC_ID.
// sweep also schedules the keys of AWS_KMS_REPLICA_REGION when it is set. A
// sweep tries every kind. It exits 1 when a listing or a removal failed, and
// leftovers exits 1 when it printed a line or a listing failed. Both exit 2 on
// wrong arguments or a missing input, before any AWS call.
//
// In AWS Lambda it is the handler of the function cpo-sandbox-sweep. Each
// invocation is one pass of both sweeps, with the ages of sweep-rules.json.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/konsole-is/camunda-operator-plugins/hack/aws-sandbox/cleanup/internal/sandbox"
	"github.com/konsole-is/camunda-operator-plugins/pkg/awskit"
)

const (
	sweepCommand     = "sweep"
	eksSweepCommand  = "eks-sweep"
	leftoversCommand = "leftovers"
)

const usage = `usage: cleanup sweep --run <run-id> | --older-than <hours>
       cleanup eks-sweep --run <run-id> | --older-than <hours>
       cleanup leftovers [--eks] [--all-regions] <run-id>
`

// The names of terraform/aws-sandbox/eks-registry.tf.
const (
	defaultRepositories  = "cpo-sandbox-eks/camunda-operator,cpo-sandbox-eks/aws"
	defaultScheduleGroup = "cpo-sandbox-eks"
)

// maxAttempts is how often the SDK tries a call. The calls on a full account
// meet the request limits of KMS and IAM.
const maxAttempts = 10

type (
	getenv     func(name string) string
	newClients func(ctx context.Context, region string) (sandbox.Clients, error)
)

// inputError is a wrong argument or a missing input.
type inputError string

func (e inputError) Error() string {
	return string(e)
}

func main() {
	if os.Getenv("AWS_LAMBDA_RUNTIME_API") != "" {
		lambda.Start(func(ctx context.Context) (map[string]int, error) {
			return function(ctx, os.Getenv, loadClients, os.Stdout)
		})
		return
	}
	os.Exit(run(context.Background(), os.Args[1:], os.Getenv, loadClients, os.Stdout, os.Stderr))
}

// function runs the hourly pass. It fails the invocation when a step failed,
// because the alarm on the Errors metric fires only on a failed invocation.
func function(ctx context.Context, env getenv, clientsFor newClients, stdout io.Writer) (map[string]int, error) {
	if err := need(env, "AWS_REGION", "AWS_EKS_VPC_ID"); err != nil {
		return nil, err
	}
	in := readEnv(env)
	clients, err := clientsFor(ctx, in.Region)
	if err != nil {
		return nil, err
	}
	if err := sandbox.HourlyPass(ctx, clients, in, time.Now(), lines(stdout)); err != nil {
		return nil, err
	}
	return map[string]int{"failures": 0}, nil
}

// run runs a subcommand and returns the exit code.
func run(ctx context.Context, args []string, env getenv, clientsFor newClients, stdout, stderr io.Writer) int {
	err := dispatch(ctx, args, env, clientsFor, stdout, stderr)
	if err == nil {
		return 0
	}
	_, _ = fmt.Fprintln(stderr, "cleanup:", err)
	if _, ok := errors.AsType[inputError](err); ok {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	return 1
}

func dispatch(
	ctx context.Context,
	args []string,
	env getenv,
	clientsFor newClients,
	stdout, stderr io.Writer,
) error {
	if len(args) == 0 {
		return inputError("no command")
	}
	switch name, rest := args[0], args[1:]; name {
	case sweepCommand, eksSweepCommand:
		return sweep(ctx, name, rest, env, clientsFor, stdout, stderr)
	case leftoversCommand:
		return leftovers(ctx, rest, env, clientsFor, stdout, stderr)
	default:
		return inputError("unknown command: " + strconv.Quote(name))
	}
}

func sweep(
	ctx context.Context,
	name string,
	args []string,
	env getenv,
	clientsFor newClients,
	stdout, stderr io.Writer,
) error {
	flags := newFlags(name, stderr)
	runID := flags.String("run", "", "the run to remove, at any age")
	olderThan := flags.String("older-than", "", "the age in hours of what to remove, of any run")
	if err := flags.Parse(args); err != nil {
		return inputError(err.Error())
	}
	selection, err := selectionOf(*runID, *olderThan, flags.Args())
	if err != nil {
		return err
	}

	inputs := []string{"AWS_REGION"}
	if name == eksSweepCommand {
		inputs = append(inputs, "AWS_EKS_VPC_ID")
	}
	if err := need(env, inputs...); err != nil {
		return err
	}
	in := readEnv(env)
	clients, err := clientsFor(ctx, in.Region)
	if err != nil {
		return err
	}

	pass := &sandbox.Pass{Clients: clients, Env: in, Log: lines(stdout), Wait: true}
	if name == eksSweepCommand {
		pass.SweepEKS(ctx, selection)
	} else {
		pass.SweepAccount(ctx, selection)
	}
	return pass.Done()
}

// selectionOf reads the arguments of a sweep. Exactly one of runID and
// olderThan has a value.
func selectionOf(runID, olderThan string, rest []string) (sandbox.Selection, error) {
	if len(rest) > 0 || (runID == "") == (olderThan == "") {
		return sandbox.Selection{}, inputError("give one of --run and --older-than")
	}
	if runID != "" {
		selection, err := sandbox.OfRun(runID, time.Now())
		if err != nil {
			return sandbox.Selection{}, inputError(err.Error())
		}
		return selection, nil
	}
	hours, err := strconv.ParseUint(olderThan, 10, 16)
	if err != nil {
		return sandbox.Selection{}, inputError("--older-than is not a number of hours: " + strconv.Quote(olderThan))
	}
	return sandbox.OlderThan(uint16(hours), time.Now()), nil
}

func leftovers(
	ctx context.Context,
	args []string,
	env getenv,
	clientsFor newClients,
	stdout, stderr io.Writer,
) error {
	var opts sandbox.LeftoverOptions
	flags := newFlags(leftoversCommand, stderr)
	flags.BoolVar(&opts.EKS, "eks", false, "also list what an EKS run left in AWS_REGION")
	flags.BoolVar(&opts.AllRegions, "all-regions", false, "also list what an EKS run left in each other region")
	if err := flags.Parse(args); err != nil {
		return inputError(err.Error())
	}
	if flags.NArg() != 1 {
		return inputError("give one run ID")
	}
	runID := flags.Arg(0)
	if _, err := sandbox.OfRun(runID, time.Now()); err != nil {
		return inputError(err.Error())
	}
	if opts.AllRegions && !opts.EKS {
		return inputError("--all-regions needs --eks")
	}

	inputs := []string{"AWS_REGION"}
	if opts.EKS {
		inputs = append(inputs, "AWS_EKS_VPC_ID")
	}
	if err := need(env, inputs...); err != nil {
		return err
	}
	in := readEnv(env)
	clients, err := clientsFor(ctx, in.Region)
	if err != nil {
		return err
	}

	if !sandbox.Leftovers(ctx, clients, in, runID, opts, stdout, stderr) {
		return fmt.Errorf("the run %s left something, or a listing failed", runID)
	}
	return nil
}

// newFlags returns the flags of a subcommand. run prints the usage.
func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {}
	return flags
}

func need(env getenv, names ...string) error {
	for _, name := range names {
		if env(name) == "" {
			return inputError(name + " is not set")
		}
	}
	return nil
}

func readEnv(env getenv) sandbox.Env {
	repositories := strings.Split(cmp.Or(env("AWS_EKS_REPOSITORIES"), defaultRepositories), ",")
	return sandbox.Env{
		Region:        env("AWS_REGION"),
		ReplicaRegion: env("AWS_KMS_REPLICA_REGION"),
		VPC:           env("AWS_EKS_VPC_ID"),
		Repositories:  slices.DeleteFunc(repositories, func(name string) bool { return name == "" }),
		ScheduleGroup: cmp.Or(env("AWS_EKS_SCHEDULE_GROUP"), defaultScheduleGroup),
	}
}

func loadClients(ctx context.Context, region string) (sandbox.Clients, error) {
	cfg, err := awskit.LoadConfig(ctx, region)
	if err != nil {
		return sandbox.Clients{}, err
	}
	cfg.RetryMode = aws.RetryModeAdaptive
	cfg.RetryMaxAttempts = maxAttempts
	return sandbox.NewClients(cfg), nil
}

// lines returns a log that writes each line to w.
func lines(w io.Writer) func(line string) {
	return func(line string) { _, _ = fmt.Fprintln(w, line) }
}
