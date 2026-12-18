// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rendering

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	routev1 "github.com/openshift/api/route/v1"
	mcoshared "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/shared"
	mcov1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	mcoconfig "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/rendering/templates"
	mcoutil "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/util"
	templatesutil "github.com/stolostron/multicluster-observability-operator/operators/pkg/rendering/templates"
	"github.com/stolostron/multicluster-observability-operator/operators/pkg/util/tlstesting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	kustomizeres "sigs.k8s.io/kustomize/api/resource"
)

func TestRenderMCOADeployment(t *testing.T) {
	tlstesting.NewFakeTLSClientBuilder().Build(t)

	wd, err := os.Getwd()
	assert.NoError(t, err)
	templatesPath := filepath.Join(wd, "..", "..", "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)

	tmplRenderer := templatesutil.NewTemplateRenderer(templatesPath)
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(tmplRenderer)
	assert.NoError(t, err)

	var dp *kustomizeres.Resource
	for _, template := range mcoaTemplates {
		if template.GetKind() == "Deployment" {
			dp = template.DeepCopy()
			break
		}
	}

	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{
				"cr-key": "cr-value",
			},
			Name: "multicluster-observability",
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			ImagePullPolicy: corev1.PullIfNotPresent,
			AdvancedConfig: &mcov1beta2.AdvancedConfig{
				MultiClusterObservabilityAddon: &mcov1beta2.CommonSpec{
					Replicas: ptr.To[int32](1),
					Resources: &corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("100m"),
							corev1.ResourceMemory: resource.MustParse("256M"),
						},
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:              resource.MustParse("200m"),
							corev1.ResourceMemory:           resource.MustParse("512M"),
							corev1.ResourceEphemeralStorage: resource.MustParse("4Gi"),
						},
					},
				},
			},
		},
	}

	renderer := &MCORenderer{cr: mco}

	uobj, err := renderer.renderMCOADeployment(t.Context(), dp, "test", map[string]string{"key": "value"})
	assert.NoError(t, err)
	assert.NotNil(t, uobj)

	got := &appsv1.Deployment{}
	err = runtime.DefaultUnstructuredConverter.FromUnstructured(uobj.Object, got)
	assert.NoError(t, err)

	// Assert labels include the CR label key
	assert.Len(t, got.Labels, 4)
	assert.Contains(t, got.Labels, mcoconfig.GetCrLabelKey())
	assert.Len(t, got.Spec.Selector.MatchLabels, 2)
	assert.Contains(t, got.Spec.Selector.MatchLabels, mcoconfig.GetCrLabelKey())
	assert.Len(t, got.Spec.Template.ObjectMeta.Labels, 2)
	assert.Contains(t, got.Spec.Template.ObjectMeta.Labels, mcoconfig.GetCrLabelKey())

	// Assert pod spec values
	assert.Equal(t, mco.Spec.AdvancedConfig.MultiClusterObservabilityAddon.Replicas, got.Spec.Replicas)

	var managerContainer, kubeRbacProxyContainer *corev1.Container
	for i := range got.Spec.Template.Spec.Containers {
		switch got.Spec.Template.Spec.Containers[i].Name {
		case "manager":
			managerContainer = &got.Spec.Template.Spec.Containers[i]
		case "kube-rbac-proxy":
			kubeRbacProxyContainer = &got.Spec.Template.Spec.Containers[i]
		}
	}
	require.NotNil(t, managerContainer, "manager container should be present")
	assert.Contains(t, managerContainer.Image, mcoconfig.MultiClusterObservabilityAddonImgRepo)
	assert.Contains(t, managerContainer.Image, mcoconfig.MultiClusterObservabilityAddonImgName)
	assert.Contains(t, managerContainer.Image, mcoconfig.MultiClusterObservabilityAddonImgTagSuffix)
	assert.Equal(t, corev1.PullIfNotPresent, managerContainer.ImagePullPolicy)
	assert.Equal(t, *mco.Spec.AdvancedConfig.MultiClusterObservabilityAddon.Resources, managerContainer.Resources)
	assert.True(t, *managerContainer.SecurityContext.RunAsNonRoot)
	assert.Contains(t, managerContainer.Args, "--metrics-bind-address=127.0.0.1:8080")
	assert.NotContains(t, managerContainer.Args, "--metrics-cert-dir")
	assert.Empty(t, managerContainer.Ports)

	require.NotNil(t, kubeRbacProxyContainer, "kube-rbac-proxy container should be present")
	assert.Equal(t, corev1.PullIfNotPresent, kubeRbacProxyContainer.ImagePullPolicy)
	assert.Contains(t, kubeRbacProxyContainer.Args, "--secure-listen-address=0.0.0.0:8444")
	assert.Contains(t, kubeRbacProxyContainer.Args, "--upstream=http://127.0.0.1:8080")
	assert.Contains(t, kubeRbacProxyContainer.Args, "--tls-cert-file=/etc/tls/private/tls.crt")
	assert.Contains(t, kubeRbacProxyContainer.Args, "--tls-private-key-file=/etc/tls/private/tls.key")
	assert.Contains(t, kubeRbacProxyContainer.Args, "--logtostderr=true")
	assert.Contains(t, kubeRbacProxyContainer.Args, "--allow-paths=/metrics")
	assertHasTLSArgs(t, kubeRbacProxyContainer.Args, "kube-rbac-proxy")
	assertHasTLSCurvePreferences(t, kubeRbacProxyContainer.Args, "kube-rbac-proxy")
	assert.Contains(t, kubeRbacProxyContainer.Ports, corev1.ContainerPort{
		Name:          "https-metrics",
		ContainerPort: 8444,
		Protocol:      corev1.ProtocolTCP,
	})
	assert.Contains(t, kubeRbacProxyContainer.VolumeMounts, corev1.VolumeMount{
		Name:      "sa-token",
		MountPath: "/var/run/secrets/kubernetes.io/serviceaccount",
		ReadOnly:  true,
	})
	assert.Contains(t, kubeRbacProxyContainer.VolumeMounts, corev1.VolumeMount{
		Name:      "metrics-certs",
		MountPath: "/etc/tls/private",
		ReadOnly:  true,
	})

	var foundMetricsVolume bool
	for _, vol := range got.Spec.Template.Spec.Volumes {
		if vol.Name == "metrics-certs" {
			foundMetricsVolume = true
			require.NotNil(t, vol.Secret)
			assert.Equal(t, "multicluster-observability-addon-manager-metrics-certs", vol.Secret.SecretName)
		}
	}
	assert.True(t, foundMetricsVolume, "metrics-certs volume should be present in pod spec")

	// Test with AddonManager resources and logVerbosity overrides
	mco.Spec.Capabilities = &mcov1beta2.CapabilitiesSpec{
		AddonManager: &mcov1beta2.AddonManagerSpec{
			LogVerbosity: ptr.To[int32](5),
			Resources: &corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("300m"),
					corev1.ResourceMemory: resource.MustParse("1Gi"),
				},
			},
		},
	}
	uobj, err = renderer.renderMCOADeployment(t.Context(), dp, "test", map[string]string{"key": "value"})
	assert.NoError(t, err)
	err = runtime.DefaultUnstructuredConverter.FromUnstructured(uobj.Object, got)
	assert.NoError(t, err)
	managerContainer = nil
	for i := range got.Spec.Template.Spec.Containers {
		if got.Spec.Template.Spec.Containers[i].Name == "manager" {
			managerContainer = &got.Spec.Template.Spec.Containers[i]
			break
		}
	}
	require.NotNil(t, managerContainer)
	assert.Equal(t, *mco.Spec.Capabilities.AddonManager.Resources, managerContainer.Resources)
	assert.Contains(t, managerContainer.Args, "--log-verbosity=5")
	assert.Contains(t, managerContainer.Args, "controller")
	assert.Contains(t, managerContainer.Args, "--metrics-bind-address=127.0.0.1:8080")

	// Test kube-rbac-proxy image replacement via annotation
	mco.SetAnnotations(map[string]string{
		"mco-kube_rbac_proxy-image": "quay.io/custom/kube-rbac-proxy:custom",
	})
	uobj, err = renderer.renderMCOADeployment(t.Context(), dp, "test", map[string]string{"key": "value"})
	assert.NoError(t, err)
	err = runtime.DefaultUnstructuredConverter.FromUnstructured(uobj.Object, got)
	assert.NoError(t, err)
	kubeRbacProxyContainer = nil
	for i := range got.Spec.Template.Spec.Containers {
		if got.Spec.Template.Spec.Containers[i].Name == "kube-rbac-proxy" {
			kubeRbacProxyContainer = &got.Spec.Template.Spec.Containers[i]
			break
		}
	}
	require.NotNil(t, kubeRbacProxyContainer)
	assert.Equal(t, "quay.io/custom/kube-rbac-proxy:custom", kubeRbacProxyContainer.Image)
}

