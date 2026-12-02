// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

//go:build integration

package multiclusterobservability

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	mcoshared "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/shared"
	mcov1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/rendering"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/util"
	operatorconfig "github.com/stolostron/multicluster-observability-operator/operators/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/operators/pkg/deploying"
	tlsutil "github.com/stolostron/multicluster-observability-operator/operators/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kubescheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	addonv1alpha1 "open-cluster-management.io/api/addon/v1alpha1"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// TestIntegrationRefreshKeptADC checks the refresh of the kept AddOnDeploymentConfig
// against a real API server. The fake client cannot cover it: it does not track
// managedFields like the API server, so an older analytics controller's Update never
// sends the deployer down its legacy-ownership path there.
func TestIntegrationRefreshKeptADC(t *testing.T) {
	// Use the templates path of the other integration tests: the template renderer
	// reads it only once per test binary.
	wd, err := os.Getwd()
	require.NoError(t, err)
	t.Setenv("TEMPLATES_PATH", filepath.Join(wd, "../../manifests"))

	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("testdata", "crd")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, env.Stop()) })

	s := runtime.NewScheme()
	require.NoError(t, kubescheme.AddToScheme(s))
	require.NoError(t, mcov1beta2.AddToScheme(s))
	require.NoError(t, addonv1alpha1.Install(s))
	require.NoError(t, addonv1beta1.Install(s))
	c, err := client.New(cfg, client.Options{Scheme: s})
	require.NoError(t, err)
	tlsutil.SetTLSClientFunc(func() (client.Client, error) { return c, nil })
	t.Cleanup(tlsutil.ResetTLSState)

	const crName = "observability"
	prevCRName := config.GetMonitoringCRName()
	config.SetMonitoringCRName(crName)
	t.Cleanup(func() { config.SetMonitoringCRName(prevCRName) })
	namespace := config.GetDefaultNamespace()
	require.NoError(t, c.Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))

	r := &MultiClusterObservabilityReconciler{Client: c, Scheme: s}
	rsKeys := []string{
		util.ADCKeyPlatformNamespaceRightSizing,
		util.ADCKeyPlatformVirtualizationRightSizing,
		util.ADCKeyPlatformWorkloadRightSizing,
		util.ADCKeyPlatformPodRightSizing,
	}
	adcKey := types.NamespacedName{Name: config.MultiClusterObservabilityAddon, Namespace: namespace}

	newMCO := func(rsEnabled bool) *mcov1beta2.MultiClusterObservability {
		rs := mcov1beta2.PlatformRightSizingRecommendationSpec{Enabled: rsEnabled}
		return &mcov1beta2.MultiClusterObservability{
			ObjectMeta: metav1.ObjectMeta{Name: crName, UID: "mco-uid-adc-integration-test"},
			Spec: mcov1beta2.MultiClusterObservabilitySpec{
				Capabilities: &mcov1beta2.CapabilitiesSpec{
					Platform: &mcov1beta2.PlatformCapabilitiesSpec{
						Analytics: mcov1beta2.PlatformAnalyticsSpec{
							NamespaceRightSizingRecommendation:      rs,
							VirtualizationRightSizingRecommendation: rs,
							WorkloadRightSizingRecommendation:       rs,
							PodRightSizingRecommendation:            rs,
						},
					},
				},
				StorageConfig: &mcov1beta2.StorageConfig{
					MetricObjectStorage: &mcoshared.PreConfiguredStorage{Key: "test", Name: "test"},
				},
				ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{EnableMetrics: true},
			},
		}
	}
	// The helpers that assert take the caller's t, so a failure is reported on, and
	// stops, only the subtest that hit it.
	render := func(t testing.TB, mco *mcov1beta2.MultiClusterObservability) []*unstructured.Unstructured {
		t.Helper()
		renderer := rendering.NewMCORenderer(mco, c, nil).WithRendererOptions(&rendering.RendererOptions{
			MCOAOptions: rendering.MCOARendererOptions{MetricsHubHostname: "obs.example.com"},
		})
		ns, labels := renderer.NamespaceAndLabels()
		resources, err := renderer.MCOAResources(t.Context(), ns, labels)
		require.NoError(t, err)
		return resources
	}
	// deploy applies the ADC the way the main reconcile does for the given CR.
	deploy := func(t testing.TB, mco *mcov1beta2.MultiClusterObservability) {
		t.Helper()
		for _, res := range render(t, mco) {
			if res.GetKind() != "AddOnDeploymentConfig" {
				continue
			}
			require.NoError(t, controllerutil.SetControllerReference(mco, res, s))
			require.NoError(t, deploying.NewDeployer(c, crName).Deploy(t.Context(), res))
			return
		}
		t.Fatal("no AddOnDeploymentConfig rendered")
	}
	// deployWhileOn applies the ADC the way the main reconcile does while right-sizing is on.
	deployWhileOn := func(t testing.TB) {
		t.Helper()
		deploy(t, newMCO(true))
	}
	getADC := func(t testing.TB) *addonv1beta1.AddOnDeploymentConfig {
		t.Helper()
		adc := &addonv1beta1.AddOnDeploymentConfig{}
		require.NoError(t, c.Get(t.Context(), adcKey, adc))
		return adc
	}
	// syncDisabled writes the RS variables like older analytics controllers did: a typed
	// Update under the operator's default field manager.
	syncDisabled := func(t testing.TB) {
		t.Helper()
		adc := getADC(t)
		for i, v := range adc.Spec.CustomizedVariables {
			if slices.Contains(rsKeys, v.Name) {
				adc.Spec.CustomizedVariables[i].Value = "disabled"
			}
		}
		require.NoError(t, c.Update(t.Context(), adc, client.FieldOwner(operatorconfig.MCOOperatorManagerName)))
	}
	refresh := func(t testing.TB) *addonv1beta1.AddOnDeploymentConfig {
		t.Helper()
		mco := newMCO(false)
		require.NoError(t, r.refreshKeptMCOAAddOnDeploymentConfig(t.Context(), mco, render(t, mco)))
		return getADC(t)
	}
	value := func(adc *addonv1beta1.AddOnDeploymentConfig, name string) string {
		for _, v := range adc.Spec.CustomizedVariables {
			if v.Name == name {
				return v.Value
			}
		}
		return ""
	}
	assertRSValues := func(t testing.TB, adc *addonv1beta1.AddOnDeploymentConfig, want string) {
		t.Helper()
		for _, key := range rsKeys {
			assert.Equal(t, want, value(adc, key), "ADC variable %s", key)
		}
	}
	hasManager := func(adc *addonv1beta1.AddOnDeploymentConfig, manager string) bool {
		return slices.ContainsFunc(adc.ManagedFields, func(mf metav1.ManagedFieldsEntry) bool { return mf.Manager == manager })
	}
	// ownsValue reports whether the Apply entry of manager owns the value of the named variable.
	ownsValue := func(t testing.TB, adc *addonv1beta1.AddOnDeploymentConfig, manager, name string) bool {
		t.Helper()
		item := fmt.Sprintf(`k:{"name":%q}`, name)
		for _, mf := range adc.ManagedFields {
			if mf.Manager != manager || mf.Operation != metav1.ManagedFieldsOperationApply || mf.FieldsV1 == nil {
				continue
			}
			var fields map[string]any
			require.NoError(t, json.Unmarshal(mf.FieldsV1.Raw, &fields))
			spec, _ := fields["f:spec"].(map[string]any)
			vars, _ := spec["f:customizedVariables"].(map[string]any)
			entry, _ := vars[item].(map[string]any)
			_, ok := entry["f:value"]
			return ok
		}
		return false
	}
	names := func(adc *addonv1beta1.AddOnDeploymentConfig) []string {
		out := make([]string, 0, len(adc.Spec.CustomizedVariables))
		for _, v := range adc.Spec.CustomizedVariables {
			out = append(out, v.Name)
		}
		return out
	}
	deleteADC := func(t testing.TB) {
		t.Helper()
		adc := &addonv1beta1.AddOnDeploymentConfig{ObjectMeta: metav1.ObjectMeta{Name: adcKey.Name, Namespace: adcKey.Namespace}}
		require.NoError(t, client.IgnoreNotFound(c.Delete(t.Context(), adc)))
	}

	t.Run("stale right-sizing-on apply after a legacy analytics sync is reset", func(t *testing.T) {
		defer deleteADC(t)
		deployWhileOn(t)
		syncDisabled(t)
		// A reconcile that read the CR before right-sizing was turned off applies last.
		deployWhileOn(t)
		stale := getADC(t)
		assertRSValues(t, stale, "enabled")
		require.True(t, hasManager(stale, operatorconfig.LegacyCleanerManagerName),
			"the stale apply must take the deployer's legacy path, as on an upgraded hub")

		adc := refresh(t)
		assertRSValues(t, adc, "disabled")
		assert.Equal(t, "true", value(adc, util.ADCKeyRightSizingDelegated))
		require.Len(t, adc.OwnerReferences, 1, "the kept ADC must stay owned by the MCO CR")
		assert.Equal(t, types.UID("mco-uid-adc-integration-test"), adc.OwnerReferences[0].UID)
		assert.True(t, ptr.Deref(adc.OwnerReferences[0].Controller, false))
		// The refresh applies under the deploy loop's field manager, so that manager
		// owns the right-sizing values again.
		for _, key := range rsKeys {
			assert.True(t, ownsValue(t, adc, crName, key), "%s must own the value of %s", crName, key)
		}

		// Later all-off reconciles change nothing, so the owned ADC sends no new events.
		for range 2 {
			assert.Equal(t, adc.ResourceVersion, refresh(t).ResourceVersion)
		}
	})

	t.Run("user changes to the kept ADC are not reset", func(t *testing.T) {
		defer deleteADC(t)
		deployWhileOn(t)
		adc := getADC(t)
		adc.Annotations = map[string]string{config.McoaObsAPIAnnotation: "true"}
		adc.Spec.NodePlacement = &addonv1beta1.NodePlacement{NodeSelector: map[string]string{"node-role.kubernetes.io/infra": ""}}
		adc.Spec.CustomizedVariables = append(adc.Spec.CustomizedVariables, addonv1beta1.CustomizedVariable{Name: "userVariable", Value: "kept"})
		require.NoError(t, c.Update(t.Context(), adc, client.FieldOwner("kubectl-edit")))
		syncDisabled(t)

		adc = refresh(t)
		assertRSValues(t, adc, "disabled")
		assert.False(t, hasManager(adc, operatorconfig.LegacyCleanerManagerName),
			"the refresh must not run the deployer's legacy migration")
		assert.Equal(t, "true", adc.Annotations[config.McoaObsAPIAnnotation])
		require.NotNil(t, adc.Spec.NodePlacement)
		assert.Equal(t, map[string]string{"node-role.kubernetes.io/infra": ""}, adc.Spec.NodePlacement.NodeSelector)
		assert.Equal(t, "kept", value(adc, "userVariable"))
	})

	t.Run("variables of MCOA features that were on are dropped", func(t *testing.T) {
		defer deleteADC(t)
		mco := newMCO(true)
		mco.Spec.Capabilities.Platform.Metrics.Default.Enabled = ptr.To(true)
		mco.Spec.Capabilities.Platform.Analytics.IncidentDetection.Enabled = true
		deploy(t, mco)
		seeded := names(getADC(t))
		require.Greater(t, len(seeded), len(rsKeys)+1, "the seed must hold MCOA feature variables, got %v", seeded)

		// The kept ADC holds only what the all-off render holds.
		adc := refresh(t)
		assert.ElementsMatch(t, slices.Concat(rsKeys, []string{util.ADCKeyRightSizingDelegated}), names(adc))
		assertRSValues(t, adc, "disabled")
	})
}
