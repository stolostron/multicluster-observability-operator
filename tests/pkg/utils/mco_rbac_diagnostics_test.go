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
  "-n open-cluster-management get pods -l name=multiclusterhub-operator -o name")
    printf '%s\n' pod/mch-first pod/mch-second
    ;;
  "-n open-cluster-management get pods -l name=multiclusterhub-operator -o custom-columns="*)
    echo 'test-mch-image@sha256:test-digest'
    ;;
  "-n open-cluster-management get lease multicloudhub-operator-lock -o custom-columns="*)
    echo 'mch-second_lease-owner'
    ;;
  "-n open-cluster-management logs pod/mch-first --all-containers=true --prefix=true --timestamps=true --tail=-1")
    if [ "$MCO_TEST_BINDING_MISSING" = true ]; then
      echo 'first replica log unavailable' >&2
      exit 1
    fi
    echo '[pod/mch-first/mch] 2026-12-08T12:00:00Z first replica log'
    ;;
  "-n open-cluster-management logs pod/mch-second --all-containers=true --prefix=true --timestamps=true --tail=-1")
    echo '[pod/mch-second/mch] 2026-12-08T12:00:00Z reconciling resources'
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
			assert.Contains(t, string(output), string(artifact))
			assert.Contains(t, string(artifact), "operatorgroups.operators.coreos.com in kubernetes-operators?\nno")
			assert.Contains(t, string(artifact), "subscriptions.operators.coreos.com in kubernetes-operators?\nyes")
			assert.Contains(t, string(artifact), tc.wantRBAC)
			assert.Contains(t, string(artifact), "test-mch-image@sha256:test-digest")
			assert.Contains(t, string(artifact), "mch-second_lease-owner")

			mchPath := filepath.Join(artifactDir, "mch-"+tc.phase+".log")
			mchLogs, err := os.ReadFile(mchPath)
			require.NoError(t, err)
			assert.Contains(t, string(output), mchPath)
			assert.NotContains(t, string(output), "reconciling resources")
			assert.Contains(t, string(mchLogs), "[pod/mch-second/mch] 2026-12-08T12:00:00Z reconciling resources")
			if tc.bindingMissing == "true" {
				assert.Contains(t, string(mchLogs), "first replica log unavailable")
				assert.Contains(t, string(mchLogs), "Could not collect all logs for pod/mch-first")
			} else {
				assert.Contains(t, string(mchLogs), "[pod/mch-first/mch] 2026-12-08T12:00:00Z first replica log")
			}
		})
	}
}
