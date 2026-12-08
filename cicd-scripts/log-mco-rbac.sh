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
mch_selector=name=multiclusterhub-operator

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
  "${oc_cmd[@]}" -n "$hub_namespace" get pods -l "$mch_selector" \
    -o 'custom-columns=POD:.metadata.name,IMAGE:.status.containerStatuses[*].image,IMAGEID:.status.containerStatuses[*].imageID' || true

  echo "MCH leader election lease"
  "${oc_cmd[@]}" -n "$hub_namespace" get lease multicloudhub-operator-lock \
    -o 'custom-columns=HOLDER:.spec.holderIdentity,RENEWED:.spec.renewTime' || true
}

log_mch() {
  local pods pod
  if ! pods=$("${oc_cmd[@]}" -n "$hub_namespace" get pods -l "$mch_selector" -o name); then
    return
  fi
  if [[ -z $pods ]]; then
    echo "No MCH pods found in $hub_namespace"
    return
  fi

  # Collect each replica separately so an unavailable pod does not hide the other logs.
  while IFS= read -r pod; do
    printf '\nMCH logs for %s\n' "$pod"
    "${oc_cmd[@]}" -n "$hub_namespace" logs "$pod" \
      --all-containers=true --prefix=true --timestamps=true --tail=-1 ||
      printf 'Could not collect all logs for %s\n' "$pod" >&2
  done <<<"$pods"
}

if [[ -n ${ARTIFACT_DIR:-} ]] && mkdir -p "$ARTIFACT_DIR"; then
  log_rbac 2>&1 | tee "$ARTIFACT_DIR/mco-rbac-$phase.log"
  mch_log="$ARTIFACT_DIR/mch-$phase.log"
  log_mch >"$mch_log" 2>&1
  printf 'MCH replica logs saved to %s\n' "$mch_log"
else
  log_rbac
  log_mch
fi
