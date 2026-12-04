// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package analytics

import (
	"context"
	"fmt"
	"testing"
	"time"

	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	mcov1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/util"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	clusterv1beta1 "open-cluster-management.io/api/cluster/v1beta1"
	policyv1 "open-cluster-management.io/governance-policy-propagator/api/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func setupTestScheme(t *testing.T) *runtime.Scheme {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, mcov1beta2.AddToScheme(scheme))
	require.NoError(t, clusterv1beta1.AddToScheme(scheme))
	require.NoError(t, policyv1.AddToScheme(scheme))
	require.NoError(t, addonv1beta1.AddToScheme(scheme))
	require.NoError(t, monitoringv1.AddToScheme(scheme))
	return scheme
}

func newTestMCOWithBothRS(nsEnabled, virtEnabled bool) *mcov1beta2.MultiClusterObservability {
	return &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{Name: "observability"},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			Capabilities: &mcov1beta2.CapabilitiesSpec{
				Platform: &mcov1beta2.PlatformCapabilitiesSpec{
					Analytics: mcov1beta2.PlatformAnalyticsSpec{
						NamespaceRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{
							Enabled: nsEnabled,
						},
						VirtualizationRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{
							Enabled: virtEnabled,
						},
					},
				},
			},
		},
	}
}

func newTestMCO(binding string, enabled bool, paused bool) *mcov1beta2.MultiClusterObservability {
	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "observability",
			Finalizers: []string{analyticsFinalizer},
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			Capabilities: &mcov1beta2.CapabilitiesSpec{
				Platform: &mcov1beta2.PlatformCapabilitiesSpec{
					Analytics: mcov1beta2.PlatformAnalyticsSpec{
						NamespaceRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{
							Enabled:          enabled,
							NamespaceBinding: binding,
						},
					},
				},
			},
		},
	}
	if paused {
		if mco.Annotations == nil {
			mco.Annotations = map[string]string{}
		}
		mco.Annotations["mco-pause"] = "true"
	}
	return mco
}

func TestEnsureRightSizingDefaultsAddsMissingFlags(t *testing.T) {
	scheme := setupTestScheme(t)
	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{Name: "observability"},
	}

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(mco).
		Build()

	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}
	updated, err := r.ensureRightSizingDefaults(context.TODO(), mco.DeepCopy(), ctrl.Log.WithName("test"))
	require.NoError(t, err)
	require.NotNil(t, updated.Spec.Capabilities)
	require.NotNil(t, updated.Spec.Capabilities.Platform)

	analytics := updated.Spec.Capabilities.Platform.Analytics
	require.True(t, analytics.NamespaceRightSizingRecommendation.Enabled)
	require.True(t, analytics.VirtualizationRightSizingRecommendation.Enabled)
	require.True(t, analytics.WorkloadRightSizingRecommendation.Enabled)
	require.True(t, analytics.PodRightSizingRecommendation.Enabled)

	persisted := &mcov1beta2.MultiClusterObservability{}
	err = c.Get(context.TODO(), types.NamespacedName{Name: mco.GetName()}, persisted)
	require.NoError(t, err)
	require.True(t, persisted.Spec.Capabilities.Platform.Analytics.NamespaceRightSizingRecommendation.Enabled)
	require.True(t, persisted.Spec.Capabilities.Platform.Analytics.VirtualizationRightSizingRecommendation.Enabled)
	require.True(t, persisted.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled)
	require.True(t, persisted.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled)
}

func TestEnsureRightSizingDefaultsPreservesExistingValue(t *testing.T) {
	scheme := setupTestScheme(t)

	// Use unstructured object so namespace RS has enabled=true explicitly
	// and virtualization RS is truly absent (not Go's zero-value false).
	mco := &unstructured.Unstructured{}
	mco.SetGroupVersionKind(mcoGVK)
	mco.SetName("observability")
	require.NoError(t, unstructured.SetNestedField(mco.Object, true,
		"spec", "capabilities", "platform", "analytics", "namespaceRightSizingRecommendation", "enabled"))
	// Deliberately do NOT set virtualizationRightSizingRecommendation — it's absent

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mco).Build()

	// Create a typed instance to pass to ensureRightSizingDefaults
	typedMCO := &mcov1beta2.MultiClusterObservability{}
	require.NoError(t, c.Get(context.TODO(), types.NamespacedName{Name: "observability"}, typedMCO))

	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}
	updated, err := r.ensureRightSizingDefaults(context.TODO(), typedMCO, ctrl.Log.WithName("test"))
	require.NoError(t, err)

	// Namespace RS must stay true (explicitly set by user)
	require.True(t, updated.Spec.Capabilities.Platform.Analytics.NamespaceRightSizingRecommendation.Enabled,
		"existing true value must be preserved")
	// Virtualization RS must default to true (was absent)
	require.True(t, updated.Spec.Capabilities.Platform.Analytics.VirtualizationRightSizingRecommendation.Enabled,
		"absent field must default to true")
	require.True(t, updated.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled)
	require.True(t, updated.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled)
}

