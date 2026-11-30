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

package gatewayaccess

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/konsole-is/camunda-operator-plugins/pkg/pluginkit"
)

func TestStaleRoutes_ReturnsRoutesThatAreNotWanted(t *testing.T) {
	http := func(name string) client.Object {
		return &gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: name}}
	}
	grpc := func(name string) client.Object {
		return &gatewayv1.GRPCRoute{ObjectMeta: metav1.ObjectMeta{Name: name}}
	}

	live := []client.Object{http("a"), grpc("a-grpc"), http("a-optimize")}
	desired := []client.Object{http("a"), grpc("a-grpc")}
	assert.Equal(t, []client.Object{http("a-optimize")}, StaleRoutes(live, desired))

	// A GRPCRoute and an HTTPRoute with one name are two routes.
	assert.Equal(t, []client.Object{grpc("a")}, StaleRoutes([]client.Object{grpc("a")}, []client.Object{http("a")}))
	assert.Empty(t, StaleRoutes(live, live))
}

func TestDeleteRoutes_DeletesOnlyTheListedRoute(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, gatewayv1.Install(scheme))
	var preconditions *metav1.Preconditions
	// The fake client does not check preconditions, so the interceptor
	// answers as the API server does for a route that replaced the listed one.
	c := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(_ context.Context, _ client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			var o client.DeleteOptions
			o.ApplyOptions(opts)
			preconditions = o.Preconditions
			return apierrors.NewConflict(schema.GroupResource{Resource: "httproutes"}, obj.GetName(), nil)
		},
	}).Build()
	listed := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "orders-access", UID: "listed"},
	}

	err := deleteRoutes(context.Background(), c, pluginkit.Request[Params, map[string]string]{},
		[]client.Object{listed}, "whose endpoint is gone")
	require.Error(t, err)
	assert.True(t, apierrors.IsConflict(err), err)
	require.NotNil(t, preconditions)
	assert.Equal(t, listed.UID, *preconditions.UID)
}

// policyTargeting returns a policy of the kind gvk named name whose target is
// the HTTPRoute route.
func policyTargeting(gvk schema.GroupVersionKind, name, route string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"targetRefs": []any{map[string]any{"group": gatewayv1.GroupName, "kind": "HTTPRoute", "name": route}},
	}}}
	u.SetGroupVersionKind(gvk)
	u.SetName(name)
	return u
}

// staleOf returns StalePolicies for the Gateway of validParams under
// testController.
func staleOf(live, desired []*unstructured.Unstructured, going ...client.Object) []*unstructured.Unstructured {
	return StalePolicies(live, desired, going, ParentRef(validParams()), testController)
}

// acceptedPolicy returns the live copy of desired that testController accepted.
func acceptedPolicy(t *testing.T, desired *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	return livePolicy(t, desired, 1, ancestor(testController, metav1.ConditionTrue, "Accepted", 1))
}

func TestStalePolicies_ReturnsTheOldKindOnceTheReplacementIsAccepted(t *testing.T) {
	old := policyTargeting(examplePolicy, "a-policy", "a")
	replacement := policyTargeting(secondPolicy, "a-policy", "a")

	got := staleOf(
		[]*unstructured.Unstructured{old, acceptedPolicy(t, replacement)},
		[]*unstructured.Unstructured{replacement},
	)

	assert.Equal(t, []*unstructured.Unstructured{old}, got)
}

func TestStalePolicies_KeepsTheOldKindUntilTheReplacementIsAccepted(t *testing.T) {
	old := policyTargeting(examplePolicy, "a-policy", "a")
	replacement := policyTargeting(secondPolicy, "a-policy", "a")
	terminating := acceptedPolicy(t, replacement)
	terminating.SetDeletionTimestamp(new(metav1.Now()))
	otherSpec := acceptedPolicy(t, replacement)
	require.NoError(t, unstructured.SetNestedField(otherSpec.Object, []any{}, "spec", "targetRefs"))

	for name, live := range map[string]*unstructured.Unstructured{
		"without a report": livePolicy(t, replacement, 1),
		"refused": livePolicy(
			t,
			replacement,
			1,
			ancestor(testController, metav1.ConditionFalse, "Conflicted", 1),
		),
		"accepted in an older generation": livePolicy(
			t,
			replacement,
			2,
			ancestor(testController, metav1.ConditionTrue, "Accepted", 1),
		),
		"accepted by another controller": livePolicy(
			t,
			replacement,
			1,
			ancestor("other.example/controller", metav1.ConditionTrue, "Accepted", 1),
		),
		"with another spec": otherSpec,
		"terminating":       terminating,
	} {
		got := staleOf([]*unstructured.Unstructured{old, live}, []*unstructured.Unstructured{replacement})
		assert.Empty(t, got, name)
	}

	assert.Empty(
		t,
		staleOf([]*unstructured.Unstructured{old}, []*unstructured.Unstructured{replacement}),
		"not applied yet",
	)
}

