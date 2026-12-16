// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package mcoa

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	hyperv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	promv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	prometheusv1alpha1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/stolostron/multicluster-observability-operator/operators/endpointmetrics/pkg/hypershift"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlbuilder "sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	// hcpReconcileRequestName is the single work queue key of the HCP controller: every event triggers a
	// full reconciliation of all hosted clusters, which keeps garbage collection of stale resources simple.
	hcpReconcileRequestName = "hcp-monitoring"

	etcdHcpComponentLabel      = "etcd-hcp-user-workload-metrics-collector"
	apiserverHcpComponentLabel = "apiserver-hcp-user-workload-metrics-collector"

	// The names differ from the acm-* ServiceMonitors managed by the legacy endpoint operator and formerly
	// delivered by the MCOA ManifestWork on the hub. This lets them coexist during transitions instead of
	// having several actors fight over the same objects.
	mcoaEtcdSmName      = "mcoa-etcd"
	mcoaApiServerSmName = "mcoa-kube-apiserver"

	hcpScrapeInterval = "30s"

	// hcpRuleNamePrefix prefixes the copies of MCOA's HCP PrometheusRules made in the HCP namespaces.
	hcpRuleNamePrefix = "mcoa-"
	// Without this label, the UWL stack would send the rules to Thanos Ruler, whose results are not exposed
	// by the UWL Prometheus /federate endpoint scraped by MCOA's HCP ScrapeConfigs.
	ruleEvaluationScopeLabelKey  = "openshift.io/prometheus-rule-evaluation-scope"
	ruleEvaluationScopeLeafValue = "leaf-prometheus"

	// hcpMissingClusterIDRequeue bounds how long we wait before retrying hosted clusters whose
	// spec.clusterID has not been defaulted yet by the HyperShift operator.
	hcpMissingClusterIDRequeue = time.Minute

	clusterIDMetricLabel             = "clusterID"
	clusterNameMetricLabel           = "cluster"
	managementClusterIDMetricLabel   = "managementclusterID"
	managementClusterNameMetricLabel = "managementcluster"
)

type hcpComponent struct {
	// collectorComponent is the component label of the ScrapeConfigs and PrometheusRules delivered by MCOA.
	collectorComponent string
	// sourceSMName is the name of the ServiceMonitor created by HyperShift in the HCP namespace.
	sourceSMName string
	// targetSMName is the name of the ServiceMonitor managed by this controller in the HCP namespace.
	targetSMName string
	// targetLabels are set on the scraped targets (including the up series) so that HCP series look like
	// those of standalone clusters, as expected by the HCP rules, ScrapeConfigs and dashboards.
	targetLabels map[string]string
}

var hcpComponents = []hcpComponent{
	{
		collectorComponent: etcdHcpComponentLabel,
		sourceSMName:       hypershift.EtcdSmName,
		targetSMName:       mcoaEtcdSmName,
		targetLabels:       map[string]string{"job": "etcd"},
	},
	{
		collectorComponent: apiserverHcpComponentLabel,
		sourceSMName:       hypershift.ApiServerSmName,
		targetSMName:       mcoaApiServerSmName,
		targetLabels: map[string]string{
			"job": "apiserver",
			// On standalone clusters, the label comes from the default/kubernetes Service. The HCP Service is
			// named kube-apiserver, which would not match filters such as up{service="kubernetes"}.
			"service": "kubernetes",
		},
	},
}

type hcpClusterIdentity struct {
	id   string
	name string
}

// HCPMonitoringReconciler creates, for each HyperShift hosted cluster running on this cluster, ServiceMonitors
// scraping the hosted control plane's etcd and kube-apiserver. They are picked up by the UWL Prometheus, and
// MCOA's HCP ScrapeConfigs federate the resulting series. Each series is stamped with the hosted cluster identity
// (clusterID, cluster) and this cluster's identity (managementclusterID, managementcluster), which MCOA requires.
//
// It also copies MCOA's HCP PrometheusRules into each HCP namespace. MCOA delivers them to the addon namespace,
// which is labeled for cluster monitoring and thus evaluated by the platform Prometheus, while the HCP series are
// only in the UWL Prometheus. The copies are evaluated by the UWL Prometheus, which enforces the HCP namespace
// on their selectors, matching the HCP series.
//
// It runs as a dedicated controller so that failures or slow API calls cannot delay the CMO config reconciliation.
type HCPMonitoringReconciler struct {
	Client client.Client
	// APIReader is used to list HostedClusters without an informer, so that a missing HyperShift CRD is
	// handled gracefully and the CRD being installed later is picked up without restarting.
	APIReader   client.Reader
	Log         logr.Logger
	Namespace   string
	ClusterID   string
	ClusterName string
}

