// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package utils

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCORBACDiagnostics(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "oc"), []byte(`#!/bin/sh
shift
case "$*" in
  "auth can-i create operatorgroups.operators.coreos.com -n kubernetes-operators --as=system:serviceaccount:open-cluster-management:multicluster-observability-operator")
    echo no
    exit 1
    ;;
  "auth can-i create subscriptions.operators.coreos.com -n kubernetes-operators --as=system:serviceaccount:open-cluster-management:multicluster-observability-operator")
    echo yes
    ;;
  "get clusterrolebinding "*" -o yaml")
    if [ "$MCO_TEST_BINDING_MISSING" = true ]; then
      echo 'ClusterRoleBinding not found' >&2
      exit 1
    fi
    echo 'kind: ClusterRoleBinding'
    ;;
  "get clusterrolebinding "*" -o jsonpath={.roleRef.name}")
    echo 'role-from-binding'
    ;;
  "get clusterrole role-from-binding -o yaml")
    echo 'kind: ClusterRole'
    ;;
  "-n open-cluster-management get pods -l name=multiclusterhub-operator "*)
    echo 'test-mch-image@sha256:test-digest'
    ;;
  "-n open-cluster-management logs deployment/multiclusterhub-operator "*)
    echo 'Skipping update of resource not managed by this operator'
    echo 'unrelated log line'
    ;;
  *) echo "Unexpected oc arguments: $*" >&2; exit 2 ;;
esac
`), 0o700))

	for _, tc := range []struct {
		phase          string
		bindingMissing string
		wantRBAC       string
	}{
		{"post-upgrade", "false", "MCO ClusterRole role-from-binding"},
		{"managed-logging-failure", "true", "ClusterRoleBinding not found"},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			artifactDir := t.TempDir()
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("ARTIFACT_DIR", artifactDir)
			t.Setenv("MCO_TEST_BINDING_MISSING", tc.bindingMissing)
			cmd := exec.CommandContext(t.Context(), "bash", "../../../cicd-scripts/log-mco-rbac.sh", tc.phase)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", output)
			artifact, err := os.ReadFile(filepath.Join(artifactDir, "mco-rbac-"+tc.phase+".log"))
			require.NoError(t, err)
			assert.Equal(t, output, artifact)
			assert.Contains(t, string(artifact), "operatorgroups.operators.coreos.com in kubernetes-operators?\nno")
			assert.Contains(t, string(artifact), "subscriptions.operators.coreos.com in kubernetes-operators?\nyes")
			assert.Contains(t, string(artifact), tc.wantRBAC)
			assert.Contains(t, string(artifact), "test-mch-image@sha256:test-digest")
			assert.Contains(t, string(artifact), "Skipping update of resource not managed by this operator")
			assert.NotContains(t, string(artifact), "unrelated log line")
		})
	}
}
