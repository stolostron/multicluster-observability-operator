# Copyright (c) 2021 Red Hat, Inc.
# Copyright Contributors to the Open Cluster Management project

-include /opt/build-harness/Makefile.prow
include .bingo/Variables.mk

FILES_TO_FMT ?= $(shell find . -path ./vendor -prune -o -name '*.deepcopy.go' -prune -o -name '*.go' -print)
TMP_DIR := $(shell pwd)/tmp
BIN_DIR ?= $(TMP_DIR)/bin
export PATH := $(BIN_DIR):$(PATH)
GIT ?= $(shell which git)

# Support gsed on OSX (installed via brew), falling back to sed. On Linux
# systems gsed won't be installed, so will use sed as expected.
export SED ?= $(shell which gsed 2>/dev/null || which sed)

XARGS ?= $(shell which gxargs 2>/dev/null || which xargs)
GREP ?= $(shell which ggrep 2>/dev/null || which grep)

# Setting SHELL to bash allows bash commands to be executed by recipes.
# This is a requirement for 'setup-envtest.sh' in the test target.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

##@ General

# The help target prints out all targtoolsets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk commands is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php
.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: check-git
check-git:
ifneq ($(GIT),)
	@test -x $(GIT) || (echo >&2 "No git executable binary found at $(GIT)."; exit 1)
else
	@echo >&2 "No git binary found."; exit 1
endif

.PHONY: deps
deps: ## Ensures fresh go.mod and go.sum.
	@go mod tidy
	@go mod verify
	@go mod vendor

.PHONY: go-format
go-format: ## Formats Go code including imports.
go-format: $(GOLANGCI_LINT)
	@echo ">> formatting go code"
	@$(GOLANGCI_LINT) fmt

.PHONY: shell-format
shell-format: $(SHFMT) ## Formats shell code.
	@echo ">> formatting shell scripts"
	@$(SHFMT) -i 2 -ci -w -s $(shell find . -type f -name "*.sh" -not -path "*vendor*" -not -path "tmp/*")

.PHONY: format
format: ## Formats code including imports.
format: go-format shell-format

define require_clean_work_tree
	@git update-index -q --ignore-submodules --refresh

	@if ! git diff-files --quiet --ignore-submodules --; then \
		echo >&2 "cannot $1: you have unstaged changes."; \
		git diff -r --ignore-submodules -- >&2; \
		echo >&2 "Please commit or stash them."; \
		exit 1; \
	fi

	@if ! git diff-index --cached --quiet HEAD --ignore-submodules --; then \
		echo >&2 "cannot $1: your index contains uncommitted changes."; \
		git diff --cached -r --ignore-submodules HEAD -- >&2; \
		echo >&2 "Please commit or stash them."; \
		exit 1; \
	fi

endef

.PHONY: verify-containerfile-labels
verify-containerfile-labels: ## Verify Containerfile.operator RHEL version consistency
	@echo ">> verifying Containerfile.operator label consistency"
	@./scripts/verify-containerfile-labels.sh

# PROTIP:
# Add
#      --cpu-profile-path string   Path to CPU profile output file
#      --mem-profile-path string   Path to memory profile output file
# to debug big allocations during linting.
.PHONY: lint
lint: check-git deps format go-lint verify-containerfile-labels $(FAILLINT) ## Applies all linting and formating checks
	$(call require_clean_work_tree,'detected files without copyright, run make lint and commit changes')
	@echo ">> verifying modules being imported"
	@$(FAILLINT) -paths "github.com/prometheus/tsdb=github.com/prometheus/prometheus/tsdb,\
github.com/prometheus/prometheus/pkg/testutils=github.com/thanos-io/thanos/pkg/testutil,\
github.com/prometheus/client_golang/prometheus.{DefaultGatherer,DefBuckets,NewUntypedFunc,UntypedFunc},\
github.com/prometheus/client_golang/prometheus.{NewCounter,NewCounterVec,NewCounterVec,NewGauge,NewGaugeVec,NewGaugeFunc,\
NewHistorgram,NewHistogramVec,NewSummary,NewSummaryVec}=github.com/prometheus/client_golang/prometheus/promauto.{NewCounter,\
NewCounterVec,NewCounterVec,NewGauge,NewGaugeVec,NewGaugeFunc,NewHistorgram,NewHistogramVec,NewSummary,NewSummaryVec},\
github.com/NYTimes/gziphandler.{GzipHandler}=github.com/klauspost/compress/gzhttp.{GzipHandler},\
io/ioutil.{Discard,NopCloser,ReadAll,ReadDir,ReadFile,TempDir,TempFile,Writefile}" ./operators/... ./collectors/... ./metrics-inspector/... ./loaders/... ./proxy/...
	@$(FAILLINT) -paths "fmt.{Print,Println}" -ignore-tests ./operators/... ./collectors/... ./metrics-inspector/... ./loaders/... ./proxy/...
	@echo ">> examining all of the Go files"
	@go vet -stdmethods=false ./...
	@echo ">> linting all of the Go files GOGC=${GOGC}"
	@echo ">> ensuring Copyright headers"
	@go run ./scripts/copyright
	$(call require_clean_work_tree,'detected files without copyright, run make lint and commit changes')