// HCPCacheByObject returns the cache restrictions for the objects only used by the HCP controller.
func HCPCacheByObject(namespace string) map[client.Object]cache.ByObject {
	return map[client.Object]cache.ByObject{
		// OpenShift ships many large PrometheusRules, while only the ones delivered by MCOA (sources) and the
		// copies managed by this controller (in the HCP namespaces) are relevant.
		&promv1.PrometheusRule{}: {
			Namespaces: map[string]cache.Config{
				namespace: {},
				cache.AllNamespaces: {
					LabelSelector: k8slabels.SelectorFromSet(k8slabels.Set{ManagedByLabelKey: ManagedByLabelValue}),
				},
			},
		},
	}
}

func (r *HCPMonitoringReconciler) Reconcile(ctx context.Context, _ ctrl.Request) (ctrl.Result, error) {
	if r.ClusterID == "" {
		return ctrl.Result{}, errors.New("cluster ID is required to stamp HCP metrics")
	}

	hostedClusters, err := r.listHostedClusters(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}

	configByComponent := make(map[string]hcpComponentConfig, len(hcpComponents))
	for _, comp := range hcpComponents {
		cfg, err := r.componentConfig(ctx, comp.collectorComponent)
		if err != nil {
			return ctrl.Result{}, err
		}
		configByComponent[comp.collectorComponent] = cfg
	}

	desiredSMs := map[types.NamespacedName]struct{}{}
	desiredRules := map[types.NamespacedName]struct{}{}
	// Namespaces where reconciliation failed are excluded from garbage collection, so that a transient
	// error does not delete resources that are still needed.
	failedNamespaces := map[string]struct{}{}
	var errs []error
	requeue := false

	for _, hc := range hostedClusters {
		if hc.Spec.ClusterID == "" {
			r.Log.V(1).Info("Hosted cluster has no clusterID yet, skipping", "namespace", hc.Namespace, "name", hc.Name)
			requeue = true
			continue
		}

		namespace := hypershift.HostedClusterNamespace(&hc)
		identity := hcpClusterIdentity{id: hc.Spec.ClusterID, name: hc.Name}

		for _, comp := range hcpComponents {
			cfg := configByComponent[comp.collectorComponent]
			if len(cfg.metrics) == 0 {
				continue
			}

			sm, err := r.desiredServiceMonitor(ctx, namespace, comp, identity, cfg.metrics)
			if err != nil {
				errs = append(errs, err)
				failedNamespaces[namespace] = struct{}{}
				continue
			}
			if sm == nil {
				continue
			}

			desiredSMs[client.ObjectKeyFromObject(sm)] = struct{}{}
			if err := r.applyServiceMonitor(ctx, sm); err != nil {
				errs = append(errs, err)
			}

			// Rules are only copied where the series they use are scraped.
			for _, rule := range desiredRuleCopies(namespace, cfg.rules) {
				desiredRules[client.ObjectKeyFromObject(rule)] = struct{}{}
				if err := r.applyPrometheusRule(ctx, rule); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}

	keep := func(desired map[types.NamespacedName]struct{}) func(client.Object) bool {
		return func(obj client.Object) bool {
			_, isDesired := desired[client.ObjectKeyFromObject(obj)]
			_, isFailed := failedNamespaces[obj.GetNamespace()]
			// Never touch the source rules, whatever their labels.
			return isDesired || isFailed || obj.GetNamespace() == r.Namespace
		}
	}
	if err := deleteManagedHCPServiceMonitors(ctx, r.Client, r.Log, keep(desiredSMs), false); err != nil {
		errs = append(errs, err)
	}
	if err := deleteManagedHCPRules(ctx, r.Client, r.Log, keep(desiredRules), false); err != nil {
		errs = append(errs, err)
	}

	if err := errors.Join(errs...); err != nil {
		return ctrl.Result{}, err
	}

	if requeue {
		return ctrl.Result{RequeueAfter: hcpMissingClusterIDRequeue}, nil
	}

	return ctrl.Result{}, nil
}

// SetupWithManager sets up the HCP controller with the Manager.
func (r *HCPMonitoringReconciler) SetupWithManager(mgr ctrl.Manager) error {
	enqueue := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: hcpReconcileRequestName}}}
	})

	// HostedClusters are not watched: creating or deleting one results in HyperShift creating or deleting
	// its ServiceMonitors (with the HCP namespace), which are watched. Hosted clusters whose clusterID is not
	// set yet are retried with RequeueAfter.
	serviceMonitorPredicate := predicate.And(
		predicate.NewPredicateFuncs(isHCPServiceMonitor),
		predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, predicate.LabelChangedPredicate{}),
	)

	// Sources are matched by namespace and component label. Copies are matched by label: the cache only
	// holds labeled rules outside of the operator namespace, and removing the label is seen as a deletion.
	prometheusRulePredicate := predicate.Or(
		r.hcpCollectorPredicate(),
		predicate.And(
			predicate.NewPredicateFuncs(func(obj client.Object) bool {
				return obj.GetNamespace() != r.Namespace && isManagedHCPRule(obj)
			}),
			predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, predicate.LabelChangedPredicate{}),
		),
	)

	return ctrl.NewControllerManagedBy(mgr).
		Named("mcoa-hcp-monitoring").
		Watches(&promv1.ServiceMonitor{}, enqueue, ctrlbuilder.WithPredicates(serviceMonitorPredicate)).
		Watches(&prometheusv1alpha1.ScrapeConfig{}, enqueue, ctrlbuilder.WithPredicates(r.hcpCollectorPredicate())).
		Watches(&promv1.PrometheusRule{}, enqueue, ctrlbuilder.WithPredicates(prometheusRulePredicate)).
		Complete(r)
}

