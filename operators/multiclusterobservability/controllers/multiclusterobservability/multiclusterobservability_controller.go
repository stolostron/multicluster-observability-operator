// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package multiclusterobservability

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	slices "slices"
	"sort"
	"strings"
	"time"

	"github.com/go-logr/logr"
	imagev1 "github.com/openshift/api/image/v1"
	routev1 "github.com/openshift/api/route/v1"
	imagev1client "github.com/openshift/client-go/image/clientset/versioned/typed/image/v1"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	monitoringv1alpha1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1alpha1"
	mcov1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	rsutility "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/controllers/analytics/rightsizing/rs-utility"
	placementctrl "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/controllers/placementrule"
	certctrl "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/certificates"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/dependencies"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/rendering"
	smctrl "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/servicemonitor"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/util"
	operatorconfig "github.com/stolostron/multicluster-observability-operator/operators/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/operators/pkg/deploying"
	commonutil "github.com/stolostron/multicluster-observability-operator/operators/pkg/util"
	observatoriumv1alpha1 "github.com/stolostron/observatorium-operator/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storev1 "k8s.io/api/storage/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	resFinalizer = "observability.open-cluster-management.io/res-cleanup"
	// deprecated one.
	certFinalizer              = "observability.open-cluster-management.io/cert-cleanup"
	mcoaCleanupRequeueInterval = 5 * time.Second
<<<<<<< HEAD
	// rightSizingScrapeConfigName is the right-sizing ScrapeConfig earlier MCO versions deployed.
	// MCOA renders it now; see deleteVestigialRightSizingScrapeConfig.
	rightSizingScrapeConfigName = "platform-metrics-right-sizing"
	// lokiOperatorRequeueInterval controls how often we recheck for the LokiStack CRD while
	// waiting for Loki Operator's OLM install to complete. TODO: replace this polling with an
	// event-driven trigger (e.g. a dedicated CRD watch) once the approach is finalized.
	lokiOperatorRequeueInterval = 10 * time.Second
=======
	// dependencyOperatorRequeueInterval controls how often we recheck for a dependency
	// operator's CRD (e.g. LokiStack, cert-manager's Certificate) while waiting for its OLM
	// install to complete. TODO: replace this polling with an event-driven trigger (e.g. a
	// dedicated CRD watch) once the approach is finalized.
	dependencyOperatorRequeueInterval = 10 * time.Second
