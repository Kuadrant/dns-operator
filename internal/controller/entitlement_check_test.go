package controller

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kuadrant/dns-operator/api/v1alpha1"
	"github.com/kuadrant/dns-operator/internal/entitlement"
)

// newEntitlementTestSetup builds a minimal reconciler and fake client for one test case.
// The base reconciler has no client of its own; applyEntitlement receives it as argument.
func newEntitlementTestSetup(mode entitlement.Mode, configMap *corev1.ConfigMap) (*BaseDNSRecordReconciler, client.Client) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		panic(err)
	}

	builder := fake.NewClientBuilder().WithScheme(scheme)
	if configMap != nil {
		builder = builder.WithRuntimeObjects(configMap)
	}

	reconciler := &BaseDNSRecordReconciler{
		EntitlementMode:          mode,
		EntitlementConfigMapName: entitlement.DefaultConfigMapName,
		EntitlementNamespace:     "dns-operator-system",
	}
	return reconciler, builder.Build()
}

func entitledTestConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "dns-operator-system", Name: entitlement.DefaultConfigMapName},
		Data: map[string]string{
			entitlement.EntitlementsDataKey: "tenants:\n- namespace: tenant-a\n  allowedRootHosts:\n  - app1.example.com\n",
		},
	}
}

func clusterScopedTestConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "dns-operator-system", Name: entitlement.DefaultConfigMapName},
		Data: map[string]string{
			entitlement.EntitlementsDataKey: "tenants:\n- cluster: cluster-b\n  namespace: tenant-a\n  allowedRootHosts:\n  - app1.example.com\n",
		},
	}
}

func entitledTestRecord(namespace, rootHost string) *DNSRecord {
	return &DNSRecord{DNSRecord: &v1alpha1.DNSRecord{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "test-record"},
		Spec:       v1alpha1.DNSRecordSpec{RootHost: rootHost},
	}}
}

// TestApplyEntitlementReadsPolicyThroughWiredReader proves the policy lookup goes through
// EntitlementReader when it is wired: with --watch-namespaces the manager cache does not
// serve the operator namespace, so the reconciler must not depend on the passed client
// being able to see the policy ConfigMap.
func TestApplyEntitlementReadsPolicyThroughWiredReader(t *testing.T) {
	ctx := context.Background()

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	// reader serves the policy; the passed client serves nothing at all
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(clusterScopedTestConfigMap()).Build()
	unserving := fake.NewClientBuilder().WithScheme(scheme).Build()

	reconciler := &BaseDNSRecordReconciler{
		EntitlementMode:          entitlement.ModeEnforce,
		EntitlementConfigMapName: entitlement.DefaultConfigMapName,
		EntitlementNamespace:     "dns-operator-system",
		EntitlementReader:        reader,
	}

	record := entitledTestRecord("tenant-a", "app1.example.com")
	allowed, err := reconciler.applyEntitlement(ctx, unserving, "cluster-b", record)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !allowed {
		t.Fatal("expected the wired reader to serve the policy although the passed client cannot")
	}
}

