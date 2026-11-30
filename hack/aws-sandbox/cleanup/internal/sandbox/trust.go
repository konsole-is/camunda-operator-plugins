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
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
)

const providerPart = ":oidc-provider/"

// trustStatement is the part of a statement of a trust policy that the trust
// rule reads.
type trustStatement struct {
	Effect       string
	Principal    json.RawMessage
	NotPrincipal json.RawMessage
}

// oneOrMany is a JSON value that holds one T or a list of T.
type oneOrMany[T any] []T

func (o *oneOrMany[T]) UnmarshalJSON(data []byte) error {
	if bytes.HasPrefix(data, []byte("[")) {
		return json.Unmarshal(data, (*[]T)(o))
	}
	var one T
	if err := json.Unmarshal(data, &one); err != nil {
		return err
	}
	*o = oneOrMany[T]{one}
	return nil
}

// foreignTrust reports whether an Allow statement of the trust policy document
// trusts a principal that no run trusts: anyone, another account, an identity
// provider of another account or of a host of untrusted_provider_hosts, or a
// service that is not in trusted_services. A role of a run trusts only the
// OIDC issuer of its kind cluster or EKS Pod Identity. The document is the
// percent-encoded JSON of IAM. An empty document trusts no one.
func foreignTrust(document, account string) (bool, error) {
	if document == "" {
		return false, nil
	}
	decoded, err := url.PathUnescape(document)
	if err != nil {
		return false, fmt.Errorf("decoding the trust policy: %w", err)
	}

	var policy struct {
		Statement oneOrMany[trustStatement]
	}
	if err := json.Unmarshal([]byte(decoded), &policy); err != nil {
		return false, fmt.Errorf("parsing the trust policy: %w", err)
	}

	for _, statement := range policy.Statement {
		if statement.Effect != "Allow" {
			continue
		}
		if statement.NotPrincipal != nil || !bytes.HasPrefix(statement.Principal, []byte("{")) {
			return true, nil
		}

		var principals map[string]oneOrMany[string]
		if err := json.Unmarshal(statement.Principal, &principals); err != nil {
			return false, fmt.Errorf("parsing the principals of the trust policy: %w", err)
		}
		for kind, values := range principals {
			if slices.ContainsFunc(values, func(v string) bool { return !trusted(kind, v, account) }) {
				return true, nil
			}
		}
	}

	return false, nil
}

func trusted(kind, value, account string) bool {
	switch kind {
	case "AWS":
		return value == account || ownARN(value, account)
	case "Federated":
		return ownARN(value, account) && strings.Contains(value, providerPart) &&
			!slices.ContainsFunc(rules.UntrustedProviderHosts, func(host string) bool {
				return strings.HasSuffix(value, providerPart+host)
			})
	case "Service":
		return slices.Contains(rules.TrustedServices, value)
	default:
		return false
	}
}

func ownARN(value, account string) bool {
	parsed, err := arn.Parse(value)
	return err == nil && strings.HasPrefix(parsed.Partition, "aws") &&
		(parsed.Service == "iam" || parsed.Service == "sts") && parsed.AccountID == account
}
