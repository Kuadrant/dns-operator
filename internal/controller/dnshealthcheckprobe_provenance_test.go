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

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	controllerruntime "sigs.k8s.io/controller-runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/external-dns/endpoint"

	"github.com/kuadrant/dns-operator/api/v1alpha1"
	"github.com/kuadrant/dns-operator/internal/common"
	"github.com/kuadrant/dns-operator/internal/metrics"
	"github.com/kuadrant/dns-operator/internal/probes"
)

// provenanceTestSetup enables probes in the package globals (restored on cleanup) and
// returns a fake client seeded by the given function, which is handed the scheme it
// should use for building objects (e.g. for owner references).
func provenanceTestSetup(t *testing.T, seed func(*runtime.Scheme) []client.Object) client.Client {
	t.Helper()

	prevProbesEnabled, prevAllowInsecure := probesEnabled, allowInsecureCert
	probesEnabled, allowInsecureCert = true, true
	t.Cleanup(func() {
		probesEnabled, allowInsecureCert = prevProbesEnabled, prevAllowInsecure
	})

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to build scheme: %v", err)
	}

	builder := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.DNSHealthCheckProbe{})
	if seed != nil {
		builder = builder.WithObjects(seed(scheme)...)
	}
	return builder.Build()
}

func provenanceRecord(name string) *v1alpha1.DNSRecord {
	return &v1alpha1.DNSRecord{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "tenant-a",
			UID:       types.UID("11111111-1111-1111-1111-111111111111"),
		},
		Spec: v1alpha1.DNSRecordSpec{
			RootHost: "app1.example.com",
			HealthCheck: &v1alpha1.HealthCheckSpec{
				Port:             443,
				Path:             "/health",
				Protocol:         v1alpha1.HttpsProtocol,
				Interval:         &metav1.Duration{Duration: time.Minute},
				FailureThreshold: 3,
			},
			Endpoints: []*endpoint.Endpoint{
				{DNSName: "app1.example.com", RecordType: "A", Targets: []string{"192.0.2.10"}},
			},
		},
	}
}

// operatorCreatedProbe returns one probe exactly as ReconcileHealthChecks would create
// it for the record: name, owner label, controller owner reference and spec all derived
// from the record.
func operatorCreatedProbe(t *testing.T, scheme *runtime.Scheme, record *v1alpha1.DNSRecord) *v1alpha1.DNSHealthCheckProbe {
	t.Helper()
	desired := buildDesiredProbes(record, common.GetLeafsTargets(common.MakeTreeFromDNSRecord(record), ptr.To([]string{})), allowInsecureCert)
	if len(desired) != 1 {
		t.Fatalf("expected exactly one desired probe, got %d", len(desired))
	}
	for _, probe := range desired {
		if err := controllerruntime.SetControllerReference(record, probe, scheme); err != nil {
			t.Fatalf("failed to set controller reference: %v", err)
		}
	}
	return desired[0]
}

