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

package probes_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kuadrant/dns-operator/api/v1alpha1"
	"github.com/kuadrant/dns-operator/internal/probes"
)

// TestWorker_FailureReasonsAreFixedCategories pins the reason sanitize: probe
// status reasons for connectivity failures are fixed categories, never the raw
// transport error, so the tenant-readable probe status cannot be used to probe the
// operator's network vantage.
func TestWorker_FailureReasonsAreFixedCategories(t *testing.T) {
	probe := &v1alpha1.DNSHealthCheckProbe{
		ObjectMeta: v1.ObjectMeta{Name: "test-probe", Namespace: "default"},
		Spec: v1alpha1.DNSHealthCheckProbeSpec{
			// parseable IP so no DNS resolution happens: the failure is the transport's
			Hostname:         "app1.example.com",
			Address:          "10.0.0.1",
			Path:             "/",
			Port:             443,
			Protocol:         v1alpha1.HttpsProtocol,
			Interval:         &v1.Duration{Duration: time.Hour},
			FailureThreshold: 1,
		},
	}

	w := probes.NewProbe(nil)
	leaky := errors.New("dial tcp 10.9.8.7:443: i/o timeout (resolver 10.0.0.53,Marca)")
	tt := &testTransport{
		f: func(r *http.Request) (*http.Response, error) {
			return nil, leaky
		},
	}
	w.Transport = tt.countedHTTP

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := w.ExecuteProbe(ctx, probe)

	result := <-results
	cancel()

	if result.Reason != probes.ReasonRequestFailed {
		t.Fatalf("expected fixed reason %q, got %q", probes.ReasonRequestFailed, result.Reason)
	}
	if strings.Contains(result.Reason, leaky.Error()) {
		t.Errorf("reason must not leak transport error detail, got %q", result.Reason)
	}
	if result.Healthy {
		t.Error("expected request failure to report unhealthy")
	}
}
