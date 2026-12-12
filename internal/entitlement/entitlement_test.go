package entitlement

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kuadrant/dns-operator/api/v1alpha1"
)

func TestEntitled(t *testing.T) {
	config := &Config{
		Tenants: []Tenant{
			{
				Namespace:        "tenant-a",
				AllowedRootHosts: []string{"app1.example.com", "app2.example.com"},
			},
			{
				Namespace:        "tenant-b",
				AllowedRootHosts: []string{"*.wild.example.com", "UPPER.Example.COM"},
			},
			{
				Cluster:          "cluster-b",
				Namespace:        "tenant-a",
				AllowedRootHosts: []string{"eu.app3.example.com"},
			},
			{
				Cluster:          " cluster-d ",
				Namespace:        "tenant-d",
				AllowedRootHosts: []string{"d.example.com"},
			},
		},
	}

	tests := []struct {
		name      string
		cluster   string
		namespace string
		rootHost  string
		entitled  bool
	}{
		{
			name:      "exact match is entitled",
			namespace: "tenant-a",
			rootHost:  "app1.example.com",
			entitled:  true,
		},
		{
			name:      "dot-bounded subdomain is entitled",
			namespace: "tenant-a",
			rootHost:  "geo.eu.app1.example.com",
			entitled:  true,
		},
		{
			name:      "zone apex is never entitled by a child grant",
			namespace: "tenant-a",
			rootHost:  "example.com",
			entitled:  false,
		},
		{
			name:      "sibling host under the same zone is not entitled",
			namespace: "tenant-a",
			rootHost:  "mail.example.com",
			entitled:  false,
		},
		{
			name:      "prefix-only host is not a subdomain match",
			namespace: "tenant-a",
			rootHost:  "notapp1.example.com",
			entitled:  false,
		},
		{
			name:      "grant never extends up: sibling of grant is rejected",
			namespace: "tenant-a",
			rootHost:  "app.example.com",
			entitled:  false,
		},
		{
			name:      "wildcard record root host is checked on the base name",
			namespace: "tenant-a",
			rootHost:  "*.app1.example.com",
			entitled:  true,
		},
		{
			name:      "wildcard grant covers its base domain ('*.x' and 'x' normalize the same)",
			namespace: "tenant-b",
			rootHost:  "wild.example.com",
			entitled:  true,
		},
		{
			name:      "wildcard grant covers subdomains",
			namespace: "tenant-b",
			rootHost:  "sub.wild.example.com",
			entitled:  true,
		},
		{
			name:      "grants are case-insensitive with and without trailing dot",
			namespace: "tenant-b",
			rootHost:  "upper.example.com.",
			entitled:  true,
		},
		{
			name:      "other namespaces get nothing",
			namespace: "tenant-c",
			rootHost:  "app1.example.com",
			entitled:  false,
		},
		{
			name:      "empty root host is not entitled",
			namespace: "tenant-a",
			rootHost:  "",
			entitled:  false,
		},
		{
			name:      "empty namespace is not entitled",
			namespace: "",
			rootHost:  "app1.example.com",
			entitled:  false,
		},
		{
			name:      "single-label host cannot be entitled by a multi-label grant",
			namespace: "tenant-a",
			rootHost:  "app1",
			entitled:  false,
		},
		{
			name:      "cluster-scoped grant matches records claimed on that cluster",
			cluster:   "cluster-b",
			namespace: "tenant-a",
			rootHost:  "eu.app3.example.com",
			entitled:  true,
		},
		{
			name:      "cluster-scoped grant matches dot-bounded subdomains on that cluster",
			cluster:   "cluster-b",
			namespace: "tenant-a",
			rootHost:  "sub.eu.app3.example.com",
			entitled:  true,
		},
		{
			name:      "cluster-scoped grant does not cover records on the operator's own cluster",
			namespace: "tenant-a",
			rootHost:  "eu.app3.example.com",
			entitled:  false,
		},
		{
			name:      "local grant does not cover claims from another cluster",
			cluster:   "cluster-b",
			namespace: "tenant-a",
			rootHost:  "app1.example.com",
			entitled:  false,
		},
		{
			name:      "cluster-scoped grant does not cover claims from a different cluster",
			cluster:   "cluster-c",
			namespace: "tenant-a",
			rootHost:  "eu.app3.example.com",
			entitled:  false,
		},
		{
			name:      "cluster-scoped grant still requires the namespace to match",
			cluster:   "cluster-b",
			namespace: "tenant-b",
			rootHost:  "eu.app3.example.com",
			entitled:  false,
		},
		{
			name:      "cluster identity and grants ignore surrounding whitespace",
			cluster:   " cluster-d ",
			namespace: "tenant-d",
			rootHost:  "d.example.com",
			entitled:  true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			entitled, _ := config.Entitled(test.cluster, test.namespace, test.rootHost)
			if entitled != test.entitled {
				t.Errorf("Entitled(%q, %q, %q) = %v, want %v", test.cluster, test.namespace, test.rootHost, entitled, test.entitled)
			}
		})
	}
}

