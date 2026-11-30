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

package pluginkit_test

import (
	"context"
	"errors"
	"maps"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	pluginsv1alpha1 "github.com/konsole-is/camunda-operator/api/plugins/v1alpha1"
	v1 "github.com/konsole-is/camunda-operator/api/v1"

	"github.com/konsole-is/camunda-operator-plugins/pkg/pluginkit"
)

// The registration of the labels plugin, and the name of its object.
const (
	labelsRegistrationName = "labels-plugin"
	labelsObjectName       = "labeled"
)

var _ = Describe("an object of Config.OwnsByLabels", func() {
	It("gets the labels of the request and no owner reference", func() {
		request := createRequest("labels-apply", forLabelsPlugin)
		waitReady(request)

		cm := readLabeled(Default, request)
		Expect(cm.Labels).To(Equal(map[string]string{
			pluginsv1alpha1.LabelRegistration: labelsRegistrationName,
			pluginsv1alpha1.LabelRequest:      testRequestName,
		}))
		Expect(cm.OwnerReferences).To(BeEmpty())
	})

	It("is applied again when it is deleted, changed, or loses its labels", func() {
		request := createRequest("labels-watch", forLabelsPlugin)
		waitReady(request)

		Expect(k8s.Delete(ctx, readLabeled(Default, request))).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(readLabeled(g, request).Data).To(HaveKeyWithValue("value", wantedValue))
		}).Should(Succeed())

		changeLabeled(request, func(cm *corev1.ConfigMap) { cm.Data["value"] = "changed" })
		Eventually(func(g Gomega) {
			g.Expect(readLabeled(g, request).Data).To(HaveKeyWithValue("value", wantedValue))
		}).Should(Succeed())

		changeLabeled(request, func(cm *corev1.ConfigMap) { cm.Labels = nil })
		Eventually(func(g Gomega) {
			g.Expect(readLabeled(g, request).Labels).To(HaveKeyWithValue(pluginsv1alpha1.LabelRequest, testRequestName))
		}).Should(Succeed())
	})

	It("loses the owner reference that pluginkit applied when its kind was in Owns", func() {
		request := createRequest("labels-migrate", forLabelsPlugin)
		waitReady(request)

		applyOwnerReference(request)

		Eventually(func(g Gomega) {
			g.Expect(readLabeled(g, request).OwnerReferences).To(BeEmpty())
		}).Should(Succeed())
	})

	It("is refused while it belongs to another request", func() {
		first := createRequest("labels-taken", forLabelsPlugin)
		waitReady(first)
		second := first.DeepCopy()
		second.ObjectMeta = metav1.ObjectMeta{Namespace: first.Namespace, Name: "payments-test", Labels: first.Labels}
		Expect(k8s.Create(ctx, second)).To(Succeed())

		Eventually(func(g Gomega) {
			ready := condition(g, second, v1.ConditionReady)
			g.Expect(ready.Reason).To(Equal(pluginkit.ReasonReconcileError))
			g.Expect(ready.Message).To(Equal(`ConfigMap "labeled" belongs to the request orders-test`))
		}).Should(Succeed())
		Expect(readLabeled(Default, first).Labels).To(HaveKeyWithValue(pluginsv1alpha1.LabelRequest, first.Name))
		Expect(condition(Default, first, v1.ConditionReady).Status).To(Equal(metav1.ConditionTrue))
	})

	DescribeTable(
		"is refused while another object owns it",
		func(namespace string, labels map[string]string, controller bool) {
			request := createRequest(namespace, forLabelsPlugin, func(r *pluginsv1alpha1.PluginRequest) {
				Expect(k8s.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
					Namespace: r.Namespace,
					Name:      labelsObjectName,
					Labels:    labels,
					OwnerReferences: []metav1.OwnerReference{
						{
							APIVersion: "apps/v1",
							Kind:       "Deployment",
							Name:       "web",
							UID:        "uid-of-web",
							Controller: &controller,
						},
					},
				}})).To(Succeed())
			})

			Eventually(func(g Gomega) {
				for _, conditionType := range []string{pluginsv1alpha1.ConditionOutputsReady, v1.ConditionReady} {
					c := condition(g, request, conditionType)
					g.Expect(c.Reason).To(Equal(pluginkit.ReasonReconcileError))
					g.Expect(c.Message).To(Equal(`ConfigMap "labeled" has an owner reference to Deployment web`))
				}
			}).Should(Succeed())
			Expect(readLabeled(Default, request).Data).To(BeEmpty())
		},
		Entry("as its controller", "labels-controlled", nil, true),
		Entry("without controlling it", "labels-referenced", nil, false),
		Entry(
			"without controlling it, and it has the labels of the request",
			"labels-referenced-ours",
			map[string]string{
				pluginsv1alpha1.LabelRegistration: labelsRegistrationName,
				pluginsv1alpha1.LabelRequest:      testRequestName,
			},
			false,
		),
	)

	It("is refused while it exists without the label of a request", func() {
		request := createRequest("labels-unlabeled", forLabelsPlugin, func(r *pluginsv1alpha1.PluginRequest) {
			Expect(k8s.Create(ctx, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: r.Namespace, Name: labelsObjectName},
			})).To(Succeed())
		})

		Eventually(func(g Gomega) {
			ready := condition(g, request, v1.ConditionReady)
			g.Expect(ready.Reason).To(Equal(pluginkit.ReasonReconcileError))
			g.Expect(ready.Message).To(Equal(
				`ConfigMap "labeled" exists without the label plugins.camunda.io/request of the request`))
		}).Should(Succeed())
		cm := readLabeled(Default, request)
		Expect(cm.Labels).To(BeEmpty())
		Expect(cm.Data).To(BeEmpty())
	})

	It("is taken over by a later request of the same name", func() {
		first := createRequest("labels-again", forLabelsPlugin, func(r *pluginsv1alpha1.PluginRequest) {
			r.Spec.DeletionPolicy = pluginsv1alpha1.DeletionPolicyOrphan
		})
		waitReady(first)
		kept := readLabeled(Default, first).UID
		second := first.DeepCopy()
		second.ObjectMeta = metav1.ObjectMeta{Namespace: first.Namespace, Name: first.Name, Labels: first.Labels}
		Expect(k8s.Delete(ctx, first)).To(Succeed())
		Eventually(gone(first)).Should(BeTrue())

		Expect(k8s.Create(ctx, second)).To(Succeed())

		waitReady(second)
		Expect(readLabeled(Default, second).UID).To(Equal(kept))
	})

	It("keeps the object of another request that came between the read and the create", func() {
		const ns = "labels-race-create"
		labeledWrites.before(ns, func(client.Object, client.Patch) error {
			return k8s.Create(ctx, labeledOf(ns, "payments-test"))
		})
		request := createRequest(ns, forLabelsPlugin)

		Eventually(func(g Gomega) {
			g.Expect(condition(g, request, v1.ConditionReady).Message).
				To(Equal(`ConfigMap "labeled" belongs to the request payments-test`))
		}).Should(Succeed())
		cm := readLabeled(Default, request)
		Expect(cm.Labels).To(HaveKeyWithValue(pluginsv1alpha1.LabelRequest, "payments-test"))
		Expect(cm.Data).To(Equal(map[string]string{"value": "payments"}))
	})

	It("keeps the object of another request that replaced it between the read and the apply", func() {
		const ns = "labels-race-replace"
		request := createRequest(ns, forLabelsPlugin)
		waitReady(request)
		replaced := make(chan error, 1)
		labeledWrites.before(ns, func(client.Object, client.Patch) error {
			err := k8s.Delete(ctx, readLabeled(Default, request))
			if err == nil {
				err = k8s.Create(ctx, labeledOf(ns, "payments-test"))
			}
			replaced <- err
			return err
		})

		changeLabeled(request, func(cm *corev1.ConfigMap) { cm.Data["value"] = "changed" })
		Eventually(replaced).Should(Receive(Succeed()))

		Eventually(func(g Gomega) {
			g.Expect(condition(g, request, v1.ConditionReady).Message).
				To(Equal(`ConfigMap "labeled" belongs to the request payments-test`))
		}).Should(Succeed())
		cm := readLabeled(Default, request)
		Expect(cm.Labels).To(HaveKeyWithValue(pluginsv1alpha1.LabelRequest, "payments-test"))
		Expect(cm.Data).To(Equal(map[string]string{"value": "payments"}))
	})

	It("loses a field that the plugin set at its create and then drops", func() {
		labeled.setData(map[string]string{"value": wantedValue, "extra": "set"})
		DeferCleanup(func() { labeled.setData(nil) })
		request := createRequest("labels-field", forLabelsPlugin)
		waitReady(request)
		created := readLabeled(Default, request)
		Expect(created.Data).To(HaveKey("extra"))
		Expect(created.ManagedFields).To(ConsistOf(HaveField("Operation", metav1.ManagedFieldsOperationApply)))

		labeled.setData(nil)
		updateRequest(request, func(r *pluginsv1alpha1.PluginRequest) { r.Labels["touched"] = "yes" })

		Eventually(func(g Gomega) {
			cm := readLabeled(g, request)
			g.Expect(cm.Data).To(Equal(map[string]string{"value": wantedValue}))
			g.Expect(cm.UID).To(Equal(created.UID))
		}).Should(Succeed())
	})

	It("loses a field that the plugin drops after a stop between the create and the apply", func() {
		const ns = "labels-crash"
		labeled.setData(map[string]string{"value": wantedValue, "extra": "set"})
		DeferCleanup(func() { labeled.setData(nil) })
		stopped := make(chan struct{})
		labeledWrites.before(ns, func(_ client.Object, patch client.Patch) error {
			if patch == nil {
				return errNextWrite
			}
			labeled.setData(nil)
			close(stopped)
			return errors.New("the plugin stopped")
		})
		request := createRequest(ns, forLabelsPlugin)
		Eventually(stopped).Should(BeClosed())
		created := readLabeled(Default, request)
		Expect(created.Data).To(HaveKey("extra"), "the create wrote the whole object")

		waitReady(request)

		cm := readLabeled(Default, request)
		Expect(cm.UID).To(Equal(created.UID))
		Expect(cm.Data).To(Equal(map[string]string{"value": wantedValue}))
		Expect(cm.ManagedFields).To(ConsistOf(HaveField("Operation", metav1.ManagedFieldsOperationApply)))
	})

	It("is released by the Orphan policy when it still has an owner reference", func() {
		request := createRequest("labels-orphan", forLabelsPlugin, func(r *pluginsv1alpha1.PluginRequest) {
			r.Spec.DeletionPolicy = pluginsv1alpha1.DeletionPolicyOrphan
		})
		waitReady(request)
		labeled.setErr(errors.New("not yet"))
		DeferCleanup(func() { labeled.setErr(nil) })

		// The failing Orphan holds the request, so that no reconcile applies
		// the object again.
		Expect(k8s.Delete(ctx, request)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(condition(g, request, v1.ConditionReady).Reason).To(Equal(pluginkit.ReasonDeleteFailed))
		}).Should(Succeed())
		applyOwnerReference(request)
		labeled.setErr(nil)

		Eventually(gone(request)).Should(BeTrue())
		Expect(readLabeled(Default, request).OwnerReferences).To(BeEmpty())
	})

	It("cannot be cluster-scoped", func() {
		mgr, err := ctrl.NewManager(testEnv.Config, ctrl.Options{
			Scheme:                 k8s.Scheme(),
			HealthProbeBindAddress: "0",
			Metrics:                metricsserver.Options{BindAddress: "0"},
		})
		Expect(err).NotTo(HaveOccurred())

		err = pluginkit.Setup(mgr, pluginkit.Config{
			Name:          "cluster-scoped-plugin",
			Registrations: []pluginsv1alpha1.PluginRegistration{labelsRegistration()},
			OwnsByLabels:  []client.Object{&storagev1.StorageClass{}},
		}, &labelsPlugin{})

		Expect(err).To(MatchError(ContainSubstring("OwnsByLabels[0] is cluster-scoped")))
	})
})

