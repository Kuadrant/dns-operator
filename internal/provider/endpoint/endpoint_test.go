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

package endpoint

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/kuadrant/dns-operator/api/v1alpha1"
	"github.com/kuadrant/dns-operator/internal/provider"
)

// TestNewEndpointProviderFromSecretAllowedGVR pins the GVR hardening: the
// endpoint provider's dynamic client must only ever target the authoritative
// DNSRecord GVR. The GVR comes from a Secret a namespace editor can author, so any
// other value must be refused before the dynamic client is touched.
func TestNewEndpointProviderFromSecretAllowedGVR(t *testing.T) {
	ctx := context.Background()

	providerSecret := func(gvr string) *corev1.Secret {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "endpoint-provider", Namespace: "tenant-a"},
			Data:       map[string][]byte{},
		}
		if gvr != "" {
			secret.Data[v1alpha1.EndpointGVRKey] = []byte(gvr)
		}
		return secret
	}

	t.Run("default GVR is accepted", func(t *testing.T) {
		scheme := runtime.NewScheme()
		if err := v1alpha1.AddToScheme(scheme); err != nil {
			t.Fatalf("failed to build scheme: %v", err)
		}
		dynClient := dynamicfake.NewSimpleDynamicClient(scheme)
		p, err := newEndpointProviderFromSecret(ctx, dynClient, providerSecret(""), provider.Config{})
		if err != nil {
			t.Fatalf("expected provider to be built with the default GVR, got error: %v", err)
		}
		if p == nil {
			t.Fatal("expected provider to be built")
		}
	})

	t.Run("authoritative default GVR string is accepted", func(t *testing.T) {
		scheme := runtime.NewScheme()
		if err := v1alpha1.AddToScheme(scheme); err != nil {
			t.Fatalf("failed to build scheme: %v", err)
		}
		dynClient := dynamicfake.NewSimpleDynamicClient(scheme)
		p, err := newEndpointProviderFromSecret(ctx, dynClient, providerSecret(v1alpha1.DefaultEndpointGVR), provider.Config{})
		if err != nil {
			t.Fatalf("expected provider to be built for %q, got error: %v", v1alpha1.DefaultEndpointGVR, err)
		}
		if p == nil {
			t.Fatal("expected provider to be built")
		}
	})

	for _, gvrStr := range []string{
		"kubernetesapps.com/v1.services", // sane-looking GVR, not dnsrecords
		"kuadrant.io/v1alpha1.dnshealthcheckprobes",
		// deliberately no empty string here: it defaults to the authoritative GVR
	} {
		t.Run("non-authoritative GVR "+gvrStr+" is refused", func(t *testing.T) {
			// nil dynamic client: the allowlist must reject before the client is used,
			// otherwise this test would panic
			p, err := newEndpointProviderFromSecret(ctx, nil, providerSecret(gvrStr), provider.Config{})
			if err == nil {
				t.Fatal("expected an error for a non-authoritative GVR, got none")
			}
			if p != nil {
				t.Fatalf("expected no provider, got %v", p)
			}
			if !strings.Contains(err.Error(), v1alpha1.EndpointGVRKey) {
				t.Errorf("expected error to name the offending secret key, got %q", err.Error())
			}
		})
	}
}