func TestAnalyticsReconciler_FeatureEnabled(t *testing.T) {
	scheme := setupTestScheme(t)

	mco := newTestMCO("custom-ns", true, false)

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(mco).
		Build()

	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}
	_, err := r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)
}

func TestAnalyticsReconciler_FeatureDisabled(t *testing.T) {
	scheme := setupTestScheme(t)

	mco := newTestMCO("", false, false)

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(mco).
		Build()

	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}
	_, err := r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)
}

func TestAnalyticsReconciler_PausedAnnotation(t *testing.T) {
	scheme := setupTestScheme(t)

	mco := newTestMCO("", true, true)

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(mco).
		Build()

	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}
	_, err := r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)
}

func TestAnalyticsReconciler_AddsFinalizer(t *testing.T) {
	scheme := setupTestScheme(t)

	// MCO without analytics finalizer
	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{Name: "observability"},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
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
	}

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(mco).
		Build()

	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}
	_, err := r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)

	// Verify finalizer was added
	updated := &mcov1beta2.MultiClusterObservability{}
	err = c.Get(context.TODO(), types.NamespacedName{Name: "observability"}, updated)
	require.NoError(t, err)
	require.Contains(t, updated.GetFinalizers(), analyticsFinalizer)
}

func TestAnalyticsReconciler_DeletionCleansUp(t *testing.T) {
	scheme := setupTestScheme(t)

	// Include a second finalizer (simulating MCO's resFinalizer) so the object
	// survives after removing only the analytics finalizer.
	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "observability",
			Finalizers: []string{"observability.open-cluster-management.io/res-cleanup", analyticsFinalizer},
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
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
	}

	// Pre-create ADC with "enabled" state (simulates steady-state before MCO deletion).
	// Phase 1 must flip these to "disabled" so MCOA stops deploying PrometheusRules.
	adc := &addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.MultiClusterObservabilityAddon,
			Namespace: config.GetDefaultNamespace(),
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: util.ADCKeyRightSizingDelegated, Value: "true"},
				{Name: util.ADCKeyPlatformNamespaceRightSizing, Value: "enabled"},
				{Name: util.ADCKeyPlatformVirtualizationRightSizing, Value: "enabled"},
			},
		},
	}

	// Pre-create labeled RS resources so Phase 2 cleanup is verified to actually delete them.
	rsLabels := map[string]string{"observability.open-cluster-management.io/managed-by": "analytics-rightsizing"}
	rsPlacement := &clusterv1beta1.Placement{
		ObjectMeta: metav1.ObjectMeta{Name: "rs-placement", Labels: rsLabels},
	}
	rsCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rs-namespace-config",
			Namespace: config.GetDefaultNamespace(),
			Labels:    rsLabels,
		},
	}

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(mco, adc, rsPlacement, rsCM).
		Build()

	// Delete the object to set DeletionTimestamp (finalizers prevent actual removal)
	err := c.Delete(context.TODO(), mco)
	require.NoError(t, err)

	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}

	// Phase 1: sync disabled state to ADC and start stabilization window
	result, err := r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)
	require.Equal(t, analyticsStabilizationWindow, result.RequeueAfter)
	require.False(t, r.cleanupAt.IsZero(), "cleanupAt must be set after Phase 1")

	// Verify ADC was flipped to disabled after Phase 1
	updatedADC := &addonv1beta1.AddOnDeploymentConfig{}
	require.NoError(t, c.Get(context.TODO(), types.NamespacedName{
		Name:      config.MultiClusterObservabilityAddon,
		Namespace: config.GetDefaultNamespace(),
	}, updatedADC))
	adcVars := make(map[string]string)
	for _, cv := range updatedADC.Spec.CustomizedVariables {
		adcVars[cv.Name] = cv.Value
	}
	require.Equal(t, "false", adcVars[util.ADCKeyRightSizingDelegated])
	require.Equal(t, "disabled", adcVars[util.ADCKeyPlatformNamespaceRightSizing])
	require.Equal(t, "disabled", adcVars[util.ADCKeyPlatformVirtualizationRightSizing])
	require.Equal(t, "disabled", adcVars[util.ADCKeyPlatformWorkloadRightSizing])
	require.Equal(t, "disabled", adcVars[util.ADCKeyPlatformPodRightSizing])

	// Simulate stabilization window elapsed
	r.cleanupAt = time.Now().Add(-(analyticsStabilizationWindow + time.Second))

	// Phase 2: re-sync disabled, cleanup resources, remove finalizer
	_, err = r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)

	// Verify analytics finalizer was removed but MCO's finalizer remains
	updated := &mcov1beta2.MultiClusterObservability{}
	err = c.Get(context.TODO(), types.NamespacedName{Name: "observability"}, updated)
	require.NoError(t, err)
	require.NotContains(t, updated.GetFinalizers(), analyticsFinalizer)
	require.Contains(t, updated.GetFinalizers(), "observability.open-cluster-management.io/res-cleanup")

	// Verify labeled RS resources were cleaned up by Phase 2
	err = c.Get(context.TODO(), types.NamespacedName{Name: "rs-placement"}, &clusterv1beta1.Placement{})
	require.True(t, apierrors.IsNotFound(err), "RS Placement should have been deleted in Phase 2 cleanup")
	err = c.Get(context.TODO(), types.NamespacedName{Name: "rs-namespace-config", Namespace: config.GetDefaultNamespace()}, &corev1.ConfigMap{})
	require.True(t, apierrors.IsNotFound(err), "RS ConfigMap should have been deleted in full cleanup (not migration)")
}

