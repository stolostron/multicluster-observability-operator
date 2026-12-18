// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package config

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	ocinfrav1 "github.com/openshift/api/config/v1"
	operatorv1 "github.com/openshift/api/operator/v1"
	routev1 "github.com/openshift/api/route/v1"
	imagev1client "github.com/openshift/client-go/image/clientset/versioned/typed/image/v1"
	"github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring"
	prometheusv1alpha1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1alpha1"
	observabilityv1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	obsv1alpha1 "github.com/stolostron/observatorium-operator/api/v1alpha1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	crLabelKey                        = "observability.open-cluster-management.io/name"
	clusterNameLabelKey               = "cluster"
	ObsAPIGateway                     = "observatorium-api"
	McoaObsAPIGateway                 = "mcoa-observatorium-api"
	McoaObsAPIAnnotation              = "mcoa-obs-api"
	infrastructureConfigName          = "cluster"
	defaultMCONamespace               = "open-cluster-management"
	defaultNamespace                  = "open-cluster-management-observability"
	defaultTenantName                 = "default"
	defaultCRName                     = "observability"
	operandNamePrefix                 = "observability-"
	OpenshiftIngressOperatorNamespace = "openshift-ingress-operator"
	OpenshiftIngressNamespace         = "openshift-ingress"
	OpenshiftIngressOperatorCRName    = "default"
	OpenshiftIngressDefaultCertName   = "router-certs-default"
	OpenshiftIngressRouteCAName       = "router-ca"

	AnnotationKeyImageRepository = "mco-imageRepository"
	AnnotationKeyImageTagSuffix  = "mco-imageTagSuffix"
	AnnotationMCOPause           = "mco-pause"
	AnnotationCertDuration       = "mco-cert-duration"
	AnnotationDisableMCOAlerting = "mco-disable-alerting"
	AnnotationDisableUWMAlerting = "mco-disable-uwl-alerting"
	// AnnotationMCOManagedLogging selects MCOA's managed LokiStack and log forwarder.
	AnnotationMCOManagedLogging = "mco-managed-logging"
	// AnnotationMCOThanosOperator enables MCOA's Thanos operator.
	AnnotationMCOThanosOperator = "mco-thanos-operator"
	// AnnotationMCOAThanosOperator is the corresponding annotation on the MCOA AddOnDeploymentConfig.
	AnnotationMCOAThanosOperator = "mcoa-thanos-operator"

	MCHUpdatedRequestName               = "mch-updated-request"
	MCOUpdatedRequestName               = "mco-updated-request"
	ClusterManagementAddOnUpdateName    = "clustermgmtaddon-updated-request"
	AddonDeploymentConfigUpdateName     = "addondc-updated-request"
	MulticloudConsoleRouteName          = "multicloud-console"
	ImageManifestConfigMapNamePrefix    = "mch-image-manifest-"
	OCMManifestConfigMapTypeLabelKey    = "ocm-configmap-type"
	OCMManifestConfigMapTypeLabelValue  = "image-manifest"
	OCMManifestConfigMapVersionLabelKey = "ocm-release-version"

	ComponentVersion = "COMPONENT_VERSION"

	ServerCACerts    = "observability-server-ca-certs"
	ClientCACerts    = "observability-client-ca-certs"
	ServerCerts      = "observability-server-certs"
	ServerCertCN     = "observability-server-certificate"
	GrafanaCerts     = "observability-grafana-certs"
	GrafanaCN        = "grafana"
	ManagedClusterOU = "acm"

	GrafanaRouteName         = "grafana"
	GrafanaServiceName       = "grafana"
	GrafanaOauthClientName   = "grafana-proxy-client" // #nosec G101 -- Not a hardcoded credential.
	GrafanaOauthClientSecret = "grafana-proxy-client" // #nosec G101 -- Not a hardcoded credential.

	AlertmanagerAccessorSAName     = "observability-alertmanager-accessor"
	AlertmanagerAccessorSecretName = "observability-alertmanager-accessor" // #nosec G101 -- Not a hardcoded credential.
	AlertmanagerServiceName        = "alertmanager"
	AlertmanagerRouteName          = "alertmanager"

	AlertRuleDefaultConfigMapName    = "thanos-ruler-default-rules"
	AlertRuleDefaultFileKey          = "default_rules.yaml"
	AlertRuleHubMetricsConfigMapName = "thanos-ruler-hub-metrics-rules"
	AlertRuleHubMetricsFileKey       = "hub_rules.yaml"
	AlertRuleCustomConfigMapName     = "thanos-ruler-custom-rules"
	AlertRuleCustomFileKey           = "custom_rules.yaml"
	AlertmanagerConfigName           = "alertmanager-config"

	AlertmanagersDefaultConfigMapName     = "thanos-ruler-config"
	AlertmanagersDefaultConfigFileKey     = "config.yaml"
	AlertmanagersDefaultCaBundleMountPath = "/etc/thanos/configmaps/alertmanager-ca-bundle"
	AlertmanagersDefaultCaBundleName      = "alertmanager-ca-bundle"
	AlertmanagersDefaultCaBundleKey       = "service-ca.crt"

	AllowlistCustomConfigMapName              = "observability-metrics-custom-allowlist"
	ManagedClusterLabelAllowListConfigMapName = "observability-managed-cluster-label-allowlist"

	ProxyServiceName      = "rbac-query-proxy"
	ProxyRouteName        = "rbac-query-proxy"
	ProxyRouteBYOCAName   = "proxy-byo-ca"
	ProxyRouteBYOCERTName = "proxy-byo-cert"

	ValidatingWebhookConfigurationName = "multicluster-observability-operator"
	WebhookServiceName                 = "multicluster-observability-webhook-service"
	BackupLabelName                    = "cluster.open-cluster-management.io/backup"
	BackupLabelValue                   = ""
	OpenShiftClusterMonitoringlabel    = "openshift.io/cluster-monitoring"
)

