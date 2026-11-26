// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rendering

import (
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	ocinfrav1 "github.com/openshift/api/config/v1"
	imagev1 "github.com/openshift/api/image/v1"
	fakeimageclient "github.com/openshift/client-go/image/clientset/versioned/fake"
	fakeimagev1client "github.com/openshift/client-go/image/clientset/versioned/typed/image/v1/fake"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/prometheus/prometheus/promql/parser"
	mcoshared "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/shared"
	mcov1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	templatesutil "github.com/stolostron/multicluster-observability-operator/operators/pkg/rendering/templates"
	"github.com/stolostron/multicluster-observability-operator/operators/pkg/util/tlstesting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestRender(t *testing.T) {
	clientCa := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "extension-apiserver-authentication",
			Namespace: "kube-system",
		},
		Data: map[string]string{
			"client-ca-file": "test",
		},
	}
	clusterVersion := &ocinfrav1.ClusterVersion{
		ObjectMeta: metav1.ObjectMeta{Name: "version"},
		Status: ocinfrav1.ClusterVersionStatus{
			Desired: ocinfrav1.Release{Version: "5.0.0"},
		},
	}
	kubeClient := tlstesting.NewFakeTLSClientBuilder().
		WithScheme(corev1.AddToScheme).
		WithScheme(ocinfrav1.AddToScheme).
		WithObjects(clientCa, clusterVersion).
		Build(t)

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get working dir %v", err)
	}
	templatesPath := path.Join(path.Dir(path.Dir(wd)), "manifests")
	os.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)
	defer os.Unsetenv(templatesutil.TemplatesPathEnvVar)

	mchcr := &mcov1beta2.MultiClusterObservability{
		TypeMeta:   metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			ImagePullPolicy: "IfNotPresent",
			ImagePullSecret: "test",
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
			},
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "test",
					Name: "test",
				},
				StorageClass:            "gp2",
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
		},
	}

	imageClient := &fakeimagev1client.FakeImageV1{Fake: &(fakeimageclient.NewSimpleClientset().Fake)}
	_, err = imageClient.ImageStreams(config.OauthProxyImageStreamNamespace).Create(t.Context(),
		&imagev1.ImageStream{
			ObjectMeta: metav1.ObjectMeta{
				Name:      config.OauthProxyImageStreamName,
				Namespace: config.OauthProxyImageStreamNamespace,
			},
			Spec: imagev1.ImageStreamSpec{
				Tags: []imagev1.TagReference{
					{
						Name: "v4.4",
						From: &corev1.ObjectReference{
							Kind: "DockerImage",
							Name: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
						},
					},
				},
			},
		}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	renderer := NewMCORenderer(mchcr, kubeClient, imageClient)
	resources, err := renderer.Render(t.Context())
	if err != nil {
		t.Fatalf("failed to render MultiClusterObservability: %v", err)
	}

	// Verify TLS args are set on the rbac-query-proxy oauth-proxy sidecar
	for _, obj := range resources {
		if obj.GetKind() != "Deployment" {
			continue
		}
		dep := &appsv1.Deployment{}
		require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, dep))
		if !strings.Contains(dep.Name, "rbac-query-proxy") {
			continue
		}
		// container[0] = rbac-query-proxy, container[1] = oauth-proxy
		require.GreaterOrEqual(t, len(dep.Spec.Template.Spec.Containers), 2)
		assertHasTLSArgs(t, dep.Spec.Template.Spec.Containers[0].Args, "rbac-query-proxy")
		assertHasTLSArgs(t, dep.Spec.Template.Spec.Containers[1].Args, "rbac-query-proxy oauth-proxy")
	}

	// Every MCOA capability is off in this legacy CR, so MCOA is not rendered.
	t.Run("telemetry rule records the constant while MCOA is off", func(t *testing.T) {
		assert.False(t, slices.ContainsFunc(resources, isMCOAManagerDeployment), "MCOA must not be rendered")
		requireRightSizingTelemetryRule(t, resources, RightSizingZeroTelemetryExpr, RightSizingZeroTelemetryExpr)
	})

	// One right-sizing kind on, so MCOA is rendered. Platform metrics stay off (enableMetrics true and no metrics
	// capability), so the MCOA renderer options that this test leaves unset are not read.
	t.Run("telemetry rule reads the gauges while a right-sizing kind is on", func(t *testing.T) {
		rsCR := mchcr.DeepCopy()
		rsCR.Spec.Capabilities = &mcov1beta2.CapabilitiesSpec{
			Platform: &mcov1beta2.PlatformCapabilitiesSpec{
				Analytics: mcov1beta2.PlatformAnalyticsSpec{
					NamespaceRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{Enabled: true},
				},
			},
		}
		rsResources, err := NewMCORenderer(rsCR, kubeClient, imageClient).Render(t.Context())
		require.NoError(t, err)
		assert.True(t, slices.ContainsFunc(rsResources, isMCOAManagerDeployment), "MCOA must be rendered")
		requireRightSizingTelemetryRule(t, rsResources, RightSizingEnabledTelemetryExpr, RightSizingClustersTelemetryExpr)
	})
}