// TestAnalyticsReconciler_DeletionBlocksMidWindow verifies that reconciles arriving
// before the stabilization window elapses are blocked (returning a non-zero RequeueAfter)
// and do not remove the analytics finalizer prematurely.
func TestAnalyticsReconciler_DeletionBlocksMidWindow(t *testing.T) {
	scheme := setupTestScheme(t)

	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "observability",
			Finalizers: []string{"observability.open-cluster-management.io/res-cleanup", analyticsFinalizer},
		},
	}
	adc := &addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.MultiClusterObservabilityAddon,
			Namespace: config.GetDefaultNamespace(),
		},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mco, adc).Build()
	require.NoError(t, c.Delete(context.TODO(), mco))

	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}

	// Phase 1: starts stabilization window
	result1, err := r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)
	require.Equal(t, analyticsStabilizationWindow, result1.RequeueAfter)
	require.False(t, r.cleanupAt.IsZero())

	// Simulate a mid-window early reconcile: set cleanupAt to 1ms ago so elapsed=1ms,
	// well within the window. 9.999s of buffer means the test can't flap.
	r.cleanupAt = time.Now().Add(-time.Millisecond)
	result2, err := r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)
	require.Greater(t, result2.RequeueAfter, time.Duration(0), "mid-window reconcile must requeue")
	require.Less(t, result2.RequeueAfter, analyticsStabilizationWindow, "requeue must be less than full window")

	// Analytics finalizer must still be present — Phase 2 must not have run.
	live := &mcov1beta2.MultiClusterObservability{}
	require.NoError(t, c.Get(context.TODO(), types.NamespacedName{Name: "observability"}, live))
	require.Contains(t, live.GetFinalizers(), analyticsFinalizer, "finalizer must not be removed mid-window")
}

func TestAnalyticsReconciler_DeletionSkipsWithoutFinalizer(t *testing.T) {
	scheme := setupTestScheme(t)

	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "observability",
			Finalizers: []string{"other-finalizer"}, // no analytics finalizer
		},
	}

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(mco).
		Build()

	// Delete the object to set DeletionTimestamp (finalizer prevents actual removal)
	err := c.Delete(context.TODO(), mco)
	require.NoError(t, err)

	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}
	_, err = r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)

	// Verify the other finalizer is still present (we didn't touch it)
	updated := &mcov1beta2.MultiClusterObservability{}
	err = c.Get(context.TODO(), types.NamespacedName{Name: "observability"}, updated)
	require.NoError(t, err)
	require.Contains(t, updated.GetFinalizers(), "other-finalizer")
}