const (
	DefaultImgRepository = "quay.io/stolostron"
	DefaultImgTagSuffix  = "2.13.0-SNAPSHOT-2025-03-07-03-19-34"

	ObservatoriumImgRepo           = "quay.io/observatorium"
	ObservatoriumAPIImgName        = "observatorium"
	ObservatoriumOperatorImgName   = "observatorium-operator"
	ObservatoriumOperatorImgKey    = "observatorium_operator"
	ThanosReceiveControllerImgName = "thanos-receive-controller"
	// ThanosReceiveControllerKey is used to get from mch-image-manifest.xxx configmap.
	ThanosReceiveControllerKey    = "thanos_receive_controller"
	ThanosReceiveControllerImgTag = "master-2022-04-01-b58820f"
	ThanosImgName                 = "thanos"

	MemcachedImgRepo = "quay.io/ocm-observability"
	MemcachedImgName = "memcached"
	MemcachedImgTag  = "1.6.3-alpine"

	MemcachedExporterImgRepo = "quay.io/prometheus"
	MemcachedExporterImgName = "memcached-exporter"
	MemcachedExporterKey     = "memcached_exporter"
	MemcachedExporterImgTag  = "v0.9.0"

	GrafanaImgKey               = "grafana"
	GrafanaDashboardLoaderName  = "grafana-dashboard-loader" // #nosec G101 -- Not a hardcoded credential.
	GrafanaDashboardLoaderKey   = "grafana_dashboard_loader" // #nosec G101 -- Not a hardcoded credential.
	GrafanaCustomDashboardLabel = "grafana-custom-dashboard"

	AlertManagerImgName           = "prometheus-alertmanager"
	AlertManagerImgKey            = "prometheus_alertmanager"
	ConfigmapReloaderImgRepo      = "quay.io/openshift"
	ConfigmapReloaderImgName      = "origin-configmap-reloader"
	ConfigmapReloaderImgTagSuffix = "4.8.0"
	ConfigmapReloaderKey          = "configmap_reloader"
	KubeRBACProxyKey              = "kube_rbac_proxy"
	KubeRBACProxyImgName          = "kube-rbac-proxy"

	EndpointControllerImgName = "endpoint-monitoring-operator"
	EndpointControllerKey     = "endpoint_monitoring_operator"

	MultiClusterObservabilityAddonImgRepo      = "quay.io/rhobs"
	MultiClusterObservabilityAddonImgName      = "multicluster-observability-addon"
	MultiClusterObservabilityAddonImgTagSuffix = "v0.0.1"
	MultiClusterObservabilityAddonImgKey       = "multicluster_observability_addon"

	RBACQueryProxyImgName = "rbac-query-proxy"
	RBACQueryProxyKey     = "rbac_query_proxy"

	MetricsInspectorImgName       = "metrics-inspector"
	MetricsInspectorKey           = "metrics_inspector"
	MetricsInspectorServiceName   = "observability-metrics-inspector"
	MetricsInspectorConfigMapName = "observability-metrics-inspector-config"

	DefaultQueryTimeout = "300s"

	ObservatoriumAPI               = "observatorium-api"
	ThanosCompact                  = "thanos-compact"
	ThanosQuery                    = "thanos-query"
	ThanosQueryFrontend            = "thanos-query-frontend"
	ThanosQueryFrontendMemcached   = "thanos-query-frontend-memcached"
	ThanosRule                     = "thanos-rule"
	ThanosReceive                  = "thanos-receive-default"
	ThanosStoreMemcached           = "thanos-store-memcached"
	ThanosStoreShard               = "thanos-store-shard"
	MemcachedExporter              = "memcached-exporter"
	Grafana                        = "grafana"
	RBACQueryProxy                 = "rbac-query-proxy"
	Alertmanager                   = "alertmanager"
	ThanosReceiveController        = "thanos-receive-controller"
	ObservatoriumOperator          = "observatorium-operator"
	MetricsCollector               = "metrics-collector"
	Observatorium                  = "observatorium"
	MultiClusterObservabilityAddon = "multicluster-observability-addon"
	MetricsInspector               = "metrics-inspector"
	ManagedClusterAddonName        = "observability-controller"

	RetentionResolutionRaw = "365d"
	RetentionResolution5m  = "365d"
	RetentionResolution1h  = "365d"
	RetentionInLocal       = "24h"
	DeleteDelay            = "48h"
	BlockDuration          = "2h"

	DefaultImagePullPolicy = "IfNotPresent"
	DefaultImagePullSecret = "multiclusterhub-operator-pull-secret"
)

const (
	MCORsName = "multiclusterobservabilities"
)

const (
	IngressControllerCRD           = "ingresscontrollers.operator.openshift.io"
	MCHCrdName                     = "multiclusterhubs.operator.open-cluster-management.io"
	MCHGroup                       = "operator.open-cluster-management.io"
	MCHVersion                     = "v1"
	MCHKind                        = "MultiClusterHub"
	MCOCrdName                     = "multiclusterobservabilities.observability.open-cluster-management.io"
	StorageVersionMigrationCrdName = "storageversionmigrations.migration.k8s.io"
	MCGHCrdName                    = "multiclusterglobalhubs.operator.open-cluster-management.io"
)

var PrometheusScrapeConfigsCrdName = fmt.Sprintf("%s.%s", monitoring.GroupName, prometheusv1alpha1.ScrapeConfigName)

const (
	ResourceTypeConfigMap = "ConfigMap"
	ResourceTypeSecret    = "Secret"
)

const (
	HubEndpointOperatorName    = "endpoint-observability-operator"
	HubMetricsCollectorName    = "metrics-collector-deployment"
	HubUwlMetricsCollectorName = "uwl-metrics-collector-deployment"
	HubUwlMetricsCollectorNs   = "openshift-user-workload-monitoring"
	HubEndpointSaName          = "hub-endpoint-observability-operator-sa"
	HubEndpointRoleBindingName = "open-cluster-management:hub-endpoint-observability-operator-rb"
)

