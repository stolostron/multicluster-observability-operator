# Copyright (c) 2021 Red Hat, Inc.
# Copyright Contributors to the Open Cluster Management project

DAHSBOARDS_DIR = ../../operators/multiclusterobservability/manifests/base/grafana
PLATFORM_DASH_DIR = $(DAHSBOARDS_DIR)/platform-mcoa
HCP_DASH_DIR = $(DAHSBOARDS_DIR)/hcp-mcoa
ALERTS_DASH_DIR = $(DAHSBOARDS_DIR)/alerts
VIRTUALIZATION_DASH_DIR = $(DAHSBOARDS_DIR)/virtualization
ANALYTICS_DASH_DIR = $(DAHSBOARDS_DIR)/analytics
INSPECTOR_DASH_DIR = ../../operators/multiclusterobservability/manifests/base/metrics-inspector

TMPDIR := $(shell mktemp -d)

.PHONY: check-metrics check-platform-metrics check-hcp-metrics check-uwl-hcp-etcd-metrics check-uwl-hcp-apiserver-metrics check-alerts-metrics check-virtualization-metrics check-analytics-metrics check-metrics-inspector-metrics clean-tmpdir
check-metrics: check-platform-metrics check-hcp-metrics check-uwl-hcp-etcd-metrics check-uwl-hcp-apiserver-metrics check-alerts-metrics check-virtualization-metrics check-analytics-metrics check-metrics-inspector-metrics clean-tmpdir

check-platform-metrics: 
	@echo "--> Checking platform metrics:"
	@$(CURDIR)/scripts/extract-dashboards-metrics.sh -d $(PLATFORM_DASH_DIR) | tr '\n' ',' > $(TMPDIR)/dash-metrics
	@go run cmd/dashcheck/main.go --scrape-configs=$(PLATFORM_DASH_DIR)/scrape-config.yaml \
		--ignored-scrapeconfig-metrics=node_accelerator_card_info \
		--dashboard-metrics=$$(cat $(TMPDIR)/dash-metrics)
	@cat $(PLATFORM_DASH_DIR)/prometheus-rule.yaml | yq '.spec' | promtool check rules
	@go run cmd/rulescheck/main.go --scrape-configs=$(PLATFORM_DASH_DIR)/scrape-config.yaml \
		--rules=$(PLATFORM_DASH_DIR)/prometheus-rule.yaml \
		--ignored-rules-missing-definition=cluster_health_components_map \
		--ignore-duplicated-rules=namespace_workload_pod:kube_pod_owner:relabel
	@rm -d $(TMPDIR)/dash-metrics

check-hcp-metrics: 
	@echo "--> Checking hcp metrics:"
	@$(CURDIR)/scripts/extract-dashboards-metrics.sh -d $(HCP_DASH_DIR) | tr '\n' ',' > $(TMPDIR)/dash-metrics
	@go run cmd/dashcheck/main.go --scrape-configs=$(HCP_DASH_DIR)/scrape-config.yaml \
		--dashboard-metrics=$$(cat $(TMPDIR)/dash-metrics) \
		--ignored-dashboard-metrics=$(HUB_RULES) \
		--additional-scrape-configs=$(PLATFORM_DASH_DIR)/scrape-config.yaml
	@go run cmd/rulescheck/main.go --scrape-configs=$(HCP_DASH_DIR)/scrape-config.yaml \
	@rm -d $(TMPDIR)/dash-metrics

check-uwl-hcp-etcd-metrics: 
	@echo "--> Checking uwl hcp metrics:"
	@$(CURDIR)/scripts/extract-dashboards-metrics.sh -f $(PLATFORM_DASH_DIR)/dash-k8s-etcd.yaml | tr '\n' ',' > $(TMPDIR)/dash-metrics
	@go run cmd/dashcheck/main.go --scrape-configs=$(PLATFORM_DASH_DIR)/scrape-config-uwl-hcp-etcd.yaml \
		--dashboard-metrics=$$(cat $(TMPDIR)/dash-metrics) 
	@cat $(PLATFORM_DASH_DIR)/prometheus-rule-uwl-hcp-etcd.yaml | yq '.spec' | promtool check rules
	@go run cmd/rulescheck/main.go --scrape-configs=$(PLATFORM_DASH_DIR)/scrape-config-uwl-hcp-etcd.yaml \
		--rules=$(PLATFORM_DASH_DIR)/prometheus-rule-uwl-hcp-etcd.yaml 
	@rm -d $(TMPDIR)/dash-metrics

check-uwl-hcp-apiserver-metrics: 
	@echo "--> Checking uwl apiserver metrics:"
	@$(CURDIR)/scripts/extract-dashboards-metrics.sh -f $(PLATFORM_DASH_DIR)/dash-k8s-apiserver.yaml | tr '\n' ',' > $(TMPDIR)/dash-metrics
	@go run cmd/dashcheck/main.go --scrape-configs=$(PLATFORM_DASH_DIR)/scrape-config-uwl-hcp-apiserver.yaml \
		--ignored-scrapeconfig-metrics=apiserver_request_duration_seconds:histogram_quantile_99 \
		--dashboard-metrics=$$(cat $(TMPDIR)/dash-metrics) 
	@cat $(PLATFORM_DASH_DIR)/prometheus-rule-uwl-hcp-apiserver.yaml | yq '.spec' | promtool check rules
	@go run cmd/rulescheck/main.go --scrape-configs=$(PLATFORM_DASH_DIR)/scrape-config-uwl-hcp-apiserver.yaml \
		--rules=$(PLATFORM_DASH_DIR)/prometheus-rule-uwl-hcp-apiserver.yaml 
	@rm -d $(TMPDIR)/dash-metrics

