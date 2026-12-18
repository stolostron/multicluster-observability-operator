// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package mcoa

import (
	"context"
	"errors"
	"testing"

	"github.com/go-logr/logr"
	hyperv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	promv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	prometheusv1alpha1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/stolostron/multicluster-observability-operator/operators/endpointmetrics/pkg/hypershift"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

const (
	hcpTestAddonNamespace = "addon-ns"
	hcpTestHCPNamespace   = "clusters-myhc"
	hcpTestClusterID      = "spoke-id"
	hcpTestClusterName    = "spoke-name"
)

func newHCPTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, hyperv1.AddToScheme(s))
	require.NoError(t, promv1.AddToScheme(s))
	addRhobsToScheme(t, s)
	return s
}

func newTestHostedCluster(clusterID string) *hyperv1.HostedCluster {
	return &hyperv1.HostedCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "myhc", Namespace: "clusters"},
		Spec:       hyperv1.HostedClusterSpec{ClusterID: clusterID},
	}
}

func newTestHyperShiftSM(name, port string) *promv1.ServiceMonitor {
	targetPort := intstr.FromString(port)
	return &promv1.ServiceMonitor{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: hcpTestHCPNamespace},
		Spec: promv1.ServiceMonitorSpec{
			Selector: *metav1.SetAsLabelSelector(map[string]string{"app": name}),
			Endpoints: []promv1.Endpoint{{
				Port:       port,
				TargetPort: &targetPort,
				Scheme:     "https",
				Interval:   "15s",
				TLSConfig: &promv1.TLSConfig{SafeTLSConfig: promv1.SafeTLSConfig{
					ServerName: ptr.To(name + "-server"),
				}},
			}},
		},
	}
}

func newTestHCPScrapeConfig(component, metric string) *prometheusv1alpha1.ScrapeConfig {
	return &prometheusv1alpha1.ScrapeConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      component,
			Namespace: hcpTestAddonNamespace,
			Labels:    map[string]string{labelKeyComponent: component},
		},
		Spec: prometheusv1alpha1.ScrapeConfigSpec{
			Params: map[string][]string{"match[]": {`{__name__="` + metric + `"}`}},
		},
	}
}

func newTestHCPRule(component, expr string) *promv1.PrometheusRule {
	return &promv1.PrometheusRule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      component,
			Namespace: hcpTestAddonNamespace,
			Labels:    map[string]string{labelKeyComponent: component},
		},
		Spec: promv1.PrometheusRuleSpec{
			Groups: []promv1.RuleGroup{{Name: "g", Rules: []promv1.Rule{{Record: "r:sum", Expr: intstr.FromString(expr)}}}},
		},
	}
}

func newTestManagedSM(name, namespace string) *promv1.ServiceMonitor {
	return &promv1.ServiceMonitor{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    map[string]string{ManagedByLabelKey: ManagedByLabelValue},
		},
	}
}

// nominalHCPObjects returns a hosted cluster with HyperShift's ServiceMonitors and MCOA's HCP config.
func nominalHCPObjects() []client.Object {
	return []client.Object{
		newTestHostedCluster("hc-id"),
		newTestHyperShiftSM(hypershift.EtcdSmName, "metrics"),
		newTestHyperShiftSM(hypershift.ApiServerSmName, "client"),
		newTestHCPScrapeConfig(etcdHcpComponentLabel, "etcd_server_has_leader"),
		newTestHCPRule(etcdHcpComponentLabel, `sum(grpc_server_started_total{job="etcd"})`),
		newTestHCPScrapeConfig(apiserverHcpComponentLabel, "apiserver_request_total"),
	}
}

func newTestHCPReconciler(c client.Client) *HCPMonitoringReconciler {
	return &HCPMonitoringReconciler{
		Client:      c,
		APIReader:   c,
		Log:         logr.Discard(),
		Namespace:   hcpTestAddonNamespace,
		ClusterID:   hcpTestClusterID,
		ClusterName: hcpTestClusterName,
	}
}

func newTestManagedRule(name, namespace string) *promv1.PrometheusRule {
	return &promv1.PrometheusRule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    map[string]string{ManagedByLabelKey: ManagedByLabelValue},
		},
	}
}

var etcdRuleCopyName = hcpRuleNamePrefix + etcdHcpComponentLabel

func getTestRule(t *testing.T, c client.Client, namespace, name string) (*promv1.PrometheusRule, bool) {
	t.Helper()
	rule := &promv1.PrometheusRule{}
	err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, rule)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	require.NoError(t, err)
	return rule, true
}