const schemeHttps = "https"

const (
	OauthProxyImageStreamName      = "oauth-proxy"
	OauthProxyImageStreamNamespace = "openshift"
)

const (
	ClusterLogForwarderCRDName    = "clusterlogforwarders.observability.openshift.io"
	OpenTelemetryCollectorCRDName = "opentelemetrycollectors.opentelemetry.io"
	InstrumentationCRDName        = "instrumentations.opentelemetry.io"
	PrometheusAgentCRDName        = "prometheusagents.monitoring.rhobs"
	ScrapeConfigCRDName           = "scrapeconfigs.monitoring.rhobs"
	PrometheusRuleCRDName         = "prometheusrules.monitoring.rhobs"
)

const (
	// LokiOperatorNamespace is the namespace Loki Operator is installed into via OLM. Loki
	// Operator is a global (cluster-scoped) operator, so it gets its own dedicated namespace
	// rather than reusing an app namespace, following the same convention OLM examples use for
	// community-catalog operators.
	LokiOperatorNamespace = "kubernetes-operators"

	// LokiOperatorPackageName is the OLM package/Subscription name for Loki Operator.
	LokiOperatorPackageName = "loki-operator"

	// LokiOperatorCatalogSource and LokiOperatorCatalogSourceNamespace point at the
	// community-operators catalog (rather than redhat-operators), since the Red Hat catalog
	// isn't available on every cluster we need to install Loki Operator on.
	LokiOperatorCatalogSource          = "community-operators"
	LokiOperatorCatalogSourceNamespace = "openshift-marketplace"

	// LokiOperatorChannel is the Subscription channel used for the community-operators catalog.
	// Unlike redhat-operators (which uses versioned channels such as stable-6.3 that get pruned
	// over time), community-operators publishes loki-operator on a single flat "alpha" channel,
	// so hardcoding it here doesn't carry the same risk of eventually resolving to nothing.
	LokiOperatorChannel = "alpha"

	// LokiStackCRDName is the CustomResourceDefinition Loki Operator registers once installed.
	// MCO waits for this CRD to exist before assuming Loki Operator is ready.
	LokiStackCRDName = "lokistacks.loki.grafana.com"
)

const (
	// CertManagerOperatorNamespace is the namespace the cert-manager Operator for Red Hat
	// OpenShift is installed into via OLM. It's a global (cluster-scoped) operator, so it
	// follows the same convention as other Red Hat cluster-scoped operators.
	CertManagerOperatorNamespace = "cert-manager-operator"

	// CertManagerOperatorPackageName is the OLM package/Subscription name for the cert-manager
	// Operator for Red Hat OpenShift.
	CertManagerOperatorPackageName = "openshift-cert-manager-operator"

	// CertManagerOperatorCatalogSource and CertManagerOperatorCatalogSourceNamespace point at
	// the default Red Hat operator catalog.
	CertManagerOperatorCatalogSource          = "redhat-operators"
	CertManagerOperatorCatalogSourceNamespace = "openshift-marketplace"

	// CertManagerCertificateCRDName is one of the CustomResourceDefinitions the cert-manager
	// Operator registers once installed. MCO waits for this CRD to exist before assuming
	// cert-manager is ready. MCOA's logging default stack uses cert-manager Certificate/
	// Issuer/ClusterIssuer CRs to issue mTLS certs for log collection/storage.
	CertManagerCertificateCRDName = "certificates.cert-manager.io"

	// CertManagerNamespace is the fixed operand namespace the cert-manager Operator for Red
	// Hat OpenShift deploys the cert-manager controllers into. It's enforced by the operator
	// and can't be changed, so the namespaced cert-manager resources MCO manages (the
	// self-signed Issuer and root CA Certificate below) must live here too.
	CertManagerNamespace = "cert-manager"

	// MCOARootCAIssuerName is the self-signed Issuer MCO creates to mint the MCOA root CA
	// Certificate below. It only ever issues that one Certificate, so it's not meant to be
	// referenced by anything else.
	MCOARootCAIssuerName = "mcoa-root-ca"

	// MCOARootCertificateName is the root CA Certificate (and the Secret it's written to, same
	// name) that backs MCOARootClusterIssuerName. It's what actually signs the leaf
	// certificates MCOA's logging default stack uses for mTLS.
	MCOARootCertificateName = "mcoa-root-cert"

	// MCOARootClusterIssuerName is the cluster-scoped Issuer, backed by MCOARootCertificateName's
	// Secret, that MCOA-rendered Certificates request their mTLS leaf certs from for log
	// collection/storage.
	MCOARootClusterIssuerName = "mcoa-root-issuer"
)

var (
	ErrMultipleMCOInstances = errors.New("more than one MultiClusterObservability CR exists")
	ErrMCONotFound          = errors.New("MultiClusterObservability CR not found")
	mcoaSupportedCRDs       = map[string]string{
		ClusterLogForwarderCRDName:    "v1",
		OpenTelemetryCollectorCRDName: "v1beta1",
		InstrumentationCRDName:        "v1alpha1",
		PrometheusAgentCRDName:        "v1alpha1",
		ScrapeConfigCRDName:           "v1alpha1",
		PrometheusRuleCRDName:         "v1",
	}
)

// ObjectStorgeConf is used to Unmarshal from bytes to do validation.
type ObjectStorgeConf struct {
	Type   string `yaml:"type"`
	Config Config `yaml:"config"`
}