>>>>>>> 24eff770 (First pass of adding Cert Manager Operator installation before MCOA Pod is deployed (#2712))
)

const (
	infoAddingBackupLabel  = "adding backup label"
	errorAddingBackupLabel = "failed to add backup label"
)

var (
	log                     = logf.Log.WithName("controller_multiclustermonitoring")
	isLegacyResourceRemoved = false
	lastLogTime             = time.Now()
)

// MultiClusterObservabilityReconciler reconciles a MultiClusterObservability object
type MultiClusterObservabilityReconciler struct {
	Manager           manager.Manager
	Client            client.Client
	Log               logr.Logger
	Scheme            *runtime.Scheme
	CRDMap            map[string]bool
	RESTMapper        meta.RESTMapper
	ImageClient       imagev1client.ImageV1Interface
	LastStorageConfig *mcov1beta2.StorageConfig
}

// +kubebuilder:rbac:groups=observability.open-cluster-management.io,resources=multiclusterobservabilities,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=observability.open-cluster-management.io,resources=multiclusterobservabilities/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=observability.open-cluster-management.io,resources=multiclusterobservabilities/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// Modify the Reconcile function to compare the state specified by
// the MultiClusterObservability object against the actual cluster state, and then
// perform operations to make the cluster state reflect the state specified by
// the user.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.7.0/pkg/reconcile
// In ACM 2.9, we need to ensure that the openshift.io/cluster-monitoring is added to the same namespace as the
// Multi-cluster Observability Operator to avoid conflicts with the openshift-* namespace when deploying
// PrometheusRules and ServiceMonitors in ACM.
func (r *MultiClusterObservabilityReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	reqLogger := log.WithValues("Request.Namespace", req.Namespace, "Request.Name", req.Name)
	reqLogger.Info("Reconciling MultiClusterObservability")

	if res, ok := config.BackupResourceMap[req.Name]; ok {
		reqLogger.Info(infoAddingBackupLabel)
		var err error = nil
		resourceTypeStr := ""
		switch res {
		case config.ResourceTypeConfigMap:
			resourceTypeStr = "ConfigMap"
			err = util.AddBackupLabelToConfigMap(r.Client, req.Name, config.GetDefaultNamespace())
		case config.ResourceTypeSecret:
			resourceTypeStr = "Secret"
			err = util.AddBackupLabelToSecret(r.Client, req.Name, config.GetDefaultNamespace())
		default:
			// we should never be here
			log.Info("unknown type " + res)
		}

		if err != nil {
			reqLogger.Error(err, errorAddingBackupLabel)
			return ctrl.Result{}, fmt.Errorf("failed to add backup label to %s %s in namespace %s: %w", resourceTypeStr, req.Name, config.GetDefaultNamespace(), err)
		}
	}

	// Fetch the MultiClusterObservability instance
	instance, err := config.GetMCOInstance(ctx, r.Client)
	if err != nil {
		if errors.Is(err, config.ErrMultipleMCOInstances) {
			reqLogger.Error(err, "System in inconsistent state")
			return ctrl.Result{}, nil
		}
		if errors.Is(err, config.ErrMCONotFound) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("failed to fetch MCO instance: %w", err)
	}

	if config.GetMonitoringCRName() != instance.GetName() {
		config.SetMonitoringCRName(instance.GetName())
	}

	ingressCtlCrdExists := r.CRDMap[config.IngressControllerCRD]
	if _, ok := os.LookupEnv("UNIT_TEST"); !ok {
		// start placement controller
		err := placementctrl.StartPlacementController(r.Manager, r.CRDMap)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to start placement controller: %w", err)
		}
		// setup ocm addon manager
		certctrl.Start(r.Client, ingressCtlCrdExists)

		// start servicemonitor controller
		smctrl.Start()
	}

	// Init finalizers
	finalizationResult, err := r.initFinalization(ctx, instance)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to initialize finalization: %w", err)
	}
	if finalizationResult != (ctrl.Result{}) {
		return finalizationResult, nil
	}
	if instance.GetDeletionTimestamp() != nil {
		reqLogger.Info("MCO instance is in Terminating status, skip the reconcile")
		return ctrl.Result{}, nil
	}
	operatorconfig.IsMCOTerminating.Store(false)

	// check if the MCH CRD exists
	mchCrdExists := r.CRDMap[config.MCHCrdName]
	// requeue after 10 seconds if the mch crd exists and image image manifests map is empty
	if mchCrdExists && len(config.GetImageManifests()) == 0 {
		currentTime := time.Now()

		// Log the message if it has been longer than 5 minutes since the last log
		if currentTime.Sub(lastLogTime) > 5*time.Minute {
			reqLogger.Info("Waiting for the mch CR to be ready", "mchCrdExists", mchCrdExists, "imageManifests", len(config.GetImageManifests()))
			lastLogTime = currentTime
		}

		// if the mch CR is not ready, then requeue the request after 10s
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}

	// Do not reconcile objects if this instance of mch is labeled "paused"
	if config.IsPaused(instance.GetAnnotations()) {
		reqLogger.Info("MCO reconciliation is paused. Nothing more to do.")
		return ctrl.Result{}, nil
	}

	instance, err = r.ensurePlatformMetricsDefault(ctx, instance)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to ensure platform metrics default: %w", err)
	}

	if _, ok := config.BackupResourceMap[instance.Spec.StorageConfig.MetricObjectStorage.Name]; !ok {
		log.Info(infoAddingBackupLabel, "Secret", instance.Spec.StorageConfig.MetricObjectStorage.Name)
		config.BackupResourceMap[instance.Spec.StorageConfig.MetricObjectStorage.Name] = config.ResourceTypeSecret
		err = util.AddBackupLabelToSecret(r.Client, instance.Spec.StorageConfig.MetricObjectStorage.Name, config.GetDefaultNamespace())
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to add backup label to metric object storage secret %s: %w", instance.Spec.StorageConfig.MetricObjectStorage.Name, err)
		}
	}

	imagePullSecret := config.GetImagePullSecret(instance.Spec)
	if _, ok := config.BackupResourceMap[imagePullSecret]; !ok {
		log.Info(infoAddingBackupLabel, "Secret", imagePullSecret)
		config.BackupResourceMap[imagePullSecret] = config.ResourceTypeSecret
		err = util.AddBackupLabelToSecret(r.Client, imagePullSecret, config.GetDefaultNamespace())
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to add backup label to image pull secret %s: %w", imagePullSecret, err)
		}
	}

	storageClassSelected, err := getStorageClass(ctx, instance, r.Client)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to get storage class: %w", err)
	}

	// handle storagesize changes
	result, err := r.HandleStorageSizeChange(ctx, instance)
	if result != nil {
		// If err is non-nil, wrap it. fmt.Errorf with %w handles nil err gracefully (returns nil).
		return *result, fmt.Errorf("error during storage size change handling: %w", err)
	}

	// set operand names to cover the upgrade case since we have name changed in new release
	err = config.SetOperandNames(r.Client)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to set operand names: %w", err)
	}
	instance.Spec.StorageConfig.StorageClass = storageClassSelected

	// Disable rendering the MCOA ClusterManagementAddOn resource if already exists
	mcoaCMAO := &addonv1beta1.ClusterManagementAddOn{}
	err = r.Client.Get(ctx, types.NamespacedName{Name: config.MultiClusterObservabilityAddon}, mcoaCMAO)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("failed to get ClusterManagementAddOn %s: %w", config.MultiClusterObservabilityAddon, err)
		}
	}
	disableMCOACMAORender := !apierrors.IsNotFound(err)

	// Sync Grafana link annotations on existing MCOA CMA independently of the render pipeline.
	// DisableCMAORender prevents re-rendering the CMA, so annotation changes from toggling
	// platform metrics would not propagate through Render()/Deploy().
	if disableMCOACMAORender {
		if err := syncMCOACMAGrafanaLink(ctx, r.Client, instance, mcoaCMAO); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to sync MCOA CMA Grafana link: %w", err)
		}
	}

	// Use the MCOA obs-api route when the user sets mcoa-obs-api: "true" on the AODC.
	obsAPIGateway := config.ObsAPIGateway
	if config.IsMcoaObsAPIEnabled(ctx, r.Client) {
		obsAPIGateway = config.McoaObsAPIGateway
	}

	obsAPIURL, err := config.GetObsAPIExternalURL(ctx, r.Client, obsAPIGateway, config.GetDefaultNamespace())
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to get the Observatorium API URL: %w", err) // Already wrapped
	}

	// MCOA's platform log collection capability relies on Loki Operator's LokiStack CRD as the
	// default log store, and on cert-manager's Certificate/Issuer/ClusterIssuer CRDs to issue
	// the mTLS certs used for log collection/storage. Only install these ourselves when MCOA is
	// enabled and that capability is enabled; otherwise leave any existing/manual install alone.
	// (platformLogsEnabled already implies MCOAEnabled, but we check both explicitly for clarity.)
	//
	// If a CRD isn't present yet, requeue immediately rather than rendering/deploying anything
	// else this pass, and keep requeuing every reconcile until it appears (OLM installs are
	// asynchronous and can take a while). This is deliberately simple polling for now, rather
	// than an event-driven trigger, to keep the change safe/easy to reason about; can be
	// optimized later.
	platformLogsEnabled := instance.Spec.Capabilities != nil &&
		instance.Spec.Capabilities.Platform != nil &&
		instance.Spec.Capabilities.Platform.Logs.Collection.Enabled
	if rendering.MCOAEnabled(instance) && platformLogsEnabled {
		lokiStackCRD := &apiextensionsv1.CustomResourceDefinition{}
		err = r.Client.Get(ctx, types.NamespacedName{Name: config.LokiStackCRDName}, lokiStackCRD)
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("failed to check for LokiStack CRD %s: %w", config.LokiStackCRDName, err)
		}
		if apierrors.IsNotFound(err) {
			reqLogger.Info("LokiStack CRD not found, installing Loki Operator", "crd", config.LokiStackCRDName)
			if err := dependencies.EnsureLokiOperatorInstalled(ctx, r.Client); err != nil {
				return ctrl.Result{}, fmt.Errorf("failed to install Loki Operator: %w", err)
			}
			return ctrl.Result{RequeueAfter: dependencyOperatorRequeueInterval}, nil
		}

		certManagerCRD := &apiextensionsv1.CustomResourceDefinition{}
		err = r.Client.Get(ctx, types.NamespacedName{Name: config.CertManagerCertificateCRDName}, certManagerCRD)
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("failed to check for cert-manager Certificate CRD %s: %w", config.CertManagerCertificateCRDName, err)
		}
		if apierrors.IsNotFound(err) {
			reqLogger.Info("cert-manager Certificate CRD not found, installing cert-manager Operator", "crd", config.CertManagerCertificateCRDName)
			if err := dependencies.EnsureCertManagerOperatorInstalled(ctx, r.Client); err != nil {
				return ctrl.Result{}, fmt.Errorf("failed to install cert-manager Operator: %w", err)
			}
			return ctrl.Result{RequeueAfter: dependencyOperatorRequeueInterval}, nil
		}

		// The Certificate CRD (and its sibling Issuer/ClusterIssuer CRDs) are now established,
		// so it's safe to create the root CA Issuer/Certificate/ClusterIssuer that MCOA's
		// logging default stack issues its mTLS certs from.
		if err := dependencies.EnsureMCOARootCertificatesInstalled(ctx, r.Client); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to install MCOA root certificate resources: %w", err)
		}
	}

	// Build render options
	rendererOptions := &rendering.RendererOptions{
		MCOAOptions: rendering.MCOARendererOptions{
			DisableCMAORender:  disableMCOACMAORender,
			MetricsHubHostname: obsAPIURL.Host,
		},
	}

	// Render the templates with a specified CR
	renderer := rendering.NewMCORenderer(instance, r.Client, r.ImageClient).WithRendererOptions(rendererOptions)
	toDeploy, err := renderer.Render(ctx)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to render MCO templates for %s/%s: %w", instance.GetNamespace(), instance.GetName(), err)
	}

	// Sort resources to ensure dependencies like CRDs are created first, before CRs. The sort is
	// primarily by Kind priority (lower values first), and secondarily by name for
	// deterministic ordering. Kinds without a defined priority are created last.
	defaultOrder := 100
	sort.Slice(toDeploy, func(i, j int) bool {
		orderA, okA := config.KindOrder[toDeploy[i].GetKind()]
		if !okA {
			orderA = defaultOrder
		}
		orderB, okB := config.KindOrder[toDeploy[j].GetKind()]
		if !okB {
			orderB = defaultOrder
		}
		if orderA != orderB {
			return orderA < orderB
		}
		return strings.Compare(toDeploy[i].GetName(), toDeploy[j].GetName()) < 0
	})

	deployer := deploying.NewDeployer(r.Client, config.GetMonitoringCRName())
	// Deploy the resources
	ns := &corev1.Namespace{}
	for _, res := range toDeploy {
		resNS := res.GetNamespace()
		if err := controllerutil.SetControllerReference(instance, res, r.Scheme); err != nil {
			reqLogger.Error(err, "Failed to set controller reference", "kind", res.GetKind(), "name", res.GetName())
		}
		if resNS == "" {
			resNS = config.GetDefaultNamespace()
		}
		if err := r.Client.Get(ctx, types.NamespacedName{Name: resNS}, ns); err != nil &&
			apierrors.IsNotFound(err) {
			ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
				Name: resNS,
			}}
			if err := r.Client.Create(ctx, ns); err != nil {
				return ctrl.Result{}, fmt.Errorf("failed to create namespace %s during resource deployment: %w", resNS, err)
			}
		}
		if err := deployer.Deploy(ctx, res); err != nil {
			if meta.IsNoMatchError(err) {
				kind := res.GetKind()
				if kind == monitoringv1.PrometheusRuleKind || kind == monitoringv1alpha1.ScrapeConfigsKind || kind == "ServiceMonitor" {
					reqLogger.Info("CRD not yet available, waiting for MCOA to install it", "Kind", kind)
					continue
				}
			}
			return ctrl.Result{}, fmt.Errorf("failed to deploy %s %s/%s: %w", res.GetKind(), resNS, res.GetName(), err)
		}
	}
	// MCOA renders the right-sizing ScrapeConfig; remove the copy earlier MCO versions deployed.
	// A leftover is harmless because MCOA ignores it, so a failure must not block the reconcile.
	if err := r.deleteVestigialRightSizingScrapeConfig(ctx, instance, deployer); err != nil {
		reqLogger.Error(err, "Failed to delete the vestigial right-sizing ScrapeConfig")
	}
	if !rendering.MCOAPlatformMetricsEnabled(instance) {
		if err := r.undeployMCOAGrafanaResources(ctx, instance, renderer, deployer); err != nil {
			return ctrl.Result{}, err
		}
	}
	if !rendering.MetricsInspectorEnabled(instance) {
		if err := r.undeployMetricsInspectorResources(ctx, instance, renderer, deployer); err != nil {
			return ctrl.Result{}, err
		}
	}

	mcoaOff := !rendering.MCOAEnabled(instance) && !rendering.RightSizingEnabled(instance)
	if mcoaOff && rendering.RightSizingConfigured(instance) {
		// The typed CR reads an omitted RS flag as false until the cache has the default analytics
		// persists, so the stored CR decides; otherwise that window tears MCOA down.
		rsOn, err := r.storedRightSizingEnabled(ctx, instance.GetName())
		if err != nil {
			return ctrl.Result{}, err
		}
		mcoaOff = !rsOn
	}
	if mcoaOff {
		// Explicitly delete the CMA so the addon framework cleans up ManagedClusterAddons
		// and ManifestWorks on spokes. MCOAResources() skips CMA when DisableCMAORender
		// is set (to preserve user annotations during normal operation), but during cleanup
		// we must remove it to trigger the full addon lifecycle teardown.
		requeue, res, err := r.waitForMCOATeardown(ctx, reqLogger)
		if err != nil {
			return ctrl.Result{}, err
		}

		namespace, labels := renderer.NamespaceAndLabels()
		mcoaResources, err := renderer.MCOAResources(ctx, namespace, labels)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to list MCOA resources in namespace %s: %w", namespace, err)
		}

		// Refresh the kept ADC on every pass, also during the teardown. Only this controller writes its
		// RS variables, and a pass that read the CR before right-sizing went off may have left "enabled".
		if rendering.RightSizingConfigured(instance) {
			if err := r.refreshKeptMCOAAddOnDeploymentConfig(ctx, instance, mcoaResources); err != nil {
				return ctrl.Result{}, err
			}
		}
		if requeue {
			return res, nil
		}

		// MCOA's own delete of the rs-*-config ConfigMaps needs the CMA, which is gone now. Without a
		// platform block the defaults turn right-sizing back on, so they stay.
		if rendering.RightSizingConfigured(instance) {
			if err := rsutility.CleanupRSResourcesByLabel(ctx, r.Client); err != nil {
				return ctrl.Result{}, fmt.Errorf("rs - failed to cleanup right-sizing resources: %w", err)
			}
		}

		for _, res := range mcoaResources {
			// Keep the AddOnDeploymentConfig when right-sizing has been configured
			// (even with all RS features disabled): the refresh above sets its
			// RS variables to explicit "disabled" values (MCOA auto-enables right-sizing
			// when the variables are absent, so deleting the ADC would fail open), and
			// the ADC is GC'd with the MCO CR via its ownerReference. Never-configured
			// installs (Capabilities.Platform == nil) still get full cleanup.
			if res.GetKind() == "AddOnDeploymentConfig" && rendering.RightSizingConfigured(instance) {
				continue
			}
			resNS := res.GetNamespace()
			if err := deployer.Undeploy(ctx, res, instance); err != nil {
				return ctrl.Result{}, fmt.Errorf("failed to undeploy %s %s/%s: %w", res.GetKind(), resNS, res.GetName(), err)
			}
		}
	}

	_, err = r.ensureOpenShiftNamespaceLabel(ctx, instance)
	if err != nil {
		r.Log.Error(err, "Failed to add to %s label to namespace: %s", config.OpenShiftClusterMonitoringlabel,
			instance.GetNamespace())
		return ctrl.Result{}, fmt.Errorf("failed to ensure %q label on namespace %s: %w", config.OpenShiftClusterMonitoringlabel, instance.GetNamespace(), err)
	}

	// the route resource won't be created in testing env, for instance, KinD
	// in the testing env, the service can be accessed via service name, we assume that
	// in testing env, the local-cluster is the only allowed managedcluster
	if ingressCtlCrdExists {
		// expose alertmanager through route for external read access (e.g. bearer-token GET /api/v2/alerts)
		result, err = GenerateAlertmanagerRoute(r.Client, r.Scheme, instance)
		if result != nil {
			return *result, fmt.Errorf("failed to generate Alertmanager route: %w", err)
		}

		// expose observatorium api gateway
		result, err = GenerateAPIGatewayRoute(ctx, r.Client, r.Scheme, instance)
		if result != nil {
			return *result, fmt.Errorf("failed to generate API Gateway route: %w", err)
		}

		// expose rbac proxy through route
		result, err = GenerateProxyRoute(r.Client, r.Scheme, instance)
		if result != nil {
			return *result, fmt.Errorf("failed to generate proxy route: %w", err)
		}

		// expose grafana through route
		result, err = GenerateGrafanaRoute(ctx, r.Client, r.Scheme, instance)
		if result != nil {
			return *result, fmt.Errorf("failed to generate Grafana route: %w", err)
		}
		result, err = GenerateGrafanaOauthClient(ctx, r.Client, r.Scheme, instance)
		if result != nil {
			return *result, fmt.Errorf("failed to generate Grafana OAuth client: %w", err)
		}
	}

	// create the certificates
	err = certctrl.CreateObservabilityCerts(r.Client, r.Scheme, instance, ingressCtlCrdExists)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to create observability certs: %w", err)
	}

	// create an Observatorium CR
	result, err = GenerateObservatoriumCR(ctx, r.Client, r.Scheme, instance)
	if result != nil {
		return *result, fmt.Errorf("failed to generate the observatorium CR: %w", err)
	}

	// generate grafana datasource to point to observatorium api gateway
	result, err = GenerateGrafanaDataSource(ctx, r.Client, r.Scheme, instance)
	if result != nil {
		return *result, fmt.Errorf("failed to generate Grafana data source: %w", err)
	}

	svmCrdExists := r.CRDMap[config.StorageVersionMigrationCrdName]
	if svmCrdExists {
		// create or update the storage version migration resource
		err = createOrUpdateObservabilityStorageVersionMigrationResource(r.Client, r.Scheme, instance)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to create or update ObservabilityStorageVersionMigration resource: %w", err)
		}
	}

	if _, ok := os.LookupEnv("UNIT_TEST"); !ok && !isLegacyResourceRemoved {
		// Delete PrometheusRule from openshift-monitoring namespace
		if err := r.deleteSpecificPrometheusRule(ctx); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to delete specific PrometheusRule in openshift-monitoring namespace: %w", err)
		}
		// Delete ServiceMonitor from openshft-monitoring namespace
		if err := r.deleteServiceMonitorInOpenshiftMonitoringNamespace(ctx); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to delete ServiceMonitor in openshift-monitoring namespace: %w", err)
		}
		// The rbac-query-proxy Ingress is no longer rendered; clean up any leftover from prior versions.
		if err := r.deleteVestigialProxyIngress(ctx); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to delete vestigial rbac-query-proxy-ingress: %w", err)
		}
		isLegacyResourceRemoved = true
	}

	return ctrl.Result{}, nil
}