func getTestSM(t *testing.T, c client.Client, namespace, name string) (*promv1.ServiceMonitor, bool) {
	t.Helper()
	sm := &promv1.ServiceMonitor{}
	err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, sm)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	require.NoError(t, err)
	return sm, true
}

func TestHCPMonitoringReconciler_Nominal(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newHCPTestScheme(t)).WithObjects(nominalHCPObjects()...).Build()
	r := newTestHCPReconciler(c)

	res, err := r.Reconcile(context.Background(), ctrl.Request{})
	require.NoError(t, err)
	assert.Zero(t, res.RequeueAfter)

	etcdSM, found := getTestSM(t, c, hcpTestHCPNamespace, mcoaEtcdSmName)
	require.True(t, found)
	assert.Equal(t, ManagedByLabelValue, etcdSM.Labels[ManagedByLabelKey])
	assert.Equal(t, map[string]string{"app": hypershift.EtcdSmName}, etcdSM.Spec.Selector.MatchLabels)
	require.Len(t, etcdSM.Spec.Endpoints, 1)
	ep := etcdSM.Spec.Endpoints[0]
	assert.Equal(t, "metrics", ep.Port)
	assert.Equal(t, "https", ep.Scheme)
	assert.Equal(t, promv1.Duration(hcpScrapeInterval), ep.Interval)
	assert.Equal(t, "etcd-server", *ep.TLSConfig.ServerName)
	assert.Equal(t, []promv1.RelabelConfig{{TargetLabel: "job", Action: "replace", Replacement: ptr.To("etcd")}}, ep.RelabelConfigs)
	assert.Equal(t, []promv1.RelabelConfig{
		{SourceLabels: []promv1.LabelName{"__name__"}, Action: "keep", Regex: "(etcd_server_has_leader|grpc_server_started_total)"},
		{TargetLabel: clusterIDMetricLabel, Action: "replace", Replacement: ptr.To("hc-id")},
		{TargetLabel: clusterNameMetricLabel, Action: "replace", Replacement: ptr.To("myhc")},
		{TargetLabel: managementClusterIDMetricLabel, Action: "replace", Replacement: ptr.To(hcpTestClusterID)},
		{TargetLabel: managementClusterNameMetricLabel, Action: "replace", Replacement: ptr.To(hcpTestClusterName)},
	}, ep.MetricRelabelConfigs)

	apiServerSM, found := getTestSM(t, c, hcpTestHCPNamespace, mcoaApiServerSmName)
	require.True(t, found)
	require.Len(t, apiServerSM.Spec.Endpoints, 1)
	assert.Equal(t, "client", apiServerSM.Spec.Endpoints[0].Port)
	assert.Equal(t, []promv1.RelabelConfig{
		{TargetLabel: "job", Action: "replace", Replacement: ptr.To("apiserver")},
		{TargetLabel: "service", Action: "replace", Replacement: ptr.To("kubernetes")},
	}, apiServerSM.Spec.Endpoints[0].RelabelConfigs)
	assert.Equal(t, "(apiserver_request_total)", apiServerSM.Spec.Endpoints[0].MetricRelabelConfigs[0].Regex)

	// The etcd source rule is copied to the HCP namespace, with our labels only.
	source, found := getTestRule(t, c, hcpTestAddonNamespace, etcdHcpComponentLabel)
	require.True(t, found)
	etcdRule, found := getTestRule(t, c, hcpTestHCPNamespace, etcdRuleCopyName)
	require.True(t, found)
	assert.Equal(t, map[string]string{
		ManagedByLabelKey:           ManagedByLabelValue,
		ruleEvaluationScopeLabelKey: ruleEvaluationScopeLeafValue,
	}, etcdRule.Labels)
	assert.Equal(t, source.Spec, etcdRule.Spec)

	// There is no apiserver source rule, so only the etcd rule is copied.
	rules := &promv1.PrometheusRuleList{}
	require.NoError(t, c.List(context.Background(), rules, client.InNamespace(hcpTestHCPNamespace)))
	assert.Len(t, rules.Items, 1)

	// Idempotency: a second reconciliation doesn't change anything.
	_, err = r.Reconcile(context.Background(), ctrl.Request{})
	require.NoError(t, err)
	etcdSM2, _ := getTestSM(t, c, hcpTestHCPNamespace, mcoaEtcdSmName)
	assert.Equal(t, etcdSM.ResourceVersion, etcdSM2.ResourceVersion)
	etcdRule2, _ := getTestRule(t, c, hcpTestHCPNamespace, etcdRuleCopyName)
	assert.Equal(t, etcdRule.ResourceVersion, etcdRule2.ResourceVersion)
}

