// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package utils

import (
	"context"
	"errors"
	"fmt"
	"time"

	appv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	MetricsInspectorDeploymentName = "observability-metrics-inspector"
	observatoriumAPILabel          = "app.kubernetes.io/name=observatorium-api"

	// kubeRequestTimeout bounds each API call so that a stalled request cannot block
	// the synchronous Eventually callbacks past their polling timeout.
	kubeRequestTimeout = 30 * time.Second
)

var metricsInspectorDashboardConfigMaps = []string{
	"grafana-dashboard-acm-metrics-inspector-cluster",
	"grafana-dashboard-acm-metrics-inspector-name",
	"grafana-dashboard-acm-metrics-inspector-overview",
	"grafana-dashboard-acm-metrics-thanos-bucket",
}

// metricsInspectorQueries cover each hop of the pipeline: mirrored Remote Write from
// observatorium-api, payload decoding into the estimator, and the object storage scan.
// None of them depend on the inspector's Remote Write warm-up delay.
var metricsInspectorQueries = []string{
	"cardinality_estimator_write_requests_total > 0",
	"cardinality_estimator_ingested_series_total > 0",
	"thanos_bucket_syncs_total > 0",
	"thanos_bucket_last_sync_timestamp_seconds > 0",
}

// CheckMetricsInspectorReady returns nil once the metrics-inspector deployment is fully rolled out.
func CheckMetricsInspectorReady(opt TestOptions) error {
	ctx, cancel := context.WithTimeout(context.Background(), kubeRequestTimeout)
	defer cancel()
	dep, err := GetKubeClient(opt, true).AppsV1().Deployments(MCO_NAMESPACE).
		Get(ctx, MetricsInspectorDeploymentName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get deployment %s/%s: %w", MCO_NAMESPACE, MetricsInspectorDeploymentName, err)
	}
	return checkDeploymentRolledOut(dep)
}

// CheckObservatoriumAPIRolledOut returns nil once every observatorium-api deployment has
// completed its rollout with all replicas ready and no pods left from a previous revision.
func CheckObservatoriumAPIRolledOut(opt TestOptions) error {
	ctx, cancel := context.WithTimeout(context.Background(), kubeRequestTimeout)
	defer cancel()
	deps, err := GetKubeClient(opt, true).AppsV1().Deployments(MCO_NAMESPACE).
		List(ctx, metav1.ListOptions{LabelSelector: observatoriumAPILabel})
	if err != nil {
		return fmt.Errorf("failed to list observatorium-api deployments: %w", err)
	}
	if len(deps.Items) == 0 {
		return errors.New("no observatorium-api deployment found")
	}
	for i := range deps.Items {
		if err := checkDeploymentRolledOut(&deps.Items[i]); err != nil {
			return err
		}
	}
	return nil
}

// CheckMetricsInspectorMetrics returns nil once all metrics-inspector operational metrics
// are queryable with a positive value through Grafana.
func CheckMetricsInspectorMetrics(opt TestOptions) error {
	var errs []error
	for _, query := range metricsInspectorQueries {
		res, err := QueryGrafana(opt, query)
		if err != nil {
			errs = append(errs, fmt.Errorf("query %q failed: %w", query, err))
			continue
		}
		if len(res.Data.Result) == 0 {
			errs = append(errs, fmt.Errorf("query %q returned no result", query))
		}
	}
	return errors.Join(errs...)
}

// CheckMetricsInspectorRemoved returns nil once the metrics-inspector deployment and its
// dashboard ConfigMaps no longer exist.
func CheckMetricsInspectorRemoved(opt TestOptions) error {
	ctx, cancel := context.WithTimeout(context.Background(), kubeRequestTimeout)
	defer cancel()
	kubeClient := GetKubeClient(opt, true)
	var errs []error

	dep, err := kubeClient.AppsV1().Deployments(MCO_NAMESPACE).
		Get(ctx, MetricsInspectorDeploymentName, metav1.GetOptions{})
	switch {
	case err == nil:
		errs = append(errs, FormatDeploymentStillExistsError(dep, MCO_NAMESPACE, MetricsInspectorDeploymentName))
	case !apierrors.IsNotFound(err):
		errs = append(errs, fmt.Errorf("failed to get deployment %s/%s: %w", MCO_NAMESPACE, MetricsInspectorDeploymentName, err))
	}

	for _, name := range metricsInspectorDashboardConfigMaps {
		_, err := kubeClient.CoreV1().ConfigMaps(MCO_NAMESPACE).Get(ctx, name, metav1.GetOptions{})
		switch {
		case err == nil:
			errs = append(errs, fmt.Errorf("configmap %s/%s still exists", MCO_NAMESPACE, name))
		case !apierrors.IsNotFound(err):
			errs = append(errs, fmt.Errorf("failed to get configmap %s/%s: %w", MCO_NAMESPACE, name, err))
		}
	}
	return errors.Join(errs...)
}

// checkDeploymentRolledOut mirrors the `kubectl rollout status` completion criteria.
func checkDeploymentRolledOut(dep *appv1.Deployment) error {
	if dep == nil {
		return errors.New("deployment is nil")
	}
	if dep.Status.ObservedGeneration < dep.Generation {
		return fmt.Errorf("deployment %s/%s rollout not observed yet: observed generation %d < generation %d",
			dep.Namespace, dep.Name, dep.Status.ObservedGeneration, dep.Generation)
	}
	expected := int32(1)
	if dep.Spec.Replicas != nil {
		expected = *dep.Spec.Replicas
	}
	if dep.Status.UpdatedReplicas < expected {
		return fmt.Errorf("deployment %s/%s rollout in progress: %d/%d replicas updated",
			dep.Namespace, dep.Name, dep.Status.UpdatedReplicas, expected)
	}
	if dep.Status.Replicas > dep.Status.UpdatedReplicas {
		return fmt.Errorf("deployment %s/%s rollout in progress: %d old replicas pending termination",
			dep.Namespace, dep.Name, dep.Status.Replicas-dep.Status.UpdatedReplicas)
	}
	if dep.Status.AvailableReplicas < dep.Status.UpdatedReplicas {
		return fmt.Errorf("deployment %s/%s rollout in progress: %d/%d updated replicas available",
			dep.Namespace, dep.Name, dep.Status.AvailableReplicas, dep.Status.UpdatedReplicas)
	}
	if dep.Status.ReadyReplicas < expected || dep.Status.AvailableReplicas < expected {
		return FormatDeploymentNotReadyError(dep, dep.Namespace, dep.Name)
	}
	return nil
}
