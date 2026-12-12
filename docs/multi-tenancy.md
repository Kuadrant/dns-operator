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
      # grants without a cluster field apply to this operator's own cluster:
      # records created and published here.
      - namespace: tenant-a
        allowedRootHosts:
          - app1.example.com
          - "*.tenant-a.example.com"
      # grants with a cluster field apply only to claims pushed from that
      # connected cluster (named after its kubeconfig secret):
      - cluster: shipyard-eu
        namespace: tenant-a
        allowedRootHosts:
          - eu.app1.example.com
      - namespace: tenant-b
        allowedRootHosts:
          - tenant-b.example.com
```

* The policy is read straight from the API server (the manager's uncached reader), not
  from the manager cache: policy changes take effect immediately, and the lookup keeps
  working when `--watch-namespaces` scopes the cache away from the operator namespace.
* Policy storage is deliberately **not a custom resource**: write access to the
  operator's other custom resources is commonly part of the default namespace roles, so an
  entitlement CRD would be writable the same way and could be used by tenants to
  self-entitle.
* Grants are keyed by **(cluster, namespace)**: the `cluster` field of an entry is the
  connected cluster's name — the name of its kubeconfig secret in the cluster secret
  namespace, the same name the operator logs when it joins the cluster. Entries without a
  `cluster` field apply only to the operator's own cluster. A namespace of the same name
  on any other cluster inherits nothing; authorizing a claiming namespace always means
  naming the cluster it lives on.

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
* For records claimed from a connected (delegating) cluster, both identities must match:
  an entry covers only its own cluster; `cluster` empty means the operator's own cluster.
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
  `EntitlementConfigError` rather than allowing it. A present policy that grants nothing is
  not an error — records are refused with `NotEntitled` exactly as if any other grant were
  missing. Audit mode logs and allows.
* Records that are blocked surface the detail in their status, e.g.

  ```yaml
  status:
    conditions:
      - type: Ready
        status: "False"
        reason: NotEntitled
        message: >-
          DNSRecord root host "app1.example.com" is not entitled to namespace "tenant-c" on
          this cluster. A cluster administrator can grant it by adding it to the
          "allowedRootHosts" field of the policy entry with "namespace" "tenant-c" (no
          "cluster" field) in ConfigMap dns-operator-system/dns-operator-entitlements
          (data key entitlements.yaml).
  ```

### Delegated / multi-cluster

* On **secondary** clusters, records that merely delegate (`spec.delegate: true`) skip the
  check on the secondary itself — they publish nothing there; the secondary operator still
  checks its own non-delegating records against its local policy.
* A delegated claim is enforced on the **primary, twice, by independent grants**:

  1. **Claim grant.** The remote record reconciler checks the delegating record against
     entries naming its `(cluster, namespace)`: an entry with `cluster: shipyard-eu` and
     `namespace: acme` authorizes claims pushed by the namespace `acme` on the cluster
     connected by the `shipyard-eu` kubeconfig secret — and nothing else. Without such an
     entry the claim is refused before any authoritative record exists.
  2. **Publish grant.** An accepted claim materializes an authoritative record in the
     same-named namespace *of the primary*, which publishes with that namespace's provider
     credential. The local reconciler checks it against the entries without a `cluster`
     field, exactly like a directly created record.

  A delegated slice therefore needs **both** entries to cover the root host: the claim
  grant authorizes the requesting secondary identity, the publish grant authorizes the
  credential-bearing primary namespace. When one is missing, the record is blocked, and
  its status names the entry that would fix it.

  Note the current limitation on *observability*: a claiming record on the secondary can
  still report `Ready=True` while the primary holds its authoritative record
  `NotEntitled`, because the remote reconcile mirrors endpoint sync, not the
  authoritative record's publish status. The authoritative records on the **primary**
  (name pattern `authoritative-record-*`, in the same-named namespace) are the ground
  truth for what a delegated claim actually publishes.
* The policy is always read from the primary — the cluster whose credentials publish,
  where a tenant cannot write the ConfigMap — and the blocked status is written back to the
  claiming cluster.

## Migrating a cluster to enforced entitlements

1. **Install/upgrade** an operator version that ships the entitlement check (it starts in
   `audit` mode by default; nothing changes behaviourally yet). Only add cluster-keyed
   policy entries after every relevant operator is upgraded: the strict policy parser
   rejects the *whole* ConfigMap if it sees an unknown `cluster` field, and enforce mode
   then fails closed with reason `EntitlementConfigError`.
2. **Enumerate** existing records (`kubectl get dnsrecords -A -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,ROOTHOST:.spec.rootHost`).
3. **Draft** the entitlement policy covering every legitimate (namespace, root host) pair —
   for delegated claims, every legitimate `(cluster, namespace, root host)` triple, plus
   the matching publish grant (namespace, root host) on the primary.
   Create the `dns-operator-entitlements` ConfigMap in the operator namespace.
4. **Observe** the operator's logs (`audit mode`) for `not entitled` warnings over a full
   DNS reconcile window; each warning names the namespace and root host that would be
   blocked. GATE: confirm there are no legitimate pairs still missing.
5. **Enforce**: set `ENTITLEMENTS_MODE=enforce` (or `--entitlements-mode=enforce`) and
   restart/redeploy the operator.
6. **Withdraw leftovers.** Enforcement refuses future publishes, but it does not withdraw
   endpoints that un-granted records already pushed into the provider, and it does not run
   down probes that already exist for them. For every record that is now blocked, delete
   the record (the operator unpublishes its endpoints on deletion) and let its probes
   garbage-collect with it, then confirm the provider no longer serves those names.
7. **Respond** to legitimate requests from tenants by editing the policy ConfigMap only.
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