func TestHCPMonitoringReconciler(t *testing.T) {
	noMatchErr := &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: hyperv1.GroupVersion.Group, Kind: "HostedCluster"}}

	tests := []struct {
		name            string
		objects         []client.Object
		listErr         error
		getErr          error
		expectErr       bool
		expectRequeue   bool
		expectPresent   []types.NamespacedName
		expectAbsent    []types.NamespacedName
		expectUntouched []types.NamespacedName
		// Same for PrometheusRules.
		expectRulesAbsent    []types.NamespacedName
		expectRulesUntouched []types.NamespacedName
	}{
		{
			name: "HostedCluster CRD absent prunes managed resources",
			objects: []client.Object{
				newTestManagedSM(mcoaEtcdSmName, hcpTestHCPNamespace),
				newTestManagedRule(etcdRuleCopyName, hcpTestHCPNamespace),
				// Looks like a copy but is in the operator namespace, where only sources live.
				newTestManagedRule(etcdRuleCopyName, hcpTestAddonNamespace),
			},
			listErr: noMatchErr,
			expectAbsent: []types.NamespacedName{
				{Namespace: hcpTestHCPNamespace, Name: mcoaEtcdSmName},
			},
			expectRulesAbsent:    []types.NamespacedName{{Namespace: hcpTestHCPNamespace, Name: etcdRuleCopyName}},
			expectRulesUntouched: []types.NamespacedName{{Namespace: hcpTestAddonNamespace, Name: etcdRuleCopyName}},
		},
		{
			name: "hosted cluster without clusterID is requeued",
			objects: []client.Object{
				newTestHostedCluster(""),
				newTestHyperShiftSM(hypershift.EtcdSmName, "metrics"),
				newTestHCPScrapeConfig(etcdHcpComponentLabel, "etcd_server_has_leader"),
			},
			expectRequeue: true,
			expectAbsent:  []types.NamespacedName{{Namespace: hcpTestHCPNamespace, Name: mcoaEtcdSmName}},
		},
		{
			name: "missing HyperShift ServiceMonitor is skipped",
			objects: []client.Object{
				newTestHostedCluster("hc-id"),
				newTestHCPScrapeConfig(etcdHcpComponentLabel, "etcd_server_has_leader"),
			},
			expectAbsent: []types.NamespacedName{{Namespace: hcpTestHCPNamespace, Name: mcoaEtcdSmName}},
		},
		{
			name: "no HCP config prunes existing resources",
			objects: []client.Object{
				newTestHostedCluster("hc-id"),
				newTestHyperShiftSM(hypershift.EtcdSmName, "metrics"),
				newTestManagedSM(mcoaEtcdSmName, hcpTestHCPNamespace),
				newTestManagedRule(etcdRuleCopyName, hcpTestHCPNamespace),
			},
			expectAbsent:      []types.NamespacedName{{Namespace: hcpTestHCPNamespace, Name: mcoaEtcdSmName}},
			expectRulesAbsent: []types.NamespacedName{{Namespace: hcpTestHCPNamespace, Name: etcdRuleCopyName}},
		},
		{
			name: "missing HyperShift ServiceMonitor prunes the rule copies",
			objects: []client.Object{
				newTestHostedCluster("hc-id"),
				newTestHCPScrapeConfig(etcdHcpComponentLabel, "etcd_server_has_leader"),
				newTestHCPRule(etcdHcpComponentLabel, `sum(grpc_server_started_total{job="etcd"})`),
				newTestManagedRule(etcdRuleCopyName, hcpTestHCPNamespace),
			},
			expectRulesAbsent: []types.NamespacedName{{Namespace: hcpTestHCPNamespace, Name: etcdRuleCopyName}},
		},
		{
			name: "ServiceMonitors of deleted hosted clusters are pruned, others are left untouched",
			objects: append(nominalHCPObjects(),
				newTestManagedSM(mcoaEtcdSmName, "clusters-deleted"),
				// Same name without our label: not ours.
				&promv1.ServiceMonitor{ObjectMeta: metav1.ObjectMeta{Name: mcoaEtcdSmName, Namespace: "clusters-other"}},
				// Our label with another name: not an HCP ServiceMonitor.
				newTestManagedSM("something-else", "clusters-deleted"),
				// Legacy ServiceMonitor.
				&promv1.ServiceMonitor{ObjectMeta: metav1.ObjectMeta{Name: hypershift.AcmEtcdSmName, Namespace: hcpTestHCPNamespace}},
				newTestManagedRule(etcdRuleCopyName, "clusters-deleted"),
				// Same name without our label: not ours.
				&promv1.PrometheusRule{ObjectMeta: metav1.ObjectMeta{Name: etcdRuleCopyName, Namespace: "clusters-other"}},
				// Our label without our prefix: not a copy.
				newTestManagedRule("something-else", "clusters-deleted"),
			),
			expectPresent: []types.NamespacedName{
				{Namespace: hcpTestHCPNamespace, Name: mcoaEtcdSmName},
				{Namespace: hcpTestHCPNamespace, Name: mcoaApiServerSmName},
			},
			expectAbsent: []types.NamespacedName{{Namespace: "clusters-deleted", Name: mcoaEtcdSmName}},
			expectUntouched: []types.NamespacedName{
				{Namespace: "clusters-other", Name: mcoaEtcdSmName},
				{Namespace: "clusters-deleted", Name: "something-else"},
				{Namespace: hcpTestHCPNamespace, Name: hypershift.AcmEtcdSmName},
			},
			expectRulesAbsent: []types.NamespacedName{{Namespace: "clusters-deleted", Name: etcdRuleCopyName}},
			expectRulesUntouched: []types.NamespacedName{
				{Namespace: "clusters-other", Name: etcdRuleCopyName},
				{Namespace: "clusters-deleted", Name: "something-else"},
			},
		},
		{
			name: "transient error is returned and does not prune the namespace",
			objects: append(nominalHCPObjects(),
				newTestManagedSM(mcoaEtcdSmName, hcpTestHCPNamespace),
				newTestManagedRule(etcdRuleCopyName, hcpTestHCPNamespace),
			),
			getErr:               errors.New("transient"),
			expectErr:            true,
			expectUntouched:      []types.NamespacedName{{Namespace: hcpTestHCPNamespace, Name: mcoaEtcdSmName}},
			expectRulesUntouched: []types.NamespacedName{{Namespace: hcpTestHCPNamespace, Name: etcdRuleCopyName}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().
				WithScheme(newHCPTestScheme(t)).
				WithObjects(tt.objects...).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						if _, ok := list.(*hyperv1.HostedClusterList); ok && tt.listErr != nil {
							return tt.listErr
						}
						return c.List(ctx, list, opts...)
					},
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if key.Name == hypershift.EtcdSmName && tt.getErr != nil {
							return tt.getErr
						}
						return c.Get(ctx, key, obj, opts...)
					},
				}).
				Build()

			res, err := newTestHCPReconciler(c).Reconcile(context.Background(), ctrl.Request{})
			if tt.expectErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.expectRequeue, res.RequeueAfter > 0)

			for _, key := range tt.expectPresent {
				_, found := getTestSM(t, c, key.Namespace, key.Name)
				assert.True(t, found, "expected %s to exist", key)
			}
			for _, key := range tt.expectAbsent {
				_, found := getTestSM(t, c, key.Namespace, key.Name)
				assert.False(t, found, "expected %s to be absent", key)
			}
			for _, key := range tt.expectUntouched {
				sm, found := getTestSM(t, c, key.Namespace, key.Name)
				require.True(t, found, "expected %s to exist", key)
				assert.Empty(t, sm.Spec.Endpoints, "expected %s to be untouched", key)
			}
			for _, key := range tt.expectRulesAbsent {
				_, found := getTestRule(t, c, key.Namespace, key.Name)
				assert.False(t, found, "expected rule %s to be absent", key)
			}
			for _, key := range tt.expectRulesUntouched {
				rule, found := getTestRule(t, c, key.Namespace, key.Name)
				require.True(t, found, "expected rule %s to exist", key)
				assert.Empty(t, rule.Spec.Groups, "expected rule %s to be untouched", key)
			}
		})
	}
}