// CleanUpHCPResources deletes all the HCP ServiceMonitors and PrometheusRules managed by the MCOA endpoint operator.
// Being forbidden to list them is not an error: the endpoint operator can only have created them with the same
// permissions. This happens when the MCOA chart doesn't grant them, which must not block the addon removal.
func CleanUpHCPResources(ctx context.Context, c client.Client, log logr.Logger) error {
	none := func(client.Object) bool { return false }
	return errors.Join(
		deleteManagedHCPServiceMonitors(ctx, c, log, none, true),
		deleteManagedHCPRules(ctx, c, log, none, true),
	)
}

func (r *HCPMonitoringReconciler) listHostedClusters(ctx context.Context) ([]hyperv1.HostedCluster, error) {
	list := &hyperv1.HostedClusterList{}
	if err := r.APIReader.List(ctx, list); err != nil {
		if meta.IsNoMatchError(err) {
			r.Log.V(1).Info("HostedCluster CRD not present, no HCP to monitor")
			return nil, nil
		}
		return nil, fmt.Errorf("failed to list HostedClusters: %w", err)
	}
	return list.Items, nil
}

type hcpComponentConfig struct {
	// metrics is the sorted list of metric names that must be scraped: those federated by MCOA's
	// ScrapeConfigs and those used by MCOA's PrometheusRules.
	metrics []string
	// rules are MCOA's PrometheusRules, copied into the HCP namespaces.
	rules []promv1.PrometheusRule
}

// componentConfig returns MCOA's configuration for the given HCP component.
func (r *HCPMonitoringReconciler) componentConfig(ctx context.Context, component string) (hcpComponentConfig, error) {
	listOpts := []client.ListOption{
		client.InNamespace(r.Namespace),
		client.MatchingLabels{labelKeyComponent: component},
	}

	scrapeConfigs := &prometheusv1alpha1.ScrapeConfigList{}
	if err := r.Client.List(ctx, scrapeConfigs, listOpts...); err != nil {
		return hcpComponentConfig{}, fmt.Errorf("failed to list ScrapeConfigs for component %s: %w", component, err)
	}

	rules := &promv1.PrometheusRuleList{}
	if err := r.Client.List(ctx, rules, listOpts...); err != nil {
		return hcpComponentConfig{}, fmt.Errorf("failed to list PrometheusRules for component %s: %w", component, err)
	}

	return hcpComponentConfig{
		metrics: extractDependentMetrics(r.Log, scrapeConfigs.Items, rules.Items),
		rules:   rules.Items,
	}, nil
}

