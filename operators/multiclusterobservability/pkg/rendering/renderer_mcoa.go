// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rendering

import (
	"context"
	"fmt"
	"maps"
	"net/url"

	"github.com/imdario/mergo"
	obv1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	mcoconfig "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	mcoutil "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/util"
	rendererutil "github.com/stolostron/multicluster-observability-operator/operators/pkg/rendering"
	"github.com/stolostron/multicluster-observability-operator/operators/pkg/util"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/kustomize/api/resource"
)

const (
	cmaoKind = "ClusterManagementAddOn"

	grafanaMCOAHomeDashboardID = "89eaec849a6e4837a619fb0540c22b13"
	grafanaLink                = "/d/" + grafanaMCOAHomeDashboardID + "/acm-clusters-overview"

	// GrafanaMCOADashboardPath is the MCOA Grafana dashboard URL path for the CMA launch-link annotation.
	GrafanaMCOADashboardPath = grafanaLink

	// AODC CustomizedVariable Names
	nameOpenShiftLoggingChannel       = "openshiftLoggingChannel"
	namePlatformLogsCollection        = "platformLogsCollection"
	namePlatformLogsDefault           = "platformLogsDefault"
	namePlatformIncidentDetection     = "platformIncidentDetection"
	uipluginsCRDFQDN                  = "uiplugins.v1alpha1.observability.openshift.io"
	namePlatformMetricsCollection     = "platformMetricsCollection"
	namePlatformMetricsAlerts         = "platformMetricsAlerts"
	nameUserWorkloadLogsCollection    = "userWorkloadLogsCollection"
	nameUserWorkloadTracesCollection  = "userWorkloadTracesCollection"
	nameUserWorkloadInstrumentation   = "userWorkloadInstrumentation"
	nameUserWorkloadMetricsCollection = "userWorkloadMetricsCollection"
	nameUserWorkloadMetricsAlerts     = "userWorkloadMetricsAlerts"
	nameMetricsHubHostname            = "metricsHubHostname"
	namePLatformMetricsUI             = "platformMetricsUI"
	nameMetricsStorageInstanceSize    = "metricsStorageInstanceSize"
)

type MCOARendererOptions struct {
	DisableCMAORender  bool
	MetricsHubHostname string
}

// newMCOARenderer initializes the MCOA template rendering functions.
func (r *MCORenderer) newMCOARenderer() {
	r.renderMCOAFns = map[string]rendererutil.RenderFn{
		"AddOnDeploymentConfig":  r.renderAddonDeploymentConfig,
		"ClusterManagementAddOn": r.renderClusterManagementAddOn,
		"Deployment":             r.renderMCOADeployment,
		"Service":                r.renderer.RenderNamespace,
		"ServiceMonitor":         r.renderer.RenderNamespace,
		"PrometheusRule":         r.renderer.RenderNamespace,
		"ServiceAccount":         r.renderer.RenderNamespace,
		"ClusterRole":            r.renderer.RenderClusterRole,
		"ClusterRoleBinding":     r.renderer.RenderClusterRoleBinding,
	}
}