func TestEntitledNilConfig(t *testing.T) {
	var config *Config
	if entitled, _ := config.Entitled(LocalCluster, "tenant-a", "app1.example.com"); entitled {
		t.Error("nil config must never entitle a record")
	}
}

func TestParse(t *testing.T) {
	t.Run("parses a valid policy", func(t *testing.T) {
		config, err := Parse("tenants:\n- namespace: tenant-a\n  allowedRootHosts:\n  - app1.example.com\n")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(config.Tenants) != 1 || config.Tenants[0].Namespace != "tenant-a" {
			t.Fatalf("unexpected config: %+v", config)
		}
		if entitled, _ := config.Entitled(LocalCluster, "tenant-a", "sub.app1.example.com"); !entitled {
			t.Error("expected tenant-a sub.app1.example.com to be entitled")
		}
	})

	t.Run("parses cluster-scoped grants", func(t *testing.T) {
		config, err := Parse("tenants:\n- cluster: cluster-b\n  namespace: tenant-a\n  allowedRootHosts:\n  - app1.example.com\n")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(config.Tenants) != 1 || config.Tenants[0].Cluster != "cluster-b" {
			t.Fatalf("unexpected config: %+v", config)
		}
		if entitled, _ := config.Entitled("cluster-b", "tenant-a", "app1.example.com"); !entitled {
			t.Error("expected cluster-b/tenant-a app1.example.com to be entitled")
		}
		if entitled, _ := config.Entitled(LocalCluster, "tenant-a", "app1.example.com"); entitled {
			t.Error("cluster-scoped grant must not cover the operator's own cluster")
		}
	})

	t.Run("an explicitly empty cluster scopes a grant to the operator's own cluster", func(t *testing.T) {
		config, err := Parse("tenants:\n- cluster: \"\"\n  namespace: tenant-a\n  allowedRootHosts:\n  - app1.example.com\n")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if entitled, _ := config.Entitled(LocalCluster, "tenant-a", "app1.example.com"); !entitled {
			t.Error("expected empty cluster to behave like a local grant")
		}
		if entitled, _ := config.Entitled("cluster-b", "tenant-a", "app1.example.com"); entitled {
			t.Error("empty cluster grant must not cover remote claims")
		}
	})

	t.Run("whitespace-only cluster is rejected", func(t *testing.T) {
		if _, err := Parse("tenants:\n- cluster: \" \"\n  namespace: a\n  allowedRootHosts: [b]\n"); err == nil {
			t.Error("expected blank cluster to be rejected")
		}
	})

	t.Run("cluster with embedded whitespace is rejected", func(t *testing.T) {
		if _, err := Parse("tenants:\n- cluster: \"a b\"\n  namespace: a\n  allowedRootHosts: [b]\n"); err == nil {
			t.Error("expected whitespace inside cluster to be rejected")
		}
	})

	t.Run("empty payload yields an empty policy", func(t *testing.T) {
		config, err := Parse("")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(config.Tenants) != 0 {
			t.Errorf("expected empty policy, got %+v", config)
		}
	})

	t.Run("unknown keys are rejected", func(t *testing.T) {
		if _, err := Parse("tenants:\n- namespace: a\n  allowedRootHosts: [b]\n  extra: unsupported\n"); err == nil {
			t.Error("expected strict parsing to reject unknown keys")
		}
	})

	t.Run("malformed yaml is rejected", func(t *testing.T) {
		if _, err := Parse("tenants: [this is not : yaml\n"); err == nil {
			t.Error("expected malformed yaml to be rejected")
		}
	})

	t.Run("empty namespace entry is rejected", func(t *testing.T) {
		if _, err := Parse("tenants:\n- namespace: \"\"\n  allowedRootHosts: [a.example.com]\n"); err == nil {
			t.Error("expected empty tenant namespace to be rejected")
		}
	})

	t.Run("empty root host entry is rejected", func(t *testing.T) {
		if _, err := Parse("tenants:\n- namespace: a\n  allowedRootHosts: [\" \"]\n"); err == nil {
			t.Error("expected empty allowed root host to be rejected")
		}
	})
}

