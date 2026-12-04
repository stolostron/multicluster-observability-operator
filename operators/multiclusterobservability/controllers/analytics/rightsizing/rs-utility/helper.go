// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rsutility

import (
	mcov1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// IsPlatformFeatureConfigured checks if the Platform feature is enabled
func IsPlatformFeatureConfigured(mco *mcov1beta2.MultiClusterObservability) bool {
	return mco.Spec.Capabilities != nil &&
		mco.Spec.Capabilities.Platform != nil
}

// RightSizingFlags are the right-sizing enabled flags of the MCO CR.
type RightSizingFlags struct {
	Namespace, Virtualization, Workload, Pod bool
}

// AnyEnabled reports whether any right-sizing feature is on.
func (f RightSizingFlags) AnyEnabled() bool {
	return f.Namespace || f.Virtualization || f.Workload || f.Pod
}

// RightSizingFlagsWithDefaults reads the flags from the raw MCO CR: omitted namespace and virtualization flags are on,
// omitted workload and pod flags follow namespace. found reports which flags the CR sets.
func RightSizingFlagsWithDefaults(u *unstructured.Unstructured) (flags, found RightSizingFlags) {
	enabled := func(field string) (bool, bool) {
		value, ok, _ := unstructured.NestedBool(u.Object, "spec", "capabilities", "platform", "analytics", field, "enabled")
		return value, ok
	}
	ns, nsFound := enabled("namespaceRightSizingRecommendation")
	virt, virtFound := enabled("virtualizationRightSizingRecommendation")
	workload, workloadFound := enabled("workloadRightSizingRecommendation")
	pod, podFound := enabled("podRightSizingRecommendation")
	flags.Namespace = !nsFound || ns
	flags.Virtualization = !virtFound || virt
	// Omitted workload and pod follow namespace, so a hub with namespace off does not get them turned on.
	if !workloadFound {
		workload = flags.Namespace
	}
	if !podFound {
		pod = flags.Namespace
	}
	flags.Workload, flags.Pod = workload, pod
	return flags, RightSizingFlags{Namespace: nsFound, Virtualization: virtFound, Workload: workloadFound, Pod: podFound}
}