// labelsPlugin writes one ConfigMap with the same name for each request. Its
// kind is in OwnsByLabels.
type labelsPlugin struct {
	mu sync.Mutex
	// err is the error of Delete and of Orphan.
	err error
	// data is the data of the ConfigMap. Nil is the wanted value only.
	data map[string]string
}

func (p *labelsPlugin) setData(data map[string]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.data = data
}

func (p *labelsPlugin) setErr(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

func (p *labelsPlugin) Reconcile(
	context.Context,
	pluginkit.Request[struct{}, map[string]string],
) (pluginkit.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	data := map[string]string{"value": wantedValue}
	if p.data != nil {
		data = maps.Clone(p.data)
	}
	return pluginkit.Result{Objects: []client.Object{&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: labelsObjectName},
		Data:       data,
	}}}, nil
}

func (p *labelsPlugin) Delete(context.Context, pluginkit.Request[struct{}, map[string]string]) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

func (p *labelsPlugin) Orphan(ctx context.Context, req pluginkit.Request[struct{}, map[string]string]) error {
	return p.Delete(ctx, req)
}

// errNextWrite, as the error of a hook of writeHooks, lets the write pass and
// keeps the hook for the next write.
var errNextWrite = errors.New("keep the hook for the next write")

// writeHooks runs a hook before a create or a patch of the labels plugin of
// its object, by namespace.
type writeHooks struct {
	mu    sync.Mutex
	hooks map[string]func(obj client.Object, patch client.Patch) error
}