.PHONY: go-lint
go-lint: $(GOLANGCI_LINT) ## Run the golangci linter
	@$(GOLANGCI_LINT) run

.PHONY: check-metrics
check-metrics:
	@$(MAKE) -C cicd-scripts/metrics check-metrics

.PHONY: download-crds
download-crds: ## Download OBO CRDs.
	@./tools/download-rhobs-crds.sh

.PHONY: unit-tests ## Run all unit tests.
unit-tests: unit-tests-operators unit-tests-loaders unit-tests-proxy unit-tests-collectors unit-tests-metrics-inspector unit-tests-utils

.PHONY: unit-tests-operators
unit-tests-operators: ## Run operators unit tests only.
	go test -race ${VERBOSE} `go list ./operators/... | $(GREP) -v test`

.PHONY: unit-tests-loaders
unit-tests-loaders: ## Run loaders unit tests only.
	go test -race ${VERBOSE} `go list ./loaders/... | $(GREP) -v test`

.PHONY: unit-tests-proxy
unit-tests-proxy: ## Run proxy uni tests only.
	go test -race ${VERBOSE} `go list ./proxy/... | $(GREP) -v test`

.PHONY: unit-tests-collectors
unit-tests-collectors: ## Run collectors unit tests only. 
	go test -race ${VERBOSE} `go list ./collectors/... | $(GREP) -v test`

.PHONY: unit-tests-metrics-inspector
unit-tests-metrics-inspector: ## Run metrics-inspector unit tests only.
	go test -race ${VERBOSE} `go list ./metrics-inspector/... | $(GREP) -v test`

.PHONY: unit-tests-utils
unit-tests-utils: ## Run test utility unit tests only.
	go test -race ${VERBOSE} ./tests/pkg/utils/...

.PHONY: integration-test-operators
integration-test-operators: ## Run operators integration tests.
	go test -tags integration -run=Integration ./operators/...

.PHONY: integration-test-proxy
integration-test-proxy: ## Run proxy integration tests.
	go test -tags=integration ./proxy/...

.PHONY: integration-test-loaders
integration-test-loaders: ## Run loaders integration tests.
	go test -tags=integration ./loaders/...

.PHONY: integration-test
integration-test: integration-test-operators integration-test-proxy integration-test-loaders ## Run all integration tests.

# Temporary catalog upgrade hook, disabled while the managed log store test applies RBAC directly.
.PHONY: e2e-tests
e2e-tests: tools ## Run E2E tests.
	@echo "Running e2e tests ..."
#	@CUSTOM_ACM_CATALOG_IMAGE="$${CUSTOM_ACM_CATALOG_IMAGE-quay.io/cameronmwall/acm-dev-catalog:managed-logstore-test}" \
#	 EXPECTED_MCH_OPERATOR_IMAGE="$${EXPECTED_MCH_OPERATOR_IMAGE-quay.io/cameronmwall/multiclusterhub-operator:managed-logstore-test}" \
#	 ./dev-scripts/upgrade-acm-catalog.sh
	@./cicd-scripts/run-e2e-tests.sh

.PHONY: e2e-tests-in-kind
ifeq ($(OPENSHIFT_CI),true)
e2e-tests-in-kind: $(KUSTOMIZE) ## Run E2E tests in a local kind cluster.
	@echo "Running e2e tests in KinD cluster..."
    # Set up environment specific to OpenShift CI
	@IS_KIND_ENV=true SED=$(SED) ./cicd-scripts/run-e2e-in-kind-via-prow.sh
