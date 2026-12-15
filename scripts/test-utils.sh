#!/bin/bash
# Copyright (c) 2024 Red Hat, Inc.
# Copyright Contributors to the Open Cluster Management project

WORKDIR="$(
  cd "$(dirname "$0")" || exit
  pwd -P
)"

# Gets version from the component version without the z, i.e 2.11
VERSION=$(awk -F '.' '{ print $1"."$2 }' <"$WORKDIR"/../COMPONENT_VERSION)

# Returns the image tag suffix used for ACM-hosted component images.
#
# Prefer the floating latest-<version> tag published by the component image
# mirror jobs (openshift/release#89912). Those jobs replaced the timestamped
# snapshot tags, which stopped being published in Oct 2026. Fall back to the
# legacy snapshot lookup for branches that have no mirror jobs yet.
get_latest_acm_snapshot() {
  SNAPSHOT_RELEASE=${SNAPSHOT_RELEASE:=$VERSION}
  MIRROR_TAG="latest-${SNAPSHOT_RELEASE}"

  # Only switch when every component image resolved via mco-imageTagSuffix has
  # the mirror tag; a partial set would leave pods in ImagePullBackOff. This
  # covers the images MCO renders plus the hub's images-list ConfigMap used by
  # the endpoint operator. memcached-exporter is temporarily excluded because
  # its quay repository is private; add it back once it is public.
  MIRROR_READY=true
  for repo in \
    kube-rbac-proxy thanos observatorium observatorium-operator \
    prometheus-alertmanager thanos-receive-controller grafana \
    grafana-dashboard-loader multicluster-observability-operator \
    rbac-query-proxy endpoint-monitoring-operator metrics-collector \
    multicluster-observability-addon kube-state-metrics node-exporter \
    prometheus prometheus-operator prometheus-config-reloader \
    obo-prometheus-operator; do
    if ! curl -s "https://quay.io/api/v1/repository/stolostron/${repo}/tag/?filter_tag_name=like:${MIRROR_TAG}&limit=5&onlyActiveTags=true" |
      jq -e --arg t "${MIRROR_TAG}" 'any(.tags[]?; .name == $t)' >/dev/null 2>&1; then
      MIRROR_READY=false
      break
    fi
  done

  if [[ ${MIRROR_READY} == "true" ]]; then
    echo "${MIRROR_TAG}"
    return
  fi

  # matches:
  # version number (i.e 2.11)
  # z version 1-2 digits
  # -SNAPSHOT
  MATCH=$SNAPSHOT_RELEASE".\d{1,2}-SNAPSHOT"
  LATEST_SNAPSHOT=$(curl -s "https://quay.io/api/v1/repository/stolostron/multicluster-observability-operator/tag/?filter_tag_name=like:$SNAPSHOT_RELEASE&limit=100" | jq --arg MATCH "$MATCH" '.tags[] | select(.name | match($MATCH; "i")  ).name' | sort -r --version-sort | head -n 1)

  # trim the leading and tailing quotes
  LATEST_SNAPSHOT="${LATEST_SNAPSHOT#\"}"
  LATEST_SNAPSHOT="${LATEST_SNAPSHOT%\"}"

  # try previous version if none were found.
  # this makes builds work during branching times.
  # we only go back once
  if [[ -z $LATEST_SNAPSHOT ]] && [[ -z ${PREVIOUS_VERSION:-} ]]; then
    PREVIOUS_VERSION=$(bc -l <<<"$SNAPSHOT_RELEASE-0.01")
    echo >&2 "****WARNING**** Attempting to use previous ACM version $PREVIOUS_VERSION as no snapshots found for $SNAPSHOT_RELEASE"
    LATEST_SNAPSHOT=$(SNAPSHOT_RELEASE=$PREVIOUS_VERSION get_latest_acm_snapshot)
  fi

  if [[ -z $LATEST_SNAPSHOT ]]; then
    echo >&2 "****ERROR**** Unable to find ACM image for release: $SNAPSHOT_RELEASE"
  fi

  echo "${LATEST_SNAPSHOT}"
}

get_latest_mce_snapshot() {
  SNAPSHOT_RELEASE=${SNAPSHOT_RELEASE:=$VERSION}
  # matches:
  # version number (i.e 2.11)
  # z version 1-2 digits
  # -SNAPSHOT
  MATCH=$SNAPSHOT_RELEASE".\d{1,2}-SNAPSHOT"
  LATEST_SNAPSHOT=$(curl -s "https://quay.io/api/v1/repository/stolostron/registration/tag/?filter_tag_name=like:$SNAPSHOT_RELEASE&limit=100" | jq --arg MATCH "$MATCH" '.tags[] | select(.name | match($MATCH; "i")  ).name' | sort -r --version-sort | head -n 1)

  # trim the leading and tailing quotes
  LATEST_SNAPSHOT="${LATEST_SNAPSHOT#\"}"
  LATEST_SNAPSHOT="${LATEST_SNAPSHOT%\"}"

  # try previous version if none were found.
  # this makes builds work during branching times.
  # we only go back once
  if [[ -z $LATEST_SNAPSHOT ]] && [[ -z ${PREVIOUS_VERSION:-} ]]; then
    PREVIOUS_VERSION=$(bc -l <<<"$SNAPSHOT_RELEASE-0.01")
    echo >&2 "****WARNING**** Attempting to use previous MCE version $PREVIOUS_VERSION as no snapshots found for $SNAPSHOT_RELEASE"
    LATEST_SNAPSHOT=$(SNAPSHOT_RELEASE=$PREVIOUS_VERSION get_latest_mce_snapshot)
  fi

  if [[ -z $LATEST_SNAPSHOT ]]; then
    echo >&2 "****ERROR**** Unable to find MCE image for release: $SNAPSHOT_RELEASE"
  fi

  echo "${LATEST_SNAPSHOT}"
}