var (
	log                        = logf.Log.WithName("config")
	monitoringCRName           = ""
	tenantUID                  = ""
	imageManifests             = map[string]string{}
	imageManifestConfigMapName = ""
	hasCustomRuleConfigMap     = false
	certDuration               = time.Hour * 24 * 365
	isAlertingDisabled         = false

	// use this map to store the operand name.
	operandNames = map[string]string{}

	MemoryLimitMB   = int32(1024)
	ConnectionLimit = int32(1024)
	MaxItemSize     = "1m"

	BackupResourceMap = map[string]string{
		AllowlistCustomConfigMapName:              ResourceTypeConfigMap,
		AlertRuleCustomConfigMapName:              ResourceTypeConfigMap,
		ManagedClusterLabelAllowListConfigMapName: ResourceTypeConfigMap,

		AlertmanagerConfigName: ResourceTypeSecret,
		ProxyRouteBYOCAName:    ResourceTypeSecret,
		ProxyRouteBYOCERTName:  ResourceTypeSecret,
		DefaultImagePullSecret: ResourceTypeSecret,
	}

	multicloudConsoleRouteHost = ""
	imageManifestCache         sync.Map
)

// GetCrLabelKey returns the key for the CR label injected into the resources created by the operator.
func GetCrLabelKey() string {
	return crLabelKey
}

// GetClusterNameLabelKey returns the key for the injected label.
func GetClusterNameLabelKey() string {
	return clusterNameLabelKey
}

// GetExpectedDeploymentNames returns the list of expected deployment names.
func GetExpectedDeploymentNames() []string {
	return []string{
		GetOperandNamePrefix() + Grafana,
		GetOperandNamePrefix() + ObservatoriumAPI,
		GetOperandNamePrefix() + ThanosQuery,
		GetOperandNamePrefix() + ThanosQueryFrontend,
		GetOperandNamePrefix() + ThanosReceiveController,
		GetOperandNamePrefix() + ObservatoriumOperator,
		GetOperandNamePrefix() + RBACQueryProxy,
	}
}

// GetExpectedStatefulSetNames returns the list of expected statefulset names.
func GetExpectedStatefulSetNames() []string {
	return []string{
		GetOperandNamePrefix() + Alertmanager,
		GetOperandNamePrefix() + ThanosCompact,
		GetOperandNamePrefix() + ThanosReceive,
		GetOperandNamePrefix() + ThanosRule,
		GetOperandNamePrefix() + ThanosStoreMemcached,
		GetOperandNamePrefix() + ThanosStoreShard + "-0",
	}
}

func GetImageManifestConfigMapName() string {
	return imageManifestConfigMapName
}

// ReadImageManifestConfigMap reads configmap with the label ocm-configmap-type=image-manifest.
func ReadImageManifestConfigMap(c client.Client, version string) (map[string]string, bool, error) {
	mcoNamespace := GetMCONamespace()
	// List image manifest configmap with label ocm-configmap-type=image-manifest and ocm-release-version
	matchLabels := map[string]string{
		OCMManifestConfigMapTypeLabelKey:    OCMManifestConfigMapTypeLabelValue,
		OCMManifestConfigMapVersionLabelKey: version,
	}
	listOpts := []client.ListOption{
		client.InNamespace(mcoNamespace),
		client.MatchingLabels(matchLabels),
	}

	imageCMList := &corev1.ConfigMapList{}
	err := c.List(context.TODO(), imageCMList, listOpts...)
	if err != nil {
		return nil, false, fmt.Errorf("failed to list mch-image-manifest configmaps: %w", err)
	}

	if len(imageCMList.Items) != 1 {
		// there should be only one matched image manifest configmap found
		return nil, false, nil
	}

	imageManifests = imageCMList.Items[0].Data
	return imageManifests, true, nil
}

// GetImageManifests...
func GetImageManifests() map[string]string {
	return imageManifests
}

// SetImageManifests sets imageManifests.
func SetImageManifests(images map[string]string) {
	imageManifests = images
}

// ReplaceImage is used to replace the image with specified annotation or imagemanifest configmap.
func ReplaceImage(annotations map[string]string, imageRepo, componentName string) (bool, string) {
	if annotations != nil {
		annotationImageRepo := annotations[AnnotationKeyImageRepository]
		if annotationImageRepo == "" {
			annotationImageRepo = DefaultImgRepository
		}
		// This is for test only. e.g.:
		// if there is "mco-metrics_collector-image" defined in annotation, use it for testing
		componentImage, hasComponentImage := annotations["mco-"+componentName+"-image"]
		tagSuffix, hasTagSuffix := annotations[AnnotationKeyImageTagSuffix]
		sameOrg := strings.Contains(imageRepo, DefaultImgRepository)

		switch {
		case hasComponentImage:
			log.V(1).Info("image replacement: custom image found", "componentImage", componentImage)
			return true, componentImage
		case hasTagSuffix && sameOrg:
			repoSlice := strings.Split(imageRepo, "/")
			imageName := strings.Split(repoSlice[len(repoSlice)-1], ":")[0]
			image := annotationImageRepo + "/" + imageName + ":" + tagSuffix
			log.V(1).Info("image replacement: has tag suffix", "componentName", componentName, "imageRepo", imageRepo, "image", image)
			return true, image
		case !hasTagSuffix:
			image, found := imageManifests[componentName]
			log.V(1).Info("image replacement", "componentName", componentName, "image", image)
			if found {
				return true, image
			}
			return false, ""
		}
		return false, ""
	} else {
		image, found := imageManifests[componentName]
		log.V(1).Info("image replacement", "componentName", componentName, "image", image)
		if found {
			return true, image
		}
		return false, ""
	}
}

// GetDefaultTenantName returns the default tenant name.
func GetDefaultTenantName() string {
	return defaultTenantName
}

// GetObsAPIRouteHost is used to Route's host for Observatorium API. This doesn't take into consideration
// the `advanced.customObservabilityHubURL` configuration.
func GetObsAPIRouteHost(ctx context.Context, client client.Client, namespace string) (string, error) {
	return GetRouteHost(ctx, client, ObsAPIGateway, namespace)
}