// initFinalization handles MCO deletion by cleaning up resources across namespaces and removing the finalizer.
func (r *MultiClusterObservabilityReconciler) initFinalization(ctx context.Context, mco *mcov1beta2.MultiClusterObservability) (ctrl.Result, error) {
	if mco.GetDeletionTimestamp() != nil && slices.Contains(mco.GetFinalizers(), resFinalizer) {
		// Signal termination before cleanup so other controllers (analytics, placementrule)
		// stop reconciling and don't recreate resources being deleted.
		operatorconfig.IsMCOTerminating.Store(true)

		// Explicitly delete the CMA so the addon framework cleans up ManagedClusterAddons
		// and ManifestWorks on spokes before we proceed with deleting other resources.
		requeue, res, err := r.waitForMCOATeardown(ctx, log)
		if err != nil {
			return ctrl.Result{}, err
		}
		if requeue {
			return res, nil
		}

		log.Info("To delete resources across namespaces")
		// clean up the cluster resources, eg. clusterrole, clusterrolebinding, etc
		if err := cleanUpClusterScopedResources(ctx, r, mco); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to remove cluster scoped resources: %w", err)
		}
		// clean up operand names
		config.CleanUpOperandNames()

		// Use Patch instead of Update to avoid serializing zero-value structs
		mcoCopy := mco.DeepCopy()
		mco.SetFinalizers(commonutil.Remove(mco.GetFinalizers(), resFinalizer))
		err = r.Client.Patch(ctx, mco, client.MergeFrom(mcoCopy))
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to remove finalizer from mco resource: %w", err)
		}
		log.Info("Finalizer removed from mco resource")

		return ctrl.Result{}, nil
	}

	// Do not add finalizer to an object being deleted.
	// After MCO removes resFinalizer, the CR may survive if the analytics
	// finalizer is still present. Without this guard, we'd re-add resFinalizer.
	if mco.GetDeletionTimestamp() != nil {
		return ctrl.Result{}, nil
	}

	if !slices.Contains(mco.GetFinalizers(), resFinalizer) {
		// Use Patch instead of Update to avoid serializing zero-value structs
		mcoCopy := mco.DeepCopy()
		mco.SetFinalizers(commonutil.Remove(mco.GetFinalizers(), certFinalizer))
		mco.SetFinalizers(append(mco.GetFinalizers(), resFinalizer))
		err := r.Client.Patch(ctx, mco, client.MergeFrom(mcoCopy))
		if err != nil {
			log.Error(err, "Failed to add finalizer to mco resource")
			return ctrl.Result{}, err
		}
		log.Info("Finalizer added to mco resource")
	}
	return ctrl.Result{}, nil
}

