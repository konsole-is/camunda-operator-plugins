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

package pluginkit

import (
	"context"
	"fmt"
	"maps"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	pluginsv1alpha1 "github.com/konsole-is/camunda-operator/api/plugins/v1alpha1"
)

// ownership is what ties an applied object to its request, beside the
// registration and request labels.
type ownership int

const (
	// ownedByReference is a namespaced object with a controller owner reference.
	ownedByReference ownership = iota
	// ownedByLabels is a namespaced object of a kind of Config.OwnsByLabels.
	ownedByLabels
	// clusterScoped is an object with the request namespace label.
	clusterScoped
)

// prepareOwned returns a copy of obj, ready to apply for req: without its
// status, and with the registration and request labels added to its own. A
// namespaced object goes to the namespace of req when it names none. Only an
// object that is ownedByReference gets a controller owner reference to req,
// and only a clusterScoped one gets the request namespace label. A namespaced
// object in another namespace, and a cluster-scoped object with a namespace,
// are errors.
func prepareOwned(
	req *pluginsv1alpha1.PluginRequest,
	obj client.Object,
	owned ownership,
	scheme *runtime.Scheme,
) (*unstructured.Unstructured, error) {
	gvk, err := apiutil.GVKForObject(obj, scheme)
	if err != nil {
		return nil, fmt.Errorf("finding the kind of %T %q: %w", obj, obj.GetName(), err)
	}

	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj.DeepCopyObject())
	if err != nil {
		return nil, fmt.Errorf("converting %s %q: %w", gvk.Kind, obj.GetName(), err)
	}

	u := &unstructured.Unstructured{Object: content}
	u.SetGroupVersionKind(gvk)
	delete(u.Object, "status")

	labels := maps.Clone(u.GetLabels())
	if labels == nil {
		labels = map[string]string{}
	}
	labels[pluginsv1alpha1.LabelRegistration] = req.Spec.Registration
	labels[pluginsv1alpha1.LabelRequest] = req.Name
	u.SetLabels(labels)

	if owned == clusterScoped {
		if u.GetNamespace() != "" {
			return nil, fmt.Errorf(
				"%s %q is cluster-scoped and cannot have the namespace %q",
				gvk.Kind,
				u.GetName(),
				u.GetNamespace(),
			)
		}
		maps.Copy(labels, ClusterScopedLabels(req))
		u.SetLabels(labels)
		return u, nil
	}

	switch u.GetNamespace() {
	case "":
		u.SetNamespace(req.Namespace)
	case req.Namespace:
	default:
		return nil, fmt.Errorf(
			"%s %q is in the namespace %q: an object of a request must be in the namespace %q of the request",
			gvk.Kind, u.GetName(), u.GetNamespace(), req.Namespace,
		)
	}

	if owned == ownedByLabels {
		return u, nil
	}

	if err := controllerutil.SetControllerReference(req, u, scheme); err != nil {
		return nil, fmt.Errorf("setting the owner of %s %q: %w", gvk.Kind, u.GetName(), err)
	}

	return u, nil
}

// checkNotForeign returns an error when the live object of the kind, the
// namespace, and the name of obj has a controller other than req, or the
// request label of another request. It reads with reader. Without an owner
// reference in obj, the API server does not refuse the apply over such an
// object.
func checkNotForeign(
	ctx context.Context,
	reader client.Reader,
	req *pluginsv1alpha1.PluginRequest,
	obj *unstructured.Unstructured,
) error {
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(obj.GroupVersionKind())
	err := reader.Get(ctx, client.ObjectKeyFromObject(obj), live)
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("reading %s %q: %w", obj.GetKind(), obj.GetName(), err)
	}

	if controller := metav1.GetControllerOf(live); controller != nil && controller.UID != req.UID {
		return fmt.Errorf(
			"%s %q is controlled by %s %s",
			obj.GetKind(),
			obj.GetName(),
			controller.Kind,
			controller.Name,
		)
	}

	if name := live.GetLabels()[pluginsv1alpha1.LabelRequest]; name != "" && name != req.Name {
		return fmt.Errorf("%s %q belongs to the request %s", obj.GetKind(), obj.GetName(), name)
	}

	return nil
}

// DeleteOwned deletes the object name of the kind of obj in the namespace of
// request when it carries the labels registration and request of request and
// an owner reference to its UID. An object of the name that the plugin did not
// write for this request stays, also one that an Orphan released, and a
// missing object is not an error. It reads with reader, so that it sees the
// object as it is now, and deletes with a UID precondition.
func DeleteOwned(
	ctx context.Context,
	reader client.Reader,
	writer client.Writer,
	request *pluginsv1alpha1.PluginRequest,
	obj client.Object,
	name string,
) error {
	err := reader.Get(ctx, client.ObjectKey{Namespace: request.Namespace, Name: name}, obj)
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("reading %T %q: %w", obj, name, err)
	}

	labels := obj.GetLabels()
	if labels[pluginsv1alpha1.LabelRequest] != request.Name ||
		labels[pluginsv1alpha1.LabelRegistration] != request.Spec.Registration ||
		!slices.ContainsFunc(obj.GetOwnerReferences(), func(ref metav1.OwnerReference) bool {
			return ref.UID == request.UID
		}) {
		return nil
	}

	uid := obj.GetUID()
	if err := writer.Delete(ctx, obj, client.Preconditions{UID: &uid}); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("deleting %T %q: %w", obj, name, err)
	}
	return nil
}