// IsMcoaObsAPIEnabled checks the AddOnDeploymentConfig for the mcoa-obs-api annotation.
func IsMcoaObsAPIEnabled(ctx context.Context, c client.Client) bool {
	aodc := &addonv1beta1.AddOnDeploymentConfig{}
	if err := c.Get(ctx, types.NamespacedName{
		Name:      MultiClusterObservabilityAddon,
		Namespace: GetDefaultNamespace(),
	}, aodc); err != nil {
		return false
	}
	return aodc.GetAnnotations()[McoaObsAPIAnnotation] == "true"
}

// GetObsAPIExternalURL is used to get the frontend URL that should be used to reach the Observatorium API instance.
// This takes into consideration the `advanced.customObservabilityHubURL` configuration.
func GetObsAPIExternalURL(ctx context.Context, client client.Client, obsapi string, namespace string) (*url.URL, error) {
	mco := &observabilityv1beta2.MultiClusterObservability{}
	err := client.Get(ctx,
		types.NamespacedName{
			Name: GetMonitoringCRName(),
		}, mco)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	advancedConfig := mco.Spec.AdvancedConfig
	if advancedConfig != nil && advancedConfig.CustomObservabilityHubURL != "" {
		hubObsUrl := advancedConfig.CustomObservabilityHubURL
		obsURL, err := hubObsUrl.URL()
		if err != nil {
			return nil, err
		}
		return obsURL, nil
	}
	routeHost, err := GetRouteHost(ctx, client, obsapi, namespace)
	if err != nil {
		return nil, err
	}
	return url.Parse(fmt.Sprintf("%s://%s", schemeHttps, routeHost))
}

func GetRouteHost(ctx context.Context, client client.Client, name string, namespace string) (string, error) {
	found := &routev1.Route{}

	err := client.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, found)
	if err != nil && apierrors.IsNotFound(err) {
		// if the router is not created yet, fallback to get host
		// from the domain of ingresscontroller
		domain, err := getDomainForIngressController(
			ctx,
			client,
			OpenshiftIngressOperatorCRName,
			OpenshiftIngressOperatorNamespace,
		)
		if err != nil {
			return "", nil
		}
		return name + "-" + namespace + "." + domain, nil
	} else if err != nil {
		return "", err
	}
	return found.Spec.Host, nil
}

func GetMCONamespace() string {
	podNamespace, found := os.LookupEnv("POD_NAMESPACE")
	if !found {
		podNamespace = defaultMCONamespace
	}
	return podNamespace
}

// getDomainForIngressController get the domain for the given ingresscontroller instance.
func getDomainForIngressController(ctx context.Context, client client.Client, name, namespace string) (string, error) {
	ingressOperatorInstance := &operatorv1.IngressController{}
	err := client.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, ingressOperatorInstance)
	if err != nil {
		return "", err
	}
	domain := ingressOperatorInstance.Status.Domain
	if domain == "" {
		return "", fmt.Errorf("no domain found in the ingressOperator: %s/%s", namespace, name)
	}
	return domain, nil
}

// GetAlertmanagerCA is used to get the CA of Alertmanager.
func GetAlertmanagerCA(client client.Client) (string, error) {
	amCAConfigmap := &corev1.ConfigMap{}
	err := client.Get(
		context.TODO(),
		types.NamespacedName{Name: AlertmanagersDefaultCaBundleName, Namespace: GetDefaultNamespace()},
		amCAConfigmap,
	)
	if err != nil {
		return "", err
	}
	return amCAConfigmap.Data["service-ca.crt"], nil
}

// GetObsAPIServerCA returns the CA that signed the observatorium-api server certificate.
// The observatorium-api Route uses TLS passthrough, so the pod presents a cert signed by
// the observability server CA rather than the OpenShift ingress CA.
func GetObsAPIServerCA(client client.Client) (string, error) {
	serverCASecret := &corev1.Secret{}
	err := client.Get(
		context.TODO(),
		types.NamespacedName{Name: ServerCACerts, Namespace: GetDefaultNamespace()},
		serverCASecret,
	)
	if err != nil {
		return "", fmt.Errorf("failed to get observability server CA secret %s: %w", ServerCACerts, err)
	}
	return string(serverCASecret.Data["tls.crt"]), nil
}

func GetDefaultNamespace() string {
	return defaultNamespace
}

// GetMonitoringCRName returns monitoring cr name.
func GetMonitoringCRName() string {
	return monitoringCRName
}

// SetMonitoringCRName sets the cr name.
func SetMonitoringCRName(crName string) {
	monitoringCRName = crName
}

func infrastructureConfigNameNsN() types.NamespacedName {
	return types.NamespacedName{
		Name: infrastructureConfigName,
	}
}

// GetKubeAPIServerAddress is used to get the api server url.
func GetKubeAPIServerAddress(client client.Client) (string, error) {
	infraConfig := &ocinfrav1.Infrastructure{}
	if err := client.Get(context.TODO(), infrastructureConfigNameNsN(), infraConfig); err != nil {
		return "", err
	}

	return infraConfig.Status.APIServerURL, nil
}

// GetClusterID is used to get the cluster uid.
func GetClusterID(ctx context.Context, c client.Client) (string, error) {
	clusterVersion := &ocinfrav1.ClusterVersion{}
	if err := c.Get(ctx, types.NamespacedName{Name: "version"}, clusterVersion); err != nil {
		return "", fmt.Errorf("failed to get clusterVersion: %w", err)
	}

	return string(clusterVersion.Spec.ClusterID), nil
}

// checkIsIBMCloud detects if the current cloud vendor is ibm or not
// we know we are on OCP already, so if it's also ibm cloud, it's roks.
func CheckIsIBMCloud(c client.Client) (bool, error) {
	nodes := &corev1.NodeList{}
	err := c.List(context.TODO(), nodes)
	if err != nil {
		log.Error(err, "Failed to get nodes list")
		return false, err
	}
	if len(nodes.Items) == 0 {
		log.Error(err, "Failed to list any nodes")
		return false, nil
	}

	providerID := nodes.Items[0].Spec.ProviderID
	if strings.Contains(providerID, "ibm") {
		return true, nil
	}

	return false, nil
}

