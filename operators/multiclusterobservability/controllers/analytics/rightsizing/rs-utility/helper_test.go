// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rsutility

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestRightSizingFlagsWithDefaults(t *testing.T) {
	tests := []struct {
		name string
		// stored holds the flags set in the CR, by kind; a missing kind is omitted.
		stored map[string]bool
		want   RightSizingFlags
	}{
		{
			name: "all omitted turns every kind on",
			want: RightSizingFlags{Namespace: true, Virtualization: true, Workload: true, Pod: true},
		},
		{
			// With the next case, every pair of kinds differs once, so a swapped field fails.
			name:   "all set, first mix",
			stored: map[string]bool{"namespace": true, "virtualization": false, "workload": false, "pod": true},
			want:   RightSizingFlags{Namespace: true, Pod: true},
		},
		{
			name:   "all set, second mix",
			stored: map[string]bool{"namespace": true, "virtualization": false, "workload": true, "pod": false},
			want:   RightSizingFlags{Namespace: true, Workload: true},
		},
		{
			name:   "omitted workload and pod follow namespace off",
			stored: map[string]bool{"namespace": false, "virtualization": true},
			want:   RightSizingFlags{Virtualization: true},
		},
		{
			name:   "omitted namespace is on",
			stored: map[string]bool{"virtualization": false, "workload": false, "pod": false},
			want:   RightSizingFlags{Namespace: true},
		},
		{
			name:   "omitted virtualization is on",
			stored: map[string]bool{"namespace": false, "workload": false, "pod": false},
			want:   RightSizingFlags{Virtualization: true},
		},
		{
			name:   "omitted workload follows namespace on",
			stored: map[string]bool{"namespace": true, "virtualization": false, "pod": false},
			want:   RightSizingFlags{Namespace: true, Workload: true},
		},
		{
			name:   "omitted pod follows namespace, not workload",
			stored: map[string]bool{"namespace": false, "virtualization": false, "workload": true},
			want:   RightSizingFlags{Workload: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := &unstructured.Unstructured{Object: map[string]any{}}
			for kind, on := range tt.stored {
				require.NoError(t, unstructured.SetNestedField(u.Object, on, "spec", "capabilities", "platform", "analytics", kind+"RightSizingRecommendation", "enabled"))
			}
			got, found := RightSizingFlagsWithDefaults(u)
			require.Equal(t, tt.want, got)
			_, ns := tt.stored["namespace"]
			_, virt := tt.stored["virtualization"]
			_, workload := tt.stored["workload"]
			_, pod := tt.stored["pod"]
			require.Equal(t, RightSizingFlags{Namespace: ns, Virtualization: virt, Workload: workload, Pod: pod}, found)
		})
	}
}

func TestRightSizingFlagsAnyEnabled(t *testing.T) {
	require.False(t, RightSizingFlags{}.AnyEnabled())
	for _, flags := range []RightSizingFlags{{Namespace: true}, {Virtualization: true}, {Workload: true}, {Pod: true}} {
		require.True(t, flags.AnyEnabled(), "%+v", flags)
	}
}