// before runs hook once, before the next write in namespace. A create has no
// patch. The write fails with the error of hook.
func (w *writeHooks) before(namespace string, hook func(obj client.Object, patch client.Patch) error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hooks == nil {
		w.hooks = map[string]func(client.Object, client.Patch) error{}
	}
	w.hooks[namespace] = hook
}

func (w *writeHooks) run(obj client.Object, patch client.Patch) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	hook := w.hooks[obj.GetNamespace()]
	if hook == nil || obj.GetName() != labelsObjectName {
		return nil
	}

	err := hook(obj, patch)
	if errors.Is(err, errNextWrite) {
		return nil
	}
	delete(w.hooks, obj.GetNamespace())
	return err
}

// newClient is a client.NewClientFunc whose writes run the hooks of w.
func (w *writeHooks) newClient(cfg *rest.Config, opts client.Options) (client.Client, error) {
	c, err := client.NewWithWatch(cfg, opts)
	if err != nil {
		return nil, err
	}
	return interceptor.NewClient(c, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if err := w.run(obj, nil); err != nil {
				return err
			}
			return c.Create(ctx, obj, opts...)
		},
		Patch: func(
			ctx context.Context,
			c client.WithWatch,
			obj client.Object,
			patch client.Patch,
			opts ...client.PatchOption,
		) error {
			if err := w.run(obj, patch); err != nil {
				return err
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}), nil
}

