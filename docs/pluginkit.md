# pluginkit

`pkg/pluginkit` is the shared library of every plugin. A plugin implements three methods. pluginkit does the work that the plugin contract of the operator asks of each plugin: it publishes the registrations, serves the requests, writes the status, and applies the deletion policy. This page is for the author of a plugin.

## What a plugin implements

A plugin implements `pluginkit.Plugin[P, I]`. `P` is the Go type of the parameters of a request, and `I` is the Go type of its inputs. pluginkit decodes both from JSON.

```go
type Plugin[P, I any] interface {
	Reconcile(ctx context.Context, req pluginkit.Request[P, I]) (pluginkit.Result, error)
	Delete(ctx context.Context, req pluginkit.Request[P, I]) error
	Orphan(ctx context.Context, req pluginkit.Request[P, I]) error
}
```

- `Reconcile` brings the resources of a request to their desired state. It returns a `Result`: the outputs, the Kubernetes objects to apply, and the status fields. pluginkit calls it only for a request whose parameters pass the schema of the registration, and whose required inputs have a value.
- `Delete` deletes what pluginkit does not delete itself: each resource outside the cluster, each cluster-scoped object, and each object of a kind of `OwnsByLabels`. It must succeed when the resources are already gone. Two requests in two namespaces can have the same name. A plugin deletes its cluster-scoped objects with `pluginkit.DeleteClusterScoped`, which matches all three labels: `plugins.camunda.io/registration`, `plugins.camunda.io/request`, and `plugins.camunda.io/request-namespace`. A `Delete` that cannot finish in one call, such as the delete of a large bucket, returns `pluginkit.Deleting` (see [Deletion](#deletion)).
- `Orphan` releases the resources of a request with the deletion policy `Orphan`, for example the tags that tie a cloud resource to the request.

`Request.Object` is a copy of the `PluginRequest`. `Request.Log` is a logger with the key `request`, whose value holds the `name` and the `namespace` of the request. pluginkit writes one line with this key each time the status or the reason of `Ready` of the request changes. Call `Request.Event` once for each external action, such as the create of a bucket.

The fields of `Result`:

| Field | What pluginkit does with it |
| --- | --- |
| `Outputs` | Writes them to `status.outputs`. Each key must be an output of the registration. Another key is an error. |
| `Objects` | Applies them with server-side apply, and adds the labels `plugins.camunda.io/registration` and `plugins.camunda.io/request`. A namespaced object gets an owner reference to the request, except a kind of `OwnsByLabels`, and must be in the namespace of the request. A cluster-scoped object gets no owner reference. It also gets the label `plugins.camunda.io/request-namespace` with the namespace of the request. |
| `Pending` | A `*pluginkit.Waiting` with a `Reason` and a `Message`. When set, the outputs are not ready. `OutputsReady` and `Ready` are `False` with its reason, and the outputs of the last reconcile stay. pluginkit applies no object and no Grant, and keeps the Grants that exist. It still writes `Summary`, `Links`, `PodSelector`, and `Resources`. Set `RequeueAfter` too, to look again. |
| `NotReady` | A `*pluginkit.Waiting`. When set, `Ready` is `False` with its reason. `OutputsReady` comes from the applied objects. |
| `Summary`, `Links`, `PodSelector`, `Resources` | Writes them to the status fields of the same name. `status.summaryTime` changes only when the summary changes. pluginkit adds a row to `status.resources` for each Grant of the request, so `Resources` does not need them. |
| `RequeueAfter` | Reconciles the request again after this time. Use it to wait for a resource outside the cluster. When the `Resync` of the `Config` comes first, the resync wins. |
| `Corrected` | A list of the changes that this reconcile made outside the cluster to repair drift, for example `created the bucket orders, which was gone`. The first create of a resource is not drift, so leave it out. When the list is not empty, pluginkit records one `DriftCorrected` event on the request and sets the summary item `Last drift corrected` (see [Resync](#resync)). |

To start a plugin, call `pluginkit.Setup` with the manager, a `Config`, and the plugin. The `internal/gatewayaccess` package is a complete example.

```go
err := pluginkit.Setup(mgr, pluginkit.Config{
	Name:           "s3-bucket",
	Version:        version.Version(),
	Registrations:  registrations,  // from pluginkit.LoadRegistrations
	ServiceAccount: serviceAccount, // from pluginkit.ServiceAccountFromEnv
	Owns:           []client.Object{&corev1.ConfigMap{}},
	Health:         checkCredentials,
	Resync:         time.Hour, // from a chart value
}, plugin)
```

`Owns` holds one object of each kind that `Result.Objects` returns, namespaced and cluster-scoped, except the kinds of `OwnsByLabels`. A change to an object of a namespaced kind starts a reconcile of its request. pluginkit does not watch a cluster-scoped kind of `Owns`. To wait for one, add a `Watch` or return `RequeueAfter`. `Health` checks the plugin, for example its cloud credentials. A nil `Health` is always healthy.

`OwnsByLabels` holds one object of each namespaced kind whose objects get no owner reference. Use it for an object that must outlive another object of its request: with foreground propagation, the garbage collector deletes the objects with an owner reference in any order. A change to such an object starts a reconcile of the request that its label `plugins.camunda.io/request` names. pluginkit creates these objects before it applies the others, and it never takes over an object. An object of the name that has an owner reference to another owner, the request label of another request, or that pluginkit did not write for a request, stays as it is. Then `OutputsReady` and `Ready` are `False` with reason `ReconcileError`. pluginkit deletes no object of these kinds. `Delete` must delete them, by the labels `plugins.camunda.io/registration` and `plugins.camunda.io/request`. `Orphan` must do the same, unless the objects stay. `Setup` refuses a cluster-scoped kind, and a kind that is also in `Owns`.

`Resync` reconciles each request again after this time, so that the plugin finds and repairs a change outside the cluster that no watch reports. Zero turns the resync off. [Resync](#resync) tells more.

`Watches` starts a reconcile when an object that the plugin does not own changes. Examples are a Secret that a request names, the target `CamundaCluster`, and a cluster-scoped object that the plugin applies. A `pluginkit.Watch` holds one object of the kind to watch, and a `Requests` function. The function maps a changed object to the requests to reconcile. The optional `Predicates` filter the changes before the function runs. For example, `predicate.GenerationChangedPredicate{}` skips a change of the status only. pluginkit ignores a request of a registration that the plugin does not serve. `Setup` refuses a `Watch` without an `Object` or a `Requests` function.

Each kind of `Watches` must be in the scheme of the manager. The manager caches each object of the kind in the cluster, and the ServiceAccount of the plugin needs `list` and `watch` on the kind. This `Watch` reconciles each request whose parameters name a changed Secret. `secretOf` is a function of the plugin that reads the name of the Secret from the parameters of a request.

```go
c := mgr.GetClient()
err := pluginkit.Setup(mgr, pluginkit.Config{
	// ...
	Watches: []pluginkit.Watch{{
		Object: &corev1.Secret{},
		Requests: func(ctx context.Context, secret client.Object) []reconcile.Request {
			var list pluginsv1alpha1.PluginRequestList
			if err := c.List(ctx, &list, client.InNamespace(secret.GetNamespace())); err != nil {
				return nil
			}
			var requests []reconcile.Request
			for _, request := range list.Items {
				if secretOf(&request) == secret.GetName() {
					requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&request)})
				}
			}
			return requests
		},
	}},
}, plugin)
```

Use `pluginkit.NewLogger` for the logger of the manager. It writes JSON lines, also in development mode.

## What pluginkit does for a plugin

### Registrations

At startup, pluginkit applies each registration of the `Config` with server-side apply. The field manager is `camunda-operator-plugins`. pluginkit sets `spec.controller` from `Name` and `Version`, and `spec.serviceAccount` from `ServiceAccount`. When an apply fails, pluginkit logs the error and tries again. The wait starts at one second and doubles after each failure, up to one minute.

Then pluginkit runs `Health` at each `HealthInterval` (30 seconds by default). It sets `Ready` of each registration: `True` with reason `Healthy`, or `False` with reason `Unhealthy` and the error as message. It never changes `Accepted`, which the operator sets.

pluginkit serves no request before all registrations are applied and hold `Ready` from the first run of `Health`. When the write of `Ready` fails, the first request waits for the next `HealthInterval`.

### Requests

pluginkit serves each `PluginRequest` whose label `plugins.camunda.io/registration` names a registration of the `Config`. For each request, it does these steps in this order:

1. It validates `spec.parameters` against the schema of the registration, as the Kubernetes API server validates a custom resource: the schema, the `x-kubernetes-validations` rules, the list types, and the checks of an embedded resource. It checks the stored value, before the template parameters render. The error names each failing field, for example `spec.parameters.size`, and the message of each broken rule.
2. It renders each parameter whose schema has `"x-fleet-template": true`.
3. It checks that each input that the registration marks `required` has a value in `spec.inputs`. An empty string is no value. Without one, `OutputsReady` and `Ready` are `False` with reason `MissingInput`, and the message names each such input. pluginkit does not call `Reconcile`, and adds no finalizer to a request that it never served. A served request keeps its finalizer, its outputs, and its Grants, and its delete runs as usual.
4. It adds the finalizer `plugins.camunda.io/cleanup`. A request whose parameters never passed the schema has no finalizer, so its delete does not wait.
5. It calls `Reconcile`.
6. It renders the grant templates of the registration, and applies the objects and the Grants.
7. It deletes each Grant of the request that it no longer renders.
8. It writes the status of the request, once.

### Resync

A change outside the cluster starts no reconcile. Someone can delete a bucket policy in the console of the cloud, and the request still reports `Ready=True`. When `Config.Resync` is not zero, pluginkit reconciles each served request again after that time, also when nothing in the cluster changed. Your `Reconcile` reads the resources outside the cluster, compares them with the desired state, and repairs each difference.

After each reconcile, pluginkit adds a new random part of up to 10% to the time: with a `Resync` of one hour, the next reconcile comes after 60 to 66 minutes. Because of this, the requests of a fleet do not all call the cloud API at the same time. When `Result.RequeueAfter` is shorter than this time, `RequeueAfter` wins. A request whose parameters do not pass the schema, a request without a required input, and a deleted request get no resync. `Setup` returns an error for a negative `Resync`.

Put each repair in `Result.Corrected`. When a step after a repair fails, return the `Corrected` list with the error: the retry finds the resource repaired and corrects nothing, so the repair is reported only now. With an error, pluginkit reads no other field of `Result`. For each reconcile with a `Corrected` list, pluginkit records one event on the request:

| Type | Reason | Action | Note |
| --- | --- | --- | --- |
| `Normal` | `DriftCorrected` | `Update` | `Corrected drift outside the cluster: ` and the items of the list, joined with `; ` |

pluginkit also adds the summary item `Last drift corrected` to the summary of the request. Its value is the time of the last reconcile that corrected drift, in RFC 3339 format and UTC, for example `2026-10-25T08:00:00Z`. The item stays in later reconciles until the next correction. A request that never had drift has no such item.

Set `Resync` from a chart value of the plugin, with a default of one hour. A plugin that manages no resource outside the cluster can leave it at zero.

### Templates

A grant template, and a parameter marked with `"x-fleet-template": true`, can hold these placeholders and plain text only:

| Placeholder | Value |
| --- | --- |
| `{{ .namespace }}` | The namespace of the request. |
| `{{ .claim }}` | The name of the claim of the request. |
| `{{ .request }}` | The name of the request. |
| `{{ .serviceAccount }}` | `spec.target.serviceAccountName` of the request. |
| `{{ .parameters.<name> }}` | One parameter of the request. |
| `{{ .outputs.<key> }}` | One output that `Reconcile` returned. A template parameter cannot read the outputs, because pluginkit renders it before `Reconcile`. |

A metric query can hold the same placeholders and also `{{ .pods }}`, the pods of the request as a regular expression. A grant template and a parameter cannot hold `{{ .pods }}`. Every other construct is an error that names it, for example `{{ if }}`, `{{ define }}`, a comment, a pipeline, a function, a variable, or an unknown placeholder. A placeholder whose parameter or output has no value is an error too. So is a placeholder whose parameter is a list, an object, or null, because a template prints only a string, a number, or a boolean. `pluginkit.ParseTemplate` checks a template, so a plugin can test the templates and the metric queries of its chart.

pluginkit renders each string of the JSON of a template on its own. A value with a quote stays inside its string.

### Grants

pluginkit writes one `Grant` for each grant template of the registration. It skips a template when an input of its `requiresInputs` has no value in `spec.inputs`. The name of the Grant is `pluginkit.GrantName(<request>, <template>)`, and it has at most 63 characters. Each Grant has an owner reference to the request and the labels `plugins.camunda.io/registration`, `plugins.camunda.io/request`, and `plugins.camunda.io/cluster`. A registration with grant templates needs a request with the target kind `CamundaCluster`. For another target kind, pluginkit writes no Grant and sets `Ready=False` with reason `GrantTemplateInvalid`.

When an input loses its value, or a template leaves the registration, pluginkit deletes the Grant.

Each Grant of the request has a row in `status.resources` with the kind `Grant`, its name, and `onOrphan: Kept`. When pluginkit creates or changes a Grant, it records an event on the request with the Grant as the related object. A plugin adds no row and no event for its Grants.

### Status

pluginkit writes the status of the request once for each reconcile. The `Ready` condition comes from the first rule that matches:

1. `OutputsReady` is not `True`: `Ready` is `False` with the reason of `OutputsReady`.
2. A Grant of the request has `Ready=False`: `Ready` is `False` with reason `GrantRejected`. The message names the Grant and its reason.
3. A Grant of the request does not have `Ready=True` yet: `Ready` is `False` with reason `WaitingForGrants`. The message names the Grant. The identity extension sets `Ready` on the Grant when it applied the permission.
4. `Result.NotReady` is set: `Ready` is `False` with its reason.
5. Else `Ready` is `True` with reason `Healthy`.

`OutputsReady` does not wait for the Grants. A test of a plugin that runs no identity extension must set `Ready=True` on the Grants itself before the request can get `Ready=True`.

When another writer changed the request after the read, the status write fails with a conflict. pluginkit then reconciles the request again after one second.

### Deletion

When a request is deleted, pluginkit calls `Delete` or `Orphan`, by `spec.deletionPolicy`. It decodes the parameters without the schema check, so a changed schema does not block the delete. When the template parameters render, the plugin gets the same values as in `Reconcile`. When the parameters do not decode into `P`, the plugin cannot apply the policy: the finalizer stays, and `Ready` is `False` with reason `InvalidParameters`. Correct `spec.parameters`, and the delete continues.

- `Delete`: pluginkit deletes each Grant with the label `plugins.camunda.io/request: <request>` in the namespace of the request. It does not rely on the owner reference, because a user can remove it. The garbage collector deletes the namespaced objects, except the kinds of `OwnsByLabels`. A plugin that must delete a namespaced object itself, for example because its tests run on envtest, which has no garbage collector, calls `pluginkit.DeleteOwned`. It deletes the object of a name only when the object carries the labels `plugins.camunda.io/registration` and `plugins.camunda.io/request` of the request and an owner reference to its UID, so it keeps an object that an `Orphan` released, also for a later request of the same name.
- `Orphan`: pluginkit removes the owner references to the request from the Grants and from the namespaced objects of `Owns`. They keep their labels. A cluster-scoped object and an object of `OwnsByLabels` have no owner reference, so they stay as they are.

`pluginkit.DeleteClusterScoped(ctx, reader, writer, request, list)` lists the objects of one kind from the API server by the three labels of the request, deletes them, and returns the deleted objects, so the plugin records one event for each. It returns an error while one of them still exists, for example while a finalizer holds it, so the finalizer of the request stays.

The finalizer stays until the method of the plugin returns nil and each Grant is gone. When the method returns an error, `Ready` is `False` with reason `DeleteFailed`, and pluginkit calls the method again with the backoff of controller-runtime. A Grant can hold a finalizer of the identity extension, and pluginkit waits for it.

A delete can take longer than one reconcile should. Then `Delete` works in passes: each call deletes a bounded part, and returns `pluginkit.Deleting{Message: ...}` while more remains. pluginkit sets `Ready` to `False` with reason `Deleting` and that message, keeps the finalizer, and calls the method again after a second, without a backoff. Each pass must start from what is left, because a restart of the plugin loses everything that the pass kept in memory. Return `Deleting` from a `Delete` or `Orphan` pass that is not done yet: more remains to delete, or the plugin waits for a resource outside the cluster. pluginkit has no limit on the number of passes.

### Reasons

pluginkit uses the reasons of the api module, and adds these reasons of its own:

| Reason | Condition | Meaning |
| --- | --- | --- |
| `InvalidParameters` | `OutputsReady`, `Ready` | The parameters do not pass the schema or its rules, or a template parameter does not render. The message names the field or the rule. |
| `MissingInput` | `OutputsReady`, `Ready` | A required input of the registration has no value. The message names each such input. |
| `ReconcileError` | `Ready` | `Reconcile` returned an error or an output key that the registration does not declare. Also on `OutputsReady`: pluginkit cannot create an object of a kind of `OwnsByLabels`, or the object belongs to another owner or request. |
| `GrantTemplateInvalid` | `Ready` | A grant template does not render for the request. |
| `DeleteFailed` | `Ready` | `Delete` or `Orphan` returned an error. The finalizer stays. |
| `Deleting` | `Ready` | `Delete` or `Orphan` returned `pluginkit.Deleting`: the pass is not done yet, and pluginkit calls the method again. The message comes from the plugin. The finalizer stays. |
| `Unhealthy` | `Ready` of a registration | `Health` returned an error. |

## The chart of a plugin

The chart value `registrations` is a list. Each item is a name and the fields of a `PluginRegistration` spec. The chart writes the list to a ConfigMap, mounts it in the controller, and the controller reads it with `pluginkit.LoadRegistrations`. An unknown field is an error at startup.

```yaml
registrations:
  - name: s3-bucket
    sections: [backup-storage]
    label: New S3 bucket
    mode: Default
    deletionPolicies: [Delete, Orphan]
    outputs:
      - key: bucket
```

A rolling update runs the old and the new controller together, so the chart turns on leader election: only the replica that holds the Lease publishes the registrations and serves the requests. The gateway-access chart passes `-leader-elect` and `-leader-election-id=<release>`, and ships a Role and a RoleBinding for `leases` in the release namespace, as `charts/gateway-access/templates/leader-election.yaml` shows. `make chart-verify` checks both.

The chart sets the variables `POD_NAMESPACE` and `SERVICE_ACCOUNT_NAME` from the downward API. `pluginkit.ServiceAccountFromEnv` reads them.

The controller needs this RBAC, as `charts/gateway-access/templates/rbac.yaml` shows:

| Resource | Verbs |
| --- | --- |
| `pluginregistrations`, with `resourceNames` set to the registrations | `get`, `create`, `patch` |
| `pluginregistrations/status`, with the same `resourceNames` | `update` |
| `pluginrequests` | `get`, `list`, `watch`, `update`, `patch` |
| `pluginrequests/status` | `update` |
| `pluginrequests/finalizers` | `update`, because the owner references of the objects block the delete of the request |
| `grants` | `get`, `list`, `watch`, `create`, `update`, `patch`, `delete` |
| `events.k8s.io` `events` | `create`, `patch` |
| each kind of `Owns` | `get`, `list`, `watch`, `create`, `update`, `patch` |
| each kind of `OwnsByLabels` | `get`, `list`, `watch`, `create`, `update`, `patch`, `delete` |
| each kind of `Watches` | `list`, `watch`, and each other verb that the plugin uses on the kind |
| `coordination.k8s.io` `leases`, in the release namespace only | `get`, `list`, `watch`, `create`, `update`, `patch`, `delete` |

The chart also keeps the `serve` role of the chart rule in [`CONTRIBUTING.md`](../CONTRIBUTING.md).