// desiredServiceMonitor builds the ServiceMonitor for an HCP component based on HyperShift's own ServiceMonitor.
// It returns nil when HyperShift's ServiceMonitor doesn't exist (yet). Its creation triggers a new reconciliation.
func (r *HCPMonitoringReconciler) desiredServiceMonitor(
	ctx context.Context,
	namespace string,
	comp hcpComponent,
	identity hcpClusterIdentity,
	metrics []string,
) (*promv1.ServiceMonitor, error) {
	source := &promv1.ServiceMonitor{}
	if err := r.Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: comp.sourceSMName}, source); err != nil {
		if apierrors.IsNotFound(err) {
			r.Log.V(1).Info("HyperShift ServiceMonitor not found yet, skipping", "namespace", namespace, "name", comp.sourceSMName)
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get HyperShift ServiceMonitor %s/%s: %w", namespace, comp.sourceSMName, err)
	}

	sm := &promv1.ServiceMonitor{
		ObjectMeta: metav1.ObjectMeta{
			Name:      comp.targetSMName,
			Namespace: namespace,
			Labels:    map[string]string{ManagedByLabelKey: ManagedByLabelValue},
		},
		Spec: promv1.ServiceMonitorSpec{
			Selector:          *source.Spec.Selector.DeepCopy(),
			NamespaceSelector: *source.Spec.NamespaceSelector.DeepCopy(),
		},
	}

	for _, endpoint := range source.Spec.Endpoints {
		ep := endpoint.DeepCopy()
		sm.Spec.Endpoints = append(sm.Spec.Endpoints, promv1.Endpoint{
			Interval:             hcpScrapeInterval,
			Scheme:               ep.Scheme,
			Port:                 ep.Port,
			TargetPort:           ep.TargetPort,
			TLSConfig:            ep.TLSConfig,
			RelabelConfigs:       targetRelabelConfigs(comp.targetLabels),
			MetricRelabelConfigs: r.metricRelabelConfigs(identity, metrics),
		})
	}

	return sm, nil
}

func targetRelabelConfigs(targetLabels map[string]string) []promv1.RelabelConfig {
	ret := make([]promv1.RelabelConfig, 0, len(targetLabels))
	// Sorted for a stable spec, which avoids needless updates.
	for _, name := range slices.Sorted(maps.Keys(targetLabels)) {
		ret = append(ret, promv1.RelabelConfig{
			TargetLabel: name,
			Action:      "replace",
			Replacement: new(targetLabels[name]),
		})
	}
	return ret
}

func (r *HCPMonitoringReconciler) metricRelabelConfigs(identity hcpClusterIdentity, metrics []string) []promv1.RelabelConfig {
	return []promv1.RelabelConfig{
		{
			SourceLabels: []promv1.LabelName{"__name__"},
			Action:       "keep",
			Regex:        fmt.Sprintf("(%s)", strings.Join(metrics, "|")),
		},
		{
			TargetLabel: clusterIDMetricLabel,
			Action:      "replace",
			Replacement: new(identity.id),
		},
		{
			TargetLabel: clusterNameMetricLabel,
			Action:      "replace",
			Replacement: new(identity.name),
		},
		{
			TargetLabel: managementClusterIDMetricLabel,
			Action:      "replace",
			Replacement: new(r.ClusterID),
		},
		{
			TargetLabel: managementClusterNameMetricLabel,
			Action:      "replace",
			Replacement: new(r.ClusterName),
		},
	}
}

// desiredRuleCopies returns the copies of MCOA's HCP PrometheusRules for the given HCP namespace.
// Each source rule gets its own copy, as merging them could produce duplicate group names and an invalid rule file.
// Source labels are not copied so that the copies can't be mistaken for MCOA's rules.
func desiredRuleCopies(namespace string, sources []promv1.PrometheusRule) []*promv1.PrometheusRule {
	ret := make([]*promv1.PrometheusRule, 0, len(sources))
	for _, src := range sources {
		ret = append(ret, &promv1.PrometheusRule{
			ObjectMeta: metav1.ObjectMeta{
				Name:      hcpRuleNamePrefix + src.Name,
				Namespace: namespace,
				Labels: map[string]string{
					ManagedByLabelKey:           ManagedByLabelValue,
					ruleEvaluationScopeLabelKey: ruleEvaluationScopeLeafValue,
				},
			},
			Spec: *src.Spec.DeepCopy(),
		})
	}
	return ret
}