func getStorageClass(ctx context.Context, mco *mcov1beta2.MultiClusterObservability, cl client.Client) (string, error) {
	storageClassSelected := mco.Spec.StorageConfig.StorageClass
	// for the test, the reader is just nil
	storageClassList := &storev1.StorageClassList{}
	err := cl.List(ctx, storageClassList, &client.ListOptions{})
	if err != nil {
		return "", err
	}
	configuredWithValidSC := false
	storageClassDefault := ""
	for _, storageClass := range storageClassList.Items {
		if storageClass.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" {
			storageClassDefault = storageClass.Name
		}
		if storageClass.Name == storageClassSelected {
			configuredWithValidSC = true
		}
	}
	if !configuredWithValidSC {
		storageClassSelected = storageClassDefault
	}
	return storageClassSelected, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *MultiClusterObservabilityReconciler) SetupWithManager(mgr ctrl.Manager) error {
	c := mgr.GetClient()

	mcoPred := GetMCOPredicateFunc()
	cmPred := GetConfigMapPredicateFunc()
	namespacePred := GetNamespacePredicateFunc()
	mcoaCRDPred := GetMCOACRDPredicateFunc()

	ctrBuilder := ctrl.NewControllerManagedBy(mgr).
		Named("multiclusterobservability").
		// Watch for changes to primary resource MultiClusterObservability with predicate
		For(&mcov1beta2.MultiClusterObservability{}, builder.WithPredicates(mcoPred)).
		// Watch for changes to secondary resource Deployment and requeue the owner MultiClusterObservability
		Owns(&appsv1.Deployment{}).
		// Watch for changes to secondary resource statefulSet and requeue the owner MultiClusterObservability
		Owns(&appsv1.StatefulSet{}).
		// Watch for changes to secondary resource ConfigMap and requeue the owner c
		Owns(&corev1.ConfigMap{}).
		// Watch for changes to secondary resource Secret and requeue the owner MultiClusterObservability
		Owns(&corev1.Secret{}).
		// Watch for changes to secondary resource Service and requeue the owner MultiClusterObservability
		Owns(&corev1.Service{}).
		// Watch for changes to secondary Observatorium CR and requeue the owner MultiClusterObservability
		Owns(&observatoriumv1alpha1.Observatorium{}).
		// Watch for changes to secondary AddOnDeploymentConfig CR and requeue the owner MultiClusterObservability
		Owns(&addonv1beta1.AddOnDeploymentConfig{}).
		// Watch for changes to secondary ClusterManagementAddOn CR and requeue the owner MultiClusterObservability
		Owns(&addonv1beta1.ClusterManagementAddOn{}).
		// Watch for changes to secondary PrometheusRule CR and requeue the owner MultiClusterObservability
		Owns(&monitoringv1.PrometheusRule{}).

		// Watch the configmap for thanos-ruler-custom-rules update
		Watches(&corev1.ConfigMap{}, &handler.EnqueueRequestForObject{}, builder.WithPredicates(cmPred)).
		// Watch the namespace for changes
		Watches(&corev1.Namespace{}, &handler.EnqueueRequestForObject{},
			builder.WithPredicates(namespacePred)).
		// Watch the kube-system extension-apiserver-authentication ConfigMap for changes
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, a client.Object) []reconcile.Request {
				if a.GetName() == "extension-apiserver-authentication" && a.GetNamespace() == "kube-system" {
					return []reconcile.Request{
						{NamespacedName: types.NamespacedName{
							Name:      "alertmanager-clientca-metric",
							Namespace: config.GetMCONamespace(),
						}},
					}
				}
				return nil
			}), builder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		Watches(&apiextensionsv1.CustomResourceDefinition{}, newMCOACRDEventHandler(c), builder.WithPredicates(mcoaCRDPred))

	if _, err := mgr.GetRESTMapper().KindFor(schema.GroupVersionResource{
		Group:    "image.openshift.io",
		Version:  "v1",
		Resource: "imagestreams",
	}); err != nil {
		if meta.IsNoMatchError(err) {
			log.Info("image.openshift.io/v1/imagestreams is not available")
		} else {
			log.Error(err, "failed to get kind for image.openshift.io/v1/imagestreams")
			os.Exit(1)
		}
	} else {
		// Images stream is only available in OpenShift
		imageStreamPred := GetImageStreamPredicateFunc()
		ctrBuilder = ctrBuilder.Watches(&imagev1.ImageStream{}, &handler.EnqueueRequestForObject{}, builder.WithPredicates(imageStreamPred))
	}

	mchGroupKind := schema.GroupKind{Group: config.MCHGroup, Kind: config.MCHKind}
	if _, err := r.RESTMapper.RESTMapping(mchGroupKind, config.MCHVersion); err == nil {
		mchPred := GetMCHPredicateFunc(c)
		mchCrdExists := r.CRDMap[config.MCHCrdName]
		if mchCrdExists {
			mchObj := &unstructured.Unstructured{}
			mchObj.SetGroupVersionKind(schema.GroupVersionKind{
				Group:   config.MCHGroup,
				Version: config.MCHVersion,
				Kind:    config.MCHKind,
			})
			// secondary watch for MCH
			ctrBuilder = ctrBuilder.Watches(
				mchObj,
				handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, a client.Object) []reconcile.Request {
					return []reconcile.Request{
						{NamespacedName: types.NamespacedName{
							Name:      config.MCHUpdatedRequestName,
							Namespace: a.GetNamespace(),
						}},
					}
				}),
				builder.WithPredicates(mchPred),
			)
		}
	}

	// Only watch owned ScrapeConfigs CR when the CRD exists (used by MCOA)
	if exists, ok := r.CRDMap[config.PrometheusScrapeConfigsCrdName]; ok && exists {
		ctrBuilder = ctrBuilder.Owns(&monitoringv1alpha1.ScrapeConfig{})
	} else {
		log.Info("ScrapeConfig CRD will not be watched", "exists", exists, "ok", ok)
	}

	// create and return a new controller
	return ctrBuilder.Complete(r)
}