func TestHasValidProvenance(t *testing.T) {
	ctx := context.Background()

	t.Run("valid operator-created probe is accepted", func(t *testing.T) {
		record := provenanceRecord("web")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			return []client.Object{record, operatorCreatedProbe(t, scheme, record)}
		})
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || !valid || reason != "" {
			t.Errorf("expected probe to be valid, got valid=%v reason=%q err=%v", valid, reason, err)
		}
	})

	t.Run("missing owner label is rejected", func(t *testing.T) {
		record := provenanceRecord("web")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			probe := operatorCreatedProbe(t, scheme, record)
			delete(probe.Labels, ProbeOwnerLabel)
			return []client.Object{record, probe}
		})
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeNotOwnedReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeNotOwnedReason, valid, reason, err)
		}
	})

	t.Run("label without controller owner reference is rejected", func(t *testing.T) {
		record := provenanceRecord("web")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			probe := operatorCreatedProbe(t, scheme, record)
			probe.OwnerReferences = nil
			return []client.Object{record, probe}
		})
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeNotOwnedReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeNotOwnedReason, valid, reason, err)
		}
	})

	t.Run("controller owner reference with wrong uid is rejected", func(t *testing.T) {
		record := provenanceRecord("web")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			probe := operatorCreatedProbe(t, scheme, record)
			probe.OwnerReferences[0].UID = types.UID("99999999-9999-9999-9999-999999999999")
			return []client.Object{record, probe}
		})
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeNotOwnedReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeNotOwnedReason, valid, reason, err)
		}
	})

	t.Run("address spec drift is rejected", func(t *testing.T) {
		record := provenanceRecord("web")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			probe := operatorCreatedProbe(t, scheme, record)
			// A tenant retargeting the operator at an internal address: the spec no
			// longer matches the record's desired set.
			probe.Spec.Address = "10.0.0.99"
			return []client.Object{record, probe}
		})
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeNotDesiredReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeNotDesiredReason, valid, reason, err)
		}
	})

	t.Run("hostname spec drift is rejected", func(t *testing.T) {
		record := provenanceRecord("web")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			probe := operatorCreatedProbe(t, scheme, record)
			probe.Spec.Hostname = "internal.example.com"
			return []client.Object{record, probe}
		})
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeNotDesiredReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeNotDesiredReason, valid, reason, err)
		}
	})

	t.Run("additional headers drift is rejected", func(t *testing.T) {
		record := provenanceRecord("web")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			probe := operatorCreatedProbe(t, scheme, record)
			probe.Spec.AdditionalHeadersRef = &v1alpha1.AdditionalHeadersRef{Name: "attacker-headers"}
			return []client.Object{record, probe}
		})
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeNotDesiredReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeNotDesiredReason, valid, reason, err)
		}
	})

	t.Run("label naming a nonexistent record is rejected", func(t *testing.T) {
		record := provenanceRecord("web")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			probe := operatorCreatedProbe(t, scheme, record)
			probe.Labels[ProbeOwnerLabel] = "other"
			return []client.Object{record, probe}
		})
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeNotOwnedReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeNotOwnedReason, valid, reason, err)
		}
	})

	t.Run("record in another namespace does not own the probe", func(t *testing.T) {
		record := provenanceRecord("web")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			probe := operatorCreatedProbe(t, scheme, record)
			// Probe recreated in a different namespace, still carrying the foreign
			// record's name in the owner label.
			probe.Namespace = "tenant-b"
			return []client.Object{record, probe}
		})
		probe := mustGetProbe(t, clt, "tenant-b", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeNotOwnedReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeNotOwnedReason, valid, reason, err)
		}
	})

	t.Run("long record name is found via uid hash label", func(t *testing.T) {
		longName := strings.Repeat("a", 64)
		record := provenanceRecord(longName)
		if BuildOwnerLabelValue(record) == record.Name {
			t.Fatal("expected the owner label value to be a uid hash for a >63 char record name")
		}
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			return []client.Object{record, operatorCreatedProbe(t, scheme, record)}
		})
		probe := mustGetProbe(t, clt, "tenant-a", longName+"-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || !valid || reason != "" {
			t.Errorf("expected probe to be valid, got valid=%v reason=%q err=%v", valid, reason, err)
		}
	})

	t.Run("record named after a uid hash does not shadow the true owner", func(t *testing.T) {
		longName := strings.Repeat("a", 64)
		record := provenanceRecord(longName)
		// a second record whose NAME equals the long-name record's owner label (its uid
		// hash); looking the owner up by that name must not select it
		shadow := provenanceRecord(BuildOwnerLabelValue(record))
		shadow.UID = types.UID("22222222-2222-2222-2222-222222222222")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			return []client.Object{record, shadow, operatorCreatedProbe(t, scheme, record)}
		})
		probe := mustGetProbe(t, clt, "tenant-a", longName+"-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || !valid || reason != "" {
			t.Errorf("expected the long-name record's probes to stay valid despite the shadow-named record, got valid=%v reason=%q err=%v", valid, reason, err)
		}
	})

	t.Run("wildcard root host record desires no probes", func(t *testing.T) {
		record := provenanceRecord("web")
		record.Spec.RootHost = "*.app1.example.com"
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			// the operator would never create probes for a wildcard root host, so any
			// probe carrying its label is stale or forged; hand-roll it because
			// buildDesiredProbes is not run for such records
			probe := &v1alpha1.DNSHealthCheckProbe{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "web-192.0.2.10",
					Namespace: "tenant-a",
					Labels: map[string]string{
						ProbeOwnerLabel: BuildOwnerLabelValue(record),
					},
				},
				Spec: v1alpha1.DNSHealthCheckProbeSpec{
					Port: 443, Hostname: record.Spec.RootHost, Address: "192.0.2.10", Path: "/health",
					Protocol: v1alpha1.HttpsProtocol, FailureThreshold: 3,
				},
			}
			if err := controllerruntime.SetControllerReference(record, probe, scheme); err != nil {
				t.Fatalf("failed to set controller reference: %v", err)
			}
			return []client.Object{record, probe}
		})
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeNotDesiredReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeNotDesiredReason, valid, reason, err)
		}
	})

	t.Run("record without health check desires no probes", func(t *testing.T) {
		record := provenanceRecord("web")
		record.Spec.HealthCheck = nil
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			// hand-roll the probe: buildDesiredProbes would panic on a record without
			// a health check spec (the operator never creates probes for one)
			probe := &v1alpha1.DNSHealthCheckProbe{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "web-192.0.2.10",
					Namespace: "tenant-a",
					Labels: map[string]string{
						ProbeOwnerLabel: BuildOwnerLabelValue(record),
					},
				},
				Spec: v1alpha1.DNSHealthCheckProbeSpec{
					Port: 443, Hostname: record.Spec.RootHost, Address: "192.0.2.10", Path: "/health",
					Protocol: v1alpha1.HttpsProtocol, FailureThreshold: 3,
				},
			}
			if err := controllerruntime.SetControllerReference(record, probe, scheme); err != nil {
				t.Fatalf("failed to set controller reference: %v", err)
			}
			return []client.Object{record, probe}
		})
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeNotDesiredReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeNotDesiredReason, valid, reason, err)
		}
	})

	t.Run("probes disabled rejects even operator-created probes", func(t *testing.T) {
		record := provenanceRecord("web")
		clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
			return []client.Object{record, operatorCreatedProbe(t, scheme, record)}
		})
		probesEnabled = false
		probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
		if valid, reason, err := hasValidProvenance(ctx, clt, probe); err != nil || valid || reason != probeProbesOffReason {
			t.Errorf("expected %q, got valid=%v reason=%q err=%v", probeProbesOffReason, valid, reason, err)
		}
	})
}