func TestRenderAddonDeploymentConfig_ThanosOperator(t *testing.T) {
	templatesPath := filepath.Join("..", "..", "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)
	tmplRenderer := templatesutil.NewTemplateRenderer(templatesPath)
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(tmplRenderer)
	require.NoError(t, err)

	var aodc *kustomizeres.Resource
	for _, template := range mcoaTemplates {
		if template.GetKind() == "AddOnDeploymentConfig" {
			aodc = template
		}
	}
	require.NotNil(t, aodc)

	for _, tc := range []struct {
		name        string
		annotation  string
		wantEnabled bool
	}{
		{name: "absent"},
		{name: "false", annotation: "false"},
		{name: "true", annotation: "true", wantEnabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mco := &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{EnableMetrics: true},
				},
			}
			if tc.annotation != "" {
				mco.Annotations = map[string]string{mcoconfig.AnnotationMCOThanosOperator: tc.annotation}
			}
			renderer := &MCORenderer{cr: mco}
			assert.Equal(t, tc.wantEnabled, MCOAEnabled(mco))

			aodcObj, err := renderer.renderAddonDeploymentConfig(t.Context(), aodc.DeepCopy(), "test", nil)
			require.NoError(t, err)
			gotAODC := &addonv1beta1.AddOnDeploymentConfig{}
			require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(aodcObj.Object, gotAODC))

			if tc.wantEnabled {
				assert.Equal(t, "true", gotAODC.Annotations[mcoconfig.AnnotationMCOAThanosOperator])
			} else {
				assert.NotContains(t, gotAODC.Annotations, mcoconfig.AnnotationMCOAThanosOperator)
			}
		})
	}
}