// renderMCOADeployment renders the MCOA addon manager deployment with image overrides and node placement.
func (r *MCORenderer) renderMCOADeployment(
	ctx context.Context,
	res *resource.Resource,
	namespace string,
	labels map[string]string,
) (*unstructured.Unstructured, error) {
	u, err := r.renderer.RenderNamespace(ctx, res, namespace, labels)
	if err != nil {
		return nil, err
	}

	obj := &appsv1.Deployment{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, obj); err != nil {
		return nil, err
	}
	crLabelKey := mcoconfig.GetCrLabelKey()

	img := fmt.Sprintf("%s/%s:%s",
		mcoconfig.MultiClusterObservabilityAddonImgRepo,
		mcoconfig.MultiClusterObservabilityAddonImgName,
		mcoconfig.MultiClusterObservabilityAddonImgTagSuffix,
	)
	found, replacement := mcoconfig.ReplaceImage(
		r.cr.Annotations,
		fmt.Sprintf("%s/%s",
			mcoconfig.DefaultImgRepository,
			mcoconfig.MultiClusterObservabilityAddonImgName,
		),
		mcoconfig.MultiClusterObservabilityAddonImgKey,
	)
	if found {
		img = replacement
	}

	patch := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{
				crLabelKey: r.cr.Name,
			},
			Name: mcoconfig.GetOperandName(mcoconfig.MultiClusterObservabilityAddon),
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: mcoconfig.GetReplicas(
				mcoconfig.MultiClusterObservabilityAddon,
				r.cr.Spec.InstanceSize,
				r.cr.Spec.AdvancedConfig,
			),
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					crLabelKey: r.cr.Name,
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						crLabelKey: r.cr.Name,
					},
				},
				Spec: corev1.PodSpec{
					NodeSelector: r.cr.Spec.NodeSelector,
					Tolerations:  r.cr.Spec.Tolerations,
					ImagePullSecrets: []corev1.LocalObjectReference{
						{
							Name: mcoconfig.GetImagePullSecret(r.cr.Spec),
						},
					},
				},
			},
		},
	}

	if err := mergo.Merge(obj, patch); err != nil {
		return nil, err
	}

	mcoaResources := mcoconfig.GetResources(
		mcoconfig.MultiClusterObservabilityAddon,
		r.cr.Spec.InstanceSize,
		r.cr.Spec.AdvancedConfig,
	)

	if r.cr.Spec.Capabilities != nil && r.cr.Spec.Capabilities.AddonManager != nil {
		if r.cr.Spec.Capabilities.AddonManager.Resources != nil {
			mcoaResources = *r.cr.Spec.Capabilities.AddonManager.Resources
		}
	}

	patchContainer := &corev1.Container{
		Image:           img,
		ImagePullPolicy: mcoconfig.GetImagePullPolicy(r.cr.Spec),
		Resources:       mcoaResources,
	}

	var managerContainer *corev1.Container
	var kubeRbacProxyContainer *corev1.Container
	for i := range obj.Spec.Template.Spec.Containers {
		switch obj.Spec.Template.Spec.Containers[i].Name {
		case "manager":
			managerContainer = &obj.Spec.Template.Spec.Containers[i]
		case "kube-rbac-proxy":
			kubeRbacProxyContainer = &obj.Spec.Template.Spec.Containers[i]
		}
	}
	if managerContainer == nil {
		return nil, fmt.Errorf("no manager container found in the addon-manager deployment template")
	}

	if r.cr.Spec.Capabilities != nil && r.cr.Spec.Capabilities.AddonManager != nil {
		if r.cr.Spec.Capabilities.AddonManager.LogVerbosity != nil {
			managerContainer.Args = append(managerContainer.Args, fmt.Sprintf("--log-verbosity=%d", *r.cr.Spec.Capabilities.AddonManager.LogVerbosity))
		}
	}

	if err := mergo.Merge(managerContainer, patchContainer, mergo.WithOverride); err != nil {
		return nil, err
	}

	if kubeRbacProxyContainer != nil {
		if ok, image := mcoconfig.ReplaceImage(r.cr.Annotations, mcoconfig.DefaultImgRepository+"/"+mcoconfig.KubeRBACProxyImgName, mcoconfig.KubeRBACProxyKey); ok {
			kubeRbacProxyContainer.Image = image
		}
		kubeRbacProxyContainer.ImagePullPolicy = mcoconfig.GetImagePullPolicy(r.cr.Spec)

		// Inject OpenShift cluster TLS profile (cipher suites, min TLS version & curve preferences)
		args, err := util.SetTLSSecurityConfiguration(ctx, kubeRbacProxyContainer.Args, "--tls-cipher-suites=", "--tls-min-version=", "--tls-curve-preferences=")
		if err != nil {
			return nil, err
		}
		kubeRbacProxyContainer.Args = args
	}

	uObj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, err
	}

	return &unstructured.Unstructured{Object: uObj}, nil
}

// renderClusterManagementAddOn renders the MCOA ClusterManagementAddOn resource with labels
// and conditionally adds the Grafana launch-link annotation when platform metrics are enabled.
func (r *MCORenderer) renderClusterManagementAddOn(
	ctx context.Context,
	res *resource.Resource,
	namespace string,
	labels map[string]string,
) (*unstructured.Unstructured, error) {
	m, err := res.Map()
	if err != nil {
		return nil, err
	}
	u := &unstructured.Unstructured{Object: m}

	annotations := maps.Clone(u.GetAnnotations())
	if annotations == nil {
		annotations = make(map[string]string)
	}

	// Only add the Grafana link when platform metrics are enabled via MCOA.
	// When MCOA is activated only for right-sizing (without platform metrics),
	// the legacy "observability-controller" CMA already provides the Grafana link.
	if MCOAPlatformMetricsEnabled(r.cr) {
		host, err := mcoconfig.GetRouteHost(ctx, r.kubeClient, mcoconfig.GrafanaRouteName, mcoconfig.GetDefaultNamespace())
		if err != nil || host == "" {
			// Not an error: the Grafana route is created later in the reconcile loop,
			// so it may not exist on the first pass. syncMCOACMAGrafanaLink patches
			// the annotation once the route appears. Returning an error here would
			// block CMA rendering and stall the entire reconciliation.
			ctrl.LoggerFrom(ctx).Info("Grafana route not yet available, deferring launch link annotation on CMA", "err", err)
		} else {
			grafanaUrl := url.URL{
				Scheme: "https",
				Host:   host,
				Path:   grafanaLink,
			}
			annotations[mcoutil.GrafanaLaunchLinkKey] = grafanaUrl.String()
			annotations[mcoutil.GrafanaLaunchLinkTextKey] = "Grafana"
		}
	}
	u.SetAnnotations(annotations)

	cLabels := u.GetLabels()
	if cLabels == nil {
		cLabels = make(map[string]string)
	}
	maps.Copy(cLabels, labels)
	u.SetLabels(cLabels)

	return u, nil
}

