// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package metricfamily

import (
	"slices"

	clientmodel "github.com/prometheus/client_model/go"
)

// RestoreCDIPVCNamespace preserves claim identity when CDI's scrape target
// namespace has displaced the PVC namespace into exported_namespace.
func RestoreCDIPVCNamespace(family *clientmodel.MetricFamily) (bool, error) {
	switch family.GetName() {
	case "kubevirt_cdi_pvc_allocated_size_bytes",
		"kubevirt_cdi_pvc_filesystem_overhead_bytes",
		"kubevirt_cdi_pvc_original_requested_size_bytes":
	default:
		return true, nil
	}

	for _, metric := range family.Metric {
		index := slices.IndexFunc(metric.Label, func(label *clientmodel.LabelPair) bool {
			return label.GetName() == "exported_namespace" && label.GetValue() != ""
		})
		if index < 0 {
			continue
		}
		name, value := "namespace", metric.Label[index].GetValue()
		namespace := &clientmodel.LabelPair{Name: &name, Value: &value}
		index = slices.IndexFunc(metric.Label, func(label *clientmodel.LabelPair) bool {
			return label.GetName() == "namespace"
		})
		if index >= 0 {
			metric.Label[index] = namespace
		} else {
			metric.Label = insertLexicographicallyByName(metric.Label, namespace)
		}
	}
	return true, nil
}
