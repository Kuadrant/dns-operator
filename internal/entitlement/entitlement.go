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

// Package entitlement implements a namespace- and cluster-scoped DNS entitlement policy.
//
// The operator watches DNSRecords in every namespace it is configured for, and namespace
// editors commonly hold create access to them. Publishing
// such a record steers the operator's provider credentials at whatever provider zone
// covers the record's tenant-chosen root host. This package answers one question per
// reconcile: "is this namespace, on this cluster, entitled to claim this root host?"
//
// Grants are keyed by namespace and — in delegated (multi-cluster) deployments — by the
// originating cluster, identified by the name of the kubeconfig secret that connects it
// (the multicluster-runtime cluster name). A grant without a cluster applies only to the
// operator's own cluster, so a namespace of the same name on any other cluster inherits
// nothing from it.
//
// Policy lives in a ConfigMap in the operator's own namespace (default name
// `dns-operator-entitlements`, single data key `entitlements.yaml`) and is writable only by
// cluster administrators. It is deliberately NOT a CRD: write access to the operator's
// other custom resources is commonly part of the default namespace roles, and an
// entitlement CRD would be reachable the same way, letting tenants self-entitle.
package entitlement

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kuadrant/dns-operator/api/v1alpha1"
)

// Mode controls how entitlements are applied during reconciliation.
type Mode string

const (
	// ModeAudit logs entitlement violations but keeps publishing.
	ModeAudit Mode = "audit"
	// ModeEnforce blocks publishing of DNSRecords whose root host is not entitled
	// to the record's namespace.
	ModeEnforce Mode = "enforce"
	// ModeOff disables the entitlement check entirely.
	ModeOff Mode = "off"

	// DefaultMode is the default value of --entitlements-mode. Audit observes and
	// reports without changing behaviour; a release may flip the default to enforce.
	DefaultMode = ModeAudit

	// DefaultConfigMapName is the default name of the entitlements ConfigMap. It is
	// read from the operator's own namespace (where tenants have no write access).
	DefaultConfigMapName = "dns-operator-entitlements"

	// EntitlementsDataKey is the single ConfigMap data key holding the policy YAML.
	EntitlementsDataKey = "entitlements.yaml"

	// LocalCluster is the cluster identity of the operator itself: the cluster whose
	// provider credentials publish and whose ConfigMap is read. Tenant entries without
	// a cluster, and entitlement checks for records reconciled on the operator's own
	// cluster, use this (empty) identity.
	LocalCluster = ""
)

// ParseMode validates an entitlements mode value. The empty string resolves to ModeOff so
// reconcilers built without entitlement configuration (tests, embedded wiring) keep legacy
// behaviour; the operator binary always passes the explicit flag value.
func ParseMode(value string) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case string(ModeAudit):
		return ModeAudit, nil
	case string(ModeEnforce):
		return ModeEnforce, nil
	case string(ModeOff), "":
		return ModeOff, nil
	default:
		return ModeOff, fmt.Errorf("invalid entitlements mode %q: must be one of audit, enforce or off", value)
	}
}

// Config is the parsed entitlement policy.
type Config struct {
	Tenants []Tenant `json:"tenants"`
}

// Tenant grants one namespace on one cluster the right to claim DNS records under the
// listed root hosts.
type Tenant struct {
	// Cluster optionally scopes the grant to records originating from a single
	// connected cluster, identified by the name of the kubeconfig secret the operator's
	// multicluster manager connects it with (the multicluster-runtime cluster name).
	// Empty (or omitted) scopes the grant to the operator's own cluster: records
	// created and reconciled where the operator runs. A namespace with the same name
	// on any other cluster inherits nothing from such a grant.
	Cluster          string   `json:"cluster"`
	Namespace        string   `json:"namespace"`
	AllowedRootHosts []string `json:"allowedRootHosts"`
}

