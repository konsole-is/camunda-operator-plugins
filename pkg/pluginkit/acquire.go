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

	"github.com/sourcehawk/operator-component-framework/pkg/component/concepts"
	"github.com/sourcehawk/operator-component-framework/pkg/recording"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/util/csaupgrade"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pluginsv1alpha1 "github.com/konsole-is/camunda-operator/api/plugins/v1alpha1"
)

// createManager is the field manager that creates the objects of
// Config.OwnsByLabels.
const createManager = FieldManager + "/create"

// acquireByLabels makes sure that each object of objs that is ownedByLabels
// exists and belongs to request, and returns the UIDs of these objects. It
// creates an object that does not exist, and changes only the managed fields
// of an object that exists, so that the apply of the component outputs removes
// a field of the create that objs no longer has. An object that
// checkBelongsTo refuses is an error. An AlreadyExists or a Conflict error
// means that another writer came first.
func (r *reconciler[P, I]) acquireByLabels(
	ctx context.Context,
	request *pluginsv1alpha1.PluginRequest,
	objs []ownedObject,
) (map[objectKey]types.UID, error) {
	uids := map[objectKey]types.UID{}
	for _, o := range objs {
		if o.owned != ownedByLabels {
			continue
		}

		live, err := r.getOrCreate(ctx, request, o.Unstructured)
		if err != nil {
			return nil, err
		}

		if err := r.handOverManagedFields(ctx, request, live); err != nil {
			return nil, err
		}
		uids[keyOf(live)] = live.GetUID()
	}
	return uids, nil
}

// getOrCreate returns the live object of obj, which must belong to request,
// or creates obj with an event on request.
func (r *reconciler[P, I]) getOrCreate(
	ctx context.Context,
	request *pluginsv1alpha1.PluginRequest,
	obj *unstructured.Unstructured,
) (*unstructured.Unstructured, error) {
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(obj.GroupVersionKind())
	err := r.reader.Get(ctx, client.ObjectKeyFromObject(obj), live)
	switch {
	case err == nil:
		return live, checkBelongsTo(request, live)
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("reading %s %q: %w", obj.GetKind(), obj.GetName(), err)
	}

	created := obj.DeepCopy()
	if err := r.client.Create(ctx, created, client.FieldOwner(createManager)); err != nil {
		return nil, fmt.Errorf("creating %s %q: %w", obj.GetKind(), obj.GetName(), err)
	}
	recording.RecordApplyOperationEvent(r.events, concepts.ConvergingOperationCreated, created, request)
	return created, nil
}

// handOverManagedFields gives the fields that createManager owns on live to
// the field manager of the component outputs of request. The patch carries the
// resourceVersion of live.
func (r *reconciler[P, I]) handOverManagedFields(
	ctx context.Context,
	request *pluginsv1alpha1.PluginRequest,
	live *unstructured.Unstructured,
) error {
	patch, err := csaupgrade.UpgradeManagedFieldsPatch(
		live,
		sets.New(createManager),
		outputsFieldManager(request),
	)
	if err != nil {
		return fmt.Errorf("reading the managed fields of %s %q: %w", live.GetKind(), live.GetName(), err)
	}
	if patch == nil {
		return nil
	}

	if err := r.client.Patch(
		ctx,
		live,
		client.RawPatch(types.JSONPatchType, patch),
		client.FieldOwner(createManager),
	); err != nil {
		return fmt.Errorf("handing over the managed fields of %s %q: %w", live.GetKind(), live.GetName(), err)
	}
	return nil
}

// outputsFieldManager is the field manager with which the component framework
// applies the component outputs of request.
func outputsFieldManager(request *pluginsv1alpha1.PluginRequest) string {
	return fmt.Sprintf("%s/%s/%s", request.GetKind(), outputsComponent, request.GetUID())
}

// checkBelongsTo returns an error when live has an owner reference to an owner
// other than request, or the request label of another request. An object
// without the request label belongs to request only when the component outputs
// of request applied it.
func checkBelongsTo(request *pluginsv1alpha1.PluginRequest, live *unstructured.Unstructured) error {
	for _, ref := range live.GetOwnerReferences() {
		if ref.UID != request.UID {
			return fmt.Errorf(
				"%s %q has an owner reference to %s %s",
				live.GetKind(),
				live.GetName(),
				ref.Kind,
				ref.Name,
			)
		}
	}

	switch name := live.GetLabels()[pluginsv1alpha1.LabelRequest]; {
	case name == request.Name:
		return nil
	case name != "":
		return fmt.Errorf("%s %q belongs to the request %s", live.GetKind(), live.GetName(), name)
	}

	for _, entry := range live.GetManagedFields() {
		if entry.Operation == metav1.ManagedFieldsOperationApply && entry.Manager == outputsFieldManager(request) {
			return nil
		}
	}
	return fmt.Errorf(
		"%s %q exists without the label %s of the request",
		live.GetKind(),
		live.GetName(),
		pluginsv1alpha1.LabelRequest,
	)
}

// objectKey identifies a namespaced object of any kind.
type objectKey struct {
	schema.GroupKind
	client.ObjectKey
}

func keyOf(obj client.Object) objectKey {
	return objectKey{
		GroupKind: obj.GetObjectKind().GroupVersionKind().GroupKind(),
		ObjectKey: client.ObjectKeyFromObject(obj),
	}
}

// uidClient patches an object of uids only while the live object has that UID.
// Otherwise the patch fails with a conflict, also when no object exists.
type uidClient struct {
	client.Client
	uids map[objectKey]types.UID
}

func (c uidClient) Patch(
	ctx context.Context,
	obj client.Object,
	patch client.Patch,
	opts ...client.PatchOption,
) error {
	if uid, ok := c.uids[keyOf(obj)]; ok {
		obj.SetUID(uid)
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}
