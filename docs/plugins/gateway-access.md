# Gateway access

The gateway-access plugin serves the `access` section of the operator. It gives a cluster or a management plane its host names, and it routes them through a [Gateway API](https://gateway-api.sigs.k8s.io/) Gateway. It serves through [pluginkit](../pluginkit.md).

The chart has one registration for each Gateway. The defaults are `gateway-public` and `gateway-internal`.

## What it creates

The plugin reads `status.endpoints` of the target of each request, and writes routes to the Services of those endpoints:

- For a `CamundaCluster`: one `HTTPRoute <request>` on the cluster host, with one rule for each HTTP endpoint, such as `/operate` or `/v2`. One `GRPCRoute <request>-grpc` on the gRPC host.
- For the `CamundaOptimize` of that cluster: one `HTTPRoute <request>-optimize` on the Optimize host.
- For a `CamundaManagementCluster`: one `HTTPRoute <request>` on the management host, with one rule for each endpoint, such as `/auth` or `/modeler`.

Each rule of a route carries the `ExtensionRef` filters of `routeFilters`, in the list order.

Each route is in the namespace of the claim, next to its Services. Its only parent is the Gateway of `gatewayRef`, on the listener `listenerName` when it is set. The routes are standard-channel `gateway.networking.k8s.io/v1` objects.

A route counts as accepted only when the controller of the GatewayClass of that Gateway accepts it. The plugin ignores the route status that another controller wrote. For example, a Gateway that was recreated with the same name under another implementation leaves the status of the old controller on the routes.

When an endpoint leaves `status.endpoints`, or the Optimize is deleted, the plugin deletes the route at the next reconcile.

For each item of `policyTemplates` and each route, the plugin also writes one policy of the kind of the template in the namespace of the claim. Its name is `<route>-httproute-policy` for an `HTTPRoute`, and `<route>-grpcroute-policy` for a `GRPCRoute`. See [Route policies](#route-policies). The plugin applies the policies before the routes, and deletes them after the routes.

The plugin also writes:

- One PluginRegistration for each item of the chart value `registrations`.
- One Lease `<release>` in the release namespace. Only the replica that holds it writes.

The summary of a request shows the host, the number of accepted routes, the number of accepted policies when there are policies, and the expiry date of the listener certificate. The expiry has the severity `Warning` when the certificate expires within 21 days.

## Prerequisites

Before you install the chart, make sure that the cluster has:

1. A Gateway API implementation that supports `HTTPRoute` and `GRPCRoute` of the standard channel, with their CRDs.
2. A Gateway for each registration, with an HTTPS listener and its certificate. The plugin does not manage certificates.
3. `allowedRoutes` on that listener that admits the namespaces of the claims.
4. DNS records for the hostname patterns that point at the Gateway.
5. The CRDs of the operator.
6. For route policies: the CRD of each kind of `policyKinds`, installed before the controller starts.

## Chart values

| Value | Default | Meaning |
| --- | --- | --- |
| `registrations` | `gateway-public` on the Gateway `gateway-system/public`, and `gateway-internal` on `gateway-system/internal` | The PluginRegistrations that the controller writes at startup and serves, one for each Gateway. Each item is a name and the fields of a registration spec. Set `gatewayRef` and the hostname patterns in `parameterValues`. The chart gives the controller the verb `serve` on each name and on no other registration. The chart refuses to render without one. |
| `reportCertificateExpiry` | `true` | Show the expiry of the listener certificate in the summary of each `https` request. It grants `get` on the Secrets of `certificateSecrets`. |
| `resync` | `1h` | The time after which the controller reconciles each request again, also when nothing in the cluster changed. It reads the certificate again, so the expiry in the summary follows a renewed certificate. A Go duration such as `30m`. `0` turns it off, and then the expiry changes only when something else reconciles the request. |
| `certificateSecrets` | `[]` | The Secret of each listener certificate, as `{namespace, name}`. The chart grants `get` on these Secrets only. The expiry of a certificate whose Secret is not in the list shows as `unknown`. |
| `policyKinds` | `[]` | The policy kinds that the controller can write from `policyTemplates`, as `{apiVersion, kind, resource}`. `resource` is the plural name that RBAC uses, such as `securitypolicies`. The chart grants the controller the verbs on these kinds only. The chart refuses to render an item without one of the three fields, or with an `apiVersion` that is not `<group>/<version>`. |
| `image.repository` | `ghcr.io/konsole-is/camunda-operator-plugins/gateway-access` | The image of the controller. |
| `image.tag` | the `appVersion` of the chart | The tag of the image. |
| `resources` | 10m CPU and 64Mi memory requested, 128Mi memory limit | The resources of the controller container. |

The value `registrations` replaces the default list. For example, these values serve one registration on the Gateway `ingress/edge`, with hosts such as `orders.team-a.apps.acme.io`, and report the expiry of its certificate:

```yaml
registrations:
  - name: gateway-edge
    sections: [access]
    label: Access through the edge Gateway
    mode: Optional
    deletionPolicies: [Delete, Orphan]
    outputs:
      - key: externalUrl
      - key: grpcHost
      - key: optimizeUrl
      - key: managementHost
    parameters:
      type: object
      required: [gatewayRef, hostnamePattern, grpcHostnamePattern, optimizeHostnamePattern, managementHostnamePattern]
      properties:
        gatewayRef:
          type: object
          required: [namespace, name]
          properties:
            namespace: {type: string}
            name: {type: string}
        listenerName: {type: string}
        scheme: {type: string, enum: [http, https]}
        hostnamePattern: {type: string}
        grpcHostnamePattern: {type: string}
        optimizeHostnamePattern: {type: string}
        managementHostnamePattern: {type: string}
    parameterValues:
      gatewayRef: {namespace: ingress, name: edge}
      listenerName: https
      hostnamePattern: "{name}.{namespace}.apps.acme.io"
      grpcHostnamePattern: "grpc-{name}.{namespace}.apps.acme.io"
      optimizeHostnamePattern: "optimize-{name}.{namespace}.apps.acme.io"
      managementHostnamePattern: "{name}.{namespace}.apps.acme.io"
certificateSecrets:
  - namespace: ingress
    name: edge-tls
```

The `values.yaml` of the chart has the full schema of the default registrations, with the length limits of each parameter.

## Parameters

The admin sets the parameters in `parameterValues` of each registration. An environment can override each of them. A claim cannot change a parameter unless the environment marks it `claimEditable`.

A hostname pattern takes two placeholders only: `{name}`, the name of the claim, and `{namespace}`, the namespace of the claim.

| Parameter | Required | Meaning |
| --- | --- | --- |
| `gatewayRef.namespace`, `gatewayRef.name` | yes | The Gateway that the routes attach to. |
| `listenerName` | no | The listener of the Gateway. Without it, the routes attach to the Gateway, and the expiry comes from the first HTTPS listener with a certificate. |
| `scheme` | no | `http` or `https`. The default is `https`. With `http`, the summary shows no certificate expiry. |
| `hostnamePattern` | yes | The host of the web applications and the REST API of a cluster, for example `{name}.{namespace}.example.com`. |
| `grpcHostnamePattern` | yes | The host of the gRPC API of a cluster. |
| `optimizeHostnamePattern` | yes | The host of Optimize of a cluster. |
| `managementHostnamePattern` | yes | The host of a management plane. |
| `policyTemplates` | no | The policies of each route, as `{apiVersion, kind, spec}`. See [Route policies](#route-policies). |
| `routeFilters` | no | The filters of each route rule, as `{group, kind, name}` of an object in the namespace of the claim, such as a Traefik `Middleware`. Each item becomes one `ExtensionRef` filter. The list has 16 items at most. The admin creates the objects. |

Each host must be a DNS name and not an IP address. Each label is at most 63 characters, and the host is at most 253. A long claim name and a long namespace can give a label that is too long.

## Route policies

A route policy adds a rule of the Gateway implementation to the routes of a claim, such as an IP allowlist. The Gateway API has no such rule. Some implementations have a policy kind that names its route in `spec.targetRefs`, for example `SecurityPolicy` of Envoy Gateway.

This example gives each claim an IP allowlist with an Envoy Gateway `SecurityPolicy`, and lets each claim pick the networks. First, the chart values allow the kind and add the parameter `allowedCIDRs` to the registration:

```yaml
policyKinds:
  - apiVersion: gateway.envoyproxy.io/v1alpha1
    kind: SecurityPolicy
    resource: securitypolicies
registrations:
  - name: gateway-public
    # ... the other fields of the default registration
    parameters:
      type: object
      properties:
        # ... the default properties
        allowedCIDRs:
          type: array
          items: {type: string}
    parameterValues:
      # ... the default values
      allowedCIDRs: ["203.0.113.0/24"]
      policyTemplates:
        - apiVersion: gateway.envoyproxy.io/v1alpha1
          kind: SecurityPolicy
          spec:
            authorization:
              defaultAction: Deny
              rules:
                - action: Allow
                  principal:
                    clientCIDRs: "{allowedCIDRs}"
```

Then an Environment lets a claim pick the networks from a list:

```yaml
apiVersion: fleet.camunda.io/v1alpha1
kind: Environment
metadata:
  name: production
spec:
  parameters:
    gateway-public:
      allowedCIDRs:
        claimEditable: true
        allowed:
          - name: office
            label: Office network
            value: "203.0.113.0/24"
          - name: vpn
            label: VPN
            value: "198.51.100.0/24"
```

The claim stores the names of its choices, such as `[office, vpn]`, and the request gets their values. For a claim `orders` with the request `orders-access`, the plugin writes the `SecurityPolicy` objects `orders-access-httproute-policy` for the `HTTPRoute` and `orders-access-grpc-grpcroute-policy` for the `GRPCRoute`. Each is in the namespace of the claim, and has `clientCIDRs` set to the networks of the claim.

The rules of a template:

- Each kind can have one template only, in any version. Envoy Gateway attaches one policy of a kind to a route, and the route serves without the others. Put every setting of a kind in its one template. The order of the templates has no effect.
- A string of the `spec` that is exactly `{<parameter>}` takes the value of that parameter of the request, of any type. A string with other text, such as `zone-{allowedCIDRs}`, stays as it is. The parameter must have a value, and it cannot be `policyTemplates` or `routeFilters`.
- The plugin sets `spec.targetRefs` to the route, so the template must not set it. The kind must take a route in `spec.targetRefs` and report `status.ancestors`. `AuthorizationPolicy` of Istio and `GCPBackendPolicy` of GKE do not take a route, so they do not work.
- The kind must be in `policyKinds`. A CRD that you install after the controller started is used after a restart of the controller.
- Before you remove a kind from `policyKinds`, remove its templates and wait until its policies are gone. Without the kind, the plugin cannot delete these policies. They stay on the routes, and they stay in the namespace when the claim is deleted.

A policy counts as accepted when the controller of the GatewayClass reports `Accepted=True` in `status.ancestors`, for the Gateway or for the route, for its current generation. Until then, the request is not `Ready`. When that controller refuses a policy, the routes stay, and `Ready` gives the reason and the message of the controller. When the plugin or the API server refuses a template, the plugin writes no new route and changes no route that is there.

When a policy brings a type of filter that its listener does not have yet, Envoy replaces the listener. For up to about 60 seconds, the default drain time of Envoy Gateway, a connection that was open before can still send one request without the policy. A policy that you write by hand behaves the same. To prevent this, keep one policy of each filter type in use on the Gateway at all times.

## Outputs

Every request gets all four outputs, also a request of a management plane. Each claim reads only the outputs of its own kind.

| Key | Value | Read by |
| --- | --- | --- |
| `externalUrl` | `<scheme>://<host of hostnamePattern>` | a cluster claim |
| `grpcHost` | the host of `grpcHostnamePattern` | a cluster claim |
| `optimizeUrl` | `<scheme>://<host of optimizeHostnamePattern>` | a cluster claim |
| `managementHost` | the host of `managementHostnamePattern` | a management plane claim |

The plugin publishes the outputs before the target exists, so the claim can configure the target with its URLs.

## Grants

The plugin writes no grants.

## Deletion

The registrations offer the deletion policies `Delete` and `Orphan`. Both delete every route of the request when a claim is deleted, because a route sends traffic to Services that go with the cluster. The routes belong to the request and go with it. `Orphan` keeps no route. The registrations offer `Orphan` so that a claim can keep the resources of its other plugins. A route to a Service that is gone never stays.

The policies go after their routes: the policy of a deleted route at the next reconcile after the route is gone, and every policy of a deleted request after every route of the request is gone, also with foreground propagation. When you delete the whole namespace, Kubernetes deletes the routes and the policies in any order.

When `policyTemplates` becomes empty, the policies go at once. When it drops a kind and has others, the policy of that kind stays on a route until the controller of the GatewayClass accepts every other policy of the route. So when a template changes its kind and that controller refuses the new policy, the old one stays in force. A template that changes only its `spec` or the version of its `apiVersion` keeps its policy, and the plugin changes that policy in place.

## Troubleshooting

| Reason | Condition | What to do |
| --- | --- | --- |
| `WaitingForEndpoints` | `Ready` of the request | The target does not exist yet, or it has published no endpoints yet. The outputs are ready. Wait until the operator reconciles the target. |
| `GatewayNotFound` | `Ready` of the request | The Gateway of `gatewayRef` does not exist, or its GatewayClass does not exist. The message names the missing object. Correct `gatewayRef`, or create the Gateway. |
| `Pending` | `Ready` of the request | The controller of the GatewayClass has not reported on a route or a policy yet. The message names the route or the policy. Make sure that this controller runs, and that it serves the policy kind. |
| `NotAllowedByListeners` and the other route reasons | `Ready` of the request | The Gateway refused a route. The message names the route and gives the message of the Gateway. For `NotAllowedByListeners`, make sure that `allowedRoutes` of the listener admits the namespace of the claim. For `BackendNotFound`, make sure that the Service of the target exists. |
| `InvalidParameters` | `OutputsReady` and `Ready` of the request | The parameters do not pass the schema, a pattern gives a host that is not a DNS name, or a policy template breaks a rule of [Route policies](#route-policies). The message names the parameter, the host, or the field of the template. Correct the pattern in the registration or the environment. For a label that is too long, put `{name}` and `{namespace}` in two labels, as in `{name}.{namespace}.example.com`, or use a shorter claim name. |
| `PolicyKindNotAllowed` | `OutputsReady` and `Ready` of the request | A policy template has a kind that `policyKinds` does not list. Add the kind to `policyKinds`, or correct the template. |
| `PolicyKindNotInstalled` | `OutputsReady` and `Ready` of the request | The cluster did not serve the kind of a policy template when the controller started. Install the CRD of the kind, then restart the controller. |
| `Invalid` and the other policy reasons | `Ready` of the request | The controller of the GatewayClass refused a policy. The message names the policy and gives the message of that controller. Correct the template or the parameter that it names. For `Conflicted`, remove the other policy of that kind from the route. |
| `UnsupportedTarget` | `OutputsReady` and `Ready` of the request | The target kind is not `CamundaCluster` or `CamundaManagementCluster`. |
| `ReconcileError` | `Ready` of the request, and `OutputsReady` for a refused policy | The message gives the error, for example a read of the target, of the Gateway, or of its GatewayClass, a list of the routes or the policies that failed, or a policy of that name that the plugin did not create or that has another owner. Delete or rename such a policy. pluginkit tries again. |
| `DeleteFailed` | `Ready` of a deleted request | The plugin could not delete a route or a policy of the request. The message gives the error. The finalizer stays, and pluginkit tries again. |

A summary item `Certificate expires` with the value `unknown: <cause>` means that the plugin could not read the certificate. The request is still `Ready`. Usual causes:

- The Secret is not in `certificateSecrets`, so the controller has no `get` on it.
- `listenerName` names a listener without a certificate.
- The certificate reference of the listener is not a core Secret, for example an object of the Gateway implementation.
- The Secret holds no PEM certificate in `tls.crt`.

Add the Secret to `certificateSecrets`, set `listenerName` to the HTTPS listener, or correct the Secret.

The plugin has no health check, so its registration is never `Unhealthy`.

When the controller Pod does not get ready, read its log. The controller stops when it cannot read the file of its registrations, when the variable `POD_NAMESPACE` or `SERVICE_ACCOUNT_NAME` is not set, when it cannot read the flag `-policy-kinds`, or when `policyKinds` lists a cluster-scoped kind or two versions of one kind.
