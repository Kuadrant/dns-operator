package controller

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kuadrant/dns-operator/api/v1alpha1"
	"github.com/kuadrant/dns-operator/internal/entitlement"
)

//+kubebuilder:rbac:groups=core,resources=configmaps,verbs=get;list;watch

// applyEntitlement enforces the namespace DNS entitlement policy for the given DNSRecord.
//
// Namespace editors commonly hold write access to DNSRecords (directly or through the
// default `edit` and `admin` cluster roles). Without a policy,
// the operator will reconcile them cluster-wide and publish attacker-chosen root hosts into
// whatever provider zone the reachable provider credential covers. The entitlement policy is
// read from a ConfigMap in the operator's own namespace — see the entitlement package for
// why it must never become a tenant-writable CRD.
//
// The caller passes the client to read the policy through: the local reconciler passes its
// own (cached) client, the remote reconciler passes the local manager client so that the
// policy of the publishing (primary) cluster applies. When EntitlementReader is wired
// (production deployment) it takes precedence: --watch-namespaces can exclude the
// operator namespace from the manager cache, which would make a cached read of the policy
// fail, so wiring passes the manager's uncached API reader. The caller also passes the
// cluster identity the record is claimed from: entitlement.LocalCluster for records
// reconciled on the operator's own cluster, or the requesting cluster's name (its
// kubeconfig secret name) for delegated records claimed from a connected cluster. Grants
// carry the same identity, so a namespace of the same name on another cluster inherits
// nothing.
//
// Returns:
//   - ok=true:  the record may publish (entitled, or the check is disabled/audit-only).
//   - ok=false: the record must not publish; a Ready=False status condition has been set on
//     the accessor with reason NotEntitled or EntitlementConfigError.
//   - err:      always nil today (audit-mode policy failures log and allow). The second
//     return value is kept so callers can surface read errors without a signature change.
//
// Enforce mode fails closed: a missing or malformed ConfigMap blocks publishing rather than
// re-opening the original exposure.
func (r *BaseDNSRecordReconciler) applyEntitlement(ctx context.Context, c client.Client, cluster string, dnsRecord DNSRecordAccessor) (bool, error) {
	logger := log.FromContext(ctx).WithName("entitlement")

	mode := entitlement.Mode(r.EntitlementMode)
	if mode == "" {
		// Reconcilers built without entitlement configuration keep legacy behaviour.
		mode = entitlement.ModeOff
	}
	if mode == entitlement.ModeOff {
		return true, nil
	}

	name := r.EntitlementConfigMapName
	if name == "" {
		name = entitlement.DefaultConfigMapName
	}
	if r.EntitlementNamespace == "" {
		// Without an operator namespace the policy cannot be located; never guess one.
		logger.Info("entitlements enabled but no operator namespace configured: failing closed", "mode", mode)
		if mode == entitlement.ModeEnforce {
			r.setNotEntitledCondition(dnsRecord, string(v1alpha1.ConditionReasonEntitlementConfigError),
				"DNS entitlements are enabled but no operator namespace is configured; refusing to publish")
			return false, nil
		}
		return true, nil
	}

	// A missing policy ConfigMap is a configuration error, not a verdict about this
	// record; a present policy that grants nothing is handled below and legitimately
	// denies everything. Read the policy through the wired reader when available: the
	// manager cache may be scoped with --watch-namespaces and not serve the operator
	// namespace at all.
	policyReader := client.Reader(c)
	if r.EntitlementReader != nil {
		policyReader = r.EntitlementReader
	}

	config, err := entitlement.Load(ctx, policyReader, r.EntitlementNamespace, name)
	if err != nil {
		if mode == entitlement.ModeEnforce {
			logger.Error(err, "failed to load DNS entitlements policy; refusing to publish",
				"namespace", r.EntitlementNamespace, "configmap", name)
			r.setNotEntitledCondition(dnsRecord, string(v1alpha1.ConditionReasonEntitlementConfigError),
				fmt.Sprintf("The DNS entitlements policy could not be loaded: %v. Refusing to publish DNSRecords until it is fixed.", err))
			return false, nil
		}

		// Audit mode keeps publishing: the record was allowed before this policy error
		// existed, and the error is logged for the operator.
		logger.Error(err, "failed to load DNS entitlements policy, continuing (audit mode)",
			"namespace", r.EntitlementNamespace, "configmap", name)
		return true, nil
	}
	if config == nil {
		// The policy ConfigMap itself does not exist.
		if mode == entitlement.ModeEnforce {
			logger.Error(fmt.Errorf("entitlements policy ConfigMap not found"),
				"DNS entitlements policy ConfigMap not found; refusing to publish",
				"namespace", r.EntitlementNamespace, "configmap", name)
			r.setNotEntitledCondition(dnsRecord, string(v1alpha1.ConditionReasonEntitlementConfigError),
				fmt.Sprintf("The DNS entitlements policy ConfigMap %s/%s (data key %s) was not found. Refusing to publish DNSRecords until an administrator creates it.",
					r.EntitlementNamespace, name, entitlement.EntitlementsDataKey))
			return false, nil
		}
		logger.Error(fmt.Errorf("entitlements policy ConfigMap not found"),
			"failed to load DNS entitlements policy, continuing (audit mode)",
			"namespace", r.EntitlementNamespace, "configmap", name)
		return true, nil
	}

	if entitled, _ := config.Entitled(cluster, dnsRecord.GetNamespace(), dnsRecord.GetRootHost()); entitled {
		return true, nil
	}

	rootHost := dnsRecord.GetRootHost()
	// Describe the policy entry an administrator must grant: with a cluster for remote
	// claims, without one for records on the operator's own cluster.
	entry, scope := fmt.Sprintf("\"namespace\" %q (no \"cluster\" field)", dnsRecord.GetNamespace()), "on this cluster"
	if cluster != entitlement.LocalCluster {
		entry = fmt.Sprintf("\"cluster\" %q and \"namespace\" %q", cluster, dnsRecord.GetNamespace())
		scope = fmt.Sprintf("on cluster %q", cluster)
	}
	if mode == entitlement.ModeEnforce {
		logger.Info("refusing to publish DNSRecord: root host not entitled to namespace on cluster",
			"cluster", cluster, "namespace", dnsRecord.GetNamespace(), "rootHost", rootHost)
		r.setNotEntitledCondition(dnsRecord, string(v1alpha1.ConditionReasonNotEntitled),
			fmt.Sprintf("DNSRecord root host %q is not entitled to namespace %q %s. A cluster administrator can grant it by adding it to the \"allowedRootHosts\" field of the policy entry with %s in ConfigMap %s/%s (data key %s).",
				rootHost, dnsRecord.GetNamespace(), scope, entry,
				r.EntitlementNamespace, name, entitlement.EntitlementsDataKey))
		return false, nil
	}

	logger.Info("DNSRecord root host is not entitled to namespace (audit mode, publishing anyway)",
		"cluster", cluster, "namespace", dnsRecord.GetNamespace(), "rootHost", rootHost,
		"remedy", fmt.Sprintf("add %q to the \"allowedRootHosts\" field of the policy entry with %s in ConfigMap %s/%s to silence this warning",
			rootHost, entry, r.EntitlementNamespace, name))
	return true, nil
}

// setNotEntitledCondition records why a record is blocked in its Ready condition.
func (r *BaseDNSRecordReconciler) setNotEntitledCondition(dnsRecord DNSRecordAccessor, reason, message string) {
	dnsRecord.SetStatusCondition(string(v1alpha1.ConditionTypeReady), metav1.ConditionFalse, reason, message)
}