// HandleStorageSizeChange compares the current storage config against the last known config
// and handles any changes:
// 1. For storage size changes: updates PVC sizes directly and deletes StatefulSets for re-creation
// 2. For storage class changes: deletes StatefulSets and PVCs for re-creation with the new class
func (r *MultiClusterObservabilityReconciler) HandleStorageSizeChange(
	ctx context.Context,
	mco *mcov1beta2.MultiClusterObservability,
) (*reconcile.Result, error) {
	currentConfig := mco.Spec.StorageConfig
	lastConfig := r.LastStorageConfig

	// On first reconcile there is no previous config to compare against
	if lastConfig == nil {
		r.LastStorageConfig = currentConfig.DeepCopy()
		return nil, nil
	}

	if lastConfig.AlertmanagerStorageSize != currentConfig.AlertmanagerStorageSize {
		err := updateStorageSizeChange(ctx, r.Client,
			map[string]string{
				"observability.open-cluster-management.io/name": mco.GetName(),
				"alertmanager": "observability",
			}, currentConfig.AlertmanagerStorageSize)
		if err != nil {
			return &reconcile.Result{}, err
		}
	}

	if lastConfig.ReceiveStorageSize != currentConfig.ReceiveStorageSize {
		err := updateStorageSizeChange(ctx, r.Client,
			map[string]string{
				"app.kubernetes.io/instance": mco.GetName(),
				"app.kubernetes.io/name":     "thanos-receive",
			}, currentConfig.ReceiveStorageSize)
		if err != nil {
			return &reconcile.Result{}, err
		}
	}

	if lastConfig.CompactStorageSize != currentConfig.CompactStorageSize {
		err := updateStorageSizeChange(ctx, r.Client,
			map[string]string{
				"app.kubernetes.io/instance": mco.GetName(),
				"app.kubernetes.io/name":     "thanos-compact",
			}, currentConfig.CompactStorageSize)
		if err != nil {
			return &reconcile.Result{}, err
		}
	}

	if lastConfig.RuleStorageSize != currentConfig.RuleStorageSize {
		err := updateStorageSizeChange(ctx, r.Client,
			map[string]string{
				"app.kubernetes.io/instance": mco.GetName(),
				"app.kubernetes.io/name":     "thanos-rule",
			}, currentConfig.RuleStorageSize)
		if err != nil {
			return &reconcile.Result{}, err
		}
	}

	if lastConfig.StoreStorageSize != currentConfig.StoreStorageSize {
		err := updateStorageSizeChange(ctx, r.Client,
			map[string]string{
				"app.kubernetes.io/instance": mco.GetName(),
				"app.kubernetes.io/name":     "thanos-store",
			}, currentConfig.StoreStorageSize)
		if err != nil {
			return &reconcile.Result{}, err
		}
	}

	if lastConfig.StorageClass != currentConfig.StorageClass {
		for _, component := range []map[string]string{
			{"observability.open-cluster-management.io/name": mco.GetName(), "alertmanager": "observability"},
			{"app.kubernetes.io/instance": mco.GetName(), "app.kubernetes.io/name": "thanos-receive"},
			{"app.kubernetes.io/instance": mco.GetName(), "app.kubernetes.io/name": "thanos-compact"},
			{"app.kubernetes.io/instance": mco.GetName(), "app.kubernetes.io/name": "thanos-rule"},
			{"app.kubernetes.io/instance": mco.GetName(), "app.kubernetes.io/name": "thanos-store"},
		} {
			if err := deleteStatefulSetsAndPVCs(ctx, r.Client, component); err != nil {
				return &reconcile.Result{}, err
			}
		}
	}
	r.LastStorageConfig = currentConfig.DeepCopy()
	return nil, nil
}

func deleteStatefulSetsAndPVCs(ctx context.Context, c client.Client, matchLabels map[string]string) error {
	stsList, err := commonutil.GetStatefulSetList(c, config.GetDefaultNamespace(), matchLabels)
	if err != nil {
		return err
	}
	for index, sts := range stsList {
		if err := c.Delete(ctx, &stsList[index]); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		log.Info("Deleted StatefulSet due to storage class change", "sts", sts.Name)
	}
	pvcList, err := commonutil.GetPVCList(c, config.GetDefaultNamespace(), matchLabels)
	if err != nil {
		return err
	}
	for index, pvc := range pvcList {
		if err := c.Delete(ctx, &pvcList[index]); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		log.Info("Deleted PVC due to storage class change", "pvc", pvc.Name)
	}
	return nil
}

func updateStorageSizeChange(ctx context.Context, c client.Client, matchLabels map[string]string, storageSize string) error {
	pvcList, err := commonutil.GetPVCList(c, config.GetDefaultNamespace(), matchLabels)
	if err != nil {
		return err
	}

	stsList, err := commonutil.GetStatefulSetList(c, config.GetDefaultNamespace(), matchLabels)
	if err != nil {
		return err
	}

	// update pvc directly
	newSize := resource.MustParse(storageSize)
	for index, pvc := range pvcList {
		if pvc.Spec.Resources.Requests.Storage().Equal(newSize) {
			continue
		}
		if currentCap := pvc.Status.Capacity.Storage(); currentCap != nil && newSize.Cmp(*currentCap) < 0 {
			log.Info("Skipping PVC storage shrink: Kubernetes does not support reducing PVC size",
				"pvc", pvc.Name, "currentCapacity", currentCap.String(), "requestedSize", storageSize)
			continue
		}
		pvcList[index].Spec.Resources.Requests = corev1.ResourceList{
			corev1.ResourceStorage: newSize,
		}
		err := c.Update(ctx, &pvcList[index])
		if err != nil {
			return err
		}
		log.Info("Update storage size for PVC", "pvc", pvc.Name)
	}
	// update sts
	for index, sts := range stsList {
		err := c.Delete(ctx, &stsList[index], &client.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		log.Info("Successfully delete sts due to storage size changed", "sts", sts.Name)
	}
	return nil
}

// GenerateAlertmanagerRoute creates a route for external read access to the Alertmanager API.
// Spoke alert forwarding uses observatorium-api; this route is for hub-side consumers (e.g. E2E tests, admins).
func GenerateAlertmanagerRoute(
	runclient client.Client, scheme *runtime.Scheme,
	mco *mcov1beta2.MultiClusterObservability,
) (*ctrl.Result, error) {
	amGateway := &routev1.Route{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.AlertmanagerRouteName,
			Namespace: config.GetDefaultNamespace(),
		},
		Spec: routev1.RouteSpec{
			Path: "/api/v2",
			Port: &routev1.RoutePort{
				TargetPort: intstr.FromString("oauth-proxy"),
			},
			To: routev1.RouteTargetReference{
				Kind: "Service",
				Name: config.AlertmanagerServiceName,
			},
			TLS: &routev1.TLSConfig{
				Termination:                   routev1.TLSTerminationReencrypt,
				InsecureEdgeTerminationPolicy: routev1.InsecureEdgeTerminationPolicyRedirect,
			},
		},
	}

	if err := controllerutil.SetControllerReference(mco, amGateway, scheme); err != nil {
		return &ctrl.Result{}, err
	}

	found := &routev1.Route{}
	err := runclient.Get(
		context.TODO(),
		types.NamespacedName{Name: amGateway.Name, Namespace: amGateway.Namespace},
		found,
	)
	if err != nil && apierrors.IsNotFound(err) {
		log.Info(
			"Creating a new route to expose alertmanager",
			"amGateway.Namespace", amGateway.Namespace,
			"amGateway.Name", amGateway.Name,
		)
		err = runclient.Create(context.TODO(), amGateway)
		if err != nil {
			return &ctrl.Result{}, err
		}
		return nil, nil
	} else if err != nil {
		return &ctrl.Result{}, err
	}

	if !reflect.DeepEqual(found.Spec.TLS, amGateway.Spec.TLS) {
		log.Info("Found update for the TLS configuration of the Alertmanager Route, try to update the Route")
		amGateway.ResourceVersion = found.ResourceVersion
		err = runclient.Update(context.TODO(), amGateway)
		if err != nil {
			return &ctrl.Result{}, err
		}
	}
	return nil, nil
}