// labeledOf returns the object that the labels plugin of another controller
// writes for the request named request in namespace.
func labeledOf(namespace, request string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      labelsObjectName,
			Labels: map[string]string{
				pluginsv1alpha1.LabelRegistration: labelsRegistrationName,
				pluginsv1alpha1.LabelRequest:      request,
			},
		},
		Data: map[string]string{"value": "payments"},
	}
}

func labelsRegistration() pluginsv1alpha1.PluginRegistration {
	return pluginsv1alpha1.PluginRegistration{
		ObjectMeta: metav1.ObjectMeta{Name: labelsRegistrationName},
		Spec: pluginsv1alpha1.PluginRegistrationSpec{
			Sections: []string{"test"},
			Label:    "Labels plugin",
			Mode:     pluginsv1alpha1.ModeOptional,
			DeletionPolicies: []pluginsv1alpha1.DeletionPolicy{
				pluginsv1alpha1.DeletionPolicyDelete,
				pluginsv1alpha1.DeletionPolicyOrphan,
			},
		},
	}
}

// forLabelsPlugin makes a request of createRequest a request of the labels
// plugin.
func forLabelsPlugin(r *pluginsv1alpha1.PluginRequest) {
	r.Labels[pluginsv1alpha1.LabelRegistration] = labelsRegistrationName
	r.Spec.Registration = labelsRegistrationName
	r.Spec.Parameters = nil
}

func readLabeled(g Gomega, request *pluginsv1alpha1.PluginRequest) *corev1.ConfigMap {
	var cm corev1.ConfigMap
	g.Expect(k8s.Get(ctx, client.ObjectKey{Namespace: request.Namespace, Name: labelsObjectName}, &cm)).To(Succeed())
	return &cm
}

func changeLabeled(request *pluginsv1alpha1.PluginRequest, change func(*corev1.ConfigMap)) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		cm := readLabeled(g, request)
		change(cm)
		g.Expect(k8s.Update(ctx, cm)).To(Succeed())
	}).Should(Succeed())
}

// applyOwnerReference applies the object of request with an owner reference
// to it, as the field manager that applied the object.
func applyOwnerReference(request *pluginsv1alpha1.PluginRequest) {
	GinkgoHelper()
	cm := readLabeled(Default, request)
	Expect(cm.ManagedFields).NotTo(BeEmpty())
	current := readRequest(Default, request)

	owned := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: cm.Namespace,
			Name:      cm.Name,
			Labels:    cm.Labels,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(current, pluginsv1alpha1.GroupVersion.WithKind("PluginRequest")),
			},
		},
		Data: cm.Data,
	}
	manager := client.FieldOwner(cm.ManagedFields[0].Manager)
	//nolint:staticcheck // the repository applies through the deprecated client.Apply patch
	Expect(k8s.Patch(ctx, owned, client.Apply, manager)).To(Succeed())
	Expect(owned.OwnerReferences).To(HaveLen(1))
}