// renderAddonDeploymentConfig renders the AddOnDeploymentConfig template and
// injects customized variables for platform metrics, incident detection, and
// each right-sizing feature (namespace, virtualization, workload, pod) so MCOA
// can enable or disable spoke resources independently.
func (r *MCORenderer) renderAddonDeploymentConfig(
	ctx context.Context,
	res *resource.Resource,
	namespace string,
	labels map[string]string,
) (*unstructured.Unstructured, error) {
	u, err := r.renderer.RenderNamespace(ctx, res, namespace, labels)
	if err != nil {
		return nil, err
	}

	aodc := &addonv1beta1.AddOnDeploymentConfig{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, aodc); err != nil {
		return nil, err
	}
	if mcoconfig.IsThanosOperatorEnabled(r.cr.Annotations) {
		annotations := maps.Clone(u.GetAnnotations())
		if annotations == nil {
			annotations = make(map[string]string)
		}
		annotations[mcoconfig.AnnotationMCOAThanosOperator] = "true"
		u.SetAnnotations(annotations)
	}

	appendCustomVar := func(aodc *addonv1beta1.AddOnDeploymentConfig, name, value string) {
		aodc.Spec.CustomizedVariables = append(
			aodc.Spec.CustomizedVariables,
			addonv1beta1.CustomizedVariable{Name: name, Value: value},
		)
	}

	cs := r.cr.Spec.Capabilities
	managedLogging := mcoconfig.IsManagedLoggingEnabled(r.cr.Annotations)
	if managedLogging {
		appendCustomVar(aodc, namePlatformLogsDefault, "true")
		appendCustomVar(aodc, nameOpenShiftLoggingChannel, "stable-6.7")
	}

	// Platform metrics uses controller-side defaulting — can be enabled even when cs is nil.
	if MCOAPlatformMetricsEnabled(r.cr) {
		fqdn := mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.PrometheusAgentCRDName)
		appendCustomVar(aodc, namePlatformMetricsCollection, fqdn)
		if cs != nil && cs.Platform != nil {
			if cs.Platform.Metrics.UI.Enabled {
				appendCustomVar(aodc, namePLatformMetricsUI, uipluginsCRDFQDN)
			}
			if cs.Platform.Metrics.Alerts.Enabled {
				appendCustomVar(aodc, namePlatformMetricsAlerts, "enabled")
			} else {
				appendCustomVar(aodc, namePlatformMetricsAlerts, "disabled")
			}
		} else {
			appendCustomVar(aodc, namePlatformMetricsAlerts, "disabled")
		}
	}

	if cs != nil {
		if cs.Platform != nil {
			if cs.Platform.Logs.Collection.Enabled && !managedLogging {
				fqdn := mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.ClusterLogForwarderCRDName)
				appendCustomVar(aodc, namePlatformLogsCollection, fqdn)
			}
			if cs.Platform.Analytics.IncidentDetection.Enabled {
				appendCustomVar(aodc, namePlatformIncidentDetection, uipluginsCRDFQDN)
			}

			// In ACM 5.0 GA, right-sizing is always MCOA-managed. Sync the CR's
			// actual enabled/disabled spec state so MCOA knows what to deploy.
			// Workload and pod switches independently control their resources.
			appendCustomVar(aodc, mcoutil.ADCKeyRightSizingDelegated, "true")
			if cs.Platform.Analytics.NamespaceRightSizingRecommendation.Enabled {
				appendCustomVar(aodc, mcoutil.ADCKeyPlatformNamespaceRightSizing, "enabled")
			} else {
				appendCustomVar(aodc, mcoutil.ADCKeyPlatformNamespaceRightSizing, "disabled")
			}
			if cs.Platform.Analytics.VirtualizationRightSizingRecommendation.Enabled {
				appendCustomVar(aodc, mcoutil.ADCKeyPlatformVirtualizationRightSizing, "enabled")
			} else {
				appendCustomVar(aodc, mcoutil.ADCKeyPlatformVirtualizationRightSizing, "disabled")
			}
			if cs.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled {
				appendCustomVar(aodc, mcoutil.ADCKeyPlatformWorkloadRightSizing, "enabled")
			} else {
				appendCustomVar(aodc, mcoutil.ADCKeyPlatformWorkloadRightSizing, "disabled")
			}
			if cs.Platform.Analytics.PodRightSizingRecommendation.Enabled {
				appendCustomVar(aodc, mcoutil.ADCKeyPlatformPodRightSizing, "enabled")
			} else {
				appendCustomVar(aodc, mcoutil.ADCKeyPlatformPodRightSizing, "disabled")
			}
		}

		if cs.UserWorkloads != nil {
			if cs.UserWorkloads.Logs.Collection.ClusterLogForwarder.Enabled {
				fqdn := mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.ClusterLogForwarderCRDName)
				appendCustomVar(aodc, nameUserWorkloadLogsCollection, fqdn)
			}
			if cs.UserWorkloads.Metrics.Default.Enabled {
				fqdn := mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.PrometheusAgentCRDName)
				appendCustomVar(aodc, nameUserWorkloadMetricsCollection, fqdn)
				if cs.UserWorkloads.Metrics.Alerts.Enabled {
					appendCustomVar(aodc, nameUserWorkloadMetricsAlerts, "enabled")
				} else {
					appendCustomVar(aodc, nameUserWorkloadMetricsAlerts, "disabled")
				}
			}
			if cs.UserWorkloads.Traces.Collection.Collector.Enabled {
				fqdn := mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.OpenTelemetryCollectorCRDName)
				appendCustomVar(aodc, nameUserWorkloadTracesCollection, fqdn)
			}
			if cs.UserWorkloads.Traces.Collection.Instrumentation.Enabled {
				fqdn := mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.InstrumentationCRDName)
				appendCustomVar(aodc, nameUserWorkloadInstrumentation, fqdn)
			}
		}

		if r.cr.Spec.InstanceSize != "" {
			appendCustomVar(aodc, nameMetricsStorageInstanceSize, string(r.cr.Spec.InstanceSize))
		}
	}

	userWorkloadMetrics := cs != nil && cs.UserWorkloads != nil && cs.UserWorkloads.Metrics.Default.Enabled
	if MCOAPlatformMetricsEnabled(r.cr) || userWorkloadMetrics {
		if r.rendererOptions == nil {
			return nil, fmt.Errorf("rendererOptions is nil")
		}

		metricsHubHostname := r.rendererOptions.MCOAOptions.MetricsHubHostname
		if metricsHubHostname == "" {
			return nil, fmt.Errorf("MetricsHubHostname (%q) is required when metrics collection is enabled",
				metricsHubHostname)
		}
		appendCustomVar(aodc, nameMetricsHubHostname, metricsHubHostname)
	}

	renderedSpec, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&aodc.Spec)
	if err != nil {
		return nil, err
	}
	u.Object["spec"] = renderedSpec

	cLabels := u.GetLabels()
	if cLabels == nil {
		cLabels = make(map[string]string)
	}
	maps.Copy(cLabels, labels)
	u.SetLabels(cLabels)

	return u, nil
}