func TestApplyEntitlementClusterMessages(t *testing.T) {
	ctx := context.Background()

	t.Run("remote blocked records name the claiming cluster in the remedy", func(t *testing.T) {
		reconciler, c := newEntitlementTestSetup(entitlement.ModeEnforce, clusterScopedTestConfigMap())
		record := entitledTestRecord("tenant-a", "mail.example.com")
		allowed, err := reconciler.applyEntitlement(ctx, c, "cluster-b", record)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if allowed {
			t.Fatal("expected the record to be blocked")
		}
		cond := record.GetStatusCondition(string(v1alpha1.ConditionTypeReady))
		if cond == nil {
			t.Fatal("expected a Ready condition")
		}
		for _, want := range []string{
			`on cluster "cluster-b"`,
			`"cluster" "cluster-b" and "namespace" "tenant-a"`,
			`entitlements.yaml`,
		} {
			if !strings.Contains(cond.Message, want) {
				t.Errorf("blocked message %q must contain %q", cond.Message, want)
			}
		}
	})

	t.Run("locally blocked records refer to this cluster's entry", func(t *testing.T) {
		reconciler, c := newEntitlementTestSetup(entitlement.ModeEnforce, clusterScopedTestConfigMap())
		record := entitledTestRecord("tenant-a", "app1.example.com")
		allowed, err := reconciler.applyEntitlement(ctx, c, entitlement.LocalCluster, record)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if allowed {
			t.Fatal("expected the record to be blocked")
		}
		cond := record.GetStatusCondition(string(v1alpha1.ConditionTypeReady))
		if cond == nil {
			t.Fatal("expected a Ready condition")
		}
		for _, want := range []string{
			`on this cluster`,
			`"namespace" "tenant-a" (no "cluster" field)`,
		} {
			if !strings.Contains(cond.Message, want) {
				t.Errorf("blocked message %q must contain %q", cond.Message, want)
			}
		}
	})
}