else
e2e-tests-in-kind:
	@echo "Running e2e tests in KinD cluster..."
	@kind get kubeconfig --name hub > /tmp/hub.yaml
	@IS_KIND_ENV=true KUBECONFIG=/tmp/hub.yaml SED=$(SED) ./cicd-scripts/run-e2e-tests.sh
endif

##@ Build dependencies

# Creates a KinD cluster and sets the kubeconfig context to the cluster
.PHONY: kind-env
kind-env: $(KIND) ## Bootstrap Kind envinronment.
	@echo "Setting up KinD cluster"
	@./scripts/bootstrap-kind-env.sh
	@echo "Cluster has been created"
	$(KIND) export kubeconfig --name=hub
	kubectl label node hub-control-plane node-role.kubernetes.io/master=''

# Creates a KinD cluster with MCO deployed and sets the kubeconfig context to the cluster
# This fully prepares the environment for running e2e tests.
.PHONY: mco-kind-env
mco-kind-env: kind-env ## Prepare Kind environment for E2E tests.
	@echo "Local environment has been set up"
	@echo "Installing MCO"
	@$(KIND) get kubeconfig --name hub > /tmp/hub.yaml
	KUBECONFIG=/tmp/hub.yaml IS_KIND_ENV=true ./cicd-scripts/setup-e2e-tests.sh

.PHONY: tools
tools: $(KUSTOMIZE) $(KIND) $(GOJSONTOYAML) ## Install development and e2e tools.
	mkdir -p $(BIN_DIR)
	./scripts/install-binaries.sh install_binaries $(BIN_DIR)

.PHONY: install-envtest-deps
install-envtest-deps: ## Install env-test.
	@mkdir -p $(BIN_DIR)
	@./scripts/install-binaries.sh install_envtest_deps $(BIN_DIR)

.PHONY: install-check-metrics-deps
install-check-metrics-deps:
	@mkdir -p $(BIN_DIR)
	@./scripts/install-binaries.sh install_jq $(BIN_DIR)
	@./scripts/install-binaries.sh install_yq $(BIN_DIR)
	@./scripts/install-binaries.sh install_mimirtool $(BIN_DIR)
	@./scripts/install-binaries.sh install_promtool $(BIN_DIR)

##@ Multi-Cluster-Observability Operator

.PHONY: deploy
deploy:  ## Deploy controller to the K8s cluster specified in ~/.kube/config.
	@$(MAKE) -C operators/multiclusterobservability deploy

# UnDeploy controller from the configured Kubernetes cluster in ~/.kube/config
.PHONY: undeploy
undeploy: ## Undeploy controller from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	@$(MAKE) -C operators/multiclusterobservability undeploy

# Build the operator binary
.PHONY: build
build: ## Build manager binary.
	@$(MAKE) -C operators/multiclusterobservability build

CONTAINER_ENGINE ?= docker
PLATFORM ?= linux/amd64

# Build the docker image
.PHONY: docker-build
docker-build: ## Build docker image with the manager using private RHEL base images.
	@$(MAKE) -C operators/multiclusterobservability docker-build CONTAINER_ENGINE=$(CONTAINER_ENGINE) PLATFORM=$(PLATFORM)

# Build the docker image using a public image registry
.PHONY: docker-build-local
docker-build-local:  ## Build docker image with the manager using public UBI base images.
	@$(MAKE) -C operators/multiclusterobservability docker-build-local CONTAINER_ENGINE=$(CONTAINER_ENGINE) PLATFORM=$(PLATFORM)

# Push the docker image
.PHONY: docker-push
docker-push: ## Push docker image with the manager.
	@$(MAKE) -C operators/multiclusterobservability docker-push CONTAINER_ENGINE=$(CONTAINER_ENGINE)

##@ Dev image builds (public base images, no registry auth required)
# Registry and tag for dev image targets. Override for your own fork:
#   DEV_REGISTRY=quay.io/<you> DEV_TAG=my-dev make docker-build-dev-all
DEV_REGISTRY ?= quay.io/stolostron
DEV_TAG ?= dev

_dev_build = $(CONTAINER_ENGINE) build --platform=$(PLATFORM) -f $1 -t $(DEV_REGISTRY)/$2:$(DEV_TAG) .
_dev_push  = $(CONTAINER_ENGINE) push $(DEV_REGISTRY)/$1:$(DEV_TAG)

.PHONY: docker-build-dev-mco
docker-build-dev-mco: ## Build MCO operator dev image.
	$(call _dev_build,operators/multiclusterobservability/Dockerfile.dev,multicluster-observability-operator)