func TestRenderAddonDeploymentConfig(t *testing.T) {
	wd, err := os.Getwd()
	assert.NoError(t, err)
	templatesPath := filepath.Join(wd, "..", "..", "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)

	tmplRenderer := templatesutil.NewTemplateRenderer(templatesPath)
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(tmplRenderer)
	assert.NoError(t, err)

	var aodc *kustomizeres.Resource
	for _, template := range mcoaTemplates {
		if template.GetKind() == "AddOnDeploymentConfig" {
			aodc = template.DeepCopy()
			break
		}
	}

	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{
				"cr-key": "cr-value",
			},
			Name: "multicluster-observability",
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			InstanceSize: "small",
			Capabilities: &mcov1beta2.CapabilitiesSpec{
				Platform: &mcov1beta2.PlatformCapabilitiesSpec{
					Logs: mcov1beta2.PlatformLogsSpec{
						Collection: mcov1beta2.PlatformLogsCollectionSpec{
							Enabled: true,
						},
					},
					Metrics: mcov1beta2.PlatformMetricsSpec{
						Default: mcov1beta2.PlatformMetricsDefaultSpec{
							Enabled: ptr.To(true),
						},
						UI: mcov1beta2.UIConfig{
							Enabled: true,
						},
					},
					Analytics: mcov1beta2.PlatformAnalyticsSpec{
						IncidentDetection: mcov1beta2.PlatformIncidentDetectionSpec{
							Enabled: true,
						},
						WorkloadRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{
							Enabled: true,
						},
						PodRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{
							Enabled: true,
						},
					},
				},
				UserWorkloads: &mcov1beta2.UserWorkloadCapabilitiesSpec{
					Logs: mcov1beta2.UserWorkloadLogsSpec{
						Collection: mcov1beta2.UserWorkloadLogsCollectionSpec{
							ClusterLogForwarder: mcov1beta2.ClusterLogForwarderSpec{
								Enabled: true,
							},
						},
					},
					Metrics: mcov1beta2.UserWorkloadMetricsSpec{
						Default: mcov1beta2.UserWorkloadMetricsDefaultSpec{
							Enabled: true,
						},
					},
					Traces: mcov1beta2.UserWorkloadTracesSpec{
						Collection: mcov1beta2.OpenTelemetryCollectionSpec{
							Collector: mcov1beta2.OpenTelemetryCollectorSpec{
								Enabled: true,
							},
							Instrumentation: mcov1beta2.InstrumentationSpec{
								Enabled: true,
							},
						},
					},
				},
			},
		},
	}

	renderer := &MCORenderer{cr: mco, rendererOptions: &RendererOptions{
		MCOAOptions: MCOARendererOptions{
			MetricsHubHostname: "observability-hub",
		},
	}}

	uobj, err := renderer.renderAddonDeploymentConfig(t.Context(), aodc, "test", map[string]string{"key": "value"})
	assert.NoError(t, err)
	assert.NotNil(t, uobj)

	got := &addonv1beta1.AddOnDeploymentConfig{}
	err = runtime.DefaultUnstructuredConverter.FromUnstructured(uobj.Object, got)
	assert.NoError(t, err)

	clfV1 := mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.ClusterLogForwarderCRDName)
	otelV1beta1 := mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.OpenTelemetryCollectorCRDName)
	instrV1alpha1 := mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.InstrumentationCRDName)
	promV1alpha1 := mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.PrometheusAgentCRDName)

	assert.Len(t, got.Spec.CustomizedVariables, 17)
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: nameMetricsStorageInstanceSize, Value: "small"})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: nameUserWorkloadLogsCollection, Value: clfV1})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: namePlatformIncidentDetection, Value: uipluginsCRDFQDN})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: namePlatformLogsCollection, Value: clfV1})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: nameUserWorkloadTracesCollection, Value: otelV1beta1})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: nameUserWorkloadInstrumentation, Value: instrV1alpha1})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: namePlatformMetricsCollection, Value: promV1alpha1})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: namePlatformMetricsAlerts, Value: "disabled"})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: nameUserWorkloadMetricsCollection, Value: promV1alpha1})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: nameUserWorkloadMetricsAlerts, Value: "disabled"})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: nameMetricsHubHostname, Value: "observability-hub"})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: namePLatformMetricsUI, Value: uipluginsCRDFQDN})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: mcoutil.ADCKeyRightSizingDelegated, Value: "true"})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: mcoutil.ADCKeyPlatformNamespaceRightSizing, Value: "disabled"})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: mcoutil.ADCKeyPlatformVirtualizationRightSizing, Value: "disabled"})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: mcoutil.ADCKeyPlatformWorkloadRightSizing, Value: "enabled"})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: mcoutil.ADCKeyPlatformPodRightSizing, Value: "enabled"})

	for _, workload := range []bool{false, true} {
		for _, pod := range []bool{false, true} {
			mco.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled = workload
			mco.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled = pod
			uobj, err = renderer.renderAddonDeploymentConfig(t.Context(), aodc, "test", map[string]string{"key": "value"})
			assert.NoError(t, err)
			got = &addonv1beta1.AddOnDeploymentConfig{}
			assert.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(uobj.Object, got))
			for key, enabled := range map[string]bool{mcoutil.ADCKeyPlatformWorkloadRightSizing: workload, mcoutil.ADCKeyPlatformPodRightSizing: pod} {
				value := "disabled"
				if enabled {
					value = "enabled"
				}
				assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: key, Value: value})
			}
			assert.Equal(t, workload || pod, RightSizingEnabled(mco))
		}
	}
}