func TestHCPMonitoringReconciler_UpdatesDrift(t *testing.T) {
	drifted := newTestManagedSM(mcoaEtcdSmName, hcpTestHCPNamespace)
	drifted.Labels = map[string]string{"user": "label"}
	drifted.Spec.Endpoints = []promv1.Endpoint{{Port: "wrong"}}

	// Its managed-by label was removed, which hides it from the cache in production.
	driftedRule := &promv1.PrometheusRule{
		ObjectMeta: metav1.ObjectMeta{Name: etcdRuleCopyName, Namespace: hcpTestHCPNamespace, Labels: map[string]string{"user": "label"}},
		Spec:       promv1.PrometheusRuleSpec{Groups: []promv1.RuleGroup{{Name: "wrong"}}},
	}

	c := fake.NewClientBuilder().WithScheme(newHCPTestScheme(t)).WithObjects(append(nominalHCPObjects(), drifted, driftedRule)...).Build()

	_, err := newTestHCPReconciler(c).Reconcile(context.Background(), ctrl.Request{})
	require.NoError(t, err)

	sm, found := getTestSM(t, c, hcpTestHCPNamespace, mcoaEtcdSmName)
	require.True(t, found)
	assert.Equal(t, "metrics", sm.Spec.Endpoints[0].Port)
	assert.Equal(t, ManagedByLabelValue, sm.Labels[ManagedByLabelKey])
	assert.Equal(t, "label", sm.Labels["user"])

	rule, found := getTestRule(t, c, hcpTestHCPNamespace, etcdRuleCopyName)
	require.True(t, found)
	assert.Equal(t, "g", rule.Spec.Groups[0].Name)
	assert.Equal(t, ManagedByLabelValue, rule.Labels[ManagedByLabelKey])
	assert.Equal(t, ruleEvaluationScopeLeafValue, rule.Labels[ruleEvaluationScopeLabelKey])
	assert.Equal(t, "label", rule.Labels["user"])
}