// GetDefaultCRName is used to get default CR name.
func GetDefaultCRName() string {
	return defaultCRName
}

// IsPaused returns true if the multiclusterobservability instance is labeled as paused, and false otherwise.
func IsPaused(annotations map[string]string) bool {
	if annotations == nil {
		return false
	}

	if annotations[AnnotationMCOPause] != "" &&
		strings.EqualFold(annotations[AnnotationMCOPause], "true") {
		return true
	}

	return false
}

// IsManagedLoggingEnabled returns true when the MCO CR selects MCOA's managed log store.
func IsManagedLoggingEnabled(annotations map[string]string) bool {
	return annotations[AnnotationMCOManagedLogging] == "true"
}

// IsThanosOperatorEnabled returns true when the MCO CR enables MCOA's Thanos operator.
func IsThanosOperatorEnabled(annotations map[string]string) bool {
	return annotations[AnnotationMCOThanosOperator] == "true"
}

// MCOALoggingEnabled reports whether managed logging or the existing platform
// ClusterLogForwarder path needs MCOA's logging dependencies.
func MCOALoggingEnabled(mco *observabilityv1beta2.MultiClusterObservability) bool {
	if mco == nil {
		return false
	}
	return IsManagedLoggingEnabled(mco.Annotations) ||
		(mco.Spec.Capabilities != nil && mco.Spec.Capabilities.Platform != nil &&
			mco.Spec.Capabilities.Platform.Logs.Collection.Enabled)
}

// GetTenantUID returns tenant uid.
func GetTenantUID() string {
	if tenantUID == "" {
		tenantUID = string(uuid.NewUUID())
	}
	return tenantUID
}

// GetObsAPISvc returns observatorium api service.
func GetObsAPISvc(instanceName string) string {
	return instanceName + "-observatorium-api." + defaultNamespace + ".svc.cluster.local"
}

// SetCustomRuleConfigMap set true if there is custom rule configmap.
func SetCustomRuleConfigMap(hasConfigMap bool) {
	hasCustomRuleConfigMap = hasConfigMap
}

// HasCustomRuleConfigMap returns true if there is custom rule configmap.
func HasCustomRuleConfigMap() bool {
	return hasCustomRuleConfigMap
}

func GetCertDuration() time.Duration {
	return certDuration
}

func SetCertDuration(annotations map[string]string) {
	if annotations != nil && annotations[AnnotationCertDuration] != "" {
		d, err := time.ParseDuration(annotations[AnnotationCertDuration])
		if err != nil {
			log.Error(
				err,
				"Failed to parse cert duration, use default one",
				"annotation",
				annotations[AnnotationCertDuration],
			)
		} else {
			certDuration = d
			return
		}
	}
	certDuration = time.Hour * 24 * 365
}

func GetOperandNamePrefix() string {
	return operandNamePrefix
}

func GetImagePullPolicy(mco observabilityv1beta2.MultiClusterObservabilitySpec) corev1.PullPolicy {
	if mco.ImagePullPolicy != "" {
		return mco.ImagePullPolicy
	} else {
		return DefaultImagePullPolicy
	}
}

func GetImagePullSecret(mco observabilityv1beta2.MultiClusterObservabilitySpec) string {
	if mco.ImagePullSecret != "" {
		return mco.ImagePullSecret
	} else {
		return DefaultImagePullSecret
	}
}

func GetOperandName(name string) string {
	log.V(1).Info("operand is", "key", name, "name", operandNames[name])
	return operandNames[name]
}

func GetGrafanaQueryTimeout(mco *observabilityv1beta2.MultiClusterObservability) string {
	if mco.Spec.AdvancedConfig != nil && mco.Spec.AdvancedConfig.QueryTimeout != "" {
		return mco.Spec.AdvancedConfig.QueryTimeout
	}
	return DefaultQueryTimeout
}

func SetOperandNames(c client.Client) error {
	if len(operandNames) != 0 {
		return nil
	}
	// set the default values.
	operandNames[Grafana] = GetOperandNamePrefix() + Grafana
	operandNames[RBACQueryProxy] = GetOperandNamePrefix() + RBACQueryProxy
	operandNames[Alertmanager] = GetOperandNamePrefix() + Alertmanager
	operandNames[ObservatoriumOperator] = GetOperandNamePrefix() + ObservatoriumOperator
	operandNames[Observatorium] = GetDefaultCRName()
	operandNames[ObservatoriumAPI] = GetOperandNamePrefix() + ObservatoriumAPI
	operandNames[MultiClusterObservabilityAddon] = GetOperandNamePrefix() + MultiClusterObservabilityAddon
	operandNames[MetricsInspector] = GetOperandNamePrefix() + MetricsInspector

	// Check if the Observatorium CR already exists
	opts := &client.ListOptions{
		Namespace: GetDefaultNamespace(),
	}

	observatoriumList := &obsv1alpha1.ObservatoriumList{}
	err := c.List(context.TODO(), observatoriumList, opts)
	if err != nil {
		return err
	}
	if len(observatoriumList.Items) != 0 {
		for _, observatorium := range observatoriumList.Items {
			for _, ownerRef := range observatorium.OwnerReferences {
				if ownerRef.Kind == "MultiClusterObservability" && ownerRef.Name == GetMonitoringCRName() {
					if observatorium.Name != GetDefaultCRName() {
						// this is for upgrade case.
						operandNames[Grafana] = Grafana
						operandNames[RBACQueryProxy] = RBACQueryProxy
						operandNames[Alertmanager] = Alertmanager
						operandNames[ObservatoriumOperator] = ObservatoriumOperator
						operandNames[Observatorium] = observatorium.Name
						operandNames[ObservatoriumAPI] = observatorium.Name + "-" + ObservatoriumAPI
						operandNames[MultiClusterObservabilityAddon] = MultiClusterObservabilityAddon
						operandNames[MetricsInspector] = MetricsInspector
					}
					break
				}
			}
		}
	}

	return nil
}