func TestRenderAddonDeploymentConfig_AlertsEnabled(t *testing.T) {
	wd, err := os.Getwd()
	assert.NoError(t, err)
	templatesPath := filepath.Join(wd, "..", "..", "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)

	tmplRenderer := templatesutil.NewTemplateRenderer(templatesPath)
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(tmplRenderer)
	assert.NoError(t, err)

	var aodc *kustomizeres.Resource
	for _, template := range mcoaTemplates {
		if template.GetKind() == "AddOnDeploymentConfig" {
			aodc = template.DeepCopy()
			break
		}
	}

	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{
			Name: "multicluster-observability",
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			Capabilities: &mcov1beta2.CapabilitiesSpec{
				Platform: &mcov1beta2.PlatformCapabilitiesSpec{
					Metrics: mcov1beta2.PlatformMetricsSpec{
						Default: mcov1beta2.PlatformMetricsDefaultSpec{
							Enabled: ptr.To(true),
						},
						Alerts: mcov1beta2.MetricsAlertsSpec{
							Enabled: true,
						},
					},
				},
				UserWorkloads: &mcov1beta2.UserWorkloadCapabilitiesSpec{
					Metrics: mcov1beta2.UserWorkloadMetricsSpec{
						Default: mcov1beta2.UserWorkloadMetricsDefaultSpec{
							Enabled: true,
						},
						Alerts: mcov1beta2.MetricsAlertsSpec{
							Enabled: true,
						},
					},
				},
			},
		},
	}

	renderer := &MCORenderer{cr: mco, rendererOptions: &RendererOptions{
		MCOAOptions: MCOARendererOptions{
			MetricsHubHostname: "observability-hub",
		},
	}}

	uobj, err := renderer.renderAddonDeploymentConfig(t.Context(), aodc, "test", map[string]string{"key": "value"})
	assert.NoError(t, err)
	assert.NotNil(t, uobj)

	got := &addonv1beta1.AddOnDeploymentConfig{}
	err = runtime.DefaultUnstructuredConverter.FromUnstructured(uobj.Object, got)
	assert.NoError(t, err)

	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: namePlatformMetricsAlerts, Value: "enabled"})
	assert.Contains(t, got.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: nameUserWorkloadMetricsAlerts, Value: "enabled"})
}

// assertHasTLSCurvePreferences verifies the numeric curve-preferences flag is set to a
// non-empty value, which is what kube-rbac-proxy expects.
func assertHasTLSCurvePreferences(t *testing.T, args []string, containerName string) {
	t.Helper()

	for _, arg := range args {
		if strings.HasPrefix(arg, "--tls-curve-preferences=") {
			assert.NotEqual(t, "--tls-curve-preferences=", arg,
				"%s: --tls-curve-preferences must have a value", containerName)
			return
		}
	}
	assert.Failf(t, "missing --tls-curve-preferences arg", "%s: missing --tls-curve-preferences arg", containerName)

func TestRenderAddonDeploymentConfig_ManagedLogging(t *testing.T) {
	templatesPath := filepath.Join("..", "..", "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)
	tmplRenderer := templatesutil.NewTemplateRenderer(templatesPath)
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(tmplRenderer)
	require.NoError(t, err)

	var aodc *kustomizeres.Resource
	for _, template := range mcoaTemplates {
		if template.GetKind() == "AddOnDeploymentConfig" {
			aodc = template
			break
		}
	}
	require.NotNil(t, aodc)

	for _, tc := range []struct {
		name               string
		annotation         string
		platformLogs       bool
		wantManagedDefault bool
		wantUserDefinedCLF bool
	}{
		{name: "existing user defined CLF", platformLogs: true, wantUserDefinedCLF: true},
		{name: "false annotation keeps user defined CLF", annotation: "false", platformLogs: true, wantUserDefinedCLF: true},
		{name: "managed logging replaces user defined CLF", annotation: "true", platformLogs: true, wantManagedDefault: true},
		{name: "managed logging without CLF spec", annotation: "true", wantManagedDefault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mco := &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					mcoconfig.AnnotationMCOManagedLogging: tc.annotation,
				}},
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{EnableMetrics: true},
					Capabilities: &mcov1beta2.CapabilitiesSpec{Platform: &mcov1beta2.PlatformCapabilitiesSpec{
						Logs: mcov1beta2.PlatformLogsSpec{Collection: mcov1beta2.PlatformLogsCollectionSpec{
							Enabled: tc.platformLogs,
						}},
					}},
				},
			}
			renderer := &MCORenderer{cr: mco}
			uobj, err := renderer.renderAddonDeploymentConfig(t.Context(), aodc.DeepCopy(), "test", nil)
			require.NoError(t, err)
			got := &addonv1beta1.AddOnDeploymentConfig{}
			require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(uobj.Object, got))

			managedDefault := addonv1beta1.CustomizedVariable{Name: namePlatformLogsDefault, Value: "true"}
			loggingChannel := addonv1beta1.CustomizedVariable{Name: nameOpenShiftLoggingChannel, Value: "stable-6.7"}
			userDefinedCLF := addonv1beta1.CustomizedVariable{
				Name:  namePlatformLogsCollection,
				Value: mcoconfig.GetMCOASupportedCRDFQDN(mcoconfig.ClusterLogForwarderCRDName),
			}
			if tc.wantManagedDefault {
				assert.Contains(t, got.Spec.CustomizedVariables, managedDefault)
				assert.Contains(t, got.Spec.CustomizedVariables, loggingChannel)
			} else {
				assert.NotContains(t, got.Spec.CustomizedVariables, managedDefault)
				assert.NotContains(t, got.Spec.CustomizedVariables, loggingChannel)
			}
			if tc.wantUserDefinedCLF {
				assert.Contains(t, got.Spec.CustomizedVariables, userDefinedCLF)
			} else {
				assert.NotContains(t, got.Spec.CustomizedVariables, userDefinedCLF)
			}
		})
	}
}