check-alerts-metrics: 
	@echo "--> Checking alert metrics:"
	@$(CURDIR)/scripts/extract-dashboards-metrics.sh -d $(ALERTS_DASH_DIR) | tr '\n' ',' > $(TMPDIR)/dash-metrics
	@go run cmd/dashcheck/main.go --scrape-configs=$(ALERTS_DASH_DIR)/scrape-config.yaml \
		--dashboard-metrics=$$(cat $(TMPDIR)/dash-metrics) \
		--ignored-dashboard-metrics=$(HUB_RULES) \
		--additional-scrape-configs=$(PLATFORM_DASH_DIR)/scrape-config.yaml
	@rm -d $(TMPDIR)/dash-metrics

# These PVC sizing inputs are consumed by the addon's Perses dashboard, not the local Grafana dashboards.
PVC_SIZING_METRICS = kube_persistentvolumeclaim_resource_requests_storage_bytes,kubevirt_cdi_pvc_allocated_size_bytes,kubevirt_cdi_pvc_filesystem_overhead_bytes,kubevirt_cdi_pvc_original_requested_size_bytes,kubevirt_cdi_storageprofile_info,kubevirt_vm_disk_allocated_size_bytes

check-virtualization-metrics: 
	@echo "--> Checking virtualization metrics:"
	@$(CURDIR)/scripts/extract-dashboards-metrics.sh -d $(VIRTUALIZATION_DASH_DIR) --preprocess "sed 's/\$${status:raw}/1/g; s/\$$operator_health/==1/g; s/\$$days_in_status_gt/0/g; s/\$$days_in_status_lt/0/g'" | tr '\n' ',' > $(TMPDIR)/dash-metrics
	# Memory domain and HCO overcommit metrics are used by Perses dashboards in multicluster-observability-addon.
	@go run cmd/dashcheck/main.go --scrape-configs=$(VIRTUALIZATION_DASH_DIR)/scrape-config.yaml \
		--dashboard-metrics=$$(cat $(TMPDIR)/dash-metrics)$(PVC_SIZING_METRICS) \
		--additional-scrape-configs=$(PLATFORM_DASH_DIR)/scrape-config.yaml,$(ALERTS_DASH_DIR)/scrape-config.yaml \
		--ignored-scrapeconfig-metrics=container_memory_rss,node_memory_SwapFree_bytes,node_memory_SwapTotal_bytes,node_pressure_memory_waiting_seconds_total,kube_pod_resource_request,kube_pod_labels,kubevirt_vmi_launcher_memory_overhead_bytes,kubevirt_vmi_memory_domain_bytes,kubevirt_hco_memory_overcommit_percentage
	@rm -d $(TMPDIR)/dash-metrics

check-analytics-metrics: 
	@echo "--> Checking analytics metrics:"
	@$(CURDIR)/scripts/extract-dashboards-metrics.sh -d $(ANALYTICS_DASH_DIR) --preprocess "sed 's/\$$days/5m/g'"  | tr '\n' ',' > $(TMPDIR)/dash-metrics
	@go run cmd/dashcheck/main.go --scrape-configs=$(ANALYTICS_DASH_DIR)/scrape-config.yaml \
		--dashboard-metrics=$$(cat $(TMPDIR)/dash-metrics) \
		--additional-scrape-configs=$(PLATFORM_DASH_DIR)/scrape-config.yaml
	@rm -d $(TMPDIR)/dash-metrics

check-metrics-inspector-metrics: 
	@echo "--> Checking metrics inspector metrics:"
	@$(CURDIR)/scripts/extract-dashboards-metrics.sh -d $(INSPECTOR_DASH_DIR) | tr '\n' ',' > $(TMPDIR)/dash-metrics
	@go run cmd/dashcheck/main.go --scrape-configs=$(INSPECTOR_DASH_DIR)/scrape-config.yaml \
		--dashboard-metrics=$$(cat $(TMPDIR)/dash-metrics) \
		--ignored-dashboard-metrics=cardinality_estimate,cardinality_churn_ratio,kube_pod_info \
		--ignored-scrapeconfig-metrics=thanos_bucket_last_sync_timestamp_seconds,thanos_bucket_sync_errors_total,thanos_bucket_syncs_total,cardinality_estimator_deduplicated_series_total,cardinality_estimator_ingested_series_total,cardinality_estimator_push_errors_total,cardinality_estimator_write_requests_total,cardinality_estimator_last_push_timestamp_seconds,cardinality_estimator_pushed_series_total,cardinality_estimator_push_success_total,cardinality_estimator_write_errors_total
	@rm -d $(TMPDIR)/dash-metrics

clean-tmpdir:
	@if [ -n "$(TMPDIR)" ] && [ -d "$(TMPDIR)" ]; then \
		rm -r "$(TMPDIR)"; \
		echo "Temporary directory $(TMPDIR) removed."; \
	fi