func TestHCPMonitoringReconciler_MissingClusterID(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newHCPTestScheme(t)).Build()
	r := newTestHCPReconciler(c)
	r.ClusterID = ""

	_, err := r.Reconcile(context.Background(), ctrl.Request{})
	require.Error(t, err)
}

func TestCleanUpHCPResources(t *testing.T) {
	unmanaged := &promv1.ServiceMonitor{ObjectMeta: metav1.ObjectMeta{Name: mcoaEtcdSmName, Namespace: "other"}}
	c := fake.NewClientBuilder().WithScheme(newHCPTestScheme(t)).WithObjects(
		newTestManagedSM(mcoaEtcdSmName, "ns1"),
		newTestManagedSM(mcoaApiServerSmName, "ns2"),
		unmanaged,
		newTestManagedRule(etcdRuleCopyName, "ns1"),
		&promv1.PrometheusRule{ObjectMeta: metav1.ObjectMeta{Name: etcdRuleCopyName, Namespace: "other"}},
	).Build()

	require.NoError(t, CleanUpHCPResources(context.Background(), c, logr.Discard()))

	list := &promv1.ServiceMonitorList{}
	require.NoError(t, c.List(context.Background(), list))
	require.Len(t, list.Items, 1)
	assert.Equal(t, "other", list.Items[0].Namespace)

	rules := &promv1.PrometheusRuleList{}
	require.NoError(t, c.List(context.Background(), rules))
	require.Len(t, rules.Items, 1)
	assert.Equal(t, "other", rules.Items[0].Namespace)
}

func TestCleanUpHCPResources_NoCRD(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newHCPTestScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: promv1.SchemeGroupVersion.Group, Kind: "ServiceMonitor"}}
		},
	}).Build()

	require.NoError(t, CleanUpHCPResources(context.Background(), c, logr.Discard()))
}

func TestCleanUpHCPResources_ListForbidden(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Group: promv1.SchemeGroupVersion.Group, Resource: "servicemonitors"}, "", errors.New("denied"))

	tests := []struct {
		name      string
		listErr   error
		deleteErr error
		expectErr bool
	}{
		{name: "forbidden list is skipped", listErr: forbidden},
		{name: "other list errors are returned", listErr: errors.New("boom"), expectErr: true},
		{name: "forbidden delete is returned", deleteErr: forbidden, expectErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(newHCPTestScheme(t)).
				WithObjects(newTestManagedSM(mcoaEtcdSmName, "ns1")).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						if tt.listErr != nil {
							return tt.listErr
						}
						return c.List(ctx, list, opts...)
					},
					Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
						if tt.deleteErr != nil {
							return tt.deleteErr
						}
						return c.Delete(ctx, obj, opts...)
					},
				}).Build()

			err := CleanUpHCPResources(context.Background(), c, logr.Discard())
			if tt.expectErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestHCPMonitoringReconciler_ListForbiddenIsAnError(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Group: promv1.SchemeGroupVersion.Group, Resource: "servicemonitors"}, "", errors.New("denied"))
	c := fake.NewClientBuilder().WithScheme(newHCPTestScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*promv1.ServiceMonitorList); ok {
				return forbidden
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()

	_, err := newTestHCPReconciler(c).Reconcile(context.Background(), ctrl.Request{})
	require.Error(t, err)
}