func TestMCOAEnabled(t *testing.T) {
	tests := []struct {
		name     string
		cr       *mcov1beta2.MultiClusterObservability
		expected bool
	}{
		{
			name: "Legacy CR: capabilities nil, enableMetrics true → disabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
					Capabilities: nil,
				},
			},
			expected: false,
		},
		{
			name: "New install: capabilities nil, enableMetrics false → enabled via defaulting",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: false,
					},
					Capabilities: nil,
				},
			},
			expected: true,
		},
		{
			name: "Managed logging annotation enables MCOA without capabilities",
			cr: &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					mcoconfig.AnnotationMCOManagedLogging: "true",
				}},
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{EnableMetrics: true},
				},
			},
			expected: true,
		},
		{
			name: "Platform logs collection enabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{
							Logs: mcov1beta2.PlatformLogsSpec{
								Collection: mcov1beta2.PlatformLogsCollectionSpec{
									Enabled: true,
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "User workloads logs collection enabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						UserWorkloads: &mcov1beta2.UserWorkloadCapabilitiesSpec{
							Logs: mcov1beta2.UserWorkloadLogsSpec{
								Collection: mcov1beta2.UserWorkloadLogsCollectionSpec{
									ClusterLogForwarder: mcov1beta2.ClusterLogForwarderSpec{
										Enabled: true,
									},
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "Platform metrics collection enabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{
							Metrics: mcov1beta2.PlatformMetricsSpec{
								Default: mcov1beta2.PlatformMetricsDefaultSpec{
									Enabled: ptr.To(true),
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "User workloads metrics collection enabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						UserWorkloads: &mcov1beta2.UserWorkloadCapabilitiesSpec{
							Metrics: mcov1beta2.UserWorkloadMetricsSpec{
								Default: mcov1beta2.UserWorkloadMetricsDefaultSpec{
									Enabled: true,
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "User workloads traces collection enabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						UserWorkloads: &mcov1beta2.UserWorkloadCapabilitiesSpec{
							Traces: mcov1beta2.UserWorkloadTracesSpec{
								Collection: mcov1beta2.OpenTelemetryCollectionSpec{
									Collector: mcov1beta2.OpenTelemetryCollectorSpec{
										Enabled: true,
									},
									Instrumentation: mcov1beta2.InstrumentationSpec{
										Enabled: true,
									},
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "All capabilities disabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{
							Logs: mcov1beta2.PlatformLogsSpec{
								Collection: mcov1beta2.PlatformLogsCollectionSpec{
									Enabled: false,
								},
							},
							Metrics: mcov1beta2.PlatformMetricsSpec{
								Default: mcov1beta2.PlatformMetricsDefaultSpec{
									Enabled: ptr.To(false),
								},
							},
						},
						UserWorkloads: &mcov1beta2.UserWorkloadCapabilitiesSpec{
							Logs: mcov1beta2.UserWorkloadLogsSpec{
								Collection: mcov1beta2.UserWorkloadLogsCollectionSpec{
									ClusterLogForwarder: mcov1beta2.ClusterLogForwarderSpec{
										Enabled: false,
									},
								},
							},
							Metrics: mcov1beta2.UserWorkloadMetricsSpec{
								Default: mcov1beta2.UserWorkloadMetricsDefaultSpec{
									Enabled: false,
								},
							},
							Traces: mcov1beta2.UserWorkloadTracesSpec{
								Collection: mcov1beta2.OpenTelemetryCollectionSpec{
									Collector: mcov1beta2.OpenTelemetryCollectorSpec{
										Enabled: false,
									},
									Instrumentation: mcov1beta2.InstrumentationSpec{
										Enabled: false,
									},
								},
							},
						},
					},
				},
			},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := MCOAEnabled(tt.cr)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestRenderMCOATemplates(t *testing.T) {
	tlstesting.NewFakeTLSClientBuilder().Build(t)

	wd, err := os.Getwd()
	assert.NoError(t, err)
	templatesPath := filepath.Join(wd, "..", "..", "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)

	tmplRenderer := templatesutil.NewTemplateRenderer(templatesPath)
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(tmplRenderer)
	assert.NoError(t, err)

	tests := []struct {
		name                          string
		capabilitiesEnabled           bool
		renderOptionDisableCMAORender bool
		expectClusterManagementAddOn  bool
	}{
		{
			name:                         "Capabilites disabled, ClusterManagementAddOn should be rendered to allow deletion",
			capabilitiesEnabled:          false,
			expectClusterManagementAddOn: true,
		},
		{
			name:                          "Capabilities enabled, ClusterManagementAddOn should be rendered by default",
			capabilitiesEnabled:           true,
			renderOptionDisableCMAORender: false,
			expectClusterManagementAddOn:  true,
		},
		{
			name:                          "Capabilities enabled, disableCMAORender ClusterManagementAddOn should not be rendered",
			capabilitiesEnabled:           true,
			renderOptionDisableCMAORender: true,
			expectClusterManagementAddOn:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mco := &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"cr-key": "cr-value",
					},
					Name: "multicluster-observability",
				},
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{
							Logs: mcov1beta2.PlatformLogsSpec{
								Collection: mcov1beta2.PlatformLogsCollectionSpec{
									Enabled: tt.capabilitiesEnabled,
								},
							},
						},
					},
				},
			}
			renderer := &MCORenderer{cr: mco}
			renderer.rendererOptions = &RendererOptions{
				MCOAOptions: MCOARendererOptions{
					DisableCMAORender: tt.renderOptionDisableCMAORender,
				},
			}

			uobjs, err := renderer.renderMCOATemplates(t.Context(), mcoaTemplates, "test", map[string]string{"key": "value"})
			assert.NoError(t, err)
			assert.NotNil(t, uobjs)

			foundClusterManagementAddOn := false
			for _, uobj := range uobjs {
				if uobj.GetKind() == "ClusterManagementAddOn" {
					foundClusterManagementAddOn = true
					break
				}
			}

			if tt.expectClusterManagementAddOn {
				assert.True(t, foundClusterManagementAddOn, "Expected ClusterManagementAddOn to be rendered")
			} else {
				assert.False(t, foundClusterManagementAddOn, "Expected ClusterManagementAddOn to not be rendered")
			}
		})
	}
}

// TestRenderClusterManagementAddOn verifies that the Grafana launch-link annotation
// is set only when platform metrics are enabled via MCOA capabilities.
func TestRenderClusterManagementAddOn(t *testing.T) {
	wd, err := os.Getwd()
	assert.NoError(t, err)
	templatesPath := filepath.Join(wd, "..", "..", "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)

	tmplRenderer := templatesutil.NewTemplateRenderer(templatesPath)
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(tmplRenderer)
	assert.NoError(t, err)

	var cmaTemplate *kustomizeres.Resource
	for _, template := range mcoaTemplates {
		if template.GetKind() == "ClusterManagementAddOn" {
			cmaTemplate = template.DeepCopy()
			break
		}
	}
	assert.NotNil(t, cmaTemplate, "ClusterManagementAddOn template not found")

	grafanaRoute := &routev1.Route{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mcoconfig.GrafanaRouteName,
			Namespace: mcoconfig.GetDefaultNamespace(),
		},
		Spec: routev1.RouteSpec{
			Host: "grafana.apps.test-cluster.example.com",
		},
	}

	s := runtime.NewScheme()
	assert.NoError(t, routev1.AddToScheme(s))

	tests := []struct {
		name           string
		metricsEnabled bool
		expectLink     bool
	}{
		{
			name:           "Platform metrics enabled - should have Grafana link",
			metricsEnabled: true,
			expectLink:     true,
		},
		{
			name:           "Platform metrics disabled - should not have Grafana link",
			metricsEnabled: false,
			expectLink:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mco := &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{
					Name: "multicluster-observability",
				},
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
				},
			}
			if tt.metricsEnabled {
				mco.Spec.Capabilities = &mcov1beta2.CapabilitiesSpec{
					Platform: &mcov1beta2.PlatformCapabilitiesSpec{
						Metrics: mcov1beta2.PlatformMetricsSpec{
							Default: mcov1beta2.PlatformMetricsDefaultSpec{
								Enabled: ptr.To(true),
							},
						},
					},
				}
			}

			fakeClient := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(grafanaRoute).Build()
			renderer := &MCORenderer{cr: mco, kubeClient: fakeClient}

			uobj, err := renderer.renderClusterManagementAddOn(t.Context(), cmaTemplate.DeepCopy(), "test", map[string]string{"key": "value"})
			assert.NoError(t, err)
			assert.NotNil(t, uobj)

			annotations := uobj.GetAnnotations()
			if tt.expectLink {
				assert.Contains(t, annotations, "console.open-cluster-management.io/launch-link")
				assert.Equal(t, "Grafana", annotations["console.open-cluster-management.io/launch-link-text"])
				assert.Contains(t, annotations["console.open-cluster-management.io/launch-link"], "grafana.apps.test-cluster.example.com")
				assert.Contains(t, annotations["console.open-cluster-management.io/launch-link"], grafanaMCOAHomeDashboardID)
			} else {
				assert.NotContains(t, annotations, "console.open-cluster-management.io/launch-link")
				assert.NotContains(t, annotations, "console.open-cluster-management.io/launch-link-text")
			}

			// Labels should always be set regardless of metrics
			assert.Contains(t, uobj.GetLabels(), "key")
		})
	}
}