// GenerateProxyRoute create route for Proxy endpoint
func GenerateProxyRoute(
	runclient client.Client, scheme *runtime.Scheme,
	mco *mcov1beta2.MultiClusterObservability,
) (*ctrl.Result, error) {
	proxyGateway := &routev1.Route{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.ProxyRouteName,
			Namespace: config.GetDefaultNamespace(),
		},
		Spec: routev1.RouteSpec{
			Port: &routev1.RoutePort{
				TargetPort: intstr.FromString("https"),
			},
			To: routev1.RouteTargetReference{
				Kind: "Service",
				Name: config.ProxyServiceName,
			},
			TLS: &routev1.TLSConfig{
				Termination:                   routev1.TLSTerminationReencrypt,
				InsecureEdgeTerminationPolicy: routev1.InsecureEdgeTerminationPolicyRedirect,
			},
		},
	}

	proxyRouteBYOCaSrt := &corev1.Secret{}
	proxyRouteBYOCertSrt := &corev1.Secret{}
	err1 := runclient.Get(
		context.TODO(),
		types.NamespacedName{Name: config.ProxyRouteBYOCAName, Namespace: config.GetDefaultNamespace()},
		proxyRouteBYOCaSrt,
	)
	err2 := runclient.Get(
		context.TODO(),
		types.NamespacedName{Name: config.ProxyRouteBYOCERTName, Namespace: config.GetDefaultNamespace()},
		proxyRouteBYOCertSrt,
	)

	if err1 == nil && err2 == nil {
		log.Info("BYO CA/Certificate found for the Route of Proxy, will using BYO CA/certificate for the Route of Proxy")
		proxyRouteCA, ok := proxyRouteBYOCaSrt.Data["tls.crt"]
		if !ok {
			return &ctrl.Result{}, errors.New("invalid BYO CA for the Route of Proxy")
		}
		proxyGateway.Spec.TLS.CACertificate = string(proxyRouteCA)

		proxyRouteCert, ok := proxyRouteBYOCertSrt.Data["tls.crt"]
		if !ok {
			return &ctrl.Result{}, errors.New("invalid BYO Certificate for the Route of Proxy")
		}
		proxyGateway.Spec.TLS.Certificate = string(proxyRouteCert)

		proxyRouteCertKey, ok := proxyRouteBYOCertSrt.Data["tls.key"]
		if !ok {
			return &ctrl.Result{}, errors.New("invalid BYO Certificate Key for the Route of Proxy")
		}
		proxyGateway.Spec.TLS.Key = string(proxyRouteCertKey)
	}

	// Set MultiClusterObservability instance as the owner and controller
	if err := controllerutil.SetControllerReference(mco, proxyGateway, scheme); err != nil {
		return &ctrl.Result{}, err
	}

	found := &routev1.Route{}
	err := runclient.Get(
		context.TODO(),
		types.NamespacedName{Name: proxyGateway.Name, Namespace: proxyGateway.Namespace},
		found,
	)
	if err != nil && apierrors.IsNotFound(err) {
		log.Info(
			"Creating a new route to expose rbac proxy",
			"proxyGateway.Namespace",
			proxyGateway.Namespace,
			"proxyGateway.Name",
			proxyGateway.Name,
		)
		err = runclient.Create(context.TODO(), proxyGateway)
		if err != nil {
			return &ctrl.Result{}, err
		}
		return nil, nil
	}
	if !reflect.DeepEqual(found.Spec.TLS, proxyGateway.Spec.TLS) {
		log.Info("Found update for the TLS configuration of the Proxy Route, try to update the Route")
		proxyGateway.ResourceVersion = found.ResourceVersion
		err = runclient.Update(context.TODO(), proxyGateway)
		if err != nil {
			return &ctrl.Result{}, err
		}
	}
	return nil, nil
}

// cleanUpClusterScopedResources delete the cluster scoped resources created by the MCO operator
// The cluster scoped resources need to be deleted manually because they don't have ownerrefenence set as the MCO CR
func cleanUpClusterScopedResources(
	ctx context.Context,
	r *MultiClusterObservabilityReconciler,
	mco *mcov1beta2.MultiClusterObservability,
) error {
	matchLabels := map[string]string{config.GetCrLabelKey(): mco.Name}
	listOpts := []client.ListOption{
		client.MatchingLabels(matchLabels),
	}

	clusterRoleList := &rbacv1.ClusterRoleList{}
	err := r.Client.List(ctx, clusterRoleList, listOpts...)
	if err != nil {
		return err
	}
	for idx := range clusterRoleList.Items {
		err := r.Client.Delete(ctx, &clusterRoleList.Items[idx], &client.DeleteOptions{})
		if err != nil {
			return err
		}
	}

	clusterRoleBindingList := &rbacv1.ClusterRoleBindingList{}
	err = r.Client.List(ctx, clusterRoleBindingList, listOpts...)
	if err != nil {
		return err
	}
	for idx := range clusterRoleBindingList.Items {
		err := r.Client.Delete(ctx, &clusterRoleBindingList.Items[idx], &client.DeleteOptions{})
		if err != nil {
			return err
		}
	}

	ingressCtlCrdExists := r.CRDMap[config.IngressControllerCRD]
	if ingressCtlCrdExists {
		return DeleteGrafanaOauthClient(ctx, r.Client)
	}

	return nil
}

// ensureOpenShiftNamespaceLabel ensures the MCO namespace has the required OpenShift labels.
func (r *MultiClusterObservabilityReconciler) ensureOpenShiftNamespaceLabel(ctx context.Context,
	m *mcov1beta2.MultiClusterObservability,
) (reconcile.Result, error) {
	log := logf.FromContext(ctx)
	existingNs := &corev1.Namespace{}
	resNS := m.GetNamespace()
	if resNS == "" {
		resNS = config.GetDefaultNamespace()
	}

	err := r.Client.Get(ctx, types.NamespacedName{Name: resNS}, existingNs)
	if err != nil || apierrors.IsNotFound(err) {
		log.Error(err, fmt.Sprintf("Failed to find namespace for Multicluster Operator: %s", resNS))
		return reconcile.Result{Requeue: true}, err
	}

	if len(existingNs.Labels) == 0 {
		existingNs.Labels = make(map[string]string)
	}

	if _, ok := existingNs.Labels[config.OpenShiftClusterMonitoringlabel]; !ok {
		log.Info(fmt.Sprintf("Adding label: %s to namespace: %s", config.OpenShiftClusterMonitoringlabel, resNS))
		existingNs.Labels[config.OpenShiftClusterMonitoringlabel] = "true"

		err = r.Client.Update(ctx, existingNs)
		if err != nil {
			log.Error(err, fmt.Sprintf("Failed to update namespace for MultiClusterHub: %s with the label: %s",
				m.GetNamespace(), config.OpenShiftClusterMonitoringlabel))
			return reconcile.Result{Requeue: true}, err
		}
	}

	return reconcile.Result{}, nil
}

