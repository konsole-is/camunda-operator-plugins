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
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/konsole-is/camunda-operator-plugins/pkg/awskit"
)

// bucketTime bounds the delete of one bucket in a pass that does not wait.
const bucketTime = time.Minute

// SweepAccount removes the roles, managed policies, OIDC providers, and
// buckets of sel, and schedules its KMS keys for deletion in 7 days. It
// removes a cpo-ci-* role of any run and age that trusts a principal that no
// run trusts. When sel is by age, it also removes a cpo-ci-* bucket of that
// age without the run tag.
func (p *Pass) SweepAccount(ctx context.Context, sel Selection) {
	account, err := accountID(ctx, p.Clients.STS)
	if err != nil {
		p.fail("read the account", err)
		return
	}

	// Roles before policies, so that the policies are detached.
	p.roles(ctx, sel, account)
	p.policies(ctx, sel)
	p.providers(ctx, sel)
	p.buckets(ctx, sel)
	p.keys(ctx, sel)
}

func accountID(ctx context.Context, client STS) (string, error) {
	identity, err := client.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", err
	}
	if aws.ToString(identity.Account) == "" {
		return "", errors.New("AWS named no account")
	}
	return *identity.Account, nil
}

func (p *Pass) roles(ctx context.Context, sel Selection, account string) {
	roles, err := listRoles(ctx, p.Clients.IAM)
	if !p.listed("roles", "roles of runs", len(roles), err) {
		return
	}

	for _, role := range roles {
		name := aws.ToString(role.RoleName)
		tags, err := collect(
			ctx,
			iam.NewListRoleTagsPaginator(p.Clients.IAM, &iam.ListRoleTagsInput{RoleName: role.RoleName}),
			func(o *iam.ListRoleTagsOutput) []iamtypes.Tag { return o.Tags },
		)
		if !p.step("read the tags of role "+name, err) {
			continue
		}
		foreign, err := foreignTrust(aws.ToString(role.AssumeRolePolicyDocument), account)
		if !p.step("read the trust of role "+name, err) {
			continue
		}

		run, created := runTag(tags, iamTag), aws.ToTime(role.CreateDate)
		switch {
		// A run can rewrite the trust of a role of another run.
		case foreign:
			p.remove("role", name, "a trust of no run", func() error { return p.deleteRole(ctx, name) })
		case sel.matches(run, created):
			p.remove("role", name, sel.age(run, created), func() error { return p.deleteRole(ctx, name) })
		}
	}
}

// listRoles returns the roles with the prefix of runs.
func listRoles(ctx context.Context, client IAM) ([]iamtypes.Role, error) {
	roles, err := collect(
		ctx,
		iam.NewListRolesPaginator(client, &iam.ListRolesInput{}),
		func(o *iam.ListRolesOutput) []iamtypes.Role { return o.Roles },
	)
	return slices.DeleteFunc(roles, func(r iamtypes.Role) bool {
		return !strings.HasPrefix(aws.ToString(r.RoleName), rules.RunPrefix)
	}), err
}

func (p *Pass) deleteRole(ctx context.Context, name string) error {
	client, role := p.Clients.IAM, aws.String(name)

	inline, err := collect(
		ctx,
		iam.NewListRolePoliciesPaginator(client, &iam.ListRolePoliciesInput{RoleName: role}),
		func(o *iam.ListRolePoliciesOutput) []string { return o.PolicyNames },
	)
	if err != nil {
		return err
	}
	// A policy that is gone needs no removal. DeleteRole tells if the role is
	// gone too.
	for _, policy := range inline {
		_, err := client.DeleteRolePolicy(
			ctx,
			&iam.DeleteRolePolicyInput{RoleName: role, PolicyName: aws.String(policy)},
		)
		if ignoreGone(err) != nil {
			return err
		}
	}

	attached, err := collect(
		ctx,
		iam.NewListAttachedRolePoliciesPaginator(client, &iam.ListAttachedRolePoliciesInput{RoleName: role}),
		func(o *iam.ListAttachedRolePoliciesOutput) []iamtypes.AttachedPolicy { return o.AttachedPolicies },
	)
	if err != nil {
		return err
	}
	for _, policy := range attached {
		_, err := client.DetachRolePolicy(
			ctx,
			&iam.DetachRolePolicyInput{RoleName: role, PolicyArn: policy.PolicyArn},
		)
		if ignoreGone(err) != nil {
			return err
		}
	}

	_, conflict := client.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: role})
	if awskit.ErrorCode(conflict) != "DeleteConflict" {
		return conflict
	}
	// Only the role of the sweeps may list the instance profiles of a role, so
	// the profiles are read only when they can block the delete.
	if err := p.removeFromProfiles(ctx, role); gone(err) {
		return err
	} else if err != nil {
		return errors.Join(conflict, err)
	}
	_, err = client.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: role})
	return err
}