func TestExtractDependentMetrics(t *testing.T) {
	scrapeConfig := func(queries ...string) []prometheusv1alpha1.ScrapeConfig {
		return []prometheusv1alpha1.ScrapeConfig{{Spec: prometheusv1alpha1.ScrapeConfigSpec{
			Params: map[string][]string{"match[]": queries},
		}}}
	}
	rule := func(expr intstr.IntOrString) []promv1.PrometheusRule {
		return []promv1.PrometheusRule{{Spec: promv1.PrometheusRuleSpec{
			Groups: []promv1.RuleGroup{{Rules: []promv1.Rule{{Alert: "a", Expr: expr}}}},
		}}}
	}

	tests := []struct {
		name          string
		scrapeConfigs []prometheusv1alpha1.ScrapeConfig
		rules         []promv1.PrometheusRule
		expected      []string
	}{
		{
			name: "none",
		},
		{
			name:          "invalid expressions are skipped",
			scrapeConfigs: scrapeConfig(`{__name__"bad"}`, `{__name__="good"}`),
			rules:         rule(intstr.FromInt32(1)),
			expected:      []string{"good"},
		},
		{
			name: "only equality matchers on non recording rule names",
			scrapeConfigs: scrapeConfig(
				`{__name__=":node_memory_MemAvailable_bytes:sum"}`,
				`{__name__=~"acm_.+"}`,
				`{__name__="acm_managed_cluster_labels", job="x"}`,
			),
			expected: []string{"acm_managed_cluster_labels"},
		},
		{
			name:     "rule",
			rules:    rule(intstr.FromString(`sum(rate(grpc_server_started_total{job="etcd"}[5m])) / sum(foo:bar)`)),
			expected: []string{"grpc_server_started_total"},
		},
		{
			name:          "merged and deduplicated",
			scrapeConfigs: scrapeConfig(`{__name__="b"}`, `{__name__="a"}`),
			rules:         rule(intstr.FromString(`a + c`)),
			expected:      []string{"a", "b", "c"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, extractDependentMetrics(logr.Discard(), tt.scrapeConfigs, tt.rules))
		})
	}
}

func TestIsHCPServiceMonitor(t *testing.T) {
	tests := []struct {
		name     string
		expected bool
	}{
		{hypershift.EtcdSmName, true},
		{hypershift.ApiServerSmName, true},
		{mcoaEtcdSmName, true},
		{mcoaApiServerSmName, true},
		{hypershift.AcmEtcdSmName, false},
		{"other", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, isHCPServiceMonitor(&promv1.ServiceMonitor{ObjectMeta: metav1.ObjectMeta{Name: tt.name}}))
		})
	}
}

func TestHCPCollectorPredicate(t *testing.T) {
	r := newTestHCPReconciler(nil)
	p := r.hcpCollectorPredicate()

	obj := func(namespace, component string) client.Object {
		return &prometheusv1alpha1.ScrapeConfig{ObjectMeta: metav1.ObjectMeta{
			Name: "sc", Namespace: namespace, Labels: map[string]string{labelKeyComponent: component},
		}}
	}

	tests := []struct {
		name     string
		old, new client.Object
		expected bool
	}{
		{"etcd component", nil, obj(hcpTestAddonNamespace, etcdHcpComponentLabel), true},
		{"apiserver component", nil, obj(hcpTestAddonNamespace, apiserverHcpComponentLabel), true},
		{"other namespace", nil, obj("other", etcdHcpComponentLabel), false},
		{"other component", nil, obj(hcpTestAddonNamespace, userWorkloadMetricsCollectorRawComponent), false},
		{"component label removed", obj(hcpTestAddonNamespace, etcdHcpComponentLabel), obj(hcpTestAddonNamespace, ""), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.old == nil {
				assert.Equal(t, tt.expected, p.Create(event.CreateEvent{Object: tt.new}))
				assert.Equal(t, tt.expected, p.Delete(event.DeleteEvent{Object: tt.new}))
			}
			old := tt.old
			if old == nil {
				old = tt.new
			}
			assert.Equal(t, tt.expected, p.Update(event.UpdateEvent{ObjectOld: old, ObjectNew: tt.new}))
		})
	}
}