// deleteSpecificPrometheusRule removes the MCO-managed PrometheusRule from openshift-monitoring.
func (r *MultiClusterObservabilityReconciler) deleteSpecificPrometheusRule(ctx context.Context) error {
	promRule := &monitoringv1.PrometheusRule{}
	err := r.Client.Get(ctx, client.ObjectKey{
		Name:      "acm-observability-alert-rules",
		Namespace: "openshift-monitoring",
	}, promRule)
	if err == nil {
		err = r.Client.Delete(ctx, promRule)
		if err != nil {
			log.Error(err, "Failed to delete PrometheusRule in openshift-monitoring namespace")
			return err
		}
		log.Info("Deleted PrometheusRule from openshift-monitoring namespace")
	} else if !apierrors.IsNotFound(err) {
		log.Error(err, "Failed to fetch PrometheusRule")
		return err
	}

	return nil
}

// undeployMCOAGrafanaResources removes MCOA Grafana resources when platform metrics collection is disabled.
func (r *MultiClusterObservabilityReconciler) undeployMCOAGrafanaResources(
	ctx context.Context,
	instance *mcov1beta2.MultiClusterObservability,
	renderer *rendering.MCORenderer,
	deployer *deploying.Deployer,
) error {
	namespace, labels := renderer.NamespaceAndLabels()
	toDelete, err := renderer.MCOAGrafanaResourcesForRemoval(ctx, namespace, labels)
	if err != nil {
		return fmt.Errorf("failed to list MCOA Grafana resources for deletion in namespace %s: %w", namespace, err)
	}
	for _, res := range toDelete {
		resNS := res.GetNamespace()
		if err := deployer.Undeploy(ctx, res, instance); err != nil {
			if meta.IsNoMatchError(err) {
				kind := res.GetKind()
				if kind == monitoringv1.PrometheusRuleKind || kind == monitoringv1alpha1.ScrapeConfigsKind {
					log.Info("CRD not available on MCO, skipping cleanup", "Kind", kind)
					continue
				}
			}
			return fmt.Errorf("failed to undeploy %s %s/%s: %w", res.GetKind(), resNS, res.GetName(), err)
		}
	}

	return nil
}

// undeployMetricsInspectorResources removes metrics-inspector resources when the inspector capability is disabled.
func (r *MultiClusterObservabilityReconciler) undeployMetricsInspectorResources(
	ctx context.Context,
	instance *mcov1beta2.MultiClusterObservability,
	renderer *rendering.MCORenderer,
	deployer *deploying.Deployer,
) error {
	namespace, labels := renderer.NamespaceAndLabels()
	toDelete, err := renderer.MetricsInspectorResourcesForRemoval(ctx, namespace, labels)
	if err != nil {
		return fmt.Errorf("failed to list metrics-inspector resources for deletion in namespace %s: %w", namespace, err)
	}
	for _, res := range toDelete {
		resNS := res.GetNamespace()
		if err := deployer.Undeploy(ctx, res, instance); err != nil {
			if meta.IsNoMatchError(err) {
				kind := res.GetKind()
				if kind == monitoringv1.PrometheusRuleKind || kind == monitoringv1alpha1.ScrapeConfigsKind || kind == "ServiceMonitor" {
					log.Info("CRD not available on MCO, skipping cleanup", "Kind", kind)
					continue
				}
			}
			return fmt.Errorf("failed to undeploy %s %s/%s: %w", res.GetKind(), resNS, res.GetName(), err)
		}
	}

	return nil
}

// deleteVestigialRightSizingScrapeConfig removes the right-sizing ScrapeConfig that MCO no longer
// renders. MCOA renders its own ScrapeConfig under the same name and ignores this one. It runs on
// every reconcile rather than once: nothing prunes removed templates, and a hub restore can bring
// the object back. Only an object controlled by this MCO CR is deleted.
func (r *MultiClusterObservabilityReconciler) deleteVestigialRightSizingScrapeConfig(
	ctx context.Context,
	instance *mcov1beta2.MultiClusterObservability,
	deployer *deploying.Deployer,
) error {
	sc := &unstructured.Unstructured{}
	sc.SetGroupVersionKind(schema.GroupVersionKind{Group: "monitoring.rhobs", Version: "v1alpha1", Kind: "ScrapeConfig"})
	sc.SetName(rightSizingScrapeConfigName)
	sc.SetNamespace(config.GetDefaultNamespace())

	err := deployer.Undeploy(ctx, sc, instance)
	if err == nil || apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		// NoMatch: the ScrapeConfig CRD is not installed, so there is nothing to remove.
		return nil
	}
	return fmt.Errorf("failed to delete ScrapeConfig %s/%s: %w", sc.GetNamespace(), sc.GetName(), err)
}

// deleteVestigialProxyIngress removes the rbac-query-proxy-ingress Ingress that is no longer
// rendered. The proxy is served via Route; the Ingress targeted the deprecated management-ingress
// controller and causes admission failures on clusters with the AWS Load Balancer Controller.
func (r *MultiClusterObservabilityReconciler) deleteVestigialProxyIngress(ctx context.Context) error {
	ingress := &networkingv1.Ingress{}
	err := r.Client.Get(ctx, client.ObjectKey{
		Name:      "rbac-query-proxy-ingress",
		Namespace: config.GetDefaultNamespace(),
	}, ingress)
	if err == nil {
		if err := r.Client.Delete(ctx, ingress); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		log.Info("Deleted vestigial rbac-query-proxy-ingress Ingress")
	} else if !apierrors.IsNotFound(err) {
		return err
	}

	return nil
}

// deleteServiceMonitorInOpenshiftMonitoringNamespace removes MCO-managed ServiceMonitors from openshift-monitoring.
func (r *MultiClusterObservabilityReconciler) deleteServiceMonitorInOpenshiftMonitoringNamespace(ctx context.Context) error {
	serviceMonitorList := &monitoringv1.ServiceMonitorList{}
	err := r.Client.List(ctx, serviceMonitorList, client.InNamespace("openshift-monitoring"))
	if !apierrors.IsNotFound(err) && err != nil {
		log.Error(err, "Failed to fetch ServiceMonitors")
		return err
	}

	for _, sm := range serviceMonitorList.Items {
		if strings.HasPrefix(sm.Name, "observability-") {
			err = r.Client.Delete(ctx, &sm)
			if err != nil {
				log.Error(err, "Failed to delete ServiceMonitor", "ServiceMonitorName", sm.Name)
				return err
			}
			log.Info("Deleted ServiceMonitor", "ServiceMonitorName", sm.Name)
		}
	}
	return nil
}

// newMCOACRDEventHandler creates an event handler that maps MCOA CRD events to MCO reconcile requests.
func newMCOACRDEventHandler(c client.Client) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(
		func(ctx context.Context, obj client.Object) []reconcile.Request {
			var reqs []reconcile.Request

			var isDependency bool
			if slices.Contains(config.GetMCOASupportedCRDNames(), obj.GetName()) {
				isDependency = true
			}

			if !isDependency {
				return reqs
			}

			mcos := &mcov1beta2.MultiClusterObservabilityList{}
			err := c.List(ctx, mcos, &client.ListOptions{})
			if err != nil {
				return nil
			}

			for _, mco := range mcos.Items {
				reqs = append(reqs, reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name:      mco.GetName(),
						Namespace: mco.GetNamespace(),
					},
				})
			}

			return reqs
		},
	)
}

