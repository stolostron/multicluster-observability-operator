// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rendering

import (
	"context"
	"fmt"

	imagev1client "github.com/openshift/client-go/image/clientset/versioned/typed/image/v1"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	obv1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	mcoconfig "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/rendering/templates"
	rendererutil "github.com/stolostron/multicluster-observability-operator/operators/pkg/rendering"
	templatesutil "github.com/stolostron/multicluster-observability-operator/operators/pkg/rendering/templates"
	"github.com/stolostron/multicluster-observability-operator/operators/pkg/util"
	v1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/discovery"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

var log = logf.Log.WithName("renderer")

// The right-sizing Telemetry rule. OpenShift Telemetry sends its two records, so their names are a contract
// with the CMO Telemetry allowlist: do not rename them.
const (
	RightSizingTelemetryRuleName  = "acm-rightsizing-telemetry-rules"
	rightSizingTelemetryGroupName = "telemetry.rules"
	rightSizingEnabledRecord      = "kind:acm_rightsizing_recommendation_enabled:max"
	rightSizingClustersRecord     = "kind:acm_rightsizing_recommendation_managed_clusters:max"

	// RightSizingEnabledTelemetryExpr reads the MCOA gauge that reports whether each right-sizing kind is on.
	// Both gauge expressions read only the MCO namespace, where MCO deploys MCOA, and only the 4 kinds, so a
	// same-named series from another namespace or an unknown kind cannot change what Telemetry sends.
	RightSizingEnabledTelemetryExpr = `max by (kind) (acm_rightsizing_recommendation_enabled{namespace="open-cluster-management-observability",kind=~"namespace|pod|virtualization|workload"})`
	// RightSizingClustersTelemetryExpr reads the MCOA gauge that counts, per kind, the managed clusters that
	// get the kind's recommendation rule.
	RightSizingClustersTelemetryExpr = `max by (kind) (acm_rightsizing_recommendation_managed_clusters{namespace="open-cluster-management-observability",kind=~"namespace|pod|virtualization|workload"})`
	// RightSizingZeroTelemetryExpr is a constant 0 per kind. Both records use it while MCOA is removed, so the
	// hub keeps reporting every kind as off.
	RightSizingZeroTelemetryExpr = `max by (kind) (label_replace(vector(0), "kind", "namespace", "", "") or label_replace(vector(0), "kind", "pod", "", "") or label_replace(vector(0), "kind", "virtualization", "", "") or label_replace(vector(0), "kind", "workload", "", ""))`
)

type RendererOptions struct {
	MCOAOptions MCOARendererOptions
}

type MCORenderer struct {
	kubeClient            client.Client
	imageClient           imagev1client.ImageV1Interface
	renderer              *rendererutil.Renderer
	cr                    *obv1beta2.MultiClusterObservability
	rendererOptions       *RendererOptions
	renderGrafanaFns      map[string]rendererutil.RenderFn
	renderAlertManagerFns map[string]rendererutil.RenderFn
	renderThanosFns       map[string]rendererutil.RenderFn
	renderProxyFns        map[string]rendererutil.RenderFn
	renderMCOAFns         map[string]rendererutil.RenderFn
}

// NewMCORenderer creates a new MCO renderer with all sub-renderers initialized.
func NewMCORenderer(multipleClusterMonitoring *obv1beta2.MultiClusterObservability, kubeClient client.Client, imageClient imagev1client.ImageV1Interface) *MCORenderer {
	mcoRenderer := &MCORenderer{
		renderer:    rendererutil.NewRenderer(),
		cr:          multipleClusterMonitoring,
		kubeClient:  kubeClient,
		imageClient: imageClient,
	}
	mcoRenderer.newGranfanaRenderer()
	mcoRenderer.newAlertManagerRenderer()
	mcoRenderer.newThanosRenderer()
	mcoRenderer.newProxyRenderer()
	mcoRenderer.newMCOARenderer()
	return mcoRenderer
}

// WithRendererOptions sets the renderer options and returns the renderer for chaining.
func (r *MCORenderer) WithRendererOptions(options *RendererOptions) *MCORenderer {
	r.rendererOptions = options
	return r
}

// Render loads and renders all MCO templates into unstructured Kubernetes resources.
func (r *MCORenderer) Render(ctx context.Context) ([]*unstructured.Unstructured, error) {
	// load and render generic templates
	genericTemplates, err := templates.GetOrLoadGenericTemplates(templatesutil.GetTemplateRenderer())
	if err != nil {
		return nil, err
	}
	namespace, labels := r.NamespaceAndLabels()
	resources, err := r.renderer.RenderTemplates(ctx, genericTemplates, namespace, labels)
	if err != nil {
		return nil, err
	}

	// load and render grafana templates
	grafanaTemplates, err := templates.GetOrLoadGrafanaTemplates(templatesutil.GetTemplateRenderer())
	if err != nil {
		return nil, err
	}
	grafanaResources, err := r.renderGrafanaTemplates(ctx, grafanaTemplates, namespace, labels)
	if err != nil {
		return nil, err
	}
	resources = append(resources, grafanaResources...)

	// load and render alertmanager templates
	alertTemplates, err := templates.GetOrLoadAlertManagerTemplates(templatesutil.GetTemplateRenderer())
	if err != nil {
		return nil, err
	}
	alertResources, err := r.renderAlertManagerTemplates(ctx, alertTemplates, namespace, labels)
	if err != nil {
		return nil, err
	}
	resources = append(resources, alertResources...)

	// load and render thanos templates
	thanosTemplates, err := templates.GetOrLoadThanosTemplates(templatesutil.GetTemplateRenderer())
	if err != nil {
		return nil, err
	}
	thanosResources, err := r.renderThanosTemplates(ctx, thanosTemplates, namespace, labels)
	if err != nil {
		return nil, err
	}
	resources = append(resources, thanosResources...)

	// load and render proxy templates
	proxyTemplates, err := templates.GetOrLoadProxyTemplates(templatesutil.GetTemplateRenderer())
	if err != nil {
		return nil, err
	}
	proxyResources, err := r.renderProxyTemplates(ctx, proxyTemplates, namespace, labels)
	if err != nil {
		return nil, err
	}
	resources = append(resources, proxyResources...)

	// load and render multicluster-observability-addon templates
	if MCOARequired(r.cr) {
		mcoaResources, err := r.MCOAResources(ctx, namespace, labels)
		if err != nil {
			return nil, err
		}
		resources = append(resources, mcoaResources...)
	}

	// Not part of MCOAResources(): the MCOA teardown deletes that list, and this rule must stay.
	telemetryRule, err := r.renderRightSizingTelemetryRule()
	if err != nil {
		return nil, err
	}
	resources = append(resources, telemetryRule)

	for idx := range resources {
		if resources[idx].GetKind() == "Deployment" {
			obj := util.GetK8sObj(resources[idx].GetKind())
			err := runtime.DefaultUnstructuredConverter.FromUnstructured(resources[idx].Object, obj)
			if err != nil {
				return nil, err
			}
			crLabelKey := mcoconfig.GetCrLabelKey()
			dep := obj.(*v1.Deployment)
			dep.Labels[crLabelKey] = r.cr.Name
			dep.Spec.Selector.MatchLabels[crLabelKey] = r.cr.Name
			dep.Spec.Template.Labels[crLabelKey] = r.cr.Name

			spec := &dep.Spec.Template.Spec
			spec.Containers[0].ImagePullPolicy = mcoconfig.GetImagePullPolicy(r.cr.Spec)
			spec.NodeSelector = r.cr.Spec.NodeSelector
			spec.Tolerations = r.cr.Spec.Tolerations
			spec.ImagePullSecrets = []corev1.LocalObjectReference{
				{Name: mcoconfig.GetImagePullSecret(r.cr.Spec)},
			}

			if resources[idx].GetName() == "observatorium-operator" {
				spec.Containers[0].Image = mcoconfig.DefaultImgRepository + "/" +
					mcoconfig.ObservatoriumOperatorImgName + ":" + mcoconfig.DefaultImgTagSuffix

				found, image := mcoconfig.ReplaceImage(r.cr.Annotations, spec.Containers[0].Image,
					mcoconfig.ObservatoriumOperatorImgKey)
				if found {
					spec.Containers[0].Image = image
				}
				dep.Name = mcoconfig.GetOperandName(mcoconfig.ObservatoriumOperator)
			}

			unstructuredObj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
			if err != nil {
				return nil, err
			}

			resources[idx].Object = unstructuredObj
		}
	}

	return resources, nil
}

// NamespaceAndLabels returns the default MCO namespace and CR labels.
func (r *MCORenderer) NamespaceAndLabels() (string, map[string]string) {
	namespace := mcoconfig.GetDefaultNamespace()
	labels := map[string]string{
		mcoconfig.GetCrLabelKey(): r.cr.Name,
	}
	return namespace, labels
}

// renderRightSizingTelemetryRule builds the PrometheusRule whose two records OpenShift Telemetry sends:
// whether each right-sizing kind is on, and how many managed clusters get the kind's rule. While MCOA is
// deployed, the records read the MCOA gauges. While MCOA is removed, both record a constant 0 per kind.
// The rule has no labels: app.kubernetes.io/part-of would switch the deployer to server-side apply, and
// MCOA ships hub rules that carry its app.kubernetes.io/component values to the managed clusters.
func (r *MCORenderer) renderRightSizingTelemetryRule() (*unstructured.Unstructured, error) {
	enabledExpr, clustersExpr := RightSizingZeroTelemetryExpr, RightSizingZeroTelemetryExpr
	if MCOARequired(r.cr) {
		enabledExpr, clustersExpr = RightSizingEnabledTelemetryExpr, RightSizingClustersTelemetryExpr
	}

	rule := &monitoringv1.PrometheusRule{
		TypeMeta: metav1.TypeMeta{
			APIVersion: monitoringv1.SchemeGroupVersion.String(),
			Kind:       monitoringv1.PrometheusRuleKind,
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      RightSizingTelemetryRuleName,
			Namespace: mcoconfig.GetDefaultNamespace(),
		},
		Spec: monitoringv1.PrometheusRuleSpec{
			Groups: []monitoringv1.RuleGroup{{
				Name: rightSizingTelemetryGroupName,
				Rules: []monitoringv1.Rule{
					{Record: rightSizingEnabledRecord, Expr: intstr.FromString(enabledExpr)},
					{Record: rightSizingClustersRecord, Expr: intstr.FromString(clustersExpr)},
				},
			}},
		},
	}
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(rule)
	if err != nil {
		return nil, fmt.Errorf("failed to convert PrometheusRule %s to unstructured: %w", RightSizingTelemetryRuleName, err)
	}

	return &unstructured.Unstructured{Object: obj}, nil
}

// MCOAResources renders the MCOA addon templates into unstructured resources.
func (r *MCORenderer) MCOAResources(ctx context.Context, namespace string, labels map[string]string) ([]*unstructured.Unstructured, error) {
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(templatesutil.GetTemplateRenderer())
	if err != nil {
		return nil, err
	}
	mcoaResources, err := r.renderMCOATemplates(ctx, mcoaTemplates, namespace, labels)
	if err != nil {
		return nil, err
	}

	return mcoaResources, nil
}

// MCOAGrafanaResourcesForRemoval renders the MCOA addon grafana templates into unstructured resources for removal.
func (r *MCORenderer) MCOAGrafanaResourcesForRemoval(ctx context.Context, namespace string, labels map[string]string) ([]*unstructured.Unstructured, error) {
	grafanaTemplates, err := templates.GetOrLoadGrafanaTemplates(templatesutil.GetTemplateRenderer())
	if err != nil {
		return nil, err
	}
	mcoaGrafanaResources, err := r.RenderGrafanaMCOATemplatesForRemoval(ctx, grafanaTemplates, namespace, labels)
	if err != nil {
		return nil, err
	}

	return mcoaGrafanaResources, nil
}

// HasImagestream checks if the cluster supports OpenShift ImageStream resources.
func (r *MCORenderer) HasImagestream() bool {
	dcl := discovery.NewDiscoveryClient(r.imageClient.RESTClient())

	apiList, err := dcl.ServerGroups()
	if err != nil {
		log.Error(err, "unable to get ServerGroups from imagestream detection")
		return false
	}

	apiGroups := apiList.Groups
	for i := range apiGroups {
		if apiGroups[i].Name == "image.openshift.io" {
			return true
		}
	}

	return false
}