// applyPrometheusRule creates or updates the rule. It reads the current state with the APIReader because the cache
// only holds labeled rules outside of the operator namespace: a rule whose label was removed would be invisible
// and its creation would fail.
func (r *HCPMonitoringReconciler) applyPrometheusRule(ctx context.Context, desired *promv1.PrometheusRule) error {
	current := &promv1.PrometheusRule{}
	err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(desired), current)
	switch {
	case apierrors.IsNotFound(err):
		if err := r.Client.Create(ctx, desired); err != nil {
			return fmt.Errorf("failed to create PrometheusRule %s/%s: %w", desired.Namespace, desired.Name, err)
		}
		r.Log.Info("HCP PrometheusRule reconciled", "namespace", desired.Namespace, "name", desired.Name, "operation", controllerutil.OperationResultCreated)
		return nil
	case err != nil:
		return fmt.Errorf("failed to get PrometheusRule %s/%s: %w", desired.Namespace, desired.Name, err)
	}

	labelsUpToDate := true
	for k, v := range desired.Labels {
		if current.Labels[k] != v {
			labelsUpToDate = false
			break
		}
	}
	if labelsUpToDate && equality.Semantic.DeepEqual(current.Spec, desired.Spec) {
		return nil
	}

	if current.Labels == nil {
		current.Labels = map[string]string{}
	}
	maps.Copy(current.Labels, desired.Labels)
	current.Spec = desired.Spec
	if err := r.Client.Update(ctx, current); err != nil {
		return fmt.Errorf("failed to update PrometheusRule %s/%s: %w", desired.Namespace, desired.Name, err)
	}
	r.Log.Info("HCP PrometheusRule reconciled", "namespace", desired.Namespace, "name", desired.Name, "operation", controllerutil.OperationResultUpdated)
	return nil
}