.PHONY: docker-push-dev-mco
docker-push-dev-mco: ## Push MCO operator dev image.
	$(call _dev_push,multicluster-observability-operator)

.PHONY: docker-build-push-dev-mco
docker-build-push-dev-mco: docker-build-dev-mco docker-push-dev-mco ## Build and push MCO operator dev image.

.PHONY: docker-build-dev-endpoint
docker-build-dev-endpoint: ## Build endpoint metrics operator dev image.
	$(call _dev_build,operators/endpointmetrics/Dockerfile.dev,endpoint-monitoring-operator)

.PHONY: docker-push-dev-endpoint
docker-push-dev-endpoint: ## Push endpoint metrics operator dev image.
	$(call _dev_push,endpoint-monitoring-operator)

.PHONY: docker-build-push-dev-endpoint
docker-build-push-dev-endpoint: docker-build-dev-endpoint docker-push-dev-endpoint ## Build and push endpoint metrics operator dev image.

.PHONY: docker-build-dev-metrics-collector
docker-build-dev-metrics-collector: ## Build metrics collector dev image.
	$(call _dev_build,collectors/metrics/Dockerfile.dev,metrics-collector)

.PHONY: docker-push-dev-metrics-collector
docker-push-dev-metrics-collector: ## Push metrics collector dev image.
	$(call _dev_push,metrics-collector)

.PHONY: docker-build-push-dev-metrics-collector
docker-build-push-dev-metrics-collector: docker-build-dev-metrics-collector docker-push-dev-metrics-collector ## Build and push metrics collector dev image.

.PHONY: docker-build-dev-rbac-proxy
docker-build-dev-rbac-proxy: ## Build RBAC query proxy dev image.
	$(call _dev_build,proxy/Dockerfile.dev,rbac-query-proxy)

.PHONY: docker-push-dev-rbac-proxy
docker-push-dev-rbac-proxy: ## Push RBAC query proxy dev image.
	$(call _dev_push,rbac-query-proxy)

.PHONY: docker-build-push-dev-rbac-proxy
docker-build-push-dev-rbac-proxy: docker-build-dev-rbac-proxy docker-push-dev-rbac-proxy ## Build and push RBAC query proxy dev image.

.PHONY: docker-build-dev-dashboard-loader
docker-build-dev-dashboard-loader: ## Build Grafana dashboard loader dev image.
	$(call _dev_build,loaders/dashboards/Dockerfile.dev,grafana-dashboard-loader)

.PHONY: docker-push-dev-dashboard-loader
docker-push-dev-dashboard-loader: ## Push Grafana dashboard loader dev image.
	$(call _dev_push,grafana-dashboard-loader)

.PHONY: docker-build-push-dev-dashboard-loader
docker-build-push-dev-dashboard-loader: docker-build-dev-dashboard-loader docker-push-dev-dashboard-loader ## Build and push Grafana dashboard loader dev image.

.PHONY: docker-build-dev-metrics-inspector
docker-build-dev-metrics-inspector: ## Build metrics inspector dev image.
	$(call _dev_build,metrics-inspector/Dockerfile.dev,metrics-inspector)

.PHONY: docker-push-dev-metrics-inspector
docker-push-dev-metrics-inspector: ## Push metrics inspector dev image.
	$(call _dev_push,metrics-inspector)

.PHONY: docker-build-push-dev-metrics-inspector
docker-build-push-dev-metrics-inspector: docker-build-dev-metrics-inspector docker-push-dev-metrics-inspector ## Build and push metrics inspector dev image.

.PHONY: docker-build-dev-all
docker-build-dev-all: docker-build-dev-mco docker-build-dev-endpoint docker-build-dev-metrics-collector docker-build-dev-rbac-proxy docker-build-dev-dashboard-loader docker-build-dev-metrics-inspector ## Build all component dev images.

.PHONY: docker-push-dev-all
docker-push-dev-all: docker-push-dev-mco docker-push-dev-endpoint docker-push-dev-metrics-collector docker-push-dev-rbac-proxy docker-push-dev-dashboard-loader docker-push-dev-metrics-inspector ## Push all component dev images.

.PHONY: docker-build-push-dev-all
docker-build-push-dev-all: docker-build-dev-all docker-push-dev-all ## Build and push all component dev images.

.PHONY: bundle
bundle: deps ## Generate bundle manifests and metadata, then validate generated files.
	$(MAKE) -C operators/multiclusterobservability bundle
