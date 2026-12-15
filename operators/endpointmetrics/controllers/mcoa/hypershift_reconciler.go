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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
	// full reconciliation of all hosted clusters, which keeps garbage collection of stale ServiceMonitors simple.
	hcpReconcileRequestName = "hcp-service-monitors"

	etcdHcpComponentLabel      = "etcd-hcp-user-workload-metrics-collector"
	apiserverHcpComponentLabel = "apiserver-hcp-user-workload-metrics-collector"

	// The names differ from the acm-* ServiceMonitors managed by the legacy endpoint operator and formerly
	// delivered by the MCOA ManifestWork on the hub. This lets them coexist during transitions instead of
	// having several actors fight over the same objects.
	mcoaEtcdSmName      = "mcoa-etcd"
	mcoaApiServerSmName = "mcoa-kube-apiserver"

	hcpScrapeInterval = "30s"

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
	// job is the job label value expected by the HCP rules and dashboards.
	job string
}

var hcpComponents = []hcpComponent{
	{
		collectorComponent: etcdHcpComponentLabel,
		sourceSMName:       hypershift.EtcdSmName,
		targetSMName:       mcoaEtcdSmName,
		job:                "etcd",
	},
	{
		collectorComponent: apiserverHcpComponentLabel,
		sourceSMName:       hypershift.ApiServerSmName,
		targetSMName:       mcoaApiServerSmName,
		job:                "apiserver",
	},
}

type hcpClusterIdentity struct {
	id   string
	name string
}

// HCPServiceMonitorReconciler creates, for each HyperShift hosted cluster running on this cluster, ServiceMonitors
// scraping the hosted control plane's etcd and kube-apiserver. They are picked up by the UWL Prometheus, and
// MCOA's HCP ScrapeConfigs federate the resulting series. Each series is stamped with the hosted cluster identity
// (clusterID, cluster) and this cluster's identity (managementclusterID, managementcluster), which MCOA requires.
//
// It runs as a dedicated controller so that failures or slow API calls cannot delay the CMO config reconciliation.
type HCPServiceMonitorReconciler struct {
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
		// OpenShift ships many large PrometheusRules, while only the ones delivered by MCOA are relevant.
		&promv1.PrometheusRule{}: {
			Namespaces: map[string]cache.Config{namespace: {}},
		},
	}
}

