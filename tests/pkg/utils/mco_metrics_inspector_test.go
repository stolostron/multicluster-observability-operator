// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package utils

import (
	"strings"
	"testing"

	appv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestCheckDeploymentRolledOut(t *testing.T) {
	newDep := func(replicas *int32, generation int64, status appv1.DeploymentStatus) *appv1.Deployment {
		return &appv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "dep", Namespace: "ns", Generation: generation},
			Spec:       appv1.DeploymentSpec{Replicas: replicas},
			Status:     status,
		}
	}
	three := int32(3)

	testCases := map[string]struct {
		dep     *appv1.Deployment
		wantErr string
	}{
		"nil deployment": {
			dep:     nil,
			wantErr: "deployment is nil",
		},
		"generation not observed": {
			dep: newDep(&three, 2, appv1.DeploymentStatus{
				ObservedGeneration: 1, Replicas: 3, UpdatedReplicas: 3, ReadyReplicas: 3, AvailableReplicas: 3,
			}),
			wantErr: "observed generation 1 < generation 2",
		},
		"replicas not all updated": {
			dep: newDep(&three, 2, appv1.DeploymentStatus{
				ObservedGeneration: 2, Replicas: 3, UpdatedReplicas: 1, ReadyReplicas: 3, AvailableReplicas: 3,
			}),
			wantErr: "1/3 replicas updated",
		},
		"old replicas pending termination": {
			dep: newDep(&three, 2, appv1.DeploymentStatus{
				ObservedGeneration: 2, Replicas: 4, UpdatedReplicas: 3, ReadyReplicas: 3, AvailableReplicas: 3,
			}),
			wantErr: "1 old replicas pending termination",
		},
		"updated replica not available during scale-down": {
			dep: newDep(&three, 2, appv1.DeploymentStatus{
				ObservedGeneration: 2, Replicas: 4, UpdatedReplicas: 4, ReadyReplicas: 3, AvailableReplicas: 3,
			}),
			wantErr: "3/4 updated replicas available",
		},
		"updated replicas not ready": {
			dep: newDep(&three, 2, appv1.DeploymentStatus{
				ObservedGeneration: 2, Replicas: 3, UpdatedReplicas: 3, ReadyReplicas: 2, AvailableReplicas: 3,
			}),
			wantErr: "2/3 ready replicas",
		},
		"nil replicas defaults to one": {
			dep: newDep(nil, 1, appv1.DeploymentStatus{
				ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1,
			}),
		},
		"fully rolled out": {
			dep: newDep(&three, 2, appv1.DeploymentStatus{
				ObservedGeneration: 2, Replicas: 3, UpdatedReplicas: 3, ReadyReplicas: 3, AvailableReplicas: 3,
			}),
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			err := checkDeploymentRolledOut(tc.dep)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("expected error containing %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}