func TestReconcile_MigrationSetsFlag(t *testing.T) {
	scheme := setupTestScheme(t)
	mco := newTestMCOWithBothRS(true, true)
	mco.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled = true
	mco.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled = true
	mco.Finalizers = []string{analyticsFinalizer}

	adc := &addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.MultiClusterObservabilityAddon,
			Namespace: config.GetDefaultNamespace(),
		},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mco, adc).Build()
	// MCO delegates rule generation to MCOA and must preserve each feature's
	// interval settings during migration and subsequent reconciles.
	configMaps := []*corev1.ConfigMap{}
	for name, ruleConfig := range map[string]string{
		"rs-workload-config": "evaluationInterval: 10m\nevaluationInterval1d: 1h\n",
		"rs-pod-config":      "evaluationInterval: 20m\nevaluationInterval1d: 2h\n",
	} {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: config.GetDefaultNamespace(),
				Labels:    map[string]string{"observability.open-cluster-management.io/managed-by": "analytics-rightsizing"},
			},
			Data: map[string]string{"prometheusRuleConfig": ruleConfig},
		}
		require.NoError(t, c.Create(t.Context(), cm))
		configMaps = append(configMaps, cm)
	}
	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}

	require.False(t, r.migrationDone)
	for range 2 {
		_, err := r.Reconcile(t.Context(), ctrl.Request{})
		require.NoError(t, err)
		require.True(t, r.migrationDone, "migrationDone should be true after first successful reconcile")
		for _, cm := range configMaps {
			var stored corev1.ConfigMap
			require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: cm.Name, Namespace: cm.Namespace}, &stored))
			require.Equal(t, cm.Data, stored.Data, "MCO must preserve interval settings in %s", cm.Name)
		}
	}

	// The main controller writes the ADC variables, not this reconcile.
	updatedADC := &addonv1beta1.AddOnDeploymentConfig{}
	require.NoError(t, c.Get(context.TODO(), types.NamespacedName{
		Name:      config.MultiClusterObservabilityAddon,
		Namespace: config.GetDefaultNamespace(),
	}, updatedADC))
	require.Empty(t, updatedADC.Spec.CustomizedVariables)
}

// TestReconcile_LeavesADCRightSizingVariablesToMainController checks that the reconcile never
// writes the ADC right-sizing variables, also with a stale cache.
func TestReconcile_LeavesADCRightSizingVariablesToMainController(t *testing.T) {
	tests := []struct {
		name       string
		workload   bool
		otherMCOA  bool
		noPlatform bool
	}{
		{name: "workload right-sizing on: the main controller deploys the ADC", workload: true},
		{name: "right-sizing off, incident detection on: the main controller deploys the ADC", otherMCOA: true},
		{name: "right-sizing and MCOA off: the main controller refreshes the kept ADC"},
		{name: "stale cache without a platform block: still left to the main controller", noPlatform: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			flags := map[string]bool{
				"namespaceRightSizingRecommendation":      false,
				"virtualizationRightSizingRecommendation": false,
				"workloadRightSizingRecommendation":       tc.workload,
				"podRightSizingRecommendation":            false,
			}
			mco := &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{Name: "observability", Finalizers: []string{analyticsFinalizer}},
			}
			if !tc.noPlatform {
				mco.Spec.Capabilities = &mcov1beta2.CapabilitiesSpec{Platform: &mcov1beta2.PlatformCapabilitiesSpec{
					Metrics: mcov1beta2.PlatformMetricsSpec{Default: mcov1beta2.PlatformMetricsDefaultSpec{Enabled: ptr.To(false)}},
					Analytics: mcov1beta2.PlatformAnalyticsSpec{
						WorkloadRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{Enabled: tc.workload},
						IncidentDetection:                 mcov1beta2.PlatformIncidentDetectionSpec{Enabled: tc.otherMCOA},
					},
				}}
			}
			stale := []addonv1beta1.CustomizedVariable{
				{Name: util.ADCKeyRightSizingDelegated, Value: "true"},
				{Name: util.ADCKeyPlatformNamespaceRightSizing, Value: "enabled"},
				{Name: util.ADCKeyPlatformVirtualizationRightSizing, Value: "enabled"},
				{Name: util.ADCKeyPlatformWorkloadRightSizing, Value: "enabled"},
				{Name: util.ADCKeyPlatformPodRightSizing, Value: "enabled"},
			}
			adc := &addonv1beta1.AddOnDeploymentConfig{
				ObjectMeta: metav1.ObjectMeta{Name: config.MultiClusterObservabilityAddon, Namespace: config.GetDefaultNamespace()},
				Spec:       addonv1beta1.AddOnDeploymentConfigSpec{CustomizedVariables: stale},
			}
			c := fake.NewClientBuilder().WithScheme(setupTestScheme(t)).WithObjects(mco, adc).WithInterceptorFuncs(interceptor.Funcs{
				// The fake client drops explicit false flags (omitempty); the API server keeps them.
				// Without a platform block this stands for a stale typed cache.
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if err := cl.Get(ctx, key, obj, opts...); err != nil {
						return err
					}
					if u, ok := obj.(*unstructured.Unstructured); ok && u.GetKind() == mcoGVK.Kind {
						for field, on := range flags {
							if err := unstructured.SetNestedField(u.Object, on, "spec", "capabilities", "platform", "analytics", field, "enabled"); err != nil {
								return err
							}
						}
					}
					return nil
				},
			}).Build()
			key := types.NamespacedName{Name: adc.Name, Namespace: adc.Namespace}
			before := &addonv1beta1.AddOnDeploymentConfig{}
			require.NoError(t, c.Get(t.Context(), key, before))

			r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}
			_, err := r.Reconcile(t.Context(), ctrl.Request{})
			require.NoError(t, err)

			after := &addonv1beta1.AddOnDeploymentConfig{}
			require.NoError(t, c.Get(t.Context(), key, after))
			require.Equal(t, before.ResourceVersion, after.ResourceVersion, "the ADC must be left to the main controller")
			require.Equal(t, stale, after.Spec.CustomizedVariables)
		})
	}
}