// renderMCOATemplates renders MCOA templates, applying per-kind render functions and filtering as needed.
func (r *MCORenderer) renderMCOATemplates(
	ctx context.Context,
	templates []*resource.Resource,
	namespace string,
	labels map[string]string,
) ([]*unstructured.Unstructured, error) {
	uobjs := []*unstructured.Unstructured{}
	for _, template := range templates {
		// Skip rendering the ClusterManagementAddOn resource if it already exists.
		// MCO creates this resource on first deploy, then allows users to manage it.
		// No MCOAEnabled guard needed here — the caller (Render/MCOAResources) already
		// gates entry via MCOAEnabled || RightSizingEnabled.
		if template.GetKind() == cmaoKind &&
			r.rendererOptions != nil && r.rendererOptions.MCOAOptions.DisableCMAORender {
			continue
		}

		render, ok := r.renderMCOAFns[template.GetKind()]
		if !ok {
			m, err := template.Map()
			if err != nil {
				return []*unstructured.Unstructured{}, err
			}
			uobjs = append(uobjs, &unstructured.Unstructured{Object: m})
			continue
		}
		uobj, err := render(ctx, template.DeepCopy(), namespace, labels)
		if err != nil {
			return []*unstructured.Unstructured{}, err
		}
		if uobj == nil {
			continue
		}
		uobjs = append(uobjs, uobj)
	}

	return uobjs, nil
}