func mustGetProbe(t *testing.T, clt client.Client, namespace, name string) *v1alpha1.DNSHealthCheckProbe {
	t.Helper()
	probe := &v1alpha1.DNSHealthCheckProbe{}
	if err := clt.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: name}, probe); err != nil {
		t.Fatalf("failed to get probe: %v", err)
	}
	return probe
}

// TestProbeReconcilerRejectsForgedProbe exercises the reconcile-level gate: a probe
// created by a namespace editor, carrying no provenance, must not be handed to the probe
// manager and must receive a fixed (non-oracle) rejection reason on its status.
func TestProbeReconcilerRejectsForgedProbe(t *testing.T) {
	ctx := context.Background()
	record := provenanceRecord("web")

	// a forged probe: plausible name and owner label, but no controller owner reference
	// and a spec the operator would never generate for the record
	forged := &v1alpha1.DNSHealthCheckProbe{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-192.0.2.10",
			Namespace: "tenant-a",
			Labels:    map[string]string{ProbeOwnerLabel: "web"},
			// the reconciler must get past the finalizer block to reach the provenance gate
			Finalizers: []string{DNSHealthCheckFinalizer},
		},
		Spec: v1alpha1.DNSHealthCheckProbeSpec{
			Port: 80, Hostname: "internal.example.com", Address: "10.0.0.99", Path: "/",
			Protocol: v1alpha1.HttpProtocol, FailureThreshold: 1,
		},
	}
	clt := provenanceTestSetup(t, func(scheme *runtime.Scheme) []client.Object {
		return []client.Object{record, forged}
	})

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to build scheme: %v", err)
	}
	r := &DNSProbeReconciler{
		Client:       clt,
		Scheme:       scheme,
		ProbeManager: probes.NewProbeManager(metrics.NewProbeCollector()),
	}

	result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "tenant-a", Name: "web-192.0.2.10"}})
	if err != nil {
		t.Fatalf("unexpected reconcile error: %v", err)
	}
	if result.RequeueAfter != 0 {
		t.Errorf("expected no requeue, got %+v", result)
	}

	probe := mustGetProbe(t, clt, "tenant-a", "web-192.0.2.10")
	if probe.Status.Reason != probeNotOwnedReason {
		t.Errorf("expected fixed rejection reason %q on status, got %q", probeNotOwnedReason, probe.Status.Reason)
	}
	if probe.Status.ConsecutiveFailures != 0 {
		t.Errorf("expected consecutive failures to be reset, got %d", probe.Status.ConsecutiveFailures)
	}
}