// Load reads the entitlement policy from the ConfigMap named name in namespace. The
// operator passes a reader that can see the operator namespace even when the manager
// cache is scoped with --watch-namespaces (the manager's uncached API reader); any
// other reader works too. A missing ConfigMap is distinct from an empty one: it yields
// a nil policy with no error so the caller can report a configuration error, while a
// present ConfigMap that grants nothing parses to an empty policy that simply entitles
// nothing. Malformed policy is returned as an error.
func Load(ctx context.Context, c client.Reader, namespace, name string) (*Config, error) {
	configMap := &corev1.ConfigMap{}
	err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, configMap)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return Parse(configMap.Data[EntitlementsDataKey])
}

// Parse decodes an entitlements.yaml payload.
func Parse(data string) (*Config, error) {
	config := &Config{}
	if strings.TrimSpace(data) == "" {
		return config, nil
	}
	if err := yaml.UnmarshalStrict([]byte(data), config); err != nil {
		return nil, fmt.Errorf("invalid entitlements config: %w", err)
	}
	for i, tenant := range config.Tenants {
		if tenant.Cluster != "" && strings.TrimSpace(tenant.Cluster) == "" {
			return nil, fmt.Errorf("invalid entitlements config: tenants[%d].cluster must be a cluster name or omitted (an empty value scopes the grant to this cluster)", i)
		}
		if strings.ContainsAny(tenant.Cluster, " \t") {
			return nil, fmt.Errorf("invalid entitlements config: tenants[%d].cluster must not contain whitespace (a cluster is named after the kubeconfig secret that connects it): %q", i, tenant.Cluster)
		}
		if strings.TrimSpace(tenant.Namespace) == "" {
			return nil, fmt.Errorf("invalid entitlements config: tenants[%d].namespace must not be empty", i)
		}
		for j, host := range tenant.AllowedRootHosts {
			if NormalizeHost(host) == "" {
				return nil, fmt.Errorf("invalid entitlements config: tenants[%d].allowedRootHosts[%d] must not be empty", i, j)
			}
		}
	}
	return config, nil
}

// Entitled reports whether namespace, claimed on cluster, may claim rootHost, returning
// the policy grant that matched (if any).
//
// cluster is the identity of the cluster the record is being claimed from:
// LocalCluster (empty) for records reconciled on the operator's own cluster, or the
// cluster's name — its kubeconfig secret name — for delegated records claimed from a
// connected cluster. A Tenant entry matches only that identity: entries carrying a
// cluster never authorize local records, and entries without one never authorize remote
// claims.
//
// A host is entitled when it equals, or is a dot-bounded subdomain of, an allowed root host
// configured for that (cluster, namespace). Grants only extend down the tree: an entry for
// "app.example.com" allows "sub.app.example.com" but never "example.com" or
// "mail.example.com".
func (c *Config) Entitled(cluster, namespace, rootHost string) (bool, string) {
	if c == nil {
		return false, ""
	}
	host := NormalizeHost(rootHost)
	if host == "" || strings.TrimSpace(namespace) == "" {
		return false, ""
	}
	cluster = strings.TrimSpace(cluster)
	for _, tenant := range c.Tenants {
		if strings.TrimSpace(tenant.Cluster) != cluster {
			continue
		}
		if strings.TrimSpace(tenant.Namespace) != strings.TrimSpace(namespace) {
			continue
		}
		for _, allowed := range tenant.AllowedRootHosts {
			grant := NormalizeHost(allowed)
			if grant == "" {
				continue
			}
			if host == grant || strings.HasSuffix(host, "."+grant) {
				return true, allowed
			}
		}
	}
	return false, ""
}

// NormalizeHost lowercases a DNS host, drops a trailing dot and strips any leading wildcard
// prefix: wildcards are a property of the record, not of the claim, and a wildcard grant
// covers the same names as its base domain. Policy matching therefore always happens on the
// base host, mirroring DNSRecord.GetRootHost().
func NormalizeHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimSuffix(host, ".")
	host, _ = strings.CutPrefix(host, v1alpha1.WildcardPrefix)
	return host
}