// TestRenderClusterManagementAddOnLegacyNilCapabilities verifies that a legacy CR
// (enableMetrics=true, capabilities nil) does not attempt a Grafana route lookup
// and produces no launch-link annotation.
func TestRenderClusterManagementAddOnLegacyNilCapabilities(t *testing.T) {
	wd, err := os.Getwd()
	assert.NoError(t, err)
	templatesPath := filepath.Join(wd, "..", "..", "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)

	tmplRenderer := templatesutil.NewTemplateRenderer(templatesPath)
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(tmplRenderer)
	assert.NoError(t, err)

	var cmaTemplate *kustomizeres.Resource
	for _, template := range mcoaTemplates {
		if template.GetKind() == "ClusterManagementAddOn" {
			cmaTemplate = template.DeepCopy()
			break
		}
	}

	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{Name: "multicluster-observability"},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
			},
		},
	}

	// kubeClient intentionally nil: with legacy CR (enableMetrics=true), no route fetch should occur
	renderer := &MCORenderer{cr: mco}
	uobj, err := renderer.renderClusterManagementAddOn(t.Context(), cmaTemplate.DeepCopy(), "test", map[string]string{"key": "value"})
	assert.NoError(t, err)
	assert.NotNil(t, uobj)
	assert.NotContains(t, uobj.GetAnnotations(), "console.open-cluster-management.io/launch-link")
}

func TestRightSizingConfigured(t *testing.T) {
	crWithRSEnabled := &mcov1beta2.MultiClusterObservability{
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			Capabilities: &mcov1beta2.CapabilitiesSpec{
				Platform: &mcov1beta2.PlatformCapabilitiesSpec{},
			},
		},
	}
	crWithRSEnabled.Spec.Capabilities.Platform.Analytics.NamespaceRightSizingRecommendation.Enabled = true

	tests := []struct {
		name     string
		cr       *mcov1beta2.MultiClusterObservability
		expected bool
	}{
		{
			name:     "capabilities not set",
			cr:       &mcov1beta2.MultiClusterObservability{},
			expected: false,
		},
		{
			name: "capabilities set without platform",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{},
				},
			},
			expected: false,
		},
		{
			name: "platform set with all features disabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{},
					},
				},
			},
			expected: true,
		},
		{
			name:     "platform set with namespace right-sizing enabled",
			cr:       crWithRSEnabled,
			expected: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, RightSizingConfigured(tt.cr))
		})
	}
}