func TestSyncRightSizingStateToADC_DelegatingEnabled(t *testing.T) {
	scheme := setupTestScheme(t)
	mco := newTestMCO("", true, false)
	mco.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled = false
	mco.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled = false

	// Create ADC with stale "disabled" values (simulates MCO → MCOA transition)
	adc := &addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.MultiClusterObservabilityAddon,
			Namespace: "open-cluster-management-observability",
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: util.ADCKeyPlatformNamespaceRightSizing, Value: "disabled"},
				{Name: util.ADCKeyPlatformVirtualizationRightSizing, Value: "disabled"},
			},
		},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mco, adc).Build()
	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}

	err := r.syncRightSizingStateToADC(context.TODO(), mco, true, ctrl.Log.WithName("test"))
	require.NoError(t, err)

	// Verify ADC was updated to "enabled"
	updated := &addonv1beta1.AddOnDeploymentConfig{}
	err = c.Get(context.TODO(), types.NamespacedName{
		Name:      config.MultiClusterObservabilityAddon,
		Namespace: "open-cluster-management-observability",
	}, updated)
	require.NoError(t, err)

	foundDelegated := false
	adcVars := make(map[string]string)
	for _, cv := range updated.Spec.CustomizedVariables {
		adcVars[cv.Name] = cv.Value
		switch cv.Name {
		case util.ADCKeyRightSizingDelegated:
			foundDelegated = true
			require.Equal(t, "true", cv.Value)
		case util.ADCKeyPlatformNamespaceRightSizing:
			require.Equal(t, "enabled", cv.Value)
		case util.ADCKeyPlatformVirtualizationRightSizing:
			// virtualization was not set in newTestMCO, so it defaults to disabled
			require.Equal(t, "disabled", cv.Value)
		case util.ADCKeyPlatformWorkloadRightSizing:
			require.Equal(t, "disabled", cv.Value)
		case util.ADCKeyPlatformPodRightSizing:
			require.Equal(t, "disabled", cv.Value)
		}
	}
	require.True(t, foundDelegated, "missing customized variable %q", util.ADCKeyRightSizingDelegated)
}

func TestSyncRightSizingStateToADC_BothEnabled(t *testing.T) {
	scheme := setupTestScheme(t)
	mco := newTestMCOWithBothRS(true, true)
	mco.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled = true
	mco.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled = true

	adc := &addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.MultiClusterObservabilityAddon,
			Namespace: "open-cluster-management-observability",
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: util.ADCKeyPlatformNamespaceRightSizing, Value: "disabled"},
				{Name: util.ADCKeyPlatformVirtualizationRightSizing, Value: "disabled"},
			},
		},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mco, adc).Build()
	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}

	err := r.syncRightSizingStateToADC(context.TODO(), mco, true, ctrl.Log.WithName("test"))
	require.NoError(t, err)

	updated := &addonv1beta1.AddOnDeploymentConfig{}
	err = c.Get(context.TODO(), types.NamespacedName{
		Name:      config.MultiClusterObservabilityAddon,
		Namespace: "open-cluster-management-observability",
	}, updated)
	require.NoError(t, err)

	foundDelegated := false
	for _, cv := range updated.Spec.CustomizedVariables {
		switch cv.Name {
		case util.ADCKeyRightSizingDelegated:
			foundDelegated = true
			require.Equal(t, "true", cv.Value)
		case util.ADCKeyPlatformNamespaceRightSizing:
			require.Equal(t, "enabled", cv.Value)
		case util.ADCKeyPlatformVirtualizationRightSizing:
			require.Equal(t, "enabled", cv.Value)
		case util.ADCKeyPlatformWorkloadRightSizing:
			require.Equal(t, "enabled", cv.Value)
		case util.ADCKeyPlatformPodRightSizing:
			require.Equal(t, "enabled", cv.Value)
		}
	}
	require.True(t, foundDelegated, "missing customized variable %q", util.ADCKeyRightSizingDelegated)
}