func TestApplyEntitlement(t *testing.T) {
	ctx := context.Background()

	testCases := []struct {
		name        string
		mode        entitlement.Mode
		configMap   *corev1.ConfigMap
		noNamespace bool
		cluster     string
		namespace   string
		rootHost    string
		wantAllowed bool
		wantReason  string
	}{
		{
			name:        "off mode allows anything",
			mode:        entitlement.ModeOff,
			namespace:   "tenant-z",
			rootHost:    "mail.example.com",
			wantAllowed: true,
		},
		{
			name:        "empty mode on an unset reconciler keeps legacy behaviour",
			namespace:   "tenant-z",
			rootHost:    "mail.example.com",
			wantAllowed: true,
		},
		{
			name:        "audit mode publishes non-entitled records but reports the verdict",
			mode:        entitlement.ModeAudit,
			configMap:   entitledTestConfigMap(),
			namespace:   "tenant-a",
			rootHost:    "mail.example.com",
			wantAllowed: true,
		},
		{
			name:        "enforce mode publishes entitled records",
			mode:        entitlement.ModeEnforce,
			configMap:   entitledTestConfigMap(),
			namespace:   "tenant-a",
			rootHost:    "sub.app1.example.com",
			wantAllowed: true,
		},
		{
			name:        "enforce mode blocks records claiming another host under the zone",
			mode:        entitlement.ModeEnforce,
			configMap:   entitledTestConfigMap(),
			namespace:   "tenant-a",
			rootHost:    "mail.example.com",
			wantAllowed: false,
			wantReason:  "NotEntitled",
		},
		{
			name:        "enforce mode blocks the zone apex even when a subdomain is granted",
			mode:        entitlement.ModeEnforce,
			configMap:   entitledTestConfigMap(),
			namespace:   "tenant-a",
			rootHost:    "example.com",
			wantAllowed: false,
			wantReason:  "NotEntitled",
		},
		{
			name:        "enforce mode blocks unlisted namespaces",
			mode:        entitlement.ModeEnforce,
			configMap:   entitledTestConfigMap(),
			namespace:   "tenant-b",
			rootHost:    "app1.example.com",
			wantAllowed: false,
			wantReason:  "NotEntitled",
		},
		{
			name:        "enforce mode fails closed on a missing policy",
			mode:        entitlement.ModeEnforce,
			namespace:   "tenant-a",
			rootHost:    "app1.example.com",
			wantAllowed: false,
			wantReason:  "EntitlementConfigError",
		},
		{
			name:        "audit mode keeps publishing although the policy ConfigMap is missing",
			mode:        entitlement.ModeAudit,
			namespace:   "tenant-a",
			rootHost:    "app1.example.com",
			wantAllowed: true,
		},
		{
			name: "audit mode keeps publishing on a malformed policy",
			mode: entitlement.ModeAudit,
			configMap: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: "dns-operator-system", Name: entitlement.DefaultConfigMapName},
				Data:       map[string]string{entitlement.EntitlementsDataKey: "tenants: [not yaml"},
			},
			namespace:   "tenant-a",
			rootHost:    "app1.example.com",
			wantAllowed: true,
		},
		{
			name: "enforce mode fails closed on a malformed policy",
			mode: entitlement.ModeEnforce,
			configMap: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: "dns-operator-system", Name: entitlement.DefaultConfigMapName},
				Data:       map[string]string{entitlement.EntitlementsDataKey: "tenants: [not yaml"},
			},
			namespace:   "tenant-a",
			rootHost:    "app1.example.com",
			wantAllowed: false,
			wantReason:  "EntitlementConfigError",
		},
		{
			name:        "enforce mode fails closed when no operator namespace is configured",
			mode:        entitlement.ModeEnforce,
			configMap:   entitledTestConfigMap(),
			noNamespace: true,
			namespace:   "tenant-a",
			rootHost:    "app1.example.com",
			wantAllowed: false,
			wantReason:  "EntitlementConfigError",
		},
		{
			name:        "enforce mode allows remote records against their cluster-scoped grant",
			mode:        entitlement.ModeEnforce,
			configMap:   clusterScopedTestConfigMap(),
			cluster:     "cluster-b",
			namespace:   "tenant-a",
			rootHost:    "sub.app1.example.com",
			wantAllowed: true,
		},
		{
			name:        "cluster-scoped grants do not cover the operator's own cluster",
			mode:        entitlement.ModeEnforce,
			configMap:   clusterScopedTestConfigMap(),
			namespace:   "tenant-a",
			rootHost:    "app1.example.com",
			wantAllowed: false,
			wantReason:  "NotEntitled",
		},
		{
			name:        "local grants do not cover claims from other clusters",
			mode:        entitlement.ModeEnforce,
			configMap:   entitledTestConfigMap(),
			cluster:     "cluster-b",
			namespace:   "tenant-a",
			rootHost:    "app1.example.com",
			wantAllowed: false,
			wantReason:  "NotEntitled",
		},
		{
			name:        "remote claims from an unlisted cluster are blocked",
			mode:        entitlement.ModeEnforce,
			configMap:   clusterScopedTestConfigMap(),
			cluster:     "cluster-x",
			namespace:   "tenant-a",
			rootHost:    "app1.example.com",
			wantAllowed: false,
			wantReason:  "NotEntitled",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			reconciler, c := newEntitlementTestSetup(tc.mode, tc.configMap)
			if tc.noNamespace {
				reconciler.EntitlementNamespace = ""
			}

			record := entitledTestRecord(tc.namespace, tc.rootHost)
			allowed, err := reconciler.applyEntitlement(ctx, c, tc.cluster, record)
			if err != nil {
				t.Fatalf("applyEntitlement unexpected error: %v", err)
			}
			if allowed != tc.wantAllowed {
				t.Fatalf("applyEntitlement allowed = %v, want %v", allowed, tc.wantAllowed)
			}

			readyCond := record.GetStatusCondition(string(v1alpha1.ConditionTypeReady))
			if tc.wantReason == "" {
				if readyCond != nil && readyCond.Status == metav1.ConditionFalse {
					t.Fatalf("expected no blocking condition, got reason %q", readyCond.Reason)
				}
				return
			}
			if readyCond == nil || readyCond.Status != metav1.ConditionFalse {
				t.Fatal("blocked records must carry a Ready=False condition explaining why")
			}
			if string(readyCond.Reason) != tc.wantReason {
				t.Fatalf("condition reason = %q, want %q", readyCond.Reason, tc.wantReason)
			}

			// an audit-mode record that is published must never receive a blocking condition
			if tc.wantAllowed && readyCond != nil && readyCond.Status == metav1.ConditionFalse {
				t.Fatalf("allowed records must not be marked blocked, got reason %q", readyCond.Reason)
			}
		})
	}
}