func TestRenderMCOAMetricsServiceAndServiceMonitor(t *testing.T) {
	tlstesting.NewFakeTLSClientBuilder().Build(t)

	wd, err := os.Getwd()
	require.NoError(t, err)
	templatesPath := filepath.Join(wd, "..", "..", "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)

	tmplRenderer := templatesutil.NewTemplateRenderer(templatesPath)
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(tmplRenderer)
	require.NoError(t, err)

	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{
				"cr-key": "cr-value",
			},
			Name: "multicluster-observability",
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
			},
		},
	}
	renderer := NewMCORenderer(mco, nil, nil).WithRendererOptions(&RendererOptions{})
	targetNamespace := "test-observability"
	labels := map[string]string{"app": "test"}

	uobjs, err := renderer.renderMCOATemplates(t.Context(), mcoaTemplates, targetNamespace, labels)
	require.NoError(t, err)
	require.NotEmpty(t, uobjs)

	var serviceObj, serviceMonitorObj *unstructured.Unstructured
	for _, uobj := range uobjs {
		if uobj.GetKind() == "Service" && uobj.GetName() == "multicluster-observability-addon-manager-metrics" {
			serviceObj = uobj
		}
		if uobj.GetKind() == "ServiceMonitor" && uobj.GetName() == "multicluster-observability-addon-manager" {
			serviceMonitorObj = uobj
		}
	}

	require.NotNil(t, serviceObj, "Service multicluster-observability-addon-manager-metrics should be rendered")
	assert.Equal(t, targetNamespace, serviceObj.GetNamespace())
	assert.Equal(t, "multicluster-observability-addon-manager-metrics-certs",
		serviceObj.GetAnnotations()["service.beta.openshift.io/serving-cert-secret-name"])

	spec, ok := serviceObj.Object["spec"].(map[string]any)
	require.True(t, ok)
	ports, ok := spec["ports"].([]any)
	require.True(t, ok)
	require.Len(t, ports, 1)
	portMap, ok := ports[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "https-metrics", portMap["name"])
	assert.Equal(t, 8444, portMap["port"])
	assert.Equal(t, "https-metrics", portMap["targetPort"])

	require.NotNil(t, serviceMonitorObj, "ServiceMonitor multicluster-observability-addon-manager should be rendered")
	assert.Equal(t, targetNamespace, serviceMonitorObj.GetNamespace())

	smSpec, ok := serviceMonitorObj.Object["spec"].(map[string]any)
	require.True(t, ok)
	endpoints, ok := smSpec["endpoints"].([]any)
	require.True(t, ok)
	require.Len(t, endpoints, 1)

	endpoint, ok := endpoints[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "https-metrics", endpoint["port"])
	assert.Equal(t, "https", endpoint["scheme"])
	assert.Equal(t, "/metrics", endpoint["path"])
	assert.Equal(t, "30s", endpoint["interval"])
	assert.Equal(t, "10s", endpoint["scrapeTimeout"])
	assert.Equal(t, "/var/run/secrets/kubernetes.io/serviceaccount/token", endpoint["bearerTokenFile"])

	tlsConfig, ok := endpoint["tlsConfig"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "/etc/prometheus/configmaps/serving-certs-ca-bundle/service-ca.crt", tlsConfig["caFile"])
	assert.Equal(t, "multicluster-observability-addon-manager-metrics.open-cluster-management-observability.svc", tlsConfig["serverName"])
}

