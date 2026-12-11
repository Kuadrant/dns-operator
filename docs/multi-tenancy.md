# Multi-tenancy and DNS entitlements

The dns-operator reconciles `DNSRecord` objects in every namespace it watches. In shared
clusters, namespace editors commonly hold write access to these objects — directly or
through the standard `edit` and `admin` cluster roles — which means **any namespace editor
can create a `DNSRecord`**. Without further checks, such a record steers the operator's
provider credentials — credentials that are privileged for the whole DNS zone set — at
whatever provider zone happens to cover the record's (tenant-chosen) `rootHost`.

This document describes the namespace entitlement policy that closes that gap for the
reconcile/publish path, how to configure it, and how to migrate a cluster from `audit`
to `enforce`.

## Entitlement policy

The entitlement policy is a ConfigMap in the **operator's own namespace** (the "cluster
secret namespace"), writable only by cluster administrators:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: dns-operator-entitlements          # default; see --entitlements-configmap
  namespace: dns-operator-system           # operator namespace
data:
  entitlements.yaml: |
    tenants:
      - namespace: tenant-a
        allowedRootHosts:
          - app1.example.com
          - "*.tenant-a.example.com"
      - namespace: tenant-b
        allowedRootHosts:
          - tenant-b.example.com
```

* The ConfigMap is read with a **cached** client: policy changes are picked up without an
  operator restart (subject to the informer's normal sync).
* Policy storage is deliberately **not a custom resource**: write access to the
  operator's other custom resources is commonly part of the default namespace roles, so an
  entitlement CRD would be writable the same way and could be used by tenants to
  self-entitle.

### Matching semantics

`rootHost` matching is host-suffix based with dot boundaries:

* `app1.example.com` is entitled by the grant `app1.example.com` (exact match).
* `www.app1.example.com` is entitled by the grant `app1.example.com` (dot-bounded
  subdomain).
* `notapp1.example.com` is **not** entitled by the grant `app1.example.com` — the suffix
  must start on a label boundary.
* A grant never extends *up* the tree: the grant `app1.example.com` does **not** make the
  zone apex `example.com` (or any sibling such as `mail.example.com`) claimable.
* Unknown record namespaces (no entry in the policy) are not entitled to anything.
* Matching is case-insensitive; trailing dots and a leading `*.` prefix on `rootHost` are
  normalized away, so a record with `rootHost: "*.tenant-a.example.com"` claims exactly
  what the (base) grant says.

### Mode of operation

Configure with `--entitlements-mode` (env override: `ENTITLEMENTS_MODE`):

| Mode | Behaviour |
| ---- | --------- |
| `audit` *(default)* | Violations are logged and every record keeps its previous publish behaviour. Use this to observe the blast radius before enforcing. |
| `enforce` | A `DNSRecord` whose root host is not entitled to its namespace is **refused**: its `Ready` condition is set to `False` with reason `NotEntitled` and no DNS changes are made on its behalf, and no health-check probes are created for it. |
| `off` | The check is disabled entirely (legacy behaviour). |

Additional notes:

* The check reads the ConfigMap named by `--entitlements-configmap`
  (env `ENTITLEMENTS_CONFIGMAP`) from the operator namespace
  (`--cluster-secret-namespace`, env `CLUSTER_SECRET_NAMESPACE`).
* Enforce mode **fails closed**: a missing or malformed policy ConfigMap, or an operator
  running without a cluster secret namespace configured, blocks publishing with reason
  `EntitlementConfigError` rather than allowing it. Audit mode logs and allows.
* Records that are blocked surface the detail in their status, e.g.

  ```yaml
  status:
    conditions:
      - type: Ready
        status: "False"
        reason: NotEntitled
        message: >-
          DNSRecord root host "app1.example.com" is not entitled to namespace "tenant-c";
          see the DNS operator's entitlement policy (ConfigMap dns-operator-system/dns-operator-entitlements,
          data key entitlements.yaml)
  ```

### Delegated / multi-cluster

* On **secondary** clusters, records that merely delegate (`spec.delegate: true`) skip the
  check — they publish nothing themselves. The record that actually publishes is subject
  to the check on the cluster where it reconciles.
* The remote/delegated record reconciler enforces the **primary cluster's** policy: the
  entitlement ConfigMap is read from the primary (local) cluster, while status is written
  back to the remote cluster.

## Migrating a cluster to enforced entitlements

1. **Install/upgrade** an operator version that ships the entitlement check (it starts in
   `audit` mode by default; nothing changes behaviourally yet).
2. **Enumerate** existing records (`kubectl get dnsrecords -A -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,ROOTHOST:.spec.rootHost`).
3. **Draft** the entitlement policy covering every legitimate (namespace, root host) pair.
   Create the `dns-operator-entitlements` ConfigMap in the operator namespace.
4. **Observe** the operator's logs (`audit mode`) for `not entitled` warnings over a full
   DNS reconcile window; each warning names the namespace and root host that would be
   blocked. GATE: confirm there are no legitimate pairs still missing.
5. **Enforce**: set `ENTITLEMENTS_MODE=enforce` (or `--entitlements-mode=enforce`) and
   restart/redeploy the operator.
6. **Respond** to legitimate requests from tenants by editing the policy ConfigMap only.
   Blocked records recover automatically once a matching grant exists (no operator
   restart needed).

## Related hardening

* Health-check probe provenance (`DNSHealthCheckProbe` objects are validated against the
  record-desired probe set so unowned probes cannot influence use of `DNSRecord` status
  or probe previously-unseen endpoints) — see the DNS health checks documentation.
* The operator's RBAC grants on core resources are read-only (`get`, `list`, `watch` on
  `configmaps`, `namespaces`, `secrets`); the operator never writes the policy ConfigMap.

## Residual risk

Enforcement operates at reconcile time, not via admission: a blocked `DNSRecord` still
exists in etcd and is visible to the tenant, but the operator refuses to act on it. An
admission-webhook variant (rejecting at API-server time) is a possible follow-up. An
entitled tenant can still point its *own* record's health checks at internal addresses;
that is the health-check feature working as designed, constrained by the probe
provenance check above.
