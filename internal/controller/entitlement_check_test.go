package controller

import (
	"context"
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

func entitledTestRecord(namespace, rootHost string) *DNSRecord {
	return &DNSRecord{DNSRecord: &v1alpha1.DNSRecord{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "test-record"},
		Spec:       v1alpha1.DNSRecordSpec{RootHost: rootHost},
	}}
}

func TestApplyEntitlement(t *testing.T) {
	ctx := context.Background()

	testCases := []struct {
		name          string
		mode          entitlement.Mode
		configMap     *corev1.ConfigMap
		noNamespace   bool
		namespace     string
		rootHost      string
		wantAllowed   bool
		wantStatusErr bool
		wantReason    string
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
			wantReason:  "NotEntitled",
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
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			reconciler, c := newEntitlementTestSetup(tc.mode, tc.configMap)
			if tc.noNamespace {
				reconciler.EntitlementNamespace = ""
			}

			record := entitledTestRecord(tc.namespace, tc.rootHost)
			allowed, err := reconciler.applyEntitlement(ctx, c, record)
			if (err != nil) != tc.wantStatusErr {
				t.Fatalf("applyEntitlement error = %v, wantErr %v", err, tc.wantStatusErr)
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
