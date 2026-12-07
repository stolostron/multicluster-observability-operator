#!/usr/bin/env bash

# Copyright (c) Red Hat, Inc.
# Copyright Contributors to the Open Cluster Management project
# Licensed under the Apache License 2.0

set -euo pipefail

case "${1:-}" in
  post-upgrade | managed-logging-failure) phase=$1 ;;
  *)
    echo "Usage: $0 post-upgrade|managed-logging-failure" >&2
    exit 2
    ;;
esac

hub_namespace=open-cluster-management
loki_namespace=kubernetes-operators
mco_sa="system:serviceaccount:$hub_namespace:multicluster-observability-operator"
binding="$hub_namespace:multicluster-observability-operator:multicluster-observability-operator"
oc_cmd=(oc --request-timeout=8s)

log_rbac() {
  local resource role
  echo "MCO Loki installation RBAC ($phase)"
  for resource in operatorgroups.operators.coreos.com subscriptions.operators.coreos.com; do
    echo "Can $mco_sa create $resource in $loki_namespace?"
    "${oc_cmd[@]}" auth can-i create "$resource" -n "$loki_namespace" --as="$mco_sa" || true
  done

  echo "MCO ClusterRoleBinding $binding"
  if "${oc_cmd[@]}" get clusterrolebinding "$binding" -o yaml; then
    if role=$("${oc_cmd[@]}" get clusterrolebinding "$binding" -o 'jsonpath={.roleRef.name}') && [[ -n $role ]]; then
      echo "MCO ClusterRole $role"
      "${oc_cmd[@]}" get clusterrole "$role" -o yaml || true
    fi
  fi

  echo "MCH pod images"
  "${oc_cmd[@]}" -n "$hub_namespace" get pods -l name=multiclusterhub-operator \
    -o 'custom-columns=POD:.metadata.name,IMAGE:.status.containerStatuses[*].image,IMAGEID:.status.containerStatuses[*].imageID' || true

  echo "Recent MCH log entries related to MCO and RBAC"
  "${oc_cmd[@]}" -n "$hub_namespace" logs deployment/multiclusterhub-operator --since=30m --tail=500 |
    grep -Ei 'multicluster-observability-operator|skipping update of resource|partial installer labels|failed to (create|update) resource|forbidden' || true
}

if [[ -n ${ARTIFACT_DIR:-} ]] && mkdir -p "$ARTIFACT_DIR"; then
  log_rbac 2>&1 | tee "$ARTIFACT_DIR/mco-rbac-$phase.log"
else
  log_rbac
fi