func (p *Pass) removeFromProfiles(ctx context.Context, role *string) error {
	profiles, err := collect(
		ctx,
		iam.NewListInstanceProfilesForRolePaginator(
			p.Clients.IAM,
			&iam.ListInstanceProfilesForRoleInput{RoleName: role},
		),
		func(o *iam.ListInstanceProfilesForRoleOutput) []iamtypes.InstanceProfile { return o.InstanceProfiles },
	)
	if err != nil {
		return err
	}
	for _, profile := range profiles {
		_, err := p.Clients.IAM.RemoveRoleFromInstanceProfile(
			ctx,
			&iam.RemoveRoleFromInstanceProfileInput{
				RoleName: role, InstanceProfileName: profile.InstanceProfileName,
			},
		)
		if ignoreGone(err) != nil {
			return err
		}
	}
	return nil
}

func (p *Pass) policies(ctx context.Context, sel Selection) {
	policies, err := listPolicies(ctx, p.Clients.IAM)
	if !p.listed("policies", "policies of runs", len(policies), err) {
		return
	}

	for _, policy := range policies {
		arn := aws.ToString(policy.Arn)
		tags, err := collect(
			ctx,
			iam.NewListPolicyTagsPaginator(p.Clients.IAM, &iam.ListPolicyTagsInput{PolicyArn: policy.Arn}),
			func(o *iam.ListPolicyTagsOutput) []iamtypes.Tag { return o.Tags },
		)
		if !p.step("read the tags of policy "+arn, err) {
			continue
		}
		if run, created := runTag(tags, iamTag), aws.ToTime(policy.CreateDate); sel.matches(run, created) {
			p.remove("policy", arn, sel.age(run, created), func() error { return p.deletePolicy(ctx, arn) })
		}
	}
}

// listPolicies returns the managed policies with the prefix of runs.
func listPolicies(ctx context.Context, client IAM) ([]iamtypes.Policy, error) {
	policies, err := collect(
		ctx,
		iam.NewListPoliciesPaginator(client, &iam.ListPoliciesInput{Scope: iamtypes.PolicyScopeTypeLocal}),
		func(o *iam.ListPoliciesOutput) []iamtypes.Policy { return o.Policies },
	)
	return slices.DeleteFunc(policies, func(policy iamtypes.Policy) bool {
		return !strings.HasPrefix(aws.ToString(policy.PolicyName), rules.RunPrefix)
	}), err
}

func (p *Pass) deletePolicy(ctx context.Context, arn string) error {
	client := p.Clients.IAM
	versions, err := collect(
		ctx,
		iam.NewListPolicyVersionsPaginator(client, &iam.ListPolicyVersionsInput{PolicyArn: aws.String(arn)}),
		func(o *iam.ListPolicyVersionsOutput) []iamtypes.PolicyVersion { return o.Versions },
	)
	if err != nil {
		return err
	}
	for _, version := range versions {
		if version.IsDefaultVersion {
			continue
		}
		_, err := client.DeletePolicyVersion(
			ctx,
			&iam.DeletePolicyVersionInput{PolicyArn: aws.String(arn), VersionId: version.VersionId},
		)
		if ignoreGone(err) != nil {
			return err
		}
	}
	_, err = client.DeletePolicy(ctx, &iam.DeletePolicyInput{PolicyArn: aws.String(arn)})
	return err
}

func (p *Pass) providers(ctx context.Context, sel Selection) {
	arns, err := listProviders(ctx, p.Clients.IAM)
	if !p.listed("OIDC providers", "OIDC providers", len(arns), err) {
		return
	}

	for _, arn := range arns {
		provider, err := p.Clients.IAM.GetOpenIDConnectProvider(
			ctx,
			&iam.GetOpenIDConnectProviderInput{OpenIDConnectProviderArn: aws.String(arn)},
		)
		// Each role reads at most the providers of the issuer bucket.
		if awskit.IsAccessDenied(err) || !p.step("read OIDC provider "+arn, err) {
			continue
		}
		if run, created := runTag(provider.Tags, iamTag), aws.ToTime(provider.CreateDate); sel.matches(run, created) {
			p.remove("OIDC provider", arn, sel.age(run, created), func() error {
				_, err := p.Clients.IAM.DeleteOpenIDConnectProvider(
					ctx,
					&iam.DeleteOpenIDConnectProviderInput{OpenIDConnectProviderArn: aws.String(arn)},
				)
				return err
			})
		}
	}
}

// listProviders returns the ARN of each OIDC provider of the account.
func listProviders(ctx context.Context, client IAM) ([]string, error) {
	out, err := client.ListOpenIDConnectProviders(ctx, &iam.ListOpenIDConnectProvidersInput{})
	if err != nil {
		return nil, err
	}
	return namesOf(out.OpenIDConnectProviderList, func(e iamtypes.OpenIDConnectProviderListEntry) *string {
		return e.Arn
	}), nil
}