func TestSyncRightSizingStateToADC_ADCNotFound(t *testing.T) {
	scheme := setupTestScheme(t)
	mco := newTestMCO("", true, false)

	// No ADC created — should return nil (not an error)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mco).Build()
	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}

	err := r.syncRightSizingStateToADC(context.TODO(), mco, true, ctrl.Log.WithName("test"))
	require.NoError(t, err)
}

func TestSyncRightSizingStateToADC_NoUpdateWhenValuesMatch(t *testing.T) {
	scheme := setupTestScheme(t)
	mco := newTestMCOWithBothRS(true, false)
	mco.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled = false
	mco.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled = false

	// ADC already has correct values — should not trigger an update
	adc := &addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.MultiClusterObservabilityAddon,
			Namespace: "open-cluster-management-observability",
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: util.ADCKeyRightSizingDelegated, Value: "true"},
				{Name: util.ADCKeyPlatformNamespaceRightSizing, Value: "enabled"},
				{Name: util.ADCKeyPlatformVirtualizationRightSizing, Value: "disabled"},
				{Name: util.ADCKeyPlatformWorkloadRightSizing, Value: "disabled"},
				{Name: util.ADCKeyPlatformPodRightSizing, Value: "disabled"},
			},
		},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mco, adc).Build()
	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}

	err := r.syncRightSizingStateToADC(context.TODO(), mco, true, ctrl.Log.WithName("test"))
	require.NoError(t, err)

	// Verify values unchanged
	updated := &addonv1beta1.AddOnDeploymentConfig{}
	err = c.Get(context.TODO(), types.NamespacedName{
		Name:      config.MultiClusterObservabilityAddon,
		Namespace: "open-cluster-management-observability",
	}, updated)
	require.NoError(t, err)

	foundDelegated := false
	for _, cv := range updated.Spec.CustomizedVariables {
		switch cv.Name {
		case util.ADCKeyRightSizingDelegated:
			foundDelegated = true
			require.Equal(t, "true", cv.Value)
		case util.ADCKeyPlatformNamespaceRightSizing:
			require.Equal(t, "enabled", cv.Value)
		case util.ADCKeyPlatformVirtualizationRightSizing:
			require.Equal(t, "disabled", cv.Value)
		case util.ADCKeyPlatformWorkloadRightSizing:
			require.Equal(t, "disabled", cv.Value)
		case util.ADCKeyPlatformPodRightSizing:
			require.Equal(t, "disabled", cv.Value)
		}
	}
	require.True(t, foundDelegated, "missing customized variable %q", util.ADCKeyRightSizingDelegated)
}

func TestSyncRightSizingStateToADC_DeletionForcesDisabled(t *testing.T) {
	scheme := setupTestScheme(t)
	// MCO CR with both RS features enabled — deletion path must override to "disabled".
	mco := newTestMCOWithBothRS(true, true)
	mco.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled = true
	mco.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled = true

	// Pre-create ADC with "enabled" values simulating an active MCOA deployment.
	adc := &addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.MultiClusterObservabilityAddon,
			Namespace: "open-cluster-management-observability",
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: util.ADCKeyRightSizingDelegated, Value: "true"},
				{Name: util.ADCKeyPlatformNamespaceRightSizing, Value: "enabled"},
				{Name: util.ADCKeyPlatformVirtualizationRightSizing, Value: "enabled"},
				{Name: util.ADCKeyPlatformWorkloadRightSizing, Value: "enabled"},
				{Name: util.ADCKeyPlatformPodRightSizing, Value: "enabled"},
			},
		},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mco, adc).Build()
	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}

	// Deletion path: delegatingToMCOA=false must force all RS vars to disabled.
	err := r.syncRightSizingStateToADC(context.TODO(), mco, false, ctrl.Log.WithName("test"))
	require.NoError(t, err)

	updated := &addonv1beta1.AddOnDeploymentConfig{}
	err = c.Get(context.TODO(), types.NamespacedName{
		Name:      config.MultiClusterObservabilityAddon,
		Namespace: "open-cluster-management-observability",
	}, updated)
	require.NoError(t, err)

	adcVars := make(map[string]string)
	for _, cv := range updated.Spec.CustomizedVariables {
		adcVars[cv.Name] = cv.Value
		switch cv.Name {
		case util.ADCKeyRightSizingDelegated:
			require.Equal(t, "false", cv.Value, "deletion must set delegated=false")
		case util.ADCKeyPlatformNamespaceRightSizing:
			require.Equal(t, "disabled", cv.Value, "deletion must set namespace RS to disabled")
		case util.ADCKeyPlatformVirtualizationRightSizing:
			require.Equal(t, "disabled", cv.Value, "deletion must set virt RS to disabled")
		case util.ADCKeyPlatformWorkloadRightSizing:
			require.Equal(t, "disabled", cv.Value, "deletion must set workload RS to disabled")
		case util.ADCKeyPlatformPodRightSizing:
			require.Equal(t, "disabled", cv.Value, "deletion must set pod RS to disabled")
		}
	}
}