// ensurePlatformMetricsDefault persists the MCOA platform metrics default into the CR
// when Enabled was never explicitly set. This makes the effective state visible in the
// CR rather than being purely implicit controller logic.
//
// On new installs (enableMetrics=false), this patches capabilities.platform.metrics.default.enabled=true.
// On legacy upgrades (enableMetrics=true), no patch is applied.
func (r *MultiClusterObservabilityReconciler) ensurePlatformMetricsDefault(
	ctx context.Context,
	instance *mcov1beta2.MultiClusterObservability,
) (*mcov1beta2.MultiClusterObservability, error) {
	if instance.Spec.Capabilities != nil &&
		instance.Spec.Capabilities.Platform != nil &&
		instance.Spec.Capabilities.Platform.Metrics.Default.Enabled != nil {
		return instance, nil
	}

	if instance.Spec.ObservabilityAddonSpec != nil && instance.Spec.ObservabilityAddonSpec.EnableMetrics {
		return instance, nil
	}

	old := instance.DeepCopy()

	if instance.Spec.Capabilities == nil {
		instance.Spec.Capabilities = &mcov1beta2.CapabilitiesSpec{}
	}
	if instance.Spec.Capabilities.Platform == nil {
		instance.Spec.Capabilities.Platform = &mcov1beta2.PlatformCapabilitiesSpec{}
	}
	enabled := true
	instance.Spec.Capabilities.Platform.Metrics.Default.Enabled = &enabled

	if err := r.Client.Patch(ctx, instance, client.MergeFrom(old)); err != nil {
		return instance, fmt.Errorf("failed to persist platform metrics default: %w", err)
	}
	log.Info("Defaulted platform metrics enabled to true (new install)")

	return instance, nil
}

// syncMCOACMAGrafanaLink ensures the MCOA ClusterManagementAddOn's Grafana launch-link
// annotation is present only when platform metrics are enabled via MCOA. This runs
// independently of the render pipeline because DisableCMAORender skips re-rendering
// the CMA once it exists.
func syncMCOACMAGrafanaLink(
	ctx context.Context,
	c client.Client,
	mco *mcov1beta2.MultiClusterObservability,
	cmao *addonv1beta1.ClusterManagementAddOn,
) error {
	annotations := cmao.GetAnnotations()
	_, hasLink := annotations[util.GrafanaLaunchLinkKey]
	metricsEnabled := rendering.MCOAPlatformMetricsEnabled(mco)

	if metricsEnabled && !hasLink {
		host, err := config.GetRouteHost(ctx, c, config.GrafanaRouteName, config.GetDefaultNamespace())
		if err != nil || host == "" {
			ctrl.LoggerFrom(ctx).Info("Grafana route not yet available, deferring launch link annotation")
			return nil
		}
		grafanaURL := url.URL{
			Scheme: "https",
			Host:   host,
			Path:   rendering.GrafanaMCOADashboardPath,
		}
		if annotations == nil {
			annotations = make(map[string]string)
		}
		annotations[util.GrafanaLaunchLinkKey] = grafanaURL.String()
		annotations[util.GrafanaLaunchLinkTextKey] = "Grafana"
		cmao.SetAnnotations(annotations)
		return c.Update(ctx, cmao)
	}

	if !metricsEnabled && hasLink {
		delete(annotations, util.GrafanaLaunchLinkKey)
		delete(annotations, util.GrafanaLaunchLinkTextKey)
		cmao.SetAnnotations(annotations)
		return c.Update(ctx, cmao)
	}

	return nil
}

// storedRightSizingEnabled reports whether any RS flag is on in the MCO CR read from the API server
// (unstructured reads skip the cache), with omitted flags at their defaults.
func (r *MultiClusterObservabilityReconciler) storedRightSizingEnabled(ctx context.Context, name string) (bool, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(mcov1beta2.GroupVersion.WithKind("MultiClusterObservability"))
	if err := r.Client.Get(ctx, types.NamespacedName{Name: name}, u); err != nil {
		return false, fmt.Errorf("failed to read the MCO CR %s: %w", name, err)
	}
	flags, _ := rsutility.RightSizingFlagsWithDefaults(u)
	return flags.AnyEnabled(), nil
}

// refreshKeptMCOAAddOnDeploymentConfig re-applies the rendered ADC while MCOA is off, so the
// right-sizing variables of the kept ADC follow the CR. A missing ADC is skipped.
func (r *MultiClusterObservabilityReconciler) refreshKeptMCOAAddOnDeploymentConfig(
	ctx context.Context,
	instance *mcov1beta2.MultiClusterObservability,
	mcoaResources []*unstructured.Unstructured,
) error {
	for _, res := range mcoaResources {
		if res.GetKind() != "AddOnDeploymentConfig" {
			continue
		}
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(res.GroupVersionKind())
		err := r.Client.Get(ctx, types.NamespacedName{Name: res.GetName(), Namespace: res.GetNamespace()}, current)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("failed to get %s %s/%s: %w", res.GetKind(), res.GetNamespace(), res.GetName(), err)
		}
		// Keep the controller reference, or the apply drops it and the ADC is no longer
		// garbage-collected with the MCO CR.
		if err := controllerutil.SetControllerReference(instance, res, r.Scheme); err != nil {
			return fmt.Errorf("failed to set the controller reference on %s %s/%s: %w", res.GetKind(), res.GetNamespace(), res.GetName(), err)
		}
		// Apply directly, not through the deployer: an RS variable Update left by an older analytics
		// controller reads there as legacy ownership, and its migration resets user changes to the ADC.
		if err := r.Client.Apply(ctx, client.ApplyConfigurationFromUnstructured(res), client.ForceOwnership,
			client.FieldOwner(config.GetMonitoringCRName())); err != nil {
			return fmt.Errorf("failed to refresh %s %s/%s: %w", res.GetKind(), res.GetNamespace(), res.GetName(), err)
		}
		if res.GetResourceVersion() != current.GetResourceVersion() {
			log.Info("Refreshed the kept AddOnDeploymentConfig", "namespace", res.GetNamespace(), "name", res.GetName())
		}
	}
	return nil
}

// deleteMCOACMA deletes the ClusterManagementAddOn for MCOA, triggering the addon framework
// to clean up ManagedClusterAddons and ManifestWorks.
func (r *MultiClusterObservabilityReconciler) deleteMCOACMA(ctx context.Context) error {
	cma := &addonv1beta1.ClusterManagementAddOn{}
	err := r.Client.Get(ctx, types.NamespacedName{Name: config.MultiClusterObservabilityAddon}, cma)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("failed to get ClusterManagementAddOn %s: %w", config.MultiClusterObservabilityAddon, err)
	}

	log.Info("Deleting ClusterManagementAddOn for MCOA cleanup", "name", config.MultiClusterObservabilityAddon)
	if err := r.Client.Delete(ctx, cma); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete ClusterManagementAddOn %s: %w", config.MultiClusterObservabilityAddon, err)
	}
	return nil
}

// waitForMCOATeardown deletes the ClusterManagementAddOn (CMA) to trigger addon teardown
// and waits for all spoke-side ManifestWorks and ManagedClusterAddOns to be fully cleaned up.
// It returns a boolean indicating whether reconciliation should be requeued, and any error encountered.
func (r *MultiClusterObservabilityReconciler) waitForMCOATeardown(ctx context.Context, logger logr.Logger) (bool, ctrl.Result, error) {
	if err := r.deleteMCOACMA(ctx); err != nil {
		return false, ctrl.Result{}, err
	}

	blockingClusters, err := util.HasRemainingMCOAResources(ctx, r.Client)
	if err != nil {
		return false, ctrl.Result{}, fmt.Errorf("failed to check for remaining MCOA resources during cleanup: %w", err)
	}
	if len(blockingClusters) > 0 {
		logClusters := blockingClusters
		if len(logClusters) > 10 {
			logClusters = logClusters[:10:10]
			logClusters = append(logClusters, fmt.Sprintf("...and %d more", len(blockingClusters)-10))
		}
		logger.Info("Waiting for MCOA ManifestWorks and ManagedClusterAddOns to be deleted", "blockingClusters", logClusters)
		return true, ctrl.Result{RequeueAfter: mcoaCleanupRequeueInterval}, nil
	}

	return false, ctrl.Result{}, nil
}
