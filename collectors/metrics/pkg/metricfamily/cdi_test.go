// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package metricfamily

import (
	"testing"

	"github.com/golang/protobuf/proto"
	clientmodel "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
)

func TestRestoreCDIPVCNamespace(t *testing.T) {
	for _, name := range []string{
		"kubevirt_cdi_pvc_allocated_size_bytes",
		"kubevirt_cdi_pvc_filesystem_overhead_bytes",
		"kubevirt_cdi_pvc_original_requested_size_bytes",
	} {
		t.Run(name, func(t *testing.T) {
			for _, test := range []struct {
				name   string
				labels map[string]string
				want   map[string]string
			}{
				{
					name:   "replace target namespace",
					labels: map[string]string{"namespace": "openshift-cnv", "exported_namespace": "tenant"},
					want:   map[string]string{"namespace": "tenant", "exported_namespace": "tenant"},
				},
				{
					name:   "add missing namespace",
					labels: map[string]string{"exported_namespace": "tenant"},
					want:   map[string]string{"namespace": "tenant", "exported_namespace": "tenant"},
				},
				{
					name:   "preserve native namespace",
					labels: map[string]string{"namespace": "tenant"},
					want:   map[string]string{"namespace": "tenant"},
				},
				{
					name:   "ignore empty exported namespace",
					labels: map[string]string{"namespace": "tenant", "exported_namespace": ""},
					want:   map[string]string{"namespace": "tenant", "exported_namespace": ""},
				},
			} {
				t.Run(test.name, func(t *testing.T) {
					metric := &clientmodel.Metric{Gauge: &clientmodel.Gauge{Value: proto.Float64(1024)}}
					for name, value := range test.labels {
						metric.Label = append(metric.Label, &clientmodel.LabelPair{Name: proto.String(name), Value: proto.String(value)})
					}
					metric.Label = append(metric.Label,
						&clientmodel.LabelPair{Name: proto.String("persistentvolumeclaim"), Value: proto.String("disk")},
						&clientmodel.LabelPair{Name: proto.String("optional"), Value: proto.String("")},
					)
					other := &clientmodel.Metric{Label: []*clientmodel.LabelPair{
						{Name: proto.String("namespace"), Value: proto.String("openshift-cnv")},
						{Name: proto.String("exported_namespace"), Value: proto.String("other-tenant")},
					}}
					expectedOther := &clientmodel.Metric{Label: []*clientmodel.LabelPair{
						{Name: proto.String("namespace"), Value: proto.String("other-tenant")},
						{Name: proto.String("exported_namespace"), Value: proto.String("other-tenant")},
					}}
					family := &clientmodel.MetricFamily{Name: proto.String(name), Metric: []*clientmodel.Metric{metric, other}}
					for range 2 {
						ok, err := RestoreCDIPVCNamespace(family)
						require.NoError(t, err)
						require.True(t, ok)
						require.Equal(t, name, family.GetName())
						require.Equal(t, 1024.0, metric.GetGauge().GetValue())
						require.Equal(t, expectedOther, other)
						want := map[string]string{"persistentvolumeclaim": "disk", "optional": ""}
						for name, value := range test.want {
							want[name] = value
						}
						got := make(map[string]string)
						for _, label := range metric.Label {
							require.NotContains(t, got, label.GetName(), "duplicate label")
							got[label.GetName()] = label.GetValue()
						}
						require.Equal(t, want, got)
					}
				})
			}
		})
	}
}

func TestRestoreCDIPVCNamespaceLeavesUnrelatedMetrics(t *testing.T) {
	for _, name := range []string{
		"kube_persistentvolumeclaim_resource_requests_storage_bytes",
		"kubevirt_cdi_storageprofile_info",
		"kubevirt_cdi_pvc_unrelated_bytes",
	} {
		t.Run(name, func(t *testing.T) {
			family := &clientmodel.MetricFamily{Name: proto.String(name), Metric: []*clientmodel.Metric{{
				Label: []*clientmodel.LabelPair{
					{Name: proto.String("namespace"), Value: proto.String("original")},
					{Name: proto.String("exported_namespace"), Value: proto.String("other")},
				},
			}}}
			original := proto.Clone(family)
			ok, err := RestoreCDIPVCNamespace(family)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, original, family)
		})
	}
}