// TestRenderMCOAPrometheusRule verifies that the MCOA PrometheusRule alerting resource
// is rendered, has the target namespace injected, and includes the expected SRE alert rules.
func TestRenderMCOAPrometheusRule(t *testing.T) {
	tlstesting.NewFakeTLSClientBuilder().Build(t)

	wd, err := os.Getwd()
	require.NoError(t, err)
	templatesPath := filepath.Join(wd, "..", "..", "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)

	tmplRenderer := templatesutil.NewTemplateRenderer(templatesPath)
	mcoaTemplates, err := templates.GetOrLoadMCOATemplates(tmplRenderer)
	require.NoError(t, err)

	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{
				"cr-key": "cr-value",
			},
			Name: "multicluster-observability",
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
			},
		},
	}
	renderer := NewMCORenderer(mco, nil, nil).WithRendererOptions(&RendererOptions{})
	targetNamespace := "test-observability"
	labels := map[string]string{"app": "test"}

	uobjs, err := renderer.renderMCOATemplates(t.Context(), mcoaTemplates, targetNamespace, labels)
	require.NoError(t, err)
	require.NotEmpty(t, uobjs)

	var promRuleObj *unstructured.Unstructured
	for _, uobj := range uobjs {
		if uobj.GetKind() == "PrometheusRule" && uobj.GetName() == "multicluster-observability-addon-alert-rules" {
			promRuleObj = uobj
			break
		}
	}

	require.NotNil(t, promRuleObj, "PrometheusRule multicluster-observability-addon-alert-rules should be rendered")
	assert.Equal(t, targetNamespace, promRuleObj.GetNamespace())
	assert.Equal(t, "multicluster-observability-addon", promRuleObj.GetLabels()["app.kubernetes.io/part-of"])

	spec, ok := promRuleObj.Object["spec"].(map[string]any)
	require.True(t, ok)
	groups, ok := spec["groups"].([]any)
	require.True(t, ok)
	require.Len(t, groups, 1)

	groupMap, ok := groups[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "multicluster-observability-addon.rules", groupMap["name"])

	rules, ok := groupMap["rules"].([]any)
	require.True(t, ok)
	require.Len(t, rules, 5)

	alertsByName := make(map[string]map[string]any)
	for _, r := range rules {
		ruleMap, ok := r.(map[string]any)
		require.True(t, ok)
		alertName, ok := ruleMap["alert"].(string)
		require.True(t, ok)
		alertsByName[alertName] = ruleMap
	}

	expectedAlerts := []string{
		"MCOAManifestReconciliationsFailing",
		"MCOAManifestReconciliationsCriticallyFailing",
		"MCOAClusterReconciliationStorm",
		"MCOAManagedClusterCollectorDegraded",
		"MCOAHighManifestRenderLatency",
	}

	for _, alertName := range expectedAlerts {
		alertRule, exists := alertsByName[alertName]
		require.True(t, exists, "Expected alert rule %s to be present", alertName)
		assert.NotEmpty(t, alertRule["expr"])
		assert.NotEmpty(t, alertRule["for"])

		labelsMap, ok := alertRule["labels"].(map[string]any)
		require.True(t, ok, "Expected labels map for %s", alertName)
		assert.NotEmpty(t, labelsMap["severity"])

		annotationsMap, ok := alertRule["annotations"].(map[string]any)
		require.True(t, ok, "Expected annotations map for %s", alertName)
		assert.NotEmpty(t, annotationsMap["summary"])
		assert.NotEmpty(t, annotationsMap["description"])
	}

	// Verify specific alert severities and durations
	assert.Equal(t, "warning", alertsByName["MCOAManifestReconciliationsFailing"]["labels"].(map[string]any)["severity"])
	assert.Equal(t, "15m", alertsByName["MCOAManifestReconciliationsFailing"]["for"])

	assert.Equal(t, "critical", alertsByName["MCOAManifestReconciliationsCriticallyFailing"]["labels"].(map[string]any)["severity"])
	assert.Equal(t, "5m", alertsByName["MCOAManifestReconciliationsCriticallyFailing"]["for"])

	assert.Equal(t, "warning", alertsByName["MCOAClusterReconciliationStorm"]["labels"].(map[string]any)["severity"])
	assert.Equal(t, "10m", alertsByName["MCOAClusterReconciliationStorm"]["for"])

	assert.Equal(t, "warning", alertsByName["MCOAManagedClusterCollectorDegraded"]["labels"].(map[string]any)["severity"])
	assert.Equal(t, "15m", alertsByName["MCOAManagedClusterCollectorDegraded"]["for"])

	assert.Equal(t, "warning", alertsByName["MCOAHighManifestRenderLatency"]["labels"].(map[string]any)["severity"])
	assert.Equal(t, "10m", alertsByName["MCOAHighManifestRenderLatency"]["for"])
}

func TestMCOAPlatformMetricsEnabled_Defaulting(t *testing.T) {
	tests := []struct {
		name     string
		cr       *mcov1beta2.MultiClusterObservability
		expected bool
	}{
		{
			name: "new install: capabilities nil, enableMetrics false → MCOA enabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: false,
					},
				},
			},
			expected: true,
		},
		{
			name: "legacy upgrade: capabilities nil, enableMetrics true → MCOA disabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
				},
			},
			expected: false,
		},
		{
			name: "explicit enable: Enabled=true regardless of enableMetrics",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{
							Metrics: mcov1beta2.PlatformMetricsSpec{
								Default: mcov1beta2.PlatformMetricsDefaultSpec{
									Enabled: ptr.To(true),
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "explicit disable: Enabled=false regardless of enableMetrics",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: false,
					},
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{
							Metrics: mcov1beta2.PlatformMetricsSpec{
								Default: mcov1beta2.PlatformMetricsDefaultSpec{
									Enabled: ptr.To(false),
								},
							},
						},
					},
				},
			},
			expected: false,
		},
		{
			name: "analytics controller side-effect: capabilities/platform set but Enabled nil, enableMetrics false → MCOA enabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: false,
					},
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{
							Analytics: mcov1beta2.PlatformAnalyticsSpec{
								NamespaceRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{
									Enabled: true,
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "analytics controller side-effect: capabilities/platform set but Enabled nil, enableMetrics true → MCOA disabled",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{
							Analytics: mcov1beta2.PlatformAnalyticsSpec{
								NamespaceRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{
									Enabled: true,
								},
							},
						},
					},
				},
			},
			expected: false,
		},
		{
			name: "nil ObservabilityAddonSpec → MCOA enabled (defensive)",
			cr: &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{},
			},
			expected: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, MCOAPlatformMetricsEnabled(tt.cr))
		})
	}
}

func TestRightSizingEnabledIncludesWorkloadAndPod(t *testing.T) {
	cr := &mcov1beta2.MultiClusterObservability{
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			Capabilities: &mcov1beta2.CapabilitiesSpec{
				Platform: &mcov1beta2.PlatformCapabilitiesSpec{
					Analytics: mcov1beta2.PlatformAnalyticsSpec{
						WorkloadRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{
							Enabled: true,
						},
						PodRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{
							Enabled: false,
						},
					},
				},
			},
		},
	}

	assert.True(t, RightSizingEnabled(cr))

	cr.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled = false
	assert.False(t, RightSizingEnabled(cr))

	cr.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled = true
	assert.True(t, RightSizingEnabled(cr))
}