func TestReconcile_MigrationRunsOnce(t *testing.T) {
	scheme := setupTestScheme(t)
	mco := newTestMCO("open-cluster-management-global-set", true, false)

	// Pre-create labeled legacy Policy and PlacementBinding to verify they are actually deleted.
	rsLabels := map[string]string{"observability.open-cluster-management.io/managed-by": "analytics-rightsizing"}
	legacyPolicy := &policyv1.Policy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rs-prom-rules-policy",
			Namespace: "open-cluster-management-global-set",
			Labels:    rsLabels,
		},
	}
	legacyPB := &policyv1.PlacementBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rs-policyset-binding",
			Namespace: "open-cluster-management-global-set",
			Labels:    rsLabels,
		},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mco, legacyPolicy, legacyPB).Build()
	r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}

	// First reconcile: migrationDone starts false, should run cleanup and transition to true.
	require.False(t, r.migrationDone)
	_, err := r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)
	require.True(t, r.migrationDone, "migrationDone should be true after first reconcile")

	// Verify legacy Policy was deleted.
	deletedPolicy := &policyv1.Policy{}
	err = c.Get(context.TODO(), types.NamespacedName{Name: "rs-prom-rules-policy", Namespace: "open-cluster-management-global-set"}, deletedPolicy)
	require.True(t, apierrors.IsNotFound(err), "legacy Policy should have been deleted by migration")

	// Verify legacy PlacementBinding was deleted.
	deletedPB := &policyv1.PlacementBinding{}
	err = c.Get(context.TODO(), types.NamespacedName{Name: "rs-policyset-binding", Namespace: "open-cluster-management-global-set"}, deletedPB)
	require.True(t, apierrors.IsNotFound(err), "legacy PlacementBinding should have been deleted by migration")

	// Second reconcile: migrationDone already true, gate is bypassed (no-op).
	_, err = r.Reconcile(context.TODO(), ctrl.Request{})
	require.NoError(t, err)
	require.True(t, r.migrationDone, "migrationDone should remain true on subsequent reconciles")
}

