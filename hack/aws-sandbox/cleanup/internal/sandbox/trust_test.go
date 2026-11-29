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
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const account = "111122223333"

// The trust policies of the tests.
const (
	issuerTrust = `{"Statement": [{"Effect": "Allow", "Action": "sts:AssumeRoleWithWebIdentity", "Principal": {` +
		`"Federated": "arn:aws:iam::111122223333:oidc-provider/b.s3.eu-west-1.amazonaws.com/cpo-ci-1"}}]}`
	podsTrust = `{"Statement": {"Effect": "Allow", "Action": ["sts:AssumeRole"], ` +
		`"Principal": {"Service": "pods.eks.amazonaws.com"}}}`
	foreignAccountTrust = `{"Statement": {"Effect": "Allow", "Action": "sts:AssumeRole", ` +
		`"Principal": {"AWS": "arn:aws:iam::999999999999:root"}}}`
)

func allow(principal string) string {
	return `{"Statement": [{"Effect": "Allow", "Principal": ` + principal + `}]}`
}

func TestTrustsOfRuns(t *testing.T) {
	for name, document := range map[string]string{
		"the issuer of a run":      issuerTrust,
		"EKS Pod Identity":         podsTrust,
		"no document":              "",
		"no statement":             `{}`,
		"a deny":                   `{"Statement": [{"Effect": "Deny", "Principal": "*"}]}`,
		"a role of the account":    allow(`{"AWS": "arn:aws:iam::111122223333:role/a"}`),
		"a session of the account": allow(`{"AWS": ["arn:aws:sts::111122223333:assumed-role/a/b"]}`),
		"the account":              allow(`{"AWS": "111122223333"}`),
		"another partition":        allow(`{"AWS": "arn:aws-cn:iam::111122223333:root"}`),
		"an escaped document":      url.PathEscape(issuerTrust),
	} {
		foreign, err := foreignTrust(document, account)
		require.NoError(t, err, name)
		assert.False(t, foreign, name)
	}
}

func TestTrustsOfNoRun(t *testing.T) {
	for name, document := range map[string]string{
		"anyone":                   allow(`"*"`),
		"anyone as an AWS account": allow(`{"AWS": "*"}`),
		"another account":          allow(`{"AWS": "arn:aws:iam::999999999999:root"}`),
		"another account by ID":    allow(`{"AWS": "999999999999"}`),
		"another service":          allow(`{"Service": "ec2.amazonaws.com"}`),
		"one more service":         allow(`{"Service": ["pods.eks.amazonaws.com", "ec2.amazonaws.com"]}`),
		"one more kind":            allow(`{"Service": "pods.eks.amazonaws.com", "AWS": "999999999999"}`),
		"GitHub": allow(
			`{"Federated": "arn:aws:iam::111122223333:oidc-provider/token.actions.githubusercontent.com"}`,
		),
		"a provider of another account": allow(`{"Federated": "arn:aws:iam::999999999999:oidc-provider/example.com"}`),
		"Cognito":                       allow(`{"Federated": "cognito-identity.amazonaws.com"}`),
		"a SAML provider":               allow(`{"Federated": "arn:aws:iam::111122223333:saml-provider/a"}`),
		"a principal of another kind":   allow(`{"CanonicalUser": "a"}`),
		"a not-principal":               `{"Statement": [{"Effect": "Allow", "NotPrincipal": {"AWS": "111122223333"}}]}`,
		"a not-principal beside a principal": `{"Statement": [{"Effect": "Allow", "NotPrincipal": {"AWS": "1"},` +
			`"Principal": {"AWS": "111122223333"}}]}`,
		"no principal": `{"Statement": [{"Effect": "Allow"}]}`,
		"a second statement": `{"Statement": [{"Effect": "Allow", "Principal": {"AWS": "111122223333"}},` +
			`{"Effect": "Allow", "Principal": "*"}]}`,
		"an escaped document": url.PathEscape(foreignAccountTrust),
	} {
		foreign, err := foreignTrust(document, account)
		require.NoError(t, err, name)
		assert.True(t, foreign, name)
	}
}

func TestTrustThatNoOneCanReadIsAnError(t *testing.T) {
	for _, document := range []string{"{", "%zz", allow(`{"AWS": 1}`), `{"Statement": "a"}`} {
		_, err := foreignTrust(document, account)
		assert.Error(t, err, document)
	}
}
