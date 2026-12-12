/*
Copyright 2024.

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

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap/zapcore"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes/scheme"
	_ "k8s.io/client-go/plugin/pkg/client/auth"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	zap "sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	kubeconfigprovider "sigs.k8s.io/multicluster-runtime/providers/kubeconfig"

	"github.com/kuadrant/dns-operator/api/v1alpha1"
	"github.com/kuadrant/dns-operator/internal/controller"
	"github.com/kuadrant/dns-operator/internal/entitlement"
	dnsMetrics "github.com/kuadrant/dns-operator/internal/metrics"
	"github.com/kuadrant/dns-operator/internal/probes"
	"github.com/kuadrant/dns-operator/internal/provider"
	_ "github.com/kuadrant/dns-operator/internal/provider/aws"
	_ "github.com/kuadrant/dns-operator/internal/provider/azure"
	_ "github.com/kuadrant/dns-operator/internal/provider/coredns"
	ep "github.com/kuadrant/dns-operator/internal/provider/endpoint"
	_ "github.com/kuadrant/dns-operator/internal/provider/google"
	_ "github.com/kuadrant/dns-operator/internal/provider/inmemory"
	"github.com/kuadrant/dns-operator/types"
	//+kubebuilder:scaffold:imports
)

var (
	setupLog        = ctrl.Log.WithName("setup")
	gitSHA          string // pass ldflag here to display gitSHA hash
	dirty           string // must be string as passed in by ldflag to determine display .
	version         string // must be string as passed in by ldflag to determine display .
	delegationRoles = []string{controller.DelegationRolePrimary, controller.DelegationRoleSecondary}

	// controller flags
	metricsAddr            string
	enableLeaderElection   bool
	probeAddr              string
	pprofAddr              string
	minRequeueTime         time.Duration
	maxRequeueTime         time.Duration
	providers              stringSliceFlags
	dnsProbesEnabled       bool
	allowInsecureCerts     bool
	clusterSecretNamespace string
	clusterSecretLabel     string
	watchNamespaces        string
	delegationRole         string
	group                  types.Group
	logMode                string
	logLevel               string
	entitlementsMode       string
	entitlementsConfigMap  string

	// represents both flag and envar key
	metricsAddrKey            = variableKey("metrics-bind-address")
	enableLeaderElectionKey   = variableKey("leader-elect")
	probeAddrKey              = variableKey("health-probe-bind-address")
	pprofAddressKey           = variableKey("pprof-bind-address")
	minRequeueTimeKey         = variableKey("min-requeue-time")
	maxRequeueTimeKey         = variableKey("max-requeue-time")
	providersKey              = variableKey("provider")
	dnsProbesEnabledKey       = variableKey("enable-probes")
	allowInsecureCertsKey     = variableKey("insecure-health-checks")
	clusterSecretNamespaceKey = variableKey("cluster-secret-namespace")
	clusterSecretLabelKey     = variableKey("cluster-secret-label")
	watchNamespacesKey        = variableKey("watch-namespaces")
	delegationRoleKey         = variableKey("delegation-role")
	groupKey                  = variableKey("group")
	logModeKey                = variableKey("log-mode")
	logLevelKey               = variableKey("log-level")
	entitlementsModeKey       = variableKey("entitlements-mode")
	entitlementsConfigMapKey  = variableKey("entitlements-configmap")
)

const (
	RequeueDuration           = time.Minute * 15
	DefaultValidationDuration = time.Second * 5

	DefaultClusterSecretNamespace = "dns-operator-system"
	DefaultClusterSecretLabel     = "kuadrant.io/multicluster-kubeconfig"

	DefaultLogLevel = zapcore.InfoLevel
	DefaultLogMode  = "debug"
)

func init() {
	runtime.Must(v1alpha1.AddToScheme(scheme.Scheme))
	//+kubebuilder:scaffold:scheme
}

func printControllerMetaInfo() {
	setupLog.Info("build information", "version", version, "commit", gitSHA, "dirty", dirty)
}

func main() {
	flag.BoolVar(&dnsProbesEnabled, dnsProbesEnabledKey.Flag(), true, "Enable DNSHealthProbes controller.")
	flag.BoolVar(&allowInsecureCerts, allowInsecureCertsKey.Flag(), true, "Allow DNSHealthProbes to use insecure certificates")

	flag.StringVar(&metricsAddr, metricsAddrKey.Flag(), ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, probeAddrKey.Flag(), ":8081", "The address the probe endpoint binds to.")
	flag.StringVar(&pprofAddr, pprofAddressKey.Flag(), ":8084", "The address the pprof endpoints can be reached at.")
	flag.BoolVar(&enableLeaderElection, enableLeaderElectionKey.Flag(), false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.DurationVar(&maxRequeueTime, maxRequeueTimeKey.Flag(), RequeueDuration,
		"The maximum times it takes between reconciliations of DNS Record "+
			"Controls how ofter record is reconciled")
	flag.DurationVar(&minRequeueTime, minRequeueTimeKey.Flag(), DefaultValidationDuration,
		"The minimal timeout between calls to the DNS Provider"+
			"Controls if we commit to the full reconcile loop")
	flag.Var(&providers, providersKey.Flag(), "DNS Provider(s) to enable. Can be passed multiple times e.g. --provider aws --provider google, or as a comma separated list e.g. --provider aws,gcp")

	flag.StringVar(&clusterSecretNamespace, clusterSecretNamespaceKey.Flag(), DefaultClusterSecretNamespace, "The Namespace to look for cluster secrets.")
	flag.StringVar(&clusterSecretLabel, clusterSecretLabelKey.Flag(), DefaultClusterSecretLabel, "The label that identifies a Secret resource as a cluster secret.")
	flag.StringVar(&watchNamespaces, watchNamespacesKey.Flag(), "", "Comma separated list of default namespaces.")
	flag.StringVar(&logLevel, logLevelKey.Flag(), DefaultLogLevel.String(), "Log level")
	flag.StringVar(&logMode, logModeKey.Flag(), DefaultLogMode, "Log mode")

	// Namespace DNS entitlement policy: any namespace editor can create
	// DNSRecords, so publishing must be gated on an explicit
	// per-namespace root host grant held in the operator's own namespace.
	flag.StringVar(&entitlementsMode, entitlementsModeKey.Flag(), string(entitlement.DefaultMode),
		"How the namespace DNS entitlement policy is applied: 'audit' (default) logs violations but keeps publishing, "+
			"'enforce' refuses to reconcile DNSRecords whose root host is not entitled to the record's namespace (and, for delegated records, cluster), 'off' disables the check.")
	flag.StringVar(&entitlementsConfigMap, entitlementsConfigMapKey.Flag(), entitlement.DefaultConfigMapName,
		"Name of the ConfigMap in the cluster secret namespace that holds the namespace DNS entitlement policy; an entry grants a namespace (optionally scoped to one remote cluster via its 'cluster' field, the cluster's kubeconfig secret name) its allowed root hosts (data key: "+entitlement.EntitlementsDataKey+").")

	flag.Var(newDelegationRoleValue(controller.DelegationRolePrimary, &delegationRole), delegationRoleKey.Flag(), "The delegation role for this controller. Must be one of 'primary'(default), or 'secondary'")

	flag.Var(&group, groupKey.Flag(), "Set Group for dns-operator")

	flag.Parse()

	ctrl.SetLogger(zap.New(withLogLevel(logLevel), withLogMode(logMode)))

	printControllerMetaInfo()
	overrideControllerFlags()

	ctx := ctrl.SetupSignalHandler()
	defaultOptions := ctrl.Options{
		Scheme:                 scheme.Scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		WebhookServer:          webhook.NewServer(webhook.Options{Port: 9443}),
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "a3f98d6c.kuadrant.io",
		// make pprof info available at /debug/pprof/${type} where type is one of (goroutine, heap, threadcreate block mutex, profile, trace)
		// https://pkg.go.dev/runtime/pprof
		PprofBindAddress: pprofAddr,
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{
				&corev1.Secret{}: {
					// The multicluster-runtime configures a watch on secrets.
					// This is out of our control.
					// Disabling caching on watches is not possible.
					// We can filter based on the expected labels for the multicluster configurations.
					// Secrets provided by the providerRefs are not cached.
					Label: labels.SelectorFromSet(labels.Set{"kuadrant.io/multicluster-kubeconfig": "true"}),
				},
			},
		},
		Client: client.Options{
			Cache: &client.CacheOptions{
				DisableFor: []client.Object{
					&corev1.Secret{},
				},
			},
		},
	}

	if pprofAddr != "" {
		setupLog.Info("Pprof configured", "listening", pprofAddr)
	}

	if watchNamespaces != "" {
		namespaces := strings.Split(watchNamespaces, ",")
		setupLog.Info("watching namespaces set ", watchNamespacesKey.Flag(), namespaces)
		defaultNamespaces := map[string]cache.Config{}
		for _, ns := range namespaces {
			defaultNamespaces[ns] = cache.Config{}
		}
		defaultOptions.Cache.DefaultNamespaces = defaultNamespaces
	}

	var mgr ctrl.Manager
	var mcmgr mcmanager.Manager
	var clusterProvider *kubeconfigprovider.Provider
	var err error
	setupLog.Info(fmt.Sprintf("using group: %s", group))
	setupLog.Info("using delegation role: ", "delegationRole", delegationRole)
	if delegationRole == controller.DelegationRoleSecondary {
		setupLog.Info("Creating manager")
		// Use the normal controller runtime manager when running with the secondary delegation role
		mgr, err = ctrl.NewManager(ctrl.GetConfigOrDie(), defaultOptions)
		if err != nil {
			setupLog.Error(err, "unable to start manager")
			os.Exit(1)
		}
	} else {
		// Create the kubeconfig provider with options
		clusterProviderOpts := kubeconfigprovider.Options{
			Namespace:             clusterSecretNamespace,
			KubeconfigSecretLabel: clusterSecretLabel,
			KubeconfigSecretKey:   "kubeconfig",
		}

		// Create the provider first, then the manager with the provider
		setupLog.Info("Creating cluster provider")
		clusterProvider = kubeconfigprovider.New(clusterProviderOpts)

		// Setup a cluster-aware Manager, with the provider to lookup clusters.
		setupLog.Info("Creating cluster aware manager")
		mcmgr, err = mcmanager.New(ctrl.GetConfigOrDie(), clusterProvider, defaultOptions)
		if err != nil {
			setupLog.Error(err, "unable to start multi cluster manager")
			os.Exit(1)
		}

		// Setup provider controller with the manager.
		err = clusterProvider.SetupWithManager(ctx, mcmgr)
		if err != nil {
			setupLog.Error(err, "Unable to setup provider with manager")
			os.Exit(1)
		}

		mgr = mcmgr.GetLocalManager()
	}

	metrics.Registry.MustRegister(&dnsMetrics.LocalCollector{Ctx: ctx, Mgr: mgr})

	// Create and register the remote cluster collector (only for primary delegation role)
	var remoteClusterCollector *dnsMetrics.RemoteClusterCollector
	if delegationRole == controller.DelegationRolePrimary {
		remoteClusterCollector = dnsMetrics.NewRemoteClusterCollector(clusterProvider)
		metrics.Registry.MustRegister(remoteClusterCollector)
	}

	if len(providers) == 0 {
		defaultProviders := provider.RegisteredDefaultProviders()
		if defaultProviders == nil {
			setupLog.Error(fmt.Errorf("no default providers registered"), "unable to set providers")
			os.Exit(1)
		}
		providers = defaultProviders
	}

	dynamicClient, err := dynamic.NewForConfig(mgr.GetConfig())
	if err != nil {
		setupLog.Error(err, "unable to create dynamic client for cluster")
		os.Exit(1)
	}

	// Resolve the entitlements mode early so an invalid value fails fast at startup.
	entitlementsEnforcementMode, err := entitlement.ParseMode(entitlementsMode)
	if err != nil {
		setupLog.Error(err, "invalid entitlements mode")
		os.Exit(1)
	}
	setupLog.Info("using entitlements mode", "mode", entitlementsEnforcementMode,
		"configmap", fmt.Sprintf("%s/%s", clusterSecretNamespace, entitlementsConfigMap))

	setupLog.Info("init provider factory", "providers", providers)
	providerFactory, err := provider.NewFactory(mgr.GetClient(), dynamicClient, providers, ep.NewAuthoritativeDNSRecordProvider)
	if err != nil {
		setupLog.Error(err, "unable to create provider factory")
		os.Exit(1)
	}

	if minRequeueTime <= 0 || maxRequeueTime <= 0 {
		setupLog.Error(fmt.Errorf("min-requeue-time (%s) and max-requeue-time (%s) must be greater than zero", minRequeueTime, maxRequeueTime), "invalid configuration")
		os.Exit(1)
	}
	if minRequeueTime > maxRequeueTime {
		setupLog.Error(fmt.Errorf("min-requeue-time (%s) must not exceed max-requeue-time (%s)", minRequeueTime, maxRequeueTime), "invalid configuration")
		os.Exit(1)
	}

	dnsRecordController := &controller.DNSRecordReconciler{
		BaseDNSRecordReconciler: controller.BaseDNSRecordReconciler{
			Scheme:                   mgr.GetScheme(),
			ProviderFactory:          providerFactory,
			DelegationRole:           delegationRole,
			Group:                    group,
			TXTResolver:              &controller.DefaultTXTResolver{},
			EntitlementMode:          entitlementsEnforcementMode,
			EntitlementConfigMapName: entitlementsConfigMap,
			EntitlementNamespace:     clusterSecretNamespace,
			EntitlementReader:        mgr.GetAPIReader(),
		},
		Client: mgr.GetClient(),
	}

	if err = dnsRecordController.SetupWithManager(mgr, maxRequeueTime, minRequeueTime, dnsProbesEnabled, allowInsecureCerts); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "DNSRecord")
		os.Exit(1)
	}

	if mcmgr != nil {
		remoteDNSRecordController := &controller.RemoteDNSRecordReconciler{
			BaseDNSRecordReconciler: controller.BaseDNSRecordReconciler{
				Scheme:                   mgr.GetScheme(),
				ProviderFactory:          providerFactory,
				DelegationRole:           delegationRole,
				Group:                    group,
				TXTResolver:              &controller.DefaultTXTResolver{},
				EntitlementMode:          entitlementsEnforcementMode,
				EntitlementConfigMapName: entitlementsConfigMap,
				EntitlementNamespace:     clusterSecretNamespace,
				EntitlementReader:        mgr.GetAPIReader(),
			},
			RemoteClusterCollector: remoteClusterCollector,
		}

		if err = remoteDNSRecordController.SetupWithManager(mcmgr, maxRequeueTime, false); err != nil {
			setupLog.Error(err, "unable to create controller", "controller", "RemoteDNSRecord")
			os.Exit(1)
		}
	}

	if dnsProbesEnabled {
		probeCollector := dnsMetrics.NewProbeCollector()
		metrics.Registry.MustRegister(probeCollector)

		probeManager := probes.NewProbeManager(probeCollector)
		if err = (&controller.DNSProbeReconciler{
			Client:       mgr.GetClient(),
			Scheme:       mgr.GetScheme(),
			ProbeManager: probeManager,
		}).SetupWithManager(mgr, maxRequeueTime, minRequeueTime); err != nil {
			setupLog.Error(err, "unable to create controller", "controller", "DNSProbe")
			os.Exit(1)
		}
	}

	//+kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

// overrideControllerFlags overrides "some-flag" with value of "SOME_FLAG" envar.
func overrideControllerFlags() {
	for _, env := range os.Environ() {
		pair := strings.SplitN(env, "=", 2)
		k := pair[0]
		v := pair[1]
		switch k {
		case dnsProbesEnabledKey.Envar():
			value, parseErr := strconv.ParseBool(v)
			if parseErr == nil {
				dnsProbesEnabled = value
				setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", dnsProbesEnabledKey.Flag(), v))
			}
		case allowInsecureCertsKey.Envar():
			value, parseErr := strconv.ParseBool(v)
			if parseErr == nil {
				allowInsecureCerts = value
				setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", allowInsecureCertsKey.Flag(), v))
			}
		case metricsAddrKey.Envar():
			metricsAddr = v
			setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", metricsAddrKey.Flag(), v))
		case probeAddrKey.Envar():
			probeAddr = v
			setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", probeAddrKey.Flag(), v))
		case enableLeaderElectionKey.Envar():
			value, parseErr := strconv.ParseBool(v)
			if parseErr == nil {
				enableLeaderElection = value
				setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", enableLeaderElectionKey.Flag(), v))
			}
		case maxRequeueTimeKey.Envar():
			value, parseErr := time.ParseDuration(v)
			if parseErr == nil {
				maxRequeueTime = value
				setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", maxRequeueTimeKey.Flag(), v))
			}
		case minRequeueTimeKey.Envar():
			value, parseErr := time.ParseDuration(v)
			if parseErr == nil {
				minRequeueTime = value
				setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", minRequeueTimeKey.Flag(), v))
			}
		case providersKey.Envar():
			sliceFlag := stringSliceFlags{}
			parseErr := sliceFlag.Set(v)
			if parseErr == nil {
				providers = sliceFlag
				setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", providersKey.Flag(), v))
			}
		case clusterSecretNamespaceKey.Envar():
			clusterSecretNamespace = v
			setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", clusterSecretNamespaceKey.Flag(), v))
		case entitlementsModeKey.Envar():
			entitlementsMode = v
			setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", entitlementsModeKey.Flag(), v))
		case entitlementsConfigMapKey.Envar():
			entitlementsConfigMap = v
			setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", entitlementsConfigMapKey.Flag(), v))
		case clusterSecretLabelKey.Envar():
			clusterSecretLabel = v
			setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", clusterSecretLabelKey.Flag(), v))
		case watchNamespacesKey.Envar():
			watchNamespaces = v
			setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", watchNamespacesKey.Flag(), v))
		case delegationRoleKey.Envar():
			role := newDelegationRoleValue(delegationRole, &delegationRole)
			parseErr := role.Set(v)
			if parseErr == nil {
				setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", delegationRoleKey.Flag(), v))
			}
		case groupKey.Envar():
			parseErr := group.Set(v)
			if parseErr != nil {
				setupLog.Info("unable to parse group type from configmap", "value", v, "error", parseErr)
				os.Exit(1)
			}
			setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", groupKey.Flag(), v))
		case logModeKey.Envar():
			logMode = v
			setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", logModeKey.Flag(), v))
		case logLevelKey.Envar():
			logLevel = v
			setupLog.Info(fmt.Sprintf("overriding %s flag with \"%s\" value", logLevelKey.Flag(), v))
		}
	}
}

type stringSliceFlags []string

func (n *stringSliceFlags) String() string {
	return strings.Join(*n, ",")
}

func (n *stringSliceFlags) Set(s string) error {
	if len(s) == 0 {
		return fmt.Errorf("cannot be empty")
	}
	for _, strVal := range strings.Split(s, ",") {
		for _, v := range *n {
			if v == strVal {
				return nil
			}
		}
		*n = append(*n, strVal)
	}
	return nil
}

// represents a variableKey of a variable that can be passed to the controller as flag or envar
type variableKey string

// Flag returns string of format "some-value"
func (v *variableKey) Flag() string {
	s := strings.ToLower(string(*v))
	return strings.ReplaceAll(s, "_", "-")
}

// Envar returns a string of format "SOME_VALUE"
func (v *variableKey) Envar() string {
	s := strings.ToUpper(string(*v))
	return strings.ReplaceAll(s, "-", "_")
}

type delegationRoleValue string

func (f *delegationRoleValue) String() string { return string(*f) }

func (f *delegationRoleValue) Set(val string) error {
	if !slices.Contains(delegationRoles, val) {
		return fmt.Errorf("must be one of %v", delegationRoles)
	}
	*f = delegationRoleValue(val)
	return nil
}

func newDelegationRoleValue(val string, p *string) *delegationRoleValue {
	*p = val
	return (*delegationRoleValue)(p)
}

func withLogLevel(logLevel string) func(*zap.Options) {
	lvl, err := zapcore.ParseLevel(logLevel)
	if err != nil {
		// If unable to parse the log level, set default
		lvl = DefaultLogLevel
	}

	return func(options *zap.Options) {
		options.Level = lvl
	}
}

func withLogMode(logMode string) func(*zap.Options) {
	return func(options *zap.Options) {
		options.Development = logMode == "development"
	}
}