// CleanUpOperandNames delete all the operand name items.
// Should be called when the MCO CR is deleted.
func CleanUpOperandNames() {
	for k := range operandNames {
		delete(operandNames, k)
	}
}

// GetValidatingWebhookConfigurationForMCO return the ValidatingWebhookConfiguration for the MCO validaing webhook.
func GetValidatingWebhookConfigurationForMCO() *admissionregistrationv1.ValidatingWebhookConfiguration {
	validatingWebhookPath := "/validate-observability-open-cluster-management-io-v1beta2-multiclusterobservability"
	noSideEffects := admissionregistrationv1.SideEffectClassNone
	allScopeType := admissionregistrationv1.AllScopes
	webhookServiceNamespace := GetMCONamespace()
	webhookServicePort := int32(443)
	return &admissionregistrationv1.ValidatingWebhookConfiguration{
		ObjectMeta: v1.ObjectMeta{
			Name: ValidatingWebhookConfigurationName,
			Labels: map[string]string{
				"name": ValidatingWebhookConfigurationName,
			},
			Annotations: map[string]string{
				"service.beta.openshift.io/inject-cabundle": "true",
			},
		},
		Webhooks: []admissionregistrationv1.ValidatingWebhook{
			{
				AdmissionReviewVersions: []string{"v1", "v1beta1"},
				Name:                    "vmulticlusterobservability.observability.open-cluster-management.io",
				ClientConfig: admissionregistrationv1.WebhookClientConfig{
					Service: &admissionregistrationv1.ServiceReference{
						Name:      WebhookServiceName,
						Namespace: webhookServiceNamespace,
						Path:      &validatingWebhookPath,
						Port:      &webhookServicePort,
					},
					CABundle: []byte(""),
				},
				SideEffects: &noSideEffects,
				Rules: []admissionregistrationv1.RuleWithOperations{
					{
						Operations: []admissionregistrationv1.OperationType{
							admissionregistrationv1.Create,
							admissionregistrationv1.Update,
						},
						Rule: admissionregistrationv1.Rule{
							APIGroups:   []string{"observability.open-cluster-management.io"},
							APIVersions: []string{"v1beta2"},
							Resources:   []string{"multiclusterobservabilities"},
							Scope:       &allScopeType,
						},
					},
				},
			},
		},
	}
}

// GetMulticloudConsoleHost is used to get the URL for multicloud-console route.
func GetMulticloudConsoleHost(client client.Client, isStandalone bool) (string, error) {
	if multicloudConsoleRouteHost != "" {
		return multicloudConsoleRouteHost, nil
	}

	if isStandalone {
		return "", nil
	}

	namespace := GetMCONamespace()
	found := &routev1.Route{}

	err := client.Get(context.TODO(), types.NamespacedName{
		Name: MulticloudConsoleRouteName, Namespace: namespace,
	}, found)
	if err != nil {
		return "", err
	}
	return found.Spec.Host, nil
}

// Set AnnotationMCOAlerting.
func SetAlertingDisabled(status bool) {
	isAlertingDisabled = status
}

func IsAlertingDisabled() bool {
	return isAlertingDisabled
}

// Get AnnotationMCOAlerting.
func IsAlertingDisabledInSpec(mco *observabilityv1beta2.MultiClusterObservability) bool {
	if mco == nil {
		return true
	}

	annotations := mco.GetAnnotations()
	return annotations != nil && annotations[AnnotationDisableMCOAlerting] == "true"
}

// Get AnnotationUWMAlerting.
func IsUWMAlertingDisabledInSpec(mco *observabilityv1beta2.MultiClusterObservability) bool {
	if mco == nil {
		return true
	}

	annotations := mco.GetAnnotations()
	return annotations != nil && annotations[AnnotationDisableUWMAlerting] == "true"
}

func GetOauthProxyImage(imageClient imagev1client.ImageV1Interface) (bool, string) {
	if imageClient != nil && !reflect.ValueOf(imageClient).IsNil() {
		// set oauth-proxy from imagestream.image.openshift.io
		oauthImageStream, err := imageClient.ImageStreams(OauthProxyImageStreamNamespace).
			Get(context.TODO(), OauthProxyImageStreamName, v1.GetOptions{})
		if err != nil {
			if !apierrors.IsNotFound(err) {
				return false, ""
			}
			// do not expect error = IsNotFound in OCP environment.
			// But for e2e test, it can be. for this case, just ignore
		} else {
			if oauthImageStream.Spec.Tags != nil {
				tag := oauthImageStream.Spec.Tags[0]
				if tag.From != nil && tag.From.Kind == "DockerImage" && len(tag.From.Name) > 0 {
					return true, tag.From.Name
				}
			}
		}
	}
	return false, ""
}

