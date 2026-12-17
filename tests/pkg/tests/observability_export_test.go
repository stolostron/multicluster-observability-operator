// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package tests

import (
	"context"
	"fmt"
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stolostron/multicluster-observability-operator/tests/pkg/kustomize"
	"github.com/stolostron/multicluster-observability-operator/tests/pkg/utils"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

var _ = Describe("", func() {
	BeforeEach(func() {
		cloudProvider := strings.ToLower(os.Getenv("CLOUD_PROVIDER"))
		if strings.Contains(cloudProvider, "ibmz") {
			Skip("skip on IMB-z as victoria-metrics image not available")
		}

		hubClient = utils.NewKubeClient(
			testOptions.HubCluster.ClusterServerURL,
			testOptions.KubeConfig,
			testOptions.HubCluster.KubeContext)

		dynClient = utils.NewKubeClientDynamic(
			testOptions.HubCluster.ClusterServerURL,
			testOptions.KubeConfig,
			testOptions.HubCluster.KubeContext)
	})

	JustBeforeEach(func() {
		Eventually(func() error {
			clusters, clusterError = utils.ListManagedClusters(testOptions)
			if clusterError != nil {
				return clusterError
			}
			return nil
		}, EventuallyTimeoutMinute*6, EventuallyIntervalSecond*5).Should(Succeed())
	})

	It(
		"RHACM4K-11170: Observability: Verify metrics would be exported to corp tools(2.5)(draft)[P2][Sev2][observability][Integration] Should have acm_remote_write_requests_total metrics with correct labels/value  @e2e (export/g0)",
		func() {
			By("Adding victoriametrics deployment/service/secret")
			yamlB, err := kustomize.Render(kustomize.Options{KustomizationPath: "../../../examples/export"})
			Expect(err).ToNot(HaveOccurred())
			Expect(
				utils.ApplyRetryOnConflict(
					testOptions.HubCluster.ClusterServerURL,
					testOptions.KubeConfig,
					testOptions.HubCluster.KubeContext,
					yamlB,
				)).NotTo(HaveOccurred())

			// The metrics inspector is enabled in the same CR update so that its
			// AdditionalWriteEndpoints entry shares the observatorium-api rollouts
			// already triggered by WriteStorage injection and cleanup.
			By("Updating mco cr to inject WriteStorage and enable the metrics inspector")
			templatePath := "../../../examples/export/v1beta2"
			if os.Getenv("IS_CANARY_ENV") != trueStr {
				templatePath = "../../../examples/export/v1beta2/custom-certs"
			}
			yamlB, err = kustomize.Render(kustomize.Options{KustomizationPath: templatePath})
			Expect(err).ToNot(HaveOccurred())
			Expect(
				utils.ApplyRetryOnConflict(
					testOptions.HubCluster.ClusterServerURL,
					testOptions.KubeConfig,
					testOptions.HubCluster.KubeContext,
					yamlB,
				)).NotTo(HaveOccurred())

			// Get name of the hub cluster

			clientDynamic := utils.GetKubeClientDynamic(testOptions, true)
			objs, err := clientDynamic.Resource(utils.NewOCMManagedClustersGVR()).List(context.TODO(), metav1.ListOptions{})
			if err != nil {
				klog.V(1).Infof("Get the managedcluster failed, The err is: %s\n", err)
			}

			hubClusterName := "local-cluster"
			for _, obj := range objs.Items {
				metadata := obj.Object["metadata"].(map[string]any)
				labels := metadata["labels"].(map[string]any)
				if labels["local-cluster"] == "true" {
					hubClusterName = metadata["name"].(string)
					klog.V(1).Infof("Found local-cluster name: %s", metadata["name"])
				}
			}

			By("Waiting for the metrics-inspector deployment to be ready")
			Eventually(func() error {
				return utils.CheckMetricsInspectorReady(testOptions)
			}, EventuallyTimeoutMinute*5, EventuallyIntervalSecond*5).Should(Succeed())

			By("Waiting for metrics acm_remote_write_requests_total on grafana console")
			Eventually(func() error {
				query := fmt.Sprintf("acm_remote_write_requests_total{cluster=\"%s\"}", hubClusterName)
				res, err := utils.QueryGrafana(
					testOptions,
					query,
				)
				if err != nil {
					return err
				}
				if len(res.Data.Result) == 0 {
					return fmt.Errorf("metric %s not found in response", query)
				}

				// Check if the metric is forwarded to thanos-receiver
				labelSet := map[string]string{"code": "200", "name": "thanos-receiver"}
				if !res.ContainsLabelsSet(labelSet) {
					return fmt.Errorf("labels %v not found in response: %v", labelSet, res)
				}

				// Check if the metric is forwarded to victoriametrics
				labelSet = map[string]string{"code": "204", "name": "victoriametrics"}
				if !res.ContainsLabelsSet(labelSet) {
					return fmt.Errorf("labels %v not found in response: %v", labelSet, res)
				}

				return nil
			}, EventuallyTimeoutMinute*5, EventuallyIntervalSecond*5).Should(Succeed())

			By("Waiting for metrics-inspector operational metrics on grafana console")
			Eventually(func() error {
				return utils.CheckMetricsInspectorMetrics(testOptions)
			}, EventuallyTimeoutMinute*5, EventuallyIntervalSecond*10).Should(Succeed())

			// Checked after the mirrored write metrics: their presence proves the new
			// observatorium-api revision is serving, so this cannot pass on the old one.
			By("Checking observatorium-api is fully rolled out and healthy")
			Eventually(func() error {
				return utils.CheckObservatoriumAPIRolledOut(testOptions)
			}, EventuallyTimeoutMinute*5, EventuallyIntervalSecond*5).Should(Succeed())
		},
	)

	JustAfterEach(func() {
		if CurrentSpecReport().Failed() {
			utils.LogFailingTestStandardDebugInfo(testOptions, false)
		}
		testFailed = testFailed || CurrentGinkgoTestDescription().Failed
	})

	AfterEach(func() {
		cloudProvider := strings.ToLower(os.Getenv("CLOUD_PROVIDER"))
		if !strings.Contains(cloudProvider, "ibmz") {
			Expect(utils.CleanExportResources(testOptions)).NotTo(HaveOccurred())

			By("Checking the metrics-inspector resources are removed once disabled")
			Eventually(func() error {
				return utils.CheckMetricsInspectorRemoved(testOptions)
			}, EventuallyTimeoutMinute*3, EventuallyIntervalSecond*5).Should(Succeed())

			Expect(utils.IntegrityChecking(testOptions)).NotTo(HaveOccurred())
		}
	})
})