func TestStalePolicies_KeepsTheOldKindWhileTheGatewayIsNotFound(t *testing.T) {
	old := policyTargeting(examplePolicy, "a-policy", "a")
	replacement := policyTargeting(secondPolicy, "a-policy", "a")

	got := StalePolicies(
		[]*unstructured.Unstructured{old, acceptedPolicy(t, replacement)},
		[]*unstructured.Unstructured{replacement},
		nil,
		ParentRef(validParams()),
		"",
	)

	assert.Empty(t, got)
}

func TestStalePolicies_KeepsADroppedKindUntilEveryRemainingKindOfItsRouteIsAccepted(t *testing.T) {
	dropped := policyTargeting(examplePolicy, "a-policy", "a")
	first := policyTargeting(secondPolicy, "a-policy", "a")
	second := policyTargeting(otherGroupPolicy, "a-policy", "a")
	desired := []*unstructured.Unstructured{first, second}
	refused := livePolicy(t, second, 1, ancestor(testController, metav1.ConditionFalse, "Invalid", 1))

	assert.Empty(t, staleOf([]*unstructured.Unstructured{dropped, acceptedPolicy(t, first), refused}, desired))
	assert.Equal(
		t,
		[]*unstructured.Unstructured{dropped},
		staleOf([]*unstructured.Unstructured{dropped, acceptedPolicy(t, first), acceptedPolicy(t, second)}, desired),
	)
}

func TestStalePolicies_APolicyOfAnotherRouteDoesNotKeepIt(t *testing.T) {
	old := policyTargeting(examplePolicy, "a-policy", "a")
	replacement := policyTargeting(secondPolicy, "a-policy", "a")
	elsewhere := policyTargeting(secondPolicy, "b-policy", "b")

	got := staleOf(
		[]*unstructured.Unstructured{old, acceptedPolicy(t, replacement)},
		[]*unstructured.Unstructured{replacement, elsewhere},
	)

	assert.Equal(t, []*unstructured.Unstructured{old}, got)
}

func TestStalePolicies_AKindOfAnotherGroupIsAnotherPolicy(t *testing.T) {
	old := policyTargeting(examplePolicy, "a-policy", "a")
	replacement := policyTargeting(otherGroupPolicy, "a-policy", "a")

	got := staleOf(
		[]*unstructured.Unstructured{old, acceptedPolicy(t, replacement)},
		[]*unstructured.Unstructured{replacement},
	)

	assert.Equal(t, []*unstructured.Unstructured{old}, got)
}

func TestStalePolicies_ANewVersionOfItsKindIsTheSamePolicy(t *testing.T) {
	alpha := policyTargeting(examplePolicy, "a-policy", "a")
	stable := policyTargeting(examplePolicy.GroupKind().WithVersion("v1"), "a-policy", "a")
	dropped := policyTargeting(secondPolicy, "a-policy", "a")

	got := staleOf(
		[]*unstructured.Unstructured{acceptedPolicy(t, alpha), dropped},
		[]*unstructured.Unstructured{stable},
	)

	assert.Equal(t, []*unstructured.Unstructured{dropped}, got)
}

func TestStalePolicies_KeepsThePolicyOfARouteThatIsStillGoing(t *testing.T) {
	policy := policyTargeting(examplePolicy, "a-optimize-policy", "a-optimize")
	going := &gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: "a-optimize"}}

	assert.Empty(t, staleOf([]*unstructured.Unstructured{policy}, nil, going))
}

func TestStalePolicies_TheGoingRouteOfAnotherKindDoesNotKeepIt(t *testing.T) {
	policy := policyTargeting(examplePolicy, "a-policy", "a")
	going := &gatewayv1.GRPCRoute{ObjectMeta: metav1.ObjectMeta{Name: "a"}}

	got := staleOf([]*unstructured.Unstructured{policy}, nil, going)

	assert.Equal(t, []*unstructured.Unstructured{policy}, got)
}

func TestStalePolicies_PolicyOfARouteWithoutTemplatesIsStale(t *testing.T) {
	policy := policyTargeting(examplePolicy, "a-policy", "a")

	got := staleOf([]*unstructured.Unstructured{policy}, nil)

	assert.Equal(t, []*unstructured.Unstructured{policy}, got)
}