func TestRightSizingTelemetryExprs(t *testing.T) {
	exprs := map[string]string{
		"enabled gauge":  RightSizingEnabledTelemetryExpr,
		"clusters gauge": RightSizingClustersTelemetryExpr,
		"constant":       RightSizingZeroTelemetryExpr,
	}
	for name, expr := range exprs {
		t.Run(name, func(t *testing.T) {
			parsed, err := parser.ParseExpr(expr)
			require.NoError(t, err)
			// Both records end in :max and keep only the kind label.
			agg, ok := parsed.(*parser.AggregateExpr)
			require.True(t, ok, "not an aggregation: %s", expr)
			assert.Equal(t, parser.ItemType(parser.MAX), agg.Op)
			assert.Equal(t, []string{"kind"}, agg.Grouping)
			assert.False(t, agg.Without)
		})
	}

	// The constant sets kind to exactly the 4 values that the MCOA gauges and the CMO Telemetry allowlist use.
	parsed, err := parser.ParseExpr(RightSizingZeroTelemetryExpr)
	require.NoError(t, err)
	var kinds []string
	parser.Inspect(parsed, func(node parser.Node, _ []parser.Node) error {
		call, ok := node.(*parser.Call)
		if !ok || call.Func.Name != "label_replace" {
			return nil
		}
		require.Len(t, call.Args, 5)
		label, ok := call.Args[1].(*parser.StringLiteral)
		require.True(t, ok)
		assert.Equal(t, "kind", label.Val)
		kind, ok := call.Args[2].(*parser.StringLiteral)
		require.True(t, ok)
		kinds = append(kinds, kind.Val)
		return nil
	})
	assert.ElementsMatch(t, []string{"namespace", "pod", "virtualization", "workload"}, kinds)
}

func isMCOAManagerDeployment(obj *unstructured.Unstructured) bool {
	return obj.GetKind() == "Deployment" && obj.GetName() == "multicluster-observability-addon-manager"
}