// TestIndependentRightSizingDefaultsAndADC covers workload/pod one-time
// defaults from namespace RS, explicit overrides, ADC sync for both delegated
// modes, and that persisted workload/pod values survive a later namespace toggle.
func TestIndependentRightSizingDefaultsAndADC(t *testing.T) {
	for _, tt := range []struct {
		name                  string
		ns                    *bool // namespace RS — nil means omitted (defaults to true)
		workload, pod         *bool
		wantWorkload, wantPod bool
	}{
		// Fresh 5.1 install: everything omitted → all default to true.
		{"fresh install: all omitted", nil, nil, nil, true, true},

		// Upgrade from 2.17/5.0 where the operator already persisted ns/virt.
		// Workload/pod are new in 5.1 and inherit from the namespace switch.
		{"upgrade: ns enabled → workload/pod inherit on", ptr.To(true), nil, nil, true, true},
		{"upgrade: ns disabled → workload/pod inherit off", ptr.To(false), nil, nil, false, false},

		// Explicit per-feature overrides.
		{"ns disabled but workload explicit on", ptr.To(false), ptr.To(true), nil, true, false},
		{"ns disabled but pod explicit on", ptr.To(false), nil, ptr.To(true), false, true},
		{"workload disabled", nil, ptr.To(false), nil, false, true},
		{"pod disabled", nil, nil, ptr.To(false), true, false},
		{"both disabled", nil, ptr.To(false), ptr.To(false), false, false},
		{"both enabled", nil, ptr.To(true), ptr.To(true), true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mco := &unstructured.Unstructured{}
			mco.SetGroupVersionKind(mcoGVK)
			mco.SetName("observability")
			// Preserve explicit bools across fake-client Get round-trips. Plain
			// bool + omitempty drops false when the tracker converts through the
			// typed API; a real API server keeps the field.
			preserved := map[string]*bool{
				"namespaceRightSizingRecommendation": tt.ns,
				"workloadRightSizingRecommendation":  tt.workload,
				"podRightSizingRecommendation":       tt.pod,
			}
			for key, value := range preserved {
				if value != nil {
					require.NoError(t, unstructured.SetNestedField(mco.Object, *value, "spec", "capabilities", "platform", "analytics", key, "enabled"))
				}
			}
			adc := &addonv1beta1.AddOnDeploymentConfig{ObjectMeta: metav1.ObjectMeta{Name: config.MultiClusterObservabilityAddon, Namespace: config.GetDefaultNamespace()}}
			c := fake.NewClientBuilder().WithScheme(setupTestScheme(t)).WithObjects(mco, adc).
				WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if err := c.Get(ctx, key, obj, opts...); err != nil {
						return err
					}
					raw, ok := obj.(*unstructured.Unstructured)
					if !ok {
						return nil
					}
					for key, value := range preserved {
						if value != nil {
							if err := unstructured.SetNestedField(raw.Object, *value, "spec", "capabilities", "platform", "analytics", key, "enabled"); err != nil {
								return err
							}
						}
					}
					return nil
				}}).Build()
			r := &AnalyticsReconciler{Client: c, Log: ctrl.Log.WithName("test")}
			instance := &mcov1beta2.MultiClusterObservability{}
			require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: mco.GetName()}, instance))
			checkDefaultsAndADC := func(t *testing.T) {
				t.Helper()
				for range 2 {
					updated, err := r.ensureRightSizingDefaults(t.Context(), instance, r.Log)
					require.NoError(t, err)
					require.Equal(t, tt.wantWorkload, updated.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled)
					require.Equal(t, tt.wantPod, updated.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled)
					// After the first reconcile the controller has persisted these
					// values; keep them visible to later unstructured Gets.
					preserved["workloadRightSizingRecommendation"] = ptr.To(tt.wantWorkload)
					preserved["podRightSizingRecommendation"] = ptr.To(tt.wantPod)
					require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: mco.GetName()}, instance))
					require.Equal(t, tt.wantWorkload, instance.Spec.Capabilities.Platform.Analytics.WorkloadRightSizingRecommendation.Enabled)
					require.Equal(t, tt.wantPod, instance.Spec.Capabilities.Platform.Analytics.PodRightSizingRecommendation.Enabled)
					require.True(t, instance.Spec.Capabilities.Platform.Analytics.VirtualizationRightSizingRecommendation.Enabled,
						"an omitted virtualization flag is persisted on, whatever namespace is")
				}
				for _, delegated := range []bool{true, false} {
					require.NoError(t, r.syncRightSizingStateToADC(t.Context(), instance, delegated, r.Log))
					require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: adc.Name, Namespace: adc.Namespace}, adc))
					values := map[string]string{}
					for _, v := range adc.Spec.CustomizedVariables {
						values[v.Name] = v.Value
					}
					for key, enabled := range map[string]bool{
						util.ADCKeyPlatformNamespaceRightSizing: tt.ns == nil || *tt.ns,
						util.ADCKeyPlatformWorkloadRightSizing:  tt.wantWorkload,
						util.ADCKeyPlatformPodRightSizing:       tt.wantPod,
					} {
						want := "disabled"
						if delegated && enabled {
							want = "enabled"
						}
						require.Equal(t, want, values[key])
					}
				}
			}
			checkDefaultsAndADC(t)

			t.Run("defaults survive namespace toggle", func(t *testing.T) {
				tt.ns = ptr.To(tt.ns != nil && !*tt.ns)
				preserved["namespaceRightSizingRecommendation"] = tt.ns
				patch := fmt.Appendf(nil, `{"spec":{"capabilities":{"platform":{"analytics":{"namespaceRightSizingRecommendation":{"enabled":%t}}}}}}`, *tt.ns)
				require.NoError(t, c.Patch(t.Context(), instance, client.RawPatch(types.MergePatchType, patch)))
				require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: mco.GetName()}, instance))
				checkDefaultsAndADC(t)
			})
		})
	}
}