func GetMCOASupportedCRDNames() []string {
	names := make([]string, 0, len(mcoaSupportedCRDs))
	for name := range mcoaSupportedCRDs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func GetMCOASupportedCRDVersion(name string) string {
	version, ok := mcoaSupportedCRDs[name]
	if !ok {
		return ""
	}

	return version
}

func GetMCOASupportedCRDFQDN(name string) string {
	version, ok := mcoaSupportedCRDs[name]
	if !ok {
		return ""
	}

	parts := strings.SplitN(name, ".", 2)

	return fmt.Sprintf("%s.%s.%s", parts[0], version, parts[1])
}

func SetCachedImageManifestData(data map[string]string) {
	imageManifestCache.Store("mch-image-manifest", data)
}

func GetCachedImageManifestData() (map[string]string, bool) {
	if value, ok := imageManifestCache.Load("mch-image-manifest"); ok {
		if cachedData, valid := value.(map[string]string); valid {
			return cachedData, true
		}
	}
	return nil, false
}

func GetTrimmedClusterID(c client.Client) (string, error) {
	id, err := GetClusterID(context.TODO(), c)
	if err != nil {
		return "", err
	}
	// We use this ID later to postfix the follow secrets:
	// hub-alertmanager-router-ca
	// observability-alertmanager-accessor
	//
	// when prom-opreator mounts these secrets to the prometheus-k8s pod
	// it will take the name of the secret, and prepend `secret-` to the
	// volume mount name. However since this is volume mount name is a label
	// that must be at most 63 chars. Therefore we trim it here to 19 chars.
	idTrim := strings.ReplaceAll(id, "-", "")
	return fmt.Sprintf("%.19s", idTrim), nil
}

func GetClusterName(obsApiURL string) string {
	// In MCOA mode, the obsApiURL (Thanos Receive endpoint)
	// might not be provided because the agent doesn't need to perform legacy metric labeling.
	// We return early to avoid unnecessary error logging from URL parsing or hostname splitting.
	if obsApiURL == "" {
		return ""
	}
	u, err := url.Parse(obsApiURL)
	if err != nil {
		log.Error(err, "Failed to parse observatorium api url", "url", obsApiURL)
		return ""
	}
	hostParts := strings.Split(u.Hostname(), ".")
	if len(hostParts) < 3 {
		log.Error(err, "Failed to get cluster name from obsApiURL", "obsApiURL", obsApiURL)
		return ""
	}
	// Example:
	// obsApiURL: https://observatorium-api-cluster1.apps.sno-4xlarge-419-5kjfk.dev07.red-chesterfield.com
	// hostname: observatorium-api-cluster1.apps.sno-4xlarge-419-5kjfk.dev07.red-chesterfield.com
	// clusterName: sno-4xlarge-419-5kjfk-dev07-red-chesterfield
	// This naming convention was added in 2.15.0 release and changed to use cluster ID in 2.15.1
	clusterName := hostParts[2]
	return clusterName
}

// KindOrder is a map that defines the deployment order for Kubernetes resource kinds.
// Resources with a lower number are deployed before resources with a higher number.
// This is used to ensure dependencies are created in the correct order, for example,
// CustomResourceDefinitions are created before their corresponding custom resources.
var KindOrder = map[string]int{
	"CustomResourceDefinition": 1,
	"Namespace":                2,
	"ClusterRole":              3,
	"Role":                     3,
	"ClusterRoleBinding":       4,
	"RoleBinding":              4,
	"ServiceAccount":           5,
	"Secret":                   6,
	"ConfigMap":                6,
	"Deployment":               8,
	"StatefulSet":              8,
	"DaemonSet":                8,
	"Service":                  9,
	"Route":                    10,
	"Ingress":                  10,
	"Observatorium":            11,
	"Prometheus":               11,
	"PrometheusRule":           11,
	"ServiceMonitor":           11,
	"AddOnDeploymentConfig":    11,
	"ClusterManagementAddOn":   11,
	"ScrapeConfig":             11,
}

// GetMCHVersions extracts current and desired versions from an unstructured MultiClusterHub object
func GetMCHVersions(u *unstructured.Unstructured) (currentVersion, desiredVersion string) {
	var err error
	currentVersion, _, err = unstructured.NestedString(u.Object, "status", "currentVersion")
	if err != nil {
		log.V(1).Info("Failed to extract currentVersion from MCH", "error", err)
	}
	desiredVersion, _, err = unstructured.NestedString(u.Object, "status", "desiredVersion")
	if err != nil {
		log.V(1).Info("Failed to extract desiredVersion from MCH", "error", err)
	}
	return currentVersion, desiredVersion
}

// GetMCOInstance fetches the singleton MultiClusterObservability instance.
func GetMCOInstance(ctx context.Context, c client.Client) (*observabilityv1beta2.MultiClusterObservability, error) {
	mcoList := &observabilityv1beta2.MultiClusterObservabilityList{}
	err := c.List(ctx, mcoList)
	if err != nil {
		return nil, fmt.Errorf("failed to list MultiClusterObservability custom resources: %w", err)
	}
	if len(mcoList.Items) > 1 {
		return nil, ErrMultipleMCOInstances
	}
	if len(mcoList.Items) == 0 {
		return nil, ErrMCONotFound
	}

	instance := mcoList.Items[0].DeepCopy()
	return instance, nil
}

// IsNetworkPoliciesEnabled reports whether MCH/MCE has spec.networkPolicies.enabled set.
func IsNetworkPoliciesEnabled(u *unstructured.Unstructured) bool {
	if u == nil {
		return false
	}
	enabled, found, err := unstructured.NestedBool(
		u.Object, "spec", "networkPolicies", "enabled")
	if err != nil || !found {
		return false
	}
	return enabled
}

// GetNetworkPoliciesEnabled lists the MultiClusterHub in the MCO namespace and returns
// whether network policies are enabled.
// When the MultiClusterHub CRD is absent (e.g. kind e2e), treat network policies as disabled
// so ManifestWork creation is not blocked.
func GetNetworkPoliciesEnabled(ctx context.Context, c client.Client) (bool, error) {
	mchList := &unstructured.UnstructuredList{}
	mchList.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   MCHGroup,
		Version: MCHVersion,
		Kind:    MCHKind,
	})
	if err := c.List(ctx, mchList, client.InNamespace(GetMCONamespace())); err != nil {
		// NotFound: MCH instance missing. NoMatch: MCH CRD not installed (kind / non-ACM).
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to list MultiClusterHub: %w", err)
	}
	if len(mchList.Items) == 0 {
		return false, nil
	}
	return IsNetworkPoliciesEnabled(&mchList.Items[0]), nil
}