func (p *Pass) buckets(ctx context.Context, sel Selection) {
	buckets, err := listBuckets(ctx, p.Clients.In(p.Env.Region).S3)
	if !p.listed("buckets", "buckets of runs", len(buckets), err) {
		return
	}

	for _, bucket := range buckets {
		name, created := aws.ToString(bucket.Name), aws.ToTime(bucket.CreationDate)
		// The SDK does not follow the redirect of S3 to the region of a bucket.
		client := p.Clients.In(cmp.Or(aws.ToString(bucket.BucketRegion), p.Env.Region)).S3
		remove := func(run string) {
			p.remove("bucket", name, sel.age(run, created), func() error { return p.deleteBucket(ctx, client, name) })
		}
		// A sweep by age takes an old bucket with and without a run tag,
		// because the boundary cannot keep a run from replacing the tags.
		if sel.older(created) {
			remove("")
			continue
		}
		if sel.run == "" {
			continue
		}
		run, err := bucketRun(ctx, client, name)
		if p.step("read the tags of bucket "+name, err) && sel.matches(run, created) {
			remove(run)
		}
	}
}

// listBuckets returns the buckets with the prefix of runs.
func listBuckets(ctx context.Context, client S3) ([]s3types.Bucket, error) {
	buckets, err := collect(
		ctx,
		// S3 names the region of each bucket only for a request with a parameter.
		s3.NewListBucketsPaginator(client, &s3.ListBucketsInput{
			Prefix:     aws.String(rules.RunPrefix),
			MaxBuckets: aws.Int32(1000),
		}),
		func(o *s3.ListBucketsOutput) []s3types.Bucket { return o.Buckets },
	)
	return slices.DeleteFunc(buckets, func(b s3types.Bucket) bool {
		return !strings.HasPrefix(aws.ToString(b.Name), rules.RunPrefix)
	}), err
}

// bucketRun returns the value of the run tag of a bucket. A bucket without
// tags has none. The EKS role cannot read the tags of a bucket, and its run
// has no bucket.
func bucketRun(ctx context.Context, client S3, name string) (string, error) {
	out, err := client.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: aws.String(name)})
	if awskit.IsNotConfigured(err) || awskit.IsAccessDenied(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return runTag(out.TagSet, s3Tag), nil
}

func (p *Pass) deleteBucket(ctx context.Context, client S3, name string) error {
	bucket := aws.String(name)
	for deadline := time.Now().Add(bucketTime); p.Wait || time.Now().Before(deadline); {
		page, err := client.ListObjectVersions(
			ctx,
			// Without the encoding, a key that XML cannot hold fails the listing.
			&s3.ListObjectVersionsInput{
				Bucket: bucket, MaxKeys: aws.Int32(500), EncodingType: s3types.EncodingTypeUrl,
			},
		)
		if err != nil {
			return err
		}
		objects := make([]s3types.ObjectIdentifier, 0, len(page.Versions)+len(page.DeleteMarkers))
		for _, version := range page.Versions {
			objects = append(objects, s3types.ObjectIdentifier{Key: version.Key, VersionId: version.VersionId})
		}
		for _, marker := range page.DeleteMarkers {
			objects = append(objects, s3types.ObjectIdentifier{Key: marker.Key, VersionId: marker.VersionId})
		}
		if err := decodeKeys(objects); err != nil {
			return err
		}
		if len(objects) == 0 {
			_, err := client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: bucket})
			return err
		}

		out, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: bucket,
			Delete: &s3types.Delete{Objects: objects, Quiet: aws.Bool(true)},
		})
		if err != nil {
			return err
		}
		if len(out.Errors) > 0 {
			first := out.Errors[0]
			return fmt.Errorf(
				"%d objects not deleted, first: %s: %s %s",
				len(out.Errors),
				aws.ToString(first.Key),
				aws.ToString(first.Code),
				aws.ToString(first.Message),
			)
		}
	}
	p.Log("later pass: bucket " + name + " still has objects")
	return nil
}

// decodeKeys replaces the URL-encoded keys of objects by their keys. The SDK
// sends another key in place of one that XML cannot hold, so such a key is an
// error.
func decodeKeys(objects []s3types.ObjectIdentifier) error {
	for i := range objects {
		key, err := url.QueryUnescape(aws.ToString(objects[i].Key))
		if err != nil {
			return fmt.Errorf("decoding the key %q: %w", aws.ToString(objects[i].Key), err)
		}
		if !utf8.ValidString(key) || strings.ContainsFunc(key, func(r rune) bool {
			return r < ' ' && r != '\t' && r != '\n' && r != '\r' || r == 0xFFFE || r == 0xFFFF
		}) {
			return fmt.Errorf("the key %q cannot be in a delete request", key)
		}
		objects[i].Key = aws.String(key)
	}
	return nil
}
