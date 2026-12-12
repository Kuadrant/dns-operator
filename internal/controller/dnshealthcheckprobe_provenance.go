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
	"reflect"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kuadrant/dns-operator/api/v1alpha1"
	"github.com/kuadrant/dns-operator/internal/common"
)

// Probe provenance checks.
//
// DNSHealthCheckProbe is a tenant-writable CR: namespace editors commonly hold write
// access to it. Without a
// provenance check the probe reconciler would honour probes no DNSRecord asked for,
// dialling arbitrary addresses/ports on behalf of whoever can write a CR in their
// namespace, and turning the probe CR status into a status-code oracle.
//
// The operator records its own provenance on every probe it creates
// (internal/controller/dnsrecord_healthchecks.go):
//   - the ProbeOwnerLabel label (record name, or UID hash for names over 63 chars),
//   - a controller owner reference to the owning DNSRecord,
//   - a spec derived deterministically from the record (name = "<record>-<leaf>",
//     spec = a copy of the record's health check config with hostname = root host
//     and address = a leaf target).
//
// hasValidProvenance recomputes that expected shape from the (untrusted) probe CR and
// the owner DNSRecord, and only probes that match it in full are reconciled. The
// residual risk is accepted: an editor cannot target endpoints its own record does not
// already use.

// Fixed status reasons for rejected probes. Deliberately not derived from any
// attacker-influenced input: a rejected probe's status must not become an oracle.
const (
	probeNotOwnedReason   = "probe is not owned by a DNSRecord in this namespace"
	probeNotDesiredReason = "probe spec does not match the desired health check probes of its owner DNSRecord"
	probeProbesOffReason  = "health check probes are disabled for this operator"
)

// hasValidProvenance reports whether the given probe was created by this operator for
// an owner DNSRecord that still desires it, i.e. whether reconciling it would act on
// the operator's intent rather than a tenant's. The returned reason is a fixed
// category string and is empty for valid probes.
func hasValidProvenance(ctx context.Context, clt client.Client, probe *v1alpha1.DNSHealthCheckProbe) (bool, string, error) {
	// When probes are disabled the operator maintains no probes at all: honour none.
	if !probesEnabled {
		return false, probeProbesOffReason, nil
	}

	record, err := findProbeOwnerRecord(ctx, clt, probe)
	if err != nil {
		return false, "", err
	}
	if record == nil {
		return false, probeNotOwnedReason, nil
	}
	desired, ok := desiredProbeFor(record, probe.Name)
	if !ok || !reflect.DeepEqual(probe.Spec, desired.Spec) {
		return false, probeNotDesiredReason, nil
	}
	return true, "", nil
}

// findProbeOwnerRecord returns the DNSRecord the given probe was created for. Ownership
// is anchored on the probe's controller owner reference (name and UID), not on the
// probe's owner label: records are looked up by their real name, so another record whose
// name happens to equal a long-name record's owner label value (its UID hash) cannot
// shadow the true owner. The owner label is then verified to be the canonical value
// (BuildOwnerLabelValue) for that record, keeping both supported representations valid —
// the record name, or its UID hash when the name is longer than 63 characters. It
// returns nil (and no error) when no such record exists.
func findProbeOwnerRecord(ctx context.Context, clt client.Client, probe *v1alpha1.DNSHealthCheckProbe) (*v1alpha1.DNSRecord, error) {
	owner := metav1.GetControllerOf(probe)
	if owner == nil {
		return nil, nil
	}

	gv, err := schema.ParseGroupVersion(owner.APIVersion)
	if err != nil || gv != v1alpha1.GroupVersion || owner.Kind != "DNSRecord" {
		return nil, nil
	}

	record := &v1alpha1.DNSRecord{}
	err = clt.Get(ctx, client.ObjectKey{Namespace: probe.Namespace, Name: owner.Name}, record)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}

	// Owner references always carry a UID; tolerate it being absent anyway, but never
	// accept a reference to a different object instance.
	if owner.UID != "" && owner.UID != record.GetUID() {
		return nil, nil
	}

	if GetOwnerFromLabel(probe) != BuildOwnerLabelValue(record) {
		return nil, nil
	}
	return record, nil
}

// desiredProbeFor rebuilds the probe set the operator would currently create for the
// given record (mirroring ReconcileHealthChecks) and returns the one matching
// probeName, if any. No probes are desired for records without a health check spec,
// for wildcard root hosts, or while probes are disabled.
func desiredProbeFor(record *v1alpha1.DNSRecord, probeName string) (*v1alpha1.DNSHealthCheckProbe, bool) {
	if record.Spec.HealthCheck == nil || strings.HasPrefix(record.Spec.RootHost, v1alpha1.WildcardPrefix) {
		return nil, false
	}
	leafs := common.GetLeafsTargets(common.MakeTreeFromDNSRecord(record), ptr.To([]string{}))
	for _, probe := range buildDesiredProbes(record, leafs, allowInsecureCert) {
		if probe.Name == probeName {
			return probe, true
		}
	}
	return nil, false
}
