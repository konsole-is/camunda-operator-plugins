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
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	pluginsv1alpha1 "github.com/konsole-is/camunda-operator/api/plugins/v1alpha1"
)

// Setup adds the plugin to mgr: a Publisher of the registrations of cfg, and
// a controller named cfg.Name that serves each PluginRequest whose
// registration label names one of them. The scheme of mgr must hold the
// plugins.camunda.io kinds and each kind of cfg.Owns, cfg.OwnsByLabels, and
// cfg.Watches, except a kind of cfg.Owns or cfg.OwnsByLabels given as an
// *unstructured.Unstructured. Setup refuses a cfg without a name or without a
// registration, a negative Resync, a Watch without an Object or a Requests
// function, an OwnsByLabels kind that is cluster-scoped or also in Owns, and a
// nil plugin.
func Setup[P, I any](mgr ctrl.Manager, cfg Config, plugin Plugin[P, I]) error {
	if cfg.Name == "" {
		return errors.New("pluginkit: the Config needs a Name")
	}

	if len(cfg.Registrations) == 0 {
		return errors.New("pluginkit: the Config needs at least one registration")
	}

	if cfg.Resync < 0 {
		return fmt.Errorf("pluginkit: the Resync %s is negative", cfg.Resync)
	}

	for i, w := range cfg.Watches {
		if w.Object == nil || w.Requests == nil {
			return fmt.Errorf("pluginkit: Watches[%d] needs an Object and a Requests function", i)
		}
	}

	if plugin == nil {
		return errors.New("pluginkit: the plugin must not be nil")
	}

	labelKinds, err := ownsByLabelsKinds(cfg, mgr.GetScheme())
	if err != nil {
		return err
	}

	publisher := newPublisher(mgr.GetClient(), mgr.GetAPIReader(), cfg)
	if err := mgr.Add(publisher); err != nil {
		return fmt.Errorf("adding the registration publisher: %w", err)
	}

	r := &reconciler[P, I]{
		client:        mgr.GetClient(),
		reader:        mgr.GetAPIReader(),
		scheme:        mgr.GetScheme(),
		events:        mgr.GetEventRecorder(cfg.Name),
		cfg:           cfg,
		plugin:        plugin,
		publisher:     publisher,
		registrations: map[string]*pluginsv1alpha1.PluginRegistration{},
		labelKinds:    labelKinds,
	}
	for i := range cfg.Registrations {
		r.registrations[cfg.Registrations[i].Name] = &cfg.Registrations[i]
	}

	b := ctrl.NewControllerManagedBy(mgr).
		Named(cfg.Name).
		For(&pluginsv1alpha1.PluginRequest{}, builder.WithPredicates(registrationLabel(r.registrations))).
		Watches(&pluginsv1alpha1.Grant{}, handler.EnqueueRequestsFromMapFunc(requestOfLabel))
	for _, obj := range cfg.Owns {
		namespaced, err := mgr.GetClient().IsObjectNamespaced(obj)
		if err != nil {
			return fmt.Errorf("finding the scope of %T: %w", obj, err)
		}
		if namespaced {
			b = b.Owns(obj)
			r.namespacedOwns = append(r.namespacedOwns, obj)
		}
	}

	for i, obj := range cfg.OwnsByLabels {
		namespaced, err := mgr.GetClient().IsObjectNamespaced(obj)
		if err != nil {
			return fmt.Errorf("finding the scope of %T: %w", obj, err)
		}
		if !namespaced {
			return fmt.Errorf("pluginkit: OwnsByLabels[%d] is cluster-scoped", i)
		}
		b = b.Watches(obj, handler.EnqueueRequestsFromMapFunc(requestOfLabel))
		// An object can still have the owner reference that it got while its
		// kind was in Owns, so Orphan releases it too.
		r.namespacedOwns = append(r.namespacedOwns, obj)
	}

	for _, w := range cfg.Watches {
		b = b.Watches(w.Object, handler.EnqueueRequestsFromMapFunc(w.Requests), builder.WithPredicates(w.Predicates...))
	}

	if err := b.Complete(r); err != nil {
		return fmt.Errorf("building the controller %s: %w", cfg.Name, err)
	}

	return nil
}

// ownsByLabelsKinds returns the kinds of cfg.OwnsByLabels. A kind that is also
// in cfg.Owns is an error.
func ownsByLabelsKinds(cfg Config, scheme *runtime.Scheme) (map[schema.GroupKind]bool, error) {
	kinds := make(map[schema.GroupKind]bool, len(cfg.OwnsByLabels))
	for _, obj := range cfg.OwnsByLabels {
		gvk, err := apiutil.GVKForObject(obj, scheme)
		if err != nil {
			return nil, fmt.Errorf("finding the kind of %T: %w", obj, err)
		}
		kinds[gvk.GroupKind()] = true
	}

	for _, obj := range cfg.Owns {
		gvk, err := apiutil.GVKForObject(obj, scheme)
		if err != nil {
			return nil, fmt.Errorf("finding the kind of %T: %w", obj, err)
		}
		if kinds[gvk.GroupKind()] {
			return nil, fmt.Errorf("pluginkit: the kind %s is in Owns and in OwnsByLabels", gvk.Kind)
		}
	}

	return kinds, nil
}

// registrationLabel passes a PluginRequest whose registration label names one
// of registrations.
func registrationLabel(registrations map[string]*pluginsv1alpha1.PluginRegistration) predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		_, ok := registrations[obj.GetLabels()[pluginsv1alpha1.LabelRegistration]]
		return ok
	})
}

// requestOfLabel maps a namespaced object to the request of its request label,
// so that an object without an owner reference still reconciles its request.
func requestOfLabel(_ context.Context, obj client.Object) []reconcile.Request {
	name := obj.GetLabels()[pluginsv1alpha1.LabelRequest]
	if name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: obj.GetNamespace(), Name: name}}}
}