// requireRightSizingTelemetryRule checks the one right-sizing Telemetry rule in resources: name and namespace only,
// and one group with the flag record first and the count record second.
func requireRightSizingTelemetryRule(t *testing.T, resources []*unstructured.Unstructured, wantEnabledExpr, wantClustersExpr string) {
	t.Helper()

	var found []*unstructured.Unstructured
	for _, obj := range resources {
		if obj.GetName() == RightSizingTelemetryRuleName {
			found = append(found, obj)
		}
	}
	require.Len(t, found, 1)
	obj := found[0]
	assert.Equal(t, "monitoring.coreos.com/v1", obj.GetAPIVersion())
	assert.Equal(t, "PrometheusRule", obj.GetKind())
	assert.Equal(t, config.GetDefaultNamespace(), obj.GetNamespace())
	// No app.kubernetes.io/part-of label, which switches the deployer to server-side apply, and no
	// app.kubernetes.io/component label, because MCOA ships MCO-owned hub rules that carry a collector value to the
	// managed clusters. So no labels and no annotations at all.
	assert.Empty(t, obj.GetLabels())
	assert.Empty(t, obj.GetAnnotations())

	rule := &monitoringv1.PrometheusRule{}
	require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, rule))
	// The record names are a contract with the CMO Telemetry allowlist, so the test spells them out.
	assert.Equal(t, monitoringv1.PrometheusRuleSpec{Groups: []monitoringv1.RuleGroup{{
		Name: "telemetry.rules",
		Rules: []monitoringv1.Rule{
			{Record: "kind:acm_rightsizing_recommendation_enabled:max", Expr: intstr.FromString(wantEnabledExpr)},
			{Record: "kind:acm_rightsizing_recommendation_managed_clusters:max", Expr: intstr.FromString(wantClustersExpr)},
		},
	}}}, rule.Spec)
}

func TestGetOauthProxyFromImageStreams(t *testing.T) {
	imageClient := &fakeimagev1client.FakeImageV1{Fake: &(fakeimageclient.NewSimpleClientset().Fake)}
	_, err := imageClient.ImageStreams(config.OauthProxyImageStreamNamespace).Create(t.Context(),
		&imagev1.ImageStream{
			ObjectMeta: metav1.ObjectMeta{
				Name:      config.OauthProxyImageStreamName,
				Namespace: config.OauthProxyImageStreamNamespace,
			},
			Spec: imagev1.ImageStreamSpec{
				Tags: []imagev1.TagReference{
					{
						Name: "v4.4",
						From: &corev1.ObjectReference{
							Kind: "DockerImage",
							Name: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
						},
					},
				},
			},
		}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	found, oauthProxyImage := config.GetOauthProxyImage(imageClient)
	if !found {
		t.Fatal("Failed to get oauth proxy image")
	}
	assert.Equal(t, "quay.io/openshift-release-dev/ocp-v4.0-art-dev", oauthProxyImage)
}

func TestMCOAGrafanaResourcesForRemoval(t *testing.T) {
	wd, err := os.Getwd()
	require.NoError(t, err)
	templatesPath := path.Join(path.Dir(path.Dir(wd)), "manifests")
	t.Setenv(templatesutil.TemplatesPathEnvVar, templatesPath)

	kubeClient := fake.NewClientBuilder().Build()

	testCases := map[string]struct {
		mco    mcov1beta2.MultiClusterObservability
		expect func(*testing.T, []*unstructured.Unstructured)
	}{
		"MCOA for metrics is enabled": {
			mco: mcov1beta2.MultiClusterObservability{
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
			expect: func(t *testing.T, resources []*unstructured.Unstructured) {
				assert.Empty(t, resources)
			},
		},
		"MCOA for metrics is disabled": {
			mco: mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
				},
			},
			expect: func(t *testing.T, resources []*unstructured.Unstructured) {
				assert.NotEmpty(t, resources)

				allowedKinds := []string{"ScrapeConfig", "PrometheusRule"}
				kindCounts := map[string]int{}
				for _, resource := range resources {
					kind := resource.GetKind()
					assert.Contains(t, allowedKinds, kind)
					kindCounts[kind]++
				}

				assert.Equal(t, 6, kindCounts["ScrapeConfig"])
				assert.Equal(t, 3, kindCounts["PrometheusRule"])
			},
		},
	}

	for tcName, tc := range testCases {
		t.Run(tcName, func(t *testing.T) {
			renderer := NewMCORenderer(&tc.mco, kubeClient, nil)

			namespace := "myns"
			resources, err := renderer.MCOAGrafanaResourcesForRemoval(t.Context(), namespace, nil)
			require.NoError(t, err)
			for _, resource := range resources {
				assert.Equal(t, namespace, resource.GetNamespace(),
					fmt.Sprintf("resource %s/%s", resource.GetKind(), resource.GetName()))
			}

			tc.expect(t, resources)
		})
	}
}
