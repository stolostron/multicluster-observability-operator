// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rightsizing

import (
	"context"
	"errors"

	mcov1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	rsutility "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/controllers/analytics/rightsizing/rs-utility"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

var log = logf.Log.WithName("analytics")

// CleanupRightSizingResources removes all right-sizing resources during MCO CR deletion.
// Label-based cleanup covers every namespace. Name-based cleanup removes unlabeled
// pre-2.17 resources from the deprecated namespaceBinding, or the historical default namespace.
func CleanupRightSizingResources(ctx context.Context, c client.Client, mco *mcov1beta2.MultiClusterObservability) error {
	log.Info("rs - cleaning up all right-sizing resources")
	nsNS, virtNS := rsutility.LegacyPolicyNamespaces(mco)

	return errors.Join(
		rsutility.CleanupRSResourcesByLabel(ctx, c),
		rsutility.CleanupLegacyPolicyResourcesByName(ctx, c, nsNS, virtNS),
	)
}

// CleanupLegacyPolicyResources removes Policy-based right-sizing resources left from pre-GA installations.
// ConfigMaps are preserved because MCOA reuses them for per-cluster configuration.
// Label-based cleanup covers every namespace. Name-based cleanup uses the deprecated namespaceBinding.
func CleanupLegacyPolicyResources(ctx context.Context, c client.Client, mco *mcov1beta2.MultiClusterObservability) error {
	nsNS, virtNS := rsutility.LegacyPolicyNamespaces(mco)
	log.Info("rs - cleaning up legacy Policy resources for upgrade migration (preserving ConfigMaps)",
		"nsNamespace", nsNS, "virtNamespace", virtNS)

	return errors.Join(
		rsutility.CleanupLegacyPolicyResourcesByLabel(ctx, c),
		rsutility.CleanupLegacyPolicyResourcesByName(ctx, c, nsNS, virtNS),
	)
}