func (r *HCPServiceMonitorReconciler) Reconcile(ctx context.Context, _ ctrl.Request) (ctrl.Result, error) {
	if r.ClusterID == "" {
		return ctrl.Result{}, errors.New("cluster ID is required to stamp HCP metrics")
	}

	hostedClusters, err := r.listHostedClusters(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}

	metricsByComponent := make(map[string][]string, len(hcpComponents))
	for _, comp := range hcpComponents {
		metrics, err := r.dependentMetrics(ctx, comp.collectorComponent)
		if err != nil {
			return ctrl.Result{}, err
		}
		metricsByComponent[comp.collectorComponent] = metrics
	}

	desired := map[types.NamespacedName]struct{}{}
	// Namespaces where reconciliation failed are excluded from garbage collection, so that a transient
	// error does not delete ServiceMonitors that are still needed.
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
			metrics := metricsByComponent[comp.collectorComponent]
			if len(metrics) == 0 {
				continue
			}

			sm, err := r.desiredServiceMonitor(ctx, namespace, comp, identity, metrics)
			if err != nil {
				errs = append(errs, err)
				failedNamespaces[namespace] = struct{}{}
				continue
			}
			if sm == nil {
				continue
			}

			desired[client.ObjectKeyFromObject(sm)] = struct{}{}
			if err := r.applyServiceMonitor(ctx, sm); err != nil {
				errs = append(errs, err)
			}
		}
	}

	err = deleteManagedHCPServiceMonitors(ctx, r.Client, r.Log, func(sm *promv1.ServiceMonitor) bool {
		_, isDesired := desired[client.ObjectKeyFromObject(sm)]
		_, isFailed := failedNamespaces[sm.Namespace]
		return isDesired || isFailed
	})
	if err != nil {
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
func (r *HCPServiceMonitorReconciler) SetupWithManager(mgr ctrl.Manager) error {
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

	return ctrl.NewControllerManagedBy(mgr).
		Named("mcoa-hcp-servicemonitors").
		Watches(&promv1.ServiceMonitor{}, enqueue, ctrlbuilder.WithPredicates(serviceMonitorPredicate)).
		Watches(&prometheusv1alpha1.ScrapeConfig{}, enqueue, ctrlbuilder.WithPredicates(r.hcpCollectorPredicate())).
		Watches(&promv1.PrometheusRule{}, enqueue, ctrlbuilder.WithPredicates(r.hcpCollectorPredicate())).
		Complete(r)
}

// CleanUpHCPServiceMonitors deletes all the HCP ServiceMonitors managed by the MCOA endpoint operator.
func CleanUpHCPServiceMonitors(ctx context.Context, c client.Client, log logr.Logger) error {
	return deleteManagedHCPServiceMonitors(ctx, c, log, func(*promv1.ServiceMonitor) bool { return false })
}

func (r *HCPServiceMonitorReconciler) listHostedClusters(ctx context.Context) ([]hyperv1.HostedCluster, error) {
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

// dependentMetrics returns the sorted list of metric names that must be scraped for the given HCP component:
// those federated by MCOA's ScrapeConfigs and those used by the PrometheusRules evaluated on this cluster.
func (r *HCPServiceMonitorReconciler) dependentMetrics(ctx context.Context, component string) ([]string, error) {
	listOpts := []client.ListOption{
		client.InNamespace(r.Namespace),
		client.MatchingLabels{labelKeyComponent: component},
	}

	scrapeConfigs := &prometheusv1alpha1.ScrapeConfigList{}
	if err := r.Client.List(ctx, scrapeConfigs, listOpts...); err != nil {
		return nil, fmt.Errorf("failed to list ScrapeConfigs for component %s: %w", component, err)
	}

	rules := &promv1.PrometheusRuleList{}
	if err := r.Client.List(ctx, rules, listOpts...); err != nil {
		return nil, fmt.Errorf("failed to list PrometheusRules for component %s: %w", component, err)
	}

	return extractDependentMetrics(r.Log, scrapeConfigs.Items, rules.Items), nil
}

// desiredServiceMonitor builds the ServiceMonitor for an HCP component based on HyperShift's own ServiceMonitor.
// It returns nil when HyperShift's ServiceMonitor doesn't exist (yet). Its creation triggers a new reconciliation.
func (r *HCPServiceMonitorReconciler) desiredServiceMonitor(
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
			Interval:   hcpScrapeInterval,
			Scheme:     ep.Scheme,
			Port:       ep.Port,
			TargetPort: ep.TargetPort,
			TLSConfig:  ep.TLSConfig,
			RelabelConfigs: []promv1.RelabelConfig{
				{
					TargetLabel: "job",
					Action:      "replace",
					Replacement: new(comp.job),
				},
			},
			MetricRelabelConfigs: r.metricRelabelConfigs(identity, metrics),
		})
	}

	return sm, nil
}

func (r *HCPServiceMonitorReconciler) metricRelabelConfigs(identity hcpClusterIdentity, metrics []string) []promv1.RelabelConfig {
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

func (r *HCPServiceMonitorReconciler) applyServiceMonitor(ctx context.Context, desired *promv1.ServiceMonitor) error {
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
func (r *HCPServiceMonitorReconciler) hcpCollectorPredicate() predicate.Predicate {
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
// except those for which keep returns true.
func deleteManagedHCPServiceMonitors(
	ctx context.Context,
	c client.Client,
	log logr.Logger,
	keep func(*promv1.ServiceMonitor) bool,
) error {
	list := &promv1.ServiceMonitorList{}
	if err := c.List(ctx, list, client.MatchingLabels{ManagedByLabelKey: ManagedByLabelValue}); err != nil {
		if meta.IsNoMatchError(err) {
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
