//go:build unit

package controller

import (
	"testing"

	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"

	"k8s.io/utils/ptr"
	"sigs.k8s.io/external-dns/endpoint"

	"github.com/kuadrant/dns-operator/api/v1alpha1"
)

func TestHealthCheckAdapter_GetEndpoints(t *testing.T) {
	RegisterTestingT(t)

	enabled := probesEnabled
	probesEnabled = true
	defer func() { probesEnabled = enabled }()

	record := &v1alpha1.DNSRecord{
		Spec: v1alpha1.DNSRecordSpec{
			RootHost:    "app.example.com",
			HealthCheck: &v1alpha1.HealthCheckSpec{},
			Endpoints: []*endpoint.Endpoint{
				{
					DNSName:    "app.example.com",
					RecordType: "A",
					RecordTTL:  60,
					Targets:    endpoint.Targets{"1.1.1.1", "2.2.2.2"},
				},
			},
		},
	}
	probes := &v1alpha1.DNSHealthCheckProbeList{
		Items: []v1alpha1.DNSHealthCheckProbe{
			{
				Spec:   v1alpha1.DNSHealthCheckProbeSpec{Address: "1.1.1.1"},
				Status: v1alpha1.DNSHealthCheckProbeStatus{Healthy: ptr.To(false)},
			},
			{
				Spec:   v1alpha1.DNSHealthCheckProbeSpec{Address: "2.2.2.2"},
				Status: v1alpha1.DNSHealthCheckProbeStatus{Healthy: ptr.To(true)},
			},
		},
	}

	adapter := newHealthCheckAdapter(&DNSRecord{DNSRecord: record}, probes)

	healthyEndpoints := ConsistOf(PointTo(MatchFields(IgnoreExtras, Fields{
		"DNSName": Equal("app.example.com"),
		"Targets": Equal(endpoint.Targets{"2.2.2.2"}),
	})))
	Expect(adapter.GetEndpoints()).To(healthyEndpoints)
	Expect(record.Spec.Endpoints[0].Targets).To(Equal(endpoint.Targets{"1.1.1.1", "2.2.2.2"}))

	// GetEndpoints is called more than once per reconcile, so it must return the same result again.
	Expect(adapter.GetEndpoints()).To(healthyEndpoints)
}