func TestParseMode(t *testing.T) {
	for _, valid := range []struct {
		in   string
		want Mode
	}{
		{"audit", ModeAudit},
		{"enforce", ModeEnforce},
		{"off", ModeOff},
		{"", ModeOff},
		{" ENFORCE ", ModeEnforce},
	} {
		got, err := ParseMode(valid.in)
		if err != nil {
			t.Errorf("ParseMode(%q) unexpected error: %v", valid.in, err)
			continue
		}
		if got != valid.want {
			t.Errorf("ParseMode(%q) = %q, want %q", valid.in, got, valid.want)
		}
	}

	if got, err := ParseMode("yolo"); err == nil || got != ModeOff {
		t.Errorf("ParseMode(%q) = (%q, %v), want an error and ModeOff", "yolo", got, err)
	}
}

func TestLoad(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	newClient := func(objects ...runtime.Object) *fake.ClientBuilder {
		return fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...)
	}

	t.Run("a missing config map is reported as absent, not as an empty policy", func(t *testing.T) {
		config, err := Load(context.Background(), newClient().Build(), "dns-operator-system", DefaultConfigMapName)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if config != nil {
			t.Errorf("expected a nil policy for an absent config map, got %+v", config)
		}
	})

	t.Run("a present config map with no data is an empty policy that entitles nothing", func(t *testing.T) {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: "dns-operator-system", Name: DefaultConfigMapName},
		}
		config, err := Load(context.Background(), newClient(cm).Build(), "dns-operator-system", DefaultConfigMapName)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if config == nil {
			t.Fatal("expected a present config map to parse to an empty policy, not nil")
		}
		if entitled, _ := config.Entitled(LocalCluster, "tenant-a", "app1.example.com"); entitled {
			t.Error("expected an empty policy to entitle nothing")
		}
	})

	t.Run("loads and parses the policy", func(t *testing.T) {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: "dns-operator-system", Name: DefaultConfigMapName},
			Data: map[string]string{
				EntitlementsDataKey: "tenants:\n- namespace: tenant-a\n  allowedRootHosts:\n  - app1.example.com\n",
			},
		}
		config, err := Load(context.Background(), newClient(cm).Build(), "dns-operator-system", DefaultConfigMapName)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if entitled, _ := config.Entitled(LocalCluster, "tenant-a", "app1.example.com"); !entitled {
			t.Error("expected tenant-a/app1.example.com to be entitled")
		}
	})

	t.Run("malformed policy surfaces as an error", func(t *testing.T) {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: "dns-operator-system", Name: DefaultConfigMapName},
			Data:       map[string]string{EntitlementsDataKey: "tenants: [not yaml !!"},
		}
		if _, err := Load(context.Background(), newClient(cm).Build(), "dns-operator-system", DefaultConfigMapName); err == nil {
			t.Error("expected malformed policy to error, so callers can fail closed")
		}
	})
}