// RightSizingEnabled reports whether any right-sizing feature is active.
// It ORs namespace, virtualization, workload, and pod switches so MCOA stays
// deployed when only an independent workload or pod recommendation is on.
func RightSizingEnabled(cr *obv1beta2.MultiClusterObservability) bool {
	if cr.Spec.Capabilities == nil || cr.Spec.Capabilities.Platform == nil {
		return false
	}
	return cr.Spec.Capabilities.Platform.Analytics.NamespaceRightSizingRecommendation.Enabled ||
		cr.Spec.Capabilities.Platform.Analytics.VirtualizationRightSizingRecommendation.Enabled ||
		cr.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled ||
		cr.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled
}

// MCOAEnabled returns true if any non-right-sizing MCOA capability is enabled.
// In ACM 5.0 GA, right-sizing is always MCOA-based — use RightSizingEnabled
// separately to check whether the RS feature itself is active.
func MCOAEnabled(cr *obv1beta2.MultiClusterObservability) bool {
	if mcoconfig.IsThanosOperatorEnabled(cr.Annotations) {
		return true
	}
	if mcoconfig.MCOALoggingEnabled(cr) {
		return true
	}
	if MCOAPlatformMetricsEnabled(cr) {
		return true
	}

	if cr.Spec.Capabilities == nil {
		return false
	}
	mcoaEnabled := false
	if cr.Spec.Capabilities.Platform != nil {
		mcoaEnabled = mcoaEnabled || cr.Spec.Capabilities.Platform.Analytics.IncidentDetection.Enabled
	}
	if cr.Spec.Capabilities.UserWorkloads != nil {
		mcoaEnabled = mcoaEnabled || cr.Spec.Capabilities.UserWorkloads.Logs.Collection.ClusterLogForwarder.Enabled
		mcoaEnabled = mcoaEnabled || cr.Spec.Capabilities.UserWorkloads.Traces.Collection.Collector.Enabled
		mcoaEnabled = mcoaEnabled || cr.Spec.Capabilities.UserWorkloads.Traces.Collection.Instrumentation.Enabled
		mcoaEnabled = mcoaEnabled || cr.Spec.Capabilities.UserWorkloads.Metrics.Default.Enabled
	}
	return mcoaEnabled
}

// RightSizingConfigured returns true when the platform capabilities block exists in
// the MCO CR spec (Capabilities.Platform != nil), even if every right-sizing feature
// under it is disabled. It distinguishes "right-sizing was configured but disabled"
// from "right-sizing was never configured", so MCOA cleanup can preserve the
// AddOnDeploymentConfig: the ADC must survive carrying the RS variables as explicit
// "disabled" values, because MCOA auto-enables right-sizing when the variables are
// absent — deleting the ADC would fail open.
//
// Note: the analytics controller's ensureRightSizingDefaults patches the RS fields
// into the CR spec whenever they are absent, so on a running hub this is effectively
// always true. Removing spec.capabilities entirely makes it transiently false (the
// ADC is undeployed with the rest of the MCOA resources), after which the defaulting
// re-enables right-sizing and the render path recreates the ADC.
func RightSizingConfigured(cr *obv1beta2.MultiClusterObservability) bool {
	return cr.Spec.Capabilities != nil && cr.Spec.Capabilities.Platform != nil
}

// MCOAPlatformMetricsEnabled checks if platform metrics collection is enabled in the MCO CR capabilities.
// When Enabled is explicitly set, that value is used directly. When it is nil (never configured),
// the controller defaults based on EnableMetrics as a migration signal:
// enableMetrics=true (legacy CR) → MCOA disabled; enableMetrics=false (new install) → MCOA enabled.
func MCOAPlatformMetricsEnabled(cr *obv1beta2.MultiClusterObservability) bool {
	if cr.Spec.Capabilities != nil && cr.Spec.Capabilities.Platform != nil &&
		cr.Spec.Capabilities.Platform.Metrics.Default.Enabled != nil {
		return *cr.Spec.Capabilities.Platform.Metrics.Default.Enabled
	}

	return cr.Spec.ObservabilityAddonSpec == nil || !cr.Spec.ObservabilityAddonSpec.EnableMetrics
}