func (r *HCPMonitoringReconciler) applyServiceMonitor(ctx context.Context, desired *promv1.ServiceMonitor) error {
	sm := &promv1.ServiceMonitor{ObjectMeta: metav1.ObjectMeta{Name: desired.Name, Namespace: desired.Namespace}}
	op, err := controllerutil.CreateOrUpdate(ctx, r.Client, sm, func() error {
		if sm.Labels == nil {
			sm.Labels = map[string]string{}
		}
		maps.Copy(sm.Labels, desired.Labels)
		sm.Spec = desired.Spec
		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to create or update ServiceMonitor %s/%s: %w", desired.Namespace, desired.Name, err)
	}
	if op != controllerutil.OperationResultNone {
		r.Log.Info("HCP ServiceMonitor reconciled", "namespace", sm.Namespace, "name", sm.Name, "operation", op)
	}
	return nil
}

// hcpCollectorPredicate filters the ScrapeConfigs and PrometheusRules delivered by MCOA for HCP metrics.
func (r *HCPMonitoringReconciler) hcpCollectorPredicate() predicate.Predicate {
	matches := func(obj client.Object) bool {
		if obj == nil || obj.GetNamespace() != r.Namespace {
			return false
		}
		comp := obj.GetLabels()[labelKeyComponent]
		return comp == etcdHcpComponentLabel || comp == apiserverHcpComponentLabel
	}
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool { return matches(e.Object) },
		DeleteFunc: func(e event.DeleteEvent) bool { return matches(e.Object) },
		// Also check the old object to catch the component label being removed.
		UpdateFunc:  func(e event.UpdateEvent) bool { return matches(e.ObjectOld) || matches(e.ObjectNew) },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

// isHCPServiceMonitor matches both HyperShift's source ServiceMonitors and the ones managed by this controller.
// Matching on names rather than the managed-by label ensures that the label being removed is also detected.
func isHCPServiceMonitor(obj client.Object) bool {
	if obj == nil {
		return false
	}
	for _, comp := range hcpComponents {
		if obj.GetName() == comp.sourceSMName || obj.GetName() == comp.targetSMName {
			return true
		}
	}
	return false
}

func isManagedHCPServiceMonitorName(name string) bool {
	return slices.ContainsFunc(hcpComponents, func(comp hcpComponent) bool { return comp.targetSMName == name })
}

// deleteManagedHCPServiceMonitors deletes the HCP ServiceMonitors managed by the MCOA endpoint operator,
// except those for which keep returns true. If ignoreForbiddenList is set, being forbidden to list them is not an error.
func deleteManagedHCPServiceMonitors(
	ctx context.Context,
	c client.Client,
	log logr.Logger,
	keep func(client.Object) bool,
	ignoreForbiddenList bool,
) error {
	list := &promv1.ServiceMonitorList{}
	if err := c.List(ctx, list, client.MatchingLabels{ManagedByLabelKey: ManagedByLabelValue}); err != nil {
		if meta.IsNoMatchError(err) {
			return nil
		}
		if ignoreForbiddenList && apierrors.IsForbidden(err) {
			log.Info("Not allowed to list managed HCP ServiceMonitors, skipping", "error", err.Error())
			return nil
		}
		return fmt.Errorf("failed to list managed HCP ServiceMonitors: %w", err)
	}

	var errs []error
	for i := range list.Items {
		sm := &list.Items[i]
		if !isManagedHCPServiceMonitorName(sm.Name) || keep(sm) {
			continue
		}
		if err := c.Delete(ctx, sm); client.IgnoreNotFound(err) != nil {
			errs = append(errs, fmt.Errorf("failed to delete ServiceMonitor %s/%s: %w", sm.Namespace, sm.Name, err))
			continue
		}
		log.Info("HCP ServiceMonitor deleted", "namespace", sm.Namespace, "name", sm.Name)
	}

	return errors.Join(errs...)
}

// extractDependentMetrics returns the sorted, deduplicated metric names selected by the ScrapeConfigs'
// federation match[] parameters and used by the PrometheusRules' expressions.
// Invalid expressions are logged and skipped so that a single bad expression doesn't prevent collecting the others.
func extractDependentMetrics(log logr.Logger, scrapeConfigs []prometheusv1alpha1.ScrapeConfig, rules []promv1.PrometheusRule) []string {
	dedup := map[string]struct{}{}
	add := func(source, expr string) {
		names, err := metricNamesFromExpr(expr)
		if err != nil {
			log.Error(err, "Ignoring invalid expression", "source", source, "expr", expr)
			return
		}
		for _, name := range names {
			dedup[name] = struct{}{}
		}
	}

	for _, sc := range scrapeConfigs {
		for _, query := range sc.Spec.Params["match[]"] {
			add("ScrapeConfig/"+sc.Name, query)
		}
	}

	for _, rule := range rules {
		for _, group := range rule.Spec.Groups {
			for _, r := range group.Rules {
				add("PrometheusRule/"+rule.Name, r.Expr.String())
			}
		}
	}

	return slices.Sorted(maps.Keys(dedup))
}

// metricNamesFromExpr returns the metric names selected by equality matchers in the PromQL expression.
// Names containing a colon are recording rules computed on the cluster, not scraped metrics, and are ignored.
// Other matcher types are not supported as they can't be translated into a list of metric names.
func metricNamesFromExpr(expr string) ([]string, error) {
	parsed, err := parser.ParseExpr(expr)
	if err != nil {
		return nil, fmt.Errorf("failed to parse expression: %w", err)
	}

	var ret []string
	for _, selector := range parser.ExtractSelectors(parsed) {
		for _, matcher := range selector {
			if matcher.Name != labels.MetricName || matcher.Type != labels.MatchEqual || strings.Contains(matcher.Value, ":") {
				continue
			}
			ret = append(ret, matcher.Value)
		}
	}
	return ret, nil
}

func isManagedHCPRule(obj client.Object) bool {
	return obj != nil &&
		obj.GetLabels()[ManagedByLabelKey] == ManagedByLabelValue &&
		strings.HasPrefix(obj.GetName(), hcpRuleNamePrefix)
}

// deleteManagedHCPRules deletes the HCP PrometheusRule copies managed by the MCOA endpoint operator,
// except those for which keep returns true. If ignoreForbiddenList is set, being forbidden to list them is not an error.
func deleteManagedHCPRules(
	ctx context.Context,
	c client.Client,
	log logr.Logger,
	keep func(client.Object) bool,
	ignoreForbiddenList bool,
) error {
	list := &promv1.PrometheusRuleList{}
	if err := c.List(ctx, list, client.MatchingLabels{ManagedByLabelKey: ManagedByLabelValue}); err != nil {
		if meta.IsNoMatchError(err) {
			return nil
		}
		if ignoreForbiddenList && apierrors.IsForbidden(err) {
			log.Info("Not allowed to list managed HCP PrometheusRules, skipping", "error", err.Error())
			return nil
		}
		return fmt.Errorf("failed to list managed HCP PrometheusRules: %w", err)
	}

	var errs []error
	for i := range list.Items {
		rule := &list.Items[i]
		if !isManagedHCPRule(rule) || keep(rule) {
			continue
		}
		if err := c.Delete(ctx, rule); client.IgnoreNotFound(err) != nil {
			errs = append(errs, fmt.Errorf("failed to delete PrometheusRule %s/%s: %w", rule.Namespace, rule.Name, err))
			continue
		}
		log.Info("HCP PrometheusRule deleted", "namespace", rule.Namespace, "name", rule.Name)
	}

	return errors.Join(errs...)
}
