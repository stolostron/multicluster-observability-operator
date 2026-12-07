// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package tests

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/alertmanager/api/v2/models"
	mcoconfig "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/tests/pkg/utils"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
)

const (
	mcoaManagerDeploymentName                = "multicluster-observability-addon-manager"
	platformPrometheusAgentStatefulSetName   = "prom-agent-platform-metrics-collector"
	uwlPrometheusAgentStatefulSetName        = "prom-agent-user-workload-metrics-collector"
	oboPrometheusOperatorDeploymentName      = "obo-prometheus-operator"
	prometheusOperatorDeploymentName         = "prometheus-operator"
	endpointMonitoringOperatorDeploymentName = "endpoint-monitoring-operator"
	metricsCollectorDeploymentName           = "metrics-collector-deployment"
	mcoaAddonName                            = "multicluster-observability-addon"
	globalPlacementName                      = "global"
	kubeStateMetricsDeploymentName           = "kube-state-metrics"
)

var _ = Describe("Observability Addon (MCOA)", Ordered, func() {
	var managedClusters []utils.Cluster
	var managedClustersWithHub []utils.Cluster
	var ocpClusters []utils.Cluster
	var accessibleOCPClusters []utils.Cluster
	// var ocpClustersWithHub []utils.Cluster

	BeforeAll(func(ctx context.Context) {
		By("Getting available managed clusters")
		var err error
		managedClusters, err = utils.GetAvailableManagedClustersAsClusters(testOptions)
		Expect(err).ToNot(HaveOccurred())
		clusterNames := []string{}
		for _, cluster := range managedClusters {
			clusterNames = append(clusterNames, cluster.Name)
		}
		managedClustersWithHub = append(managedClusters, testOptions.HubCluster)
		By(fmt.Sprintf("Running tests against the following managed clusters (excluding the hub): %v", clusterNames))

		By("Getting available OCP managed clusters")
		ocpClusters, err = utils.GetOCPClusters(testOptions)
		Expect(err).ToNot(HaveOccurred())
		ocpClusterNames := []string{}
		for _, cluster := range ocpClusters {
			ocpClusterNames = append(ocpClusterNames, cluster.Name)
		}
		// ocpClustersWithHub = append(ocpClusters, testOptions.HubCluster)
		By(fmt.Sprintf("Running tests against the following OCP managed clusters: %v", ocpClusterNames))

		By("Getting OCP managed clusters with API access")
		accessibleOCPClusters, err = utils.GetOCPClustersWithAPIAccess(testOptions)
		Expect(err).ToNot(HaveOccurred())
		accessibleOCPClusterNames := []string{}
		for _, cluster := range accessibleOCPClusters {
			accessibleOCPClusterNames = append(accessibleOCPClusterNames, cluster.Name)
		}
		accessibleOCPClusters = append(accessibleOCPClusters, testOptions.HubCluster)
		accessibleOCPClusterNames = append(accessibleOCPClusterNames, testOptions.HubCluster.Name)
		By(fmt.Sprintf("Running tests against the following OCP managed clusters with API access: %v", accessibleOCPClusterNames))

		By("Disabling MCOA", func() {
			Expect(utils.ResetMCOACapabilities(testOptions)).NotTo(HaveOccurred())
			utils.CheckStatefulSetAvailabilityOnClusters(managedClustersWithHub, platformPrometheusAgentStatefulSetName, utils.MCO_AGENT_ADDON_NAMESPACE, false)
			// Wait for the MCOA manager to go away so endpoint-operator CRD self-heal
			// is less likely to race with the explicit CRD cleanup below.
			utils.CheckDeploymentAvailability(testOptions.HubCluster, mcoaManagerDeploymentName, utils.MCO_NAMESPACE, false)
			utils.CheckClusterManagementAddonDeleted(testOptions, utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME)
			utils.CheckManagedClusterAddonDeleted(testOptions, utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME)
			Expect(utils.DeleteAddOnDeploymentConfig(testOptions, utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME, utils.MCO_NAMESPACE)).NotTo(HaveOccurred())
			Expect(utils.DisableUWLMonitoringOnManagedClusters(testOptions, accessibleOCPClusters)).NotTo(HaveOccurred())
		})
		By("Deleting COO subscription if it exists and CRDs", func() {
			// TODO: DeleteCOOSubscription has a known race: COO's UIPlugin controller clears its
			// own finalizer and lets UIPlugin be removed before the owned Perses CR's separate
			// finalizer (perses.dev/finalizer) is cleared, so if the COO Subscription/CSV then
			// gets deleted first, Perses is orphaned forever and the COO namespace gets stuck in
			// Terminating. Not fixing here since it's out of scope for this branch; tolerating
			// the failure for now so it doesn't block e2e runs. See mco_subscription.go.
			if err := utils.DeleteCOOSubscription(accessibleOCPClusters); err != nil {
				GinkgoWriter.Printf("WARNING: DeleteCOOSubscription failed (known Perses finalizer race, ignoring for now): %v\n", err)
			}
			Expect(utils.DeleteMonitoringCRDs(ctx, accessibleOCPClusters)).NotTo(HaveOccurred())
		})
	})

	Context(
		"when only platform metrics are enabled [P1][Sev1][Observability][Stable]@ocpInterop @non-ui-post-restore @non-ui-post-release @non-ui-pre-upgrade @non-ui-post-upgrade @post-upgrade @post-restore @e2e @post-release @pre-upgrade (mcoa/g0)",
		func() {
			BeforeAll(func() {
				By("Enabling only platform metrics for MCOA", func() {
					Expect(utils.SetMCOACapabilities(testOptions, true, false)).NotTo(HaveOccurred())
				})
				By("Configuring the platform scrape interval to 10s", func() {
					Eventually(func() error {
						return utils.UpdatePrometheusAgentScrapeInterval(testOptions, "platform-metrics-collector", "10s")
					}, 120, 2).Should(Not(HaveOccurred()))
				})
			})

			It("should deploy the correct agents", func() {
				By("The platform prometheus agent should be running", func() {
					utils.CheckStatefulSetAvailabilityOnClusters(managedClustersWithHub, platformPrometheusAgentStatefulSetName, utils.MCO_AGENT_ADDON_NAMESPACE, true)
				})
				By("The user workload prometheus agent should NOT be running", func() {
					utils.CheckStatefulSetAvailabilityOnClusters(managedClustersWithHub, uwlPrometheusAgentStatefulSetName, utils.MCO_AGENT_ADDON_NAMESPACE, false)
				})
				By("The prometheus operator should be running", func() {
					utils.CheckDeploymentAvailabilityOnClusters(managedClustersWithHub, prometheusOperatorDeploymentName, utils.MCO_AGENT_ADDON_NAMESPACE, true)
				})
				By("The addon status should be Available", func() {
					utils.CheckManagedClusterAddonStatus(testOptions, mcoaAddonName)
				})
			})
			It("should forward default platform metrics to the hub", func() {
				metricName := "up"
				Eventually(func() error {
					res, err := utils.QueryGrafana(testOptions, metricName)
					if err != nil {
						return err
					}
					if len(res.Data.Result) == 0 {
						return fmt.Errorf("No results found for metric %q", metricName)
					}
					return res.CheckMetricFromAllClusters(managedClustersWithHub)
				}, 300, 2).Should(Not(HaveOccurred()))
			})

			It("should monitor MCOA components and forward their up metrics to Thanos", func() {
				components := []struct {
					service  string
					clusters []utils.Cluster
				}{
					{
						service:  "multicluster-observability-addon-manager-metrics",
						clusters: []utils.Cluster{testOptions.HubCluster},
					},
					{
						service:  "platform-metrics-collector",
						clusters: managedClustersWithHub,
					},
					{
						service:  "endpoint-monitoring-operator-metrics",
						clusters: managedClustersWithHub,
					},
					{
						service:  "prometheus-operator",
						clusters: managedClustersWithHub,
					},
				}

				By("Verifying all MCOA components are monitored and reporting up=1 in Thanos", func() {
					for _, c := range components {
						Eventually(func() error {
							query := fmt.Sprintf(`up{service="%s"} == 1`, c.service)
							res, err := utils.QueryGrafana(testOptions, query)
							if err != nil {
								return err
							}
							if len(res.Data.Result) == 0 {
								return fmt.Errorf("service %s is not reporting up=1 in Thanos", c.service)
							}
							var clustersToCheck []utils.Cluster
							for _, cl := range c.clusters {
								if cl.Name != "" {
									clustersToCheck = append(clustersToCheck, cl)
								}
							}
							if len(clustersToCheck) > 0 {
								return res.CheckMetricFromAllClusters(clustersToCheck)
							}
							return nil
						}, 300, 5).Should(Succeed(), fmt.Sprintf("service %s should report up=1 in Thanos", c.service))
					}
				})
			})

			It("should configure hub Thanos components with the correct CLI arguments", func() {
				By("Checking Thanos Receive arguments for out-of-order flag", func() {
					Eventually(func() error {
						stsInfo, err := utils.GetStatefulSet(testOptions, true, "observability-thanos-receive-default", utils.MCO_NAMESPACE)
						if err != nil {
							return err
						}
						args := stsInfo.Spec.Template.Spec.Containers[0].Args
						if !slices.Contains(args, "--tsdb.out-of-order.time-window=1h") {
							return fmt.Errorf("expected out-of-order flag not found in thanos-receive args: %v", args)
						}
						return nil
					}, 60, 2).Should(Not(HaveOccurred()))
				})

				By("Checking Thanos Compact arguments for vertical-compaction flag", func() {
					Eventually(func() error {
						stsInfo, err := utils.GetStatefulSet(testOptions, true, "observability-thanos-compact", utils.MCO_NAMESPACE)
						if err != nil {
							return err
						}
						args := stsInfo.Spec.Template.Spec.Containers[0].Args
						if !slices.Contains(args, "--compact.enable-vertical-compaction") {
							return fmt.Errorf("expected vertical-compaction flag not found in thanos-compact args: %v", args)
						}
						return nil
					}, 60, 2).Should(Not(HaveOccurred()))
				})
			})
			It("should allow updating the metrics list", SpecTimeout(10*time.Minute), func(ctx context.Context) {
				customMetricName := "go_memstats_alloc_bytes"
				customScrapeConfigCR := "test-custom-metric"
				By("Creating a new ScrapeConfig for a custom metric", func() {
					Expect(utils.CreateScrapeConfig(testOptions, customScrapeConfigCR, "platform-metrics-collector", []string{fmt.Sprintf(`{__name__="%s"}`, customMetricName)})).NotTo(HaveOccurred())
					Expect(
						utils.AddConfigToPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							customScrapeConfigCR,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
				})

				By("Verifying the custom metric is forwarded to the hub", func() {
					Eventually(func() error {
						res, err := utils.QueryGrafana(testOptions, customMetricName)
						if err != nil {
							return err
						}
						if len(res.Data.Result) == 0 {
							return fmt.Errorf("No results found for metric %q", customMetricName)
						}
						return res.CheckMetricFromAllClusters(managedClustersWithHub)
					}, 600, 2).Should(Not(HaveOccurred()))
				})

				By("Deleting the custom ScrapeConfig", func() {
					Expect(
						utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							customScrapeConfigCR,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					Expect(utils.DeleteScrapeConfig(testOptions, customScrapeConfigCR)).NotTo(HaveOccurred())
				})
			})

			It("should allow adding prometheus rules", func(ctx context.Context) {
				ruleName := "test-prom-rule"
				ruleMetricName := "test_platform_metric_from_rule"
				scrapeConfigName := "test-prom-rule-metric"
				By("Creating a new PrometheusRule on the hub", func() {
					Expect(utils.CreatePrometheusRule(ctx, testOptions, ruleName, utils.MCO_NAMESPACE, "platform-metrics-collector", ruleMetricName, "")).NotTo(HaveOccurred())
					Expect(
						utils.AddConfigToPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewPrometheusRuleGVR(),
							ruleName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
				})

				By("Creating a new ScrapeConfig for the rule's metric", func() {
					Expect(utils.CreateScrapeConfig(testOptions, scrapeConfigName, "platform-metrics-collector", []string{fmt.Sprintf(`{__name__="%s"}`, ruleMetricName)})).NotTo(HaveOccurred())
					Expect(
						utils.AddConfigToPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							scrapeConfigName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
				})

				By("Verifying the rule's metric is forwarded to the hub", func() {
					Eventually(func() error {
						res, err := utils.QueryGrafana(testOptions, ruleMetricName)
						if err != nil {
							return err
						}
						if len(res.Data.Result) == 0 {
							return fmt.Errorf("No results found for metric %q", ruleMetricName)
						}
						return res.CheckMetricFromAllClusters(managedClustersWithHub)
					}, 300, 2).Should(Not(HaveOccurred()))
				})
				By("Deleting the PrometheusRule", func() {
					Expect(
						utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewPrometheusRuleGVR(),
							ruleName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					Expect(utils.DeletePrometheusRule(ctx, testOptions, ruleName, utils.MCO_NAMESPACE)).NotTo(HaveOccurred())
				})

				By("Deleting the custom ScrapeConfig", func() {
					Expect(
						utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							scrapeConfigName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					Expect(utils.DeleteScrapeConfig(testOptions, scrapeConfigName)).NotTo(HaveOccurred())
				})
			})

			It("should deploy the monitoring stack and collect metrics for a non-OCP managed cluster", SpecTimeout(10*time.Minute), func(ctx SpecContext) {
				hubClusterName := testOptions.HubCluster.Name
				vendorOverrideAnno := "mcoa-override-vendor"
				vendorOverrideTriggerLabel := "mcoa-vendor-override-trigger"

				// Record original annotation and label values to ensure full restoration after the test
				mc, err := utils.GetManagedCluster(ctx, testOptions, hubClusterName)
				Expect(err).NotTo(HaveOccurred(), "failed to retrieve ManagedCluster %s", hubClusterName)
				origAnnoVal, hadAnno := mc.Annotations[vendorOverrideAnno]
				origLabelVal, hadLabel := mc.Labels[vendorOverrideTriggerLabel]

				DeferCleanup(func(cleanupCtx context.Context) {
					By(fmt.Sprintf("Restoring cluster %s to original vendor configuration", hubClusterName), func() {
						if hadAnno {
							Expect(utils.SetManagedClusterAnnotation(cleanupCtx, testOptions, hubClusterName, vendorOverrideAnno, origAnnoVal)).To(Succeed())
						} else {
							Expect(utils.RemoveManagedClusterAnnotation(cleanupCtx, testOptions, hubClusterName, vendorOverrideAnno)).To(Succeed())
						}
						if hadLabel {
							Expect(utils.SetManagedClusterLabel(cleanupCtx, testOptions, hubClusterName, vendorOverrideTriggerLabel, origLabelVal)).To(Succeed())
						} else {
							Expect(utils.RemoveManagedClusterLabel(cleanupCtx, testOptions, hubClusterName, vendorOverrideTriggerLabel)).To(Succeed())
						}

						By("Waiting for non-OCP monitoring stack to be undeployed", func() {
							utils.CheckDeploymentAvailability(testOptions.HubCluster, kubeStateMetricsDeploymentName, utils.MCO_AGENT_ADDON_NAMESPACE, false)
						})

						By(fmt.Sprintf("Waiting for ManagedClusterAddOn %s to become Available after restore", mcoaAddonName), func() {
							utils.CheckManagedClusterAddonStatus(testOptions, mcoaAddonName)
						})
					})
				})

				By(fmt.Sprintf("Configuring cluster %s as non-OCP via %s annotation", hubClusterName, vendorOverrideAnno), func() {
					Expect(utils.SetManagedClusterAnnotation(ctx, testOptions, hubClusterName, vendorOverrideAnno, "Other")).To(Succeed())
					Expect(utils.SetManagedClusterLabel(ctx, testOptions, hubClusterName, vendorOverrideTriggerLabel, "true")).To(Succeed())
				})

				By("Waiting for non-OCP monitoring stack to be deployed", func() {
					utils.CheckDeploymentAvailability(testOptions.HubCluster, kubeStateMetricsDeploymentName, utils.MCO_AGENT_ADDON_NAMESPACE, true)
				})

				// Record deployment time to ensure we only accept metrics generated after the non-OCP stack was deployed
				startTime := time.Now().Unix()

				By("Waiting for non-OCP PrometheusAgent rollout to become ready", func() {
					Eventually(func() error {
						return utils.CheckNonOCPPrometheusAgentReady(ctx, testOptions.HubCluster,
							"platform-metrics-collector", platformPrometheusAgentStatefulSetName)
					}, 3*time.Minute, 2*time.Second).Should(Succeed())
				})

				By(fmt.Sprintf("Waiting for ManagedClusterAddOn %s to become Available", mcoaAddonName), func() {
					utils.CheckManagedClusterAddonStatus(testOptions, mcoaAddonName)
				})

				By(fmt.Sprintf("Verifying ManagedClusterAddOn %s remains Available for 10s without flapping", mcoaAddonName), func() {
					utils.CheckManagedClusterAddonStatusConsistently(testOptions, mcoaAddonName, 10*time.Second, 2*time.Second)
				})

				By(fmt.Sprintf("Verifying metrics from non-OCP cluster %s are received in Thanos", hubClusterName), func() {
					Eventually(func() error {
						query := fmt.Sprintf("up{cluster=%q, namespace=%q}", hubClusterName, utils.MCO_AGENT_ADDON_NAMESPACE)
						res, err := utils.QueryGrafana(testOptions, query)
						if err != nil {
							return err
						}
						if len(res.Data.Result) == 0 {
							return fmt.Errorf("no results found for query %q in Thanos", query)
						}
						for _, r := range res.Data.Result {
							if len(r.Value) >= 2 {
								if ts, ok := r.Value[0].(float64); ok && int64(ts) >= startTime {
									return nil
								}
							}
						}
						return fmt.Errorf("results found for query %q, but no sample timestamp >= %d", query, startTime)
					}, 5*time.Minute, 5*time.Second).Should(Succeed(), "Metrics from non-OCP cluster not received in Thanos")
				})
			})
		},
	)

	Context(
		"when platform and user workload metrics are enabled [P1][Sev1][Observability][Stable]@ocpInterop @non-ui-post-restore @non-ui-post-release @non-ui-pre-upgrade @non-ui-post-upgrade @post-upgrade @post-restore @e2e @post-release @pre-upgrade (mcoa/g0)",
		func() {
			BeforeAll(func() {
				By("Enabling user workload monitoring on all openshift managed clusters", func() {
					Expect(utils.EnableUWLMonitoringOnManagedClusters(testOptions, accessibleOCPClusters)).NotTo(HaveOccurred())
				})
			})

			It("should deploy the user workload agent only when required", SpecTimeout(10*time.Minute), func(ctx context.Context) {
				By("The user workload prometheus agent should NOT be running", func() {
					utils.CheckStatefulSetAvailabilityOnClusters(accessibleOCPClusters, uwlPrometheusAgentStatefulSetName, utils.MCO_AGENT_ADDON_NAMESPACE, false)
				})
				By("Enabling platform and user workload metrics for MCOA", func() {
					Expect(utils.SetMCOACapabilities(testOptions, true, true)).NotTo(HaveOccurred())
				})
				By("Configuring the user workload scrape interval to 10s", func() {
					Eventually(func() error {
						return utils.UpdatePrometheusAgentScrapeInterval(testOptions, "user-workload-metrics-collector", "10s")
					}, 600, 5).Should(Not(HaveOccurred()))
				})

				By("The user workload prometheus agent should be running", func() {
					utils.CheckStatefulSetAvailabilityOnClusters(accessibleOCPClusters, uwlPrometheusAgentStatefulSetName, utils.MCO_AGENT_ADDON_NAMESPACE, true)
				})
			})

			It("should allow collecting metrics for user workloads", SpecTimeout(10*time.Minute), func(ctx context.Context) {
				ruleName := "test-uwl-prom-rule"
				ruleMetricName := "test_uwl_metric_from_rule"
				scrapeConfigName := "test-uwl-prom-rule-metric"

				By("Creating a new PrometheusRule on the hub", func() {
					Expect(utils.CreatePrometheusRule(ctx, testOptions, ruleName, utils.MCO_NAMESPACE, "user-workload-metrics-collector", ruleMetricName, "default")).NotTo(HaveOccurred())
					Expect(
						utils.AddConfigToPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewPrometheusRuleGVR(),
							ruleName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
				})

				By("Creating a new ScrapeConfig for the rule's metric", func() {
					Expect(utils.CreateScrapeConfig(testOptions, scrapeConfigName, "user-workload-metrics-collector", []string{fmt.Sprintf(`{__name__="%s"}`, ruleMetricName)})).NotTo(HaveOccurred())
					Expect(
						utils.AddConfigToPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							scrapeConfigName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
				})

				By("The user workload prometheus agent should be running", func() {
					utils.CheckStatefulSetAvailabilityOnClusters(accessibleOCPClusters, uwlPrometheusAgentStatefulSetName, utils.MCO_AGENT_ADDON_NAMESPACE, true)
				})

				By("Verifying the rule's metric is forwarded to the hub", func() {
					Eventually(func() error {
						res, err := utils.QueryGrafana(testOptions, ruleMetricName)
						if err != nil {
							return err
						}
						if len(res.Data.Result) == 0 {
							return fmt.Errorf("No results found for metric %q", ruleMetricName)
						}
						return res.CheckMetricFromAllClusters(accessibleOCPClusters)
					}, 300, 2).Should(Not(HaveOccurred()))
				})

				By("Deleting the custom ScrapeConfig", func() {
					Expect(
						utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							scrapeConfigName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					Expect(utils.DeleteScrapeConfig(testOptions, scrapeConfigName)).NotTo(HaveOccurred())
				})

				By("Deleting the PrometheusRule", func() {
					Expect(
						utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewPrometheusRuleGVR(),
							ruleName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					Expect(utils.DeletePrometheusRule(ctx, testOptions, ruleName, utils.MCO_NAMESPACE)).NotTo(HaveOccurred())
				})
			})
		},
	)

	// Context("with Cluster Observability Operator (COO) installed [P1][Sev1][Observability][Stable]@ocpInterop @non-ui-post-restore @non-ui-post-release @non-ui-pre-upgrade @non-ui-post-upgrade @post-upgrade @post-restore @e2e @post-release @pre-upgrade (mcoa/g0)", func() {
	// 	// We retrict this test to the hub for simplification purpose. The processing is similar for the spokes.
	// 	onlyTheHub := []utils.Cluster{testOptions.HubCluster}

	// 	BeforeAll(func() {
	// 		By("Disabling MCOA", func() {
	// 			Expect(utils.SetMCOACapabilities(testOptions, false, false)).NotTo(HaveOccurred())

	// 			By("Waiting for 1 minute to make sure the registration controller correctly takes into account the changes")
	// 			time.Sleep(60 * time.Second)

	// 			// Wait for the metrics collector to be running
	// 			utils.CheckDeploymentAvailability(testOptions.HubCluster, metricsCollectorDeploymentName, utils.MCO_NAMESPACE, true)
	// 			utils.CheckDeploymentAvailabilityOnClusters(managedClusters, metricsCollectorDeploymentName, utils.MCO_ADDON_NAMESPACE, true)
	// 			Expect(utils.CheckAllOBAsEnabled(testOptions)).NotTo(HaveOccurred())
	// 		})
	// 	})

	// 	It("should ingest metrics from hub and spoke clusters", SpecTimeout(15*time.Minute), func(ctx context.Context) {
	// 		By("Installing COO on the hub", func() {
	// 			Expect(utils.CreateCOOSubscription(onlyTheHub)).NotTo(HaveOccurred())
	// 			// Wait for COO to be running
	// 			utils.CheckCOODeployment(onlyTheHub)
	// 		})

	// 		By("Enabling MCOA", func() {
	// 			Expect(utils.SetMCOACapabilities(testOptions, true, true)).NotTo(HaveOccurred())
	// 		})

	// 		By("MCOA components should be running", func() {
	// 			utils.CheckStatefulSetAvailabilityOnClusters(onlyTheHub, platformPrometheusAgentStatefulSetName, utils.MCO_AGENT_ADDON_NAMESPACE, true)
	// 			utils.CheckStatefulSetAvailabilityOnClusters(onlyTheHub, uwlPrometheusAgentStatefulSetName, utils.MCO_AGENT_ADDON_NAMESPACE, true)
	// 			utils.CheckManagedClusterAddonStatus(testOptions, mcoaAddonName)
	// 		})

	// 		By("Checking for obo-prometheus-operator deployment on managed clusters", func() {
	// 			// It should use the COO operator, we check that the prometheus operator is not deployed
	// 			utils.CheckDeploymentAvailabilityOnClusters(onlyTheHub, oboPrometheusOperatorDeploymentName, utils.MCO_AGENT_ADDON_NAMESPACE, false)
	// 		})
	// 	})

	// 	AfterAll(func() {
	// 		By("Disabling MCOA", func() {
	// 			Expect(utils.SetMCOACapabilities(testOptions, false, false)).NotTo(HaveOccurred())
	// 			utils.CheckStatefulSetAvailabilityOnClusters(onlyTheHub, platformPrometheusAgentStatefulSetName, utils.MCO_AGENT_ADDON_NAMESPACE, false)
	// 			utils.CheckDeploymentAvailability(testOptions.HubCluster, mcoaManagerDeploymentName, utils.MCO_NAMESPACE, false)
	// 		})
	// 		By("Deleting COO subscription", func() {
	// 			utils.DeleteCOOSubscription(onlyTheHub)
	// 			Expect(utils.DeleteMonitoringCRDs(context.Background(), onlyTheHub)).NotTo(HaveOccurred())
	// 		})
	// 	})
	// })

	Context(
		"when raw resolution (DDR) is enabled for MCOA [P1][Sev1][Observability][Stable]@ocpInterop @e2e (mcoa_ddr/g0)",
		func() {
			var hubClient kubernetes.Interface
			cooMonitoringStackNamespace := "default"
			cooMonitoringStackName := "test-monitoring-stack"

			BeforeAll(func(ctx SpecContext) {
				hubClient = utils.NewKubeClient(
					testOptions.HubCluster.ClusterServerURL,
					testOptions.KubeConfig,
					testOptions.HubCluster.KubeContext)

				By("Enabling user workload monitoring on all openshift managed clusters", func() {
					Expect(utils.EnableUWLMonitoringOnManagedClusters(testOptions, accessibleOCPClusters)).NotTo(HaveOccurred())
				})

				// This part is to be reenabled once raw metrics collection for COO is working
				// onlyTheHub := []utils.Cluster{testOptions.HubCluster}
				// By("Installing COO on the hub", func() {
				// 	Expect(utils.CreateCOOSubscription(onlyTheHub)).NotTo(HaveOccurred())
				// 	DeferCleanup(func(ctx SpecContext) {
				// 		utils.DeleteCOOSubscription(onlyTheHub)
				// 		Expect(utils.DeleteMonitoringCRDs(ctx, onlyTheHub)).NotTo(HaveOccurred())
				// 	})
				// 	// Wait for COO to be running
				// 	utils.CheckCOODeployment(onlyTheHub)
				// })

				// By("Creating a dummy MonitoringStack on the Hub as a target", func() {
				// 	Expect(utils.CreateMonitoringStack(ctx, testOptions, testOptions.HubCluster, cooMonitoringStackName, cooMonitoringStackNamespace)).NotTo(HaveOccurred())
				// 	DeferCleanup(func(ctx SpecContext) {
				// 		Expect(utils.DeleteMonitoringStack(ctx, testOptions, testOptions.HubCluster, cooMonitoringStackName, cooMonitoringStackNamespace)).NotTo(HaveOccurred())
				// 	})
				// })

				By("Enabling platform and user workload metrics for MCOA", func() {
					Expect(utils.SetMCOACapabilities(testOptions, true, true)).NotTo(HaveOccurred())
				})

				By("Configuring the platform and user workload scrape intervals to 10s", func() {
					Eventually(func() error {
						return utils.UpdatePrometheusAgentScrapeInterval(testOptions, "platform-metrics-collector", "10s")
					}, 120, 2).Should(Not(HaveOccurred()))
					Eventually(func() error {
						return utils.UpdatePrometheusAgentScrapeInterval(testOptions, "user-workload-metrics-collector", "10s")
					}, 120, 2).Should(Not(HaveOccurred()))
				})
			})

			It("should allow enabling and forwarding raw metrics for platform and uwl directly to the hub via remote write", SpecTimeout(15*time.Minute), func(ctx SpecContext) {
				platformMetricName := "go_memstats_alloc_bytes"
				uwlRuleName := "test-uwl-prom-rule"
				uwlMetricName := "test_uwl_metric_from_rule"

				platformScrapeConfigCR := "test-raw-platform-config"
				uwlScrapeConfigCR := "test-raw-uwl-config"

				By("Creating a new PrometheusRule on the hub for UWL", func() {
					Expect(utils.CreatePrometheusRule(ctx, testOptions, uwlRuleName, utils.MCO_NAMESPACE, "user-workload-metrics-collector", uwlMetricName, "default")).NotTo(HaveOccurred())
					Expect(
						utils.AddConfigToPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewPrometheusRuleGVR(),
							uwlRuleName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					DeferCleanup(func(ctx SpecContext) {
						_ = utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewPrometheusRuleGVR(),
							uwlRuleName,
							utils.MCO_NAMESPACE,
						)
						_ = utils.DeletePrometheusRule(ctx, testOptions, uwlRuleName, utils.MCO_NAMESPACE)
					})
				})

				By("Creating raw ScrapeConfig for Platform", func() {
					annotations := map[string]string{
						"observability.open-cluster-management.io/resolution-strategy": "raw",
					}
					Expect(
						utils.CreateScrapeConfigWithAnnotations(
							ctx,
							testOptions,
							platformScrapeConfigCR,
							"platform-metrics-collector",
							[]string{fmt.Sprintf(`{__name__="%s"}`, platformMetricName)},
							annotations,
						),
					).NotTo(HaveOccurred())
					Expect(
						utils.AddConfigToPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							platformScrapeConfigCR,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					DeferCleanup(func(ctx SpecContext) {
						_ = utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							platformScrapeConfigCR,
							utils.MCO_NAMESPACE,
						)
						_ = utils.DeleteScrapeConfig(testOptions, platformScrapeConfigCR)
					})
				})

				By("Creating raw ScrapeConfig for User Workload", func() {
					annotations := map[string]string{
						"observability.open-cluster-management.io/resolution-strategy": "raw",
					}
					Expect(
						utils.CreateScrapeConfigWithAnnotations(
							ctx,
							testOptions,
							uwlScrapeConfigCR,
							"user-workload-metrics-collector",
							[]string{fmt.Sprintf(`{__name__="%s"}`, uwlMetricName)},
							annotations,
						),
					).NotTo(HaveOccurred())
					Expect(
						utils.AddConfigToPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							uwlScrapeConfigCR,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					DeferCleanup(func(ctx SpecContext) {
						_ = utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							uwlScrapeConfigCR,
							utils.MCO_NAMESPACE,
						)
						_ = utils.DeleteScrapeConfig(testOptions, uwlScrapeConfigCR)
					})
				})

				By("Checking that CMO ConfigMap is updated with raw platform metrics remoteWrite config on managed clusters", func() {
					namespace := "openshift-monitoring"
					configMapName := "cluster-monitoring-config"

					Eventually(func() error {
						cm, err := hubClient.CoreV1().ConfigMaps(namespace).Get(ctx, configMapName, metav1.GetOptions{})
						if err != nil {
							return err
						}
						configContent := cm.Data["config.yaml"]
						if !strings.Contains(configContent, "mcoa-raw-") {
							return fmt.Errorf("ConfigMap does not contain mcoa-raw RemoteWrite configuration: %s", configContent)
						}
						return nil
					}, 120, 5).Should(Succeed())
				})

				By("Checking that UWL ConfigMap is updated with raw uwl metrics remoteWrite config on managed clusters", func() {
					namespace := "openshift-user-workload-monitoring"
					configMapName := "user-workload-monitoring-config"

					Eventually(func() error {
						cm, err := hubClient.CoreV1().ConfigMaps(namespace).Get(ctx, configMapName, metav1.GetOptions{})
						if err != nil {
							return err
						}
						configContent := cm.Data["config.yaml"]
						if !strings.Contains(configContent, "mcoa-raw-") {
							return fmt.Errorf("UWL ConfigMap does not contain mcoa-raw RemoteWrite configuration: %s", configContent)
						}
						return nil
					}, 120, 5).Should(Succeed())
				})

				By("Verifying the platform raw metric is queryable on the hub with cluster identification labels", func() {
					Eventually(func() error {
						res, err := utils.QueryGrafana(testOptions, platformMetricName)
						if err != nil {
							return err
						}
						if len(res.Data.Result) == 0 {
							return fmt.Errorf("No results found for metric %q", platformMetricName)
						}
						// Verify cluster label is stamped — raw ScrapeConfigs must preserve WriteRelabelConfigs
						// carrying cluster/clusterID assignments from the PrometheusAgent remoteWrite entries.
						return res.CheckMetricFromAllClusters(managedClustersWithHub)
					}, 300, 5).Should(Not(HaveOccurred()))
				})

				By("Verifying the uwl raw metric is queryable on the hub with cluster identification labels", func() {
					Eventually(func() error {
						res, err := utils.QueryGrafana(testOptions, uwlMetricName)
						if err != nil {
							return err
						}
						if len(res.Data.Result) == 0 {
							return fmt.Errorf("No results found for metric %q", uwlMetricName)
						}
						// Verify cluster label is stamped — raw ScrapeConfigs must preserve WriteRelabelConfigs
						// carrying cluster/clusterID assignments from the PrometheusAgent remoteWrite entries.
						return res.CheckMetricFromAllClusters(accessibleOCPClusters)
					}, 300, 5).Should(Not(HaveOccurred()))
				})

				By("Cleaning up Platform raw configuration", func() {
					Expect(
						utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							platformScrapeConfigCR,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					Expect(utils.DeleteScrapeConfig(testOptions, platformScrapeConfigCR)).NotTo(HaveOccurred())
				})

				By("Cleaning up UWL raw configuration", func() {
					Expect(
						utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							uwlScrapeConfigCR,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					Expect(utils.DeleteScrapeConfig(testOptions, uwlScrapeConfigCR)).NotTo(HaveOccurred())
				})

				By("Cleaning up UWL PrometheusRule", func() {
					Expect(
						utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewPrometheusRuleGVR(),
							uwlRuleName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					Expect(utils.DeletePrometheusRule(ctx, testOptions, uwlRuleName, utils.MCO_NAMESPACE)).NotTo(HaveOccurred())
				})

				By("Checking that CMO ConfigMap is cleaned up of raw platform metrics remoteWrite config on managed clusters", func() {
					namespace := "openshift-monitoring"
					configMapName := "cluster-monitoring-config"

					Eventually(func() error {
						cm, err := hubClient.CoreV1().ConfigMaps(namespace).Get(ctx, configMapName, metav1.GetOptions{})
						if err != nil {
							return err
						}
						configContent := cm.Data["config.yaml"]
						if strings.Contains(configContent, "mcoa-raw-") {
							return fmt.Errorf("ConfigMap still contains mcoa-raw RemoteWrite configuration: %s", configContent)
						}
						return nil
					}, 120, 5).Should(Succeed())
				})

				By("Checking that UWL ConfigMap is cleaned up of raw uwl metrics remoteWrite config on managed clusters", func() {
					namespace := "openshift-user-workload-monitoring"
					configMapName := "user-workload-monitoring-config"

					Eventually(func() error {
						cm, err := hubClient.CoreV1().ConfigMaps(namespace).Get(ctx, configMapName, metav1.GetOptions{})
						if err != nil {
							return err
						}
						configContent := cm.Data["config.yaml"]
						if strings.Contains(configContent, "mcoa-raw-") {
							return fmt.Errorf("UWL ConfigMap still contains mcoa-raw RemoteWrite configuration: %s", configContent)
						}
						return nil
					}, 120, 5).Should(Succeed())
				})
			})

			It("should allow enabling and forwarding raw metrics for coo directly to the hub via remote write", SpecTimeout(15*time.Minute), func(ctx SpecContext) {
				Skip("Skipping COO raw metrics verification")

				cooRuleName := "test-coo-prom-rule"
				cooMetricName := "test_coo_metric_from_rule"
				cooScrapeConfigCR := "test-raw-coo-config"

				By("Creating a new PrometheusRule on the hub for COO", func() {
					Expect(
						utils.CreateMCOAPrometheusRule(ctx, testOptions, cooRuleName, utils.MCO_NAMESPACE, "user-workload-metrics-collector", cooMetricName, cooMonitoringStackNamespace),
					).NotTo(HaveOccurred())
					Expect(
						utils.AddConfigToPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewMCOAPrometheusRuleGVR(),
							cooRuleName,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					DeferCleanup(func(ctx SpecContext) {
						_ = utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewMCOAPrometheusRuleGVR(),
							cooRuleName,
							utils.MCO_NAMESPACE,
						)
						_ = utils.DeleteMCOAPrometheusRule(ctx, testOptions, cooRuleName, utils.MCO_NAMESPACE)
					})
				})

				By("Creating raw ScrapeConfig for COO MonitoringStack", func() {
					annotations := map[string]string{
						"observability.open-cluster-management.io/resolution-strategy":   "raw",
						"observability.open-cluster-management.io/coo-monitoring-stacks": fmt.Sprintf("%s/%s", cooMonitoringStackNamespace, cooMonitoringStackName),
					}
					Expect(
						utils.CreateScrapeConfigWithAnnotations(
							ctx,
							testOptions,
							cooScrapeConfigCR,
							"user-workload-metrics-collector",
							[]string{fmt.Sprintf(`{__name__="%s"}`, cooMetricName)},
							annotations,
						),
					).NotTo(HaveOccurred())
					Expect(
						utils.AddConfigToPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							cooScrapeConfigCR,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					DeferCleanup(func(ctx SpecContext) {
						_ = utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							cooScrapeConfigCR,
							utils.MCO_NAMESPACE,
						)
						_ = utils.DeleteScrapeConfig(testOptions, cooScrapeConfigCR)
					})
				})

				By("Checking that COO MonitoringStack is updated with raw coo metrics remoteWrite config on the hub", func() {
					clientDynamic := utils.NewKubeClientDynamic(
						testOptions.HubCluster.ClusterServerURL,
						testOptions.KubeConfig,
						testOptions.HubCluster.KubeContext)

					Eventually(func() error {
						ms, err := clientDynamic.Resource(utils.NewMonitoringStackGVR()).Namespace(cooMonitoringStackNamespace).Get(ctx, cooMonitoringStackName, metav1.GetOptions{})
						if err != nil {
							return err
						}

						spec, exists, err := unstructured.NestedMap(ms.Object, "spec")
						if err != nil {
							return fmt.Errorf("failed to retrieve spec map: %w", err)
						}
						if !exists {
							return fmt.Errorf("spec field missing on MonitoringStack")
						}

						prometheusConfig, exists := spec["prometheusConfig"].(map[string]any)
						if !exists {
							return fmt.Errorf("prometheusConfig missing in MonitoringStack spec")
						}

						remoteWrite, exists := prometheusConfig["remoteWrite"].([]any)
						if !exists || len(remoteWrite) == 0 {
							return fmt.Errorf("remoteWrite missing or empty in MonitoringStack spec: %v", prometheusConfig)
						}

						return nil
					}, 120, 5).Should(Succeed())
				})

				By("Verifying the coo raw metric is queryable on the hub", func() {
					Eventually(func() error {
						res, err := utils.QueryGrafana(testOptions, cooMetricName)
						if err != nil {
							return err
						}
						if len(res.Data.Result) == 0 {
							return fmt.Errorf("No results found for metric %q", cooMetricName)
						}
						return nil
					}, 300, 5).Should(Not(HaveOccurred()))
				})

				By("Cleaning up COO raw configuration", func() {
					Expect(
						utils.RemoveConfigFromPlacementInClusterManagementAddon(
							ctx,
							testOptions,
							utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME,
							globalPlacementName,
							utils.NewScrapeConfigGVR(),
							cooScrapeConfigCR,
							utils.MCO_NAMESPACE,
						),
					).NotTo(HaveOccurred())
					Expect(utils.DeleteScrapeConfig(testOptions, cooScrapeConfigCR)).NotTo(HaveOccurred())
				})
			})
		},
	)

	Context(
		"when alert forwarding is enabled for MCOA [P1][Sev1][Observability][Stable]@ocpInterop @non-ui-post-restore @non-ui-post-release @non-ui-pre-upgrade @non-ui-post-upgrade @post-upgrade @post-restore @e2e @post-release @pre-upgrade (mcoa_alerts/g0)",
		func() {
			var hubClient kubernetes.Interface

			BeforeAll(func() {
				hubClient = utils.NewKubeClient(
					testOptions.HubCluster.ClusterServerURL,
					testOptions.KubeConfig,
					testOptions.HubCluster.KubeContext)

				By("Disabling legacy alert forwarding to avoid interference with MCOA CMO configuration", func() {
					Expect(utils.SetLegacyAlertForwardingDisabled(testOptions, true)).NotTo(HaveOccurred())
				})

				By("Enabling user workload monitoring on all openshift managed clusters", func() {
					Expect(utils.EnableUWLMonitoringOnManagedClusters(testOptions, accessibleOCPClusters)).NotTo(HaveOccurred())
				})
			})

			It("should allow enabling and forwarding alerts to the hub", SpecTimeout(10*time.Minute), func(ctx SpecContext) {
				By("Enabling platform and user workload metrics with alert forwarding for MCOA", func() {
					Expect(utils.SetMCOAAllCapabilities(testOptions, true, true, true, true)).NotTo(HaveOccurred())
					waitForEndpointMonitoringOperatorRollout(managedClustersWithHub, true)
				})

				By("Configuring the platform and user workload scrape intervals to 10s", func() {
					Eventually(func() error {
						return utils.UpdatePrometheusAgentScrapeInterval(testOptions, "platform-metrics-collector", "10s")
					}, 120, 2).Should(Not(HaveOccurred()))
					Eventually(func() error {
						return utils.UpdatePrometheusAgentScrapeInterval(testOptions, "user-workload-metrics-collector", "10s")
					}, 120, 2).Should(Not(HaveOccurred()))
				})

				By("Checking Watchdog alerts are forwarded to the hub when alert forwarding is enabled")
				Eventually(func() error {
					var amURL *url.URL
					cloudProvider := strings.ToLower(os.Getenv("CLOUD_PROVIDER"))
					if strings.Contains(cloudProvider, "rosa") && strings.Contains(cloudProvider, "hcp") {
						amURL = &url.URL{
							Scheme: "https",
							Host:   "alertmanager-open-cluster-management-observability.apps.rosa." + testOptions.HubCluster.BaseDomain,
							Path:   "/api/v2/alerts",
						}
					} else {
						amURL = &url.URL{
							Scheme: "https",
							Host:   "alertmanager-open-cluster-management-observability.apps." + testOptions.HubCluster.BaseDomain,
							Path:   "/api/v2/alerts",
						}
					}
					q := amURL.Query()
					q.Set("filter", "alertname=Watchdog")
					amURL.RawQuery = q.Encode()

					caCrt, err := utils.GetRouterCA(hubClient)
					if err != nil {
						return err
					}
					pool := x509.NewCertPool()
					pool.AppendCertsFromPEM(caCrt)

					client := &http.Client{
						Timeout: 30 * time.Second,
						Transport: &http.Transport{
							Proxy:           http.ProxyFromEnvironment,
							TLSClientConfig: &tls.Config{RootCAs: pool},
						},
					}

					alertGetReq, err := http.NewRequestWithContext(ctx, "GET", amURL.String(), nil)
					if err != nil {
						return err
					}

					if os.Getenv("IS_KIND_ENV") != "true" {
						if BearerToken == "" {
							BearerToken, err = utils.FetchBearerToken(testOptions)
							if err != nil {
								return err
							}
						}
						alertGetReq.Header.Set("Authorization", "Bearer "+BearerToken)
					}

					resp, err := client.Do(alertGetReq)
					if err != nil {
						return err
					}
					defer resp.Body.Close()

					if resp.StatusCode != http.StatusOK {
						return fmt.Errorf("failed to get alerts via alertmanager route: HTTP %d", resp.StatusCode)
					}

					alertResult, err := io.ReadAll(resp.Body)
					if err != nil {
						return err
					}

					postableAlerts := models.PostableAlerts{}
					if err := json.Unmarshal(alertResult, &postableAlerts); err != nil {
						return err
					}

					clusterIDsInAlerts := []string{}
					for _, alt := range postableAlerts {
						if alt.Labels != nil {
							labelSets := map[string]string(alt.Labels)
							clusterID := labelSets["managed_cluster"]
							if clusterID != "" {
								clusterIDsInAlerts = append(clusterIDsInAlerts, clusterID)
							}
						}
					}

					expectedOCPClusterIDs, err := utils.ListAvailableOCPManagedClusterIDs(testOptions)
					if err != nil {
						return err
					}

					missingClusters := []string{}
					for _, expectedID := range expectedOCPClusterIDs {
						if !slices.Contains(clusterIDsInAlerts, expectedID) {
							missingClusters = append(missingClusters, expectedID)
						}
					}

					if len(missingClusters) > 0 {
						return fmt.Errorf("Watchdog alerts are still missing from these clusters: %q. Found clusters: %q", missingClusters, clusterIDsInAlerts)
					}

					return nil
				}, 600, 10).Should(Not(HaveOccurred()))
			})

			It("should stop forwarding alerts and clean up config when alert forwarding or MCOA is disabled", SpecTimeout(10*time.Minute), func(ctx SpecContext) {
				By("Disabling alert forwarding for MCOA", func() {
					Expect(utils.SetMCOAAlertForwardingCapabilities(testOptions, false, false)).NotTo(HaveOccurred())
					waitForEndpointMonitoringOperatorRollout(managedClustersWithHub, false)
				})

				By("Checking that CMO ConfigMap is cleaned of additional alert forwarding config on disable", func() {
					namespace := "openshift-monitoring"
					configMapName := "cluster-monitoring-config"

					Eventually(func() error {
						cm, err := hubClient.CoreV1().ConfigMaps(namespace).Get(context.TODO(), configMapName, metav1.GetOptions{})
						if err != nil {
							if apierrors.IsNotFound(err) {
								return nil
							}
							return err
						}
						configContent := cm.Data["config.yaml"]
						if strings.Contains(configContent, "additionalAlertmanagerConfigs:") {
							return fmt.Errorf("ConfigMap still contains additionalAlertmanagerConfigs: %s", configContent)
						}
						return nil
					}, 120, 5).Should(Succeed())
				})

				By("Checking that UWL ConfigMap is cleaned of additional alert forwarding config on disable", func() {
					namespace := "openshift-user-workload-monitoring"
					configMapName := "user-workload-monitoring-config"

					Eventually(func() error {
						cm, err := hubClient.CoreV1().ConfigMaps(namespace).Get(context.TODO(), configMapName, metav1.GetOptions{})
						if err != nil {
							if apierrors.IsNotFound(err) {
								return nil
							}
							return err
						}
						configContent := cm.Data["config.yaml"]
						if strings.Contains(configContent, "additionalAlertmanagerConfigs:") {
							return fmt.Errorf("UWL ConfigMap still contains additionalAlertmanagerConfigs: %s", configContent)
						}
						return nil
					}, 120, 5).Should(Succeed())
				})

				By("Configuring alert forwarding back to enabled first", func() {
					Expect(utils.SetMCOAAlertForwardingCapabilities(testOptions, true, true)).NotTo(HaveOccurred())
					waitForEndpointMonitoringOperatorRollout(managedClustersWithHub, true)
				})

				By("Waiting for additional alert forwarding config to be recreated in CMO's Platform and UWL ConfigMaps", func() {
					Eventually(func() error {
						cm, err := hubClient.CoreV1().ConfigMaps("openshift-monitoring").Get(context.TODO(), "cluster-monitoring-config", metav1.GetOptions{})
						if err != nil {
							return err
						}
						if !strings.Contains(cm.Data["config.yaml"], "additionalAlertmanagerConfigs:") {
							return fmt.Errorf("CMO ConfigMap does not contain additionalAlertmanagerConfigs yet: %s", cm.Data["config.yaml"])
						}
						uwlCM, err := hubClient.CoreV1().ConfigMaps("openshift-user-workload-monitoring").Get(context.TODO(), "user-workload-monitoring-config", metav1.GetOptions{})
						if err != nil {
							return err
						}
						if !strings.Contains(uwlCM.Data["config.yaml"], "additionalAlertmanagerConfigs:") {
							return fmt.Errorf("UWL ConfigMap does not contain additionalAlertmanagerConfigs yet: %s", uwlCM.Data["config.yaml"])
						}
						return nil
					}, 120, 5).Should(Succeed())
				})

				By("Disabling MCOA capabilities entirely", func() {
					Expect(utils.ResetMCOACapabilities(testOptions)).NotTo(HaveOccurred())
				})

				By("Checking that CMO ConfigMap is cleaned of additional alert forwarding config when addon is disabled", func() {
					namespace := "openshift-monitoring"
					configMapName := "cluster-monitoring-config"

					Eventually(func() error {
						cm, err := hubClient.CoreV1().ConfigMaps(namespace).Get(context.TODO(), configMapName, metav1.GetOptions{})
						if err != nil {
							if apierrors.IsNotFound(err) {
								return nil
							}
							return err
						}
						configContent := cm.Data["config.yaml"]
						if strings.Contains(configContent, "additionalAlertmanagerConfigs:") {
							return fmt.Errorf("ConfigMap still contains additionalAlertmanagerConfigs: %s", configContent)
						}
						return nil
					}, 120, 5).Should(Succeed())
				})

				By("Checking that UWL ConfigMap is cleaned of additional alert forwarding config when addon is disabled", func() {
					namespace := "openshift-user-workload-monitoring"
					configMapName := "user-workload-monitoring-config"

					Eventually(func() error {
						cm, err := hubClient.CoreV1().ConfigMaps(namespace).Get(context.TODO(), configMapName, metav1.GetOptions{})
						if err != nil {
							if apierrors.IsNotFound(err) {
								return nil
							}
							return err
						}
						configContent := cm.Data["config.yaml"]
						if strings.Contains(configContent, "additionalAlertmanagerConfigs:") {
							return fmt.Errorf("UWL ConfigMap still contains additionalAlertmanagerConfigs: %s", configContent)
						}
						return nil
					}, 120, 5).Should(Succeed())
				})
			})
		},
	)

	Context(
		"when the managed log store is enabled for MCOA [P1][Sev1][Observability][Stable]@ocpInterop (mcoa_logs/g0)",
		func() {
			BeforeAll(func(ctx SpecContext) {
				/* Temporarily disabled while upgrade-acm.sh supplies the managed log store RBAC.
				By("Pausing MultiClusterHub and granting the MCO operator managed log store permissions", func() {
					rbacOverride, err := utils.NewManagedLogStoreRBACOverride(ctx, testOptions)
					Expect(err).NotTo(HaveOccurred())

					// Register cleanup before changing the cluster, including when setup fails.
					DeferCleanup(func(ctx SpecContext) {
						By("Restoring the MCO ClusterRole and resuming MultiClusterHub reconciliation", func() {
							restoreErr := rbacOverride.Restore(ctx)
							Eventually(func() error {
								return rbacOverride.CheckPaused(ctx, false)
							}, 3*time.Minute, 5*time.Second).Should(Succeed())
							Expect(restoreErr).NotTo(HaveOccurred())
						})
					})

					Expect(rbacOverride.Pause(ctx)).To(Succeed())
					Eventually(func() error {
						return rbacOverride.CheckPaused(ctx, true)
					}, 3*time.Minute, 5*time.Second).Should(Succeed())
					Expect(rbacOverride.ApplyRBAC(ctx)).To(Succeed())
				})
				*/

				By("Deploying the object storage secret for the managed log store's LokiStack", func() {
					Expect(utils.CreateMCOALoggingObjectStorageSecret(testOptions)).NotTo(HaveOccurred())
				})

				By("Enabling platform metrics and managed logging through the MCO CR", func() {
					Expect(utils.SetMCOACapabilities(testOptions, true, false)).NotTo(HaveOccurred())
					Expect(utils.SetMCOAManagedLogging(testOptions, true)).NotTo(HaveOccurred())
				})
			})

			AfterAll(func() {
				By("Disabling managed logging on the MCO CR", func() {
					Expect(utils.SetMCOAManagedLogging(testOptions, false)).NotTo(HaveOccurred())
				})
			})

			JustAfterEach(func() {
				if script := os.Getenv("MCO_RBAC_DIAGNOSTICS_SCRIPT"); script != "" && CurrentSpecReport().Failed() {
					// Collect a snapshot before AfterAll changes the managed logging configuration.
					ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
					defer cancel()
					cmd := exec.CommandContext(ctx, script, "managed-logging-failure")
					cmd.Stdout, cmd.Stderr = GinkgoWriter, GinkgoWriter
					if err := cmd.Run(); err != nil {
						GinkgoWriter.Printf("Could not collect MCO RBAC diagnostics: %v\n", err)
					}
				}
			})

			It("should install Loki Operator and the LokiStack CRD on the hub", SpecTimeout(5*time.Minute), func(ctx context.Context) {
				By("Waiting for the Loki Operator subscription to appear on the hub", func() {
					Eventually(func() error {
						return utils.CheckLokiOperatorSubscriptionExists(testOptions.HubCluster)
					}, 120, 5).Should(Not(HaveOccurred()))
				})

				By("Waiting for the LokiStack CRD to become Established on the hub", func() {
					Eventually(func() error {
						return utils.CheckLokiStackCRDEstablished(testOptions.HubCluster)
					}, 180, 5).Should(Not(HaveOccurred()))
				})
			})

			It("should select managed logging without a user-defined platform ClusterLogForwarder", SpecTimeout(10*time.Minute), func(ctx context.Context) {
				Eventually(func() error {
					return utils.CheckMCOAManagedLoggingAODC(testOptions)
				}, 300, 5).Should(Succeed())
			})

			It("should provision the MCOA root CA used to secure log collection", func(ctx context.Context) {
				By("Checking the mcoa-root-ca Issuer, mcoa-root-cert Certificate and mcoa-root-issuer ClusterIssuer exist on the hub", func() {
					Eventually(func() error {
						return utils.CheckMCOARootCertificateResourcesExist(testOptions.HubCluster)
					}, 120, 5).Should(Not(HaveOccurred()))
				})
			})

			It("should have a healthy Cluster Logging Operator and LokiStack on the hub", SpecTimeout(18*time.Minute), func(ctx context.Context) {
				By("Waiting for the Cluster Logging Operator and managed LokiStack to become healthy on the hub", func() {
					Eventually(func() error {
						if err := utils.CheckClusterLoggingOperatorHealthy(testOptions.HubCluster); err != nil {
							return err
						}
						return utils.CheckMCOAManagedLokiStackHealthy(testOptions.HubCluster)
					}, 15*time.Minute, 5*time.Second).Should(Succeed())
				})
			})

			It("should deploy a ClusterLogForwarder to collect platform logs on the hub", SpecTimeout(10*time.Minute), func(ctx context.Context) {
				By("Checking a ClusterLogForwarder is reconciled on the hub", func() {
					Eventually(func() error {
						return utils.CheckClusterLogForwarderExists(testOptions.HubCluster, "openshift-logging")
					}, 300, 5).Should(Succeed())
				})
			})

			It("should deploy a ClusterLogForwarder to collect platform logs on OpenShift managed clusters", SpecTimeout(35*time.Minute), func(ctx context.Context) {
				if len(accessibleOCPClusters) == 1 {
					Skip("no OpenShift managed clusters with API access")
				}

				By("Waiting for the ClusterLogForwarder CRD to become Established on every accessible OpenShift managed cluster", func() {
					Eventually(func() error {
						for _, cluster := range accessibleOCPClusters {
							if cluster.Name == testOptions.HubCluster.Name {
								continue
							}
							if err := utils.CheckCRDEstablished(cluster, mcoconfig.ClusterLogForwarderCRDName); err != nil {
								return err
							}
						}
						return nil
					}, 10*time.Minute, 5*time.Second).Should(Succeed())
				})

				By("Waiting for the Cluster Logging Operator to become healthy on every accessible OpenShift managed cluster", func() {
					Eventually(func() error {
						for _, cluster := range accessibleOCPClusters {
							if cluster.Name == testOptions.HubCluster.Name {
								continue
							}
							if err := utils.CheckClusterLoggingOperatorHealthy(cluster); err != nil {
								return err
							}
						}
						return nil
					}, 10*time.Minute, 5*time.Second).Should(Succeed())
				})

				By("Checking a ClusterLogForwarder is reconciled on every accessible OpenShift managed cluster", func() {
					Eventually(func() error {
						for _, cluster := range accessibleOCPClusters {
							if cluster.Name == testOptions.HubCluster.Name {
								continue
							}
							if err := utils.CheckClusterLogForwarderExists(cluster, "openshift-logging"); err != nil {
								return err
							}
						}
						return nil
					}, 10*time.Minute, 5*time.Second).Should(Succeed())
				})
			})
		},
	)

	JustAfterEach(func() {
		if CurrentSpecReport().Failed() {
			testFailed = true
			utils.LogFailingTestStandardDebugInfo(testOptions, true)
			return
		}
		Expect(utils.IntegrityChecking(testOptions)).NotTo(HaveOccurred())
	})

	AfterAll(func() {
		afterAllFailed := true
		legacyAlertForwardingRestored := false
		defer func() {
			if !legacyAlertForwardingRestored {
				_ = utils.SetLegacyAlertForwardingDisabled(testOptions, false)
			}
		}()
		defer func() {
			if afterAllFailed {
				testFailed = true
				utils.LogFailingTestStandardDebugInfo(testOptions, true)
			}
		}()
		By("Disabling MCOA", func() {
			Expect(utils.ResetMCOACapabilities(testOptions)).NotTo(HaveOccurred())
			utils.CheckStatefulSetAvailabilityOnClusters(managedClustersWithHub, platformPrometheusAgentStatefulSetName, utils.MCO_AGENT_ADDON_NAMESPACE, false)
			// Loki ingester termination can take up to 10 minutes and hold the
			// local-cluster ManifestWork finalizer during addon teardown.
			Eventually(func() error {
				dep, err := utils.GetDeploymentWithCluster(testOptions.HubCluster, mcoaManagerDeploymentName, utils.MCO_NAMESPACE)
				if apierrors.IsNotFound(err) {
					return nil
				}
				if err != nil {
					return fmt.Errorf("failed to get deployment %s/%s: %w", utils.MCO_NAMESPACE, mcoaManagerDeploymentName, err)
				}
				return utils.FormatDeploymentStillExistsError(dep, utils.MCO_NAMESPACE, mcoaManagerDeploymentName)
			}, 15*time.Minute, 5*time.Second).Should(Succeed())
			utils.CheckClusterManagementAddonDeleted(testOptions, utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME)
			utils.CheckManagedClusterAddonDeleted(testOptions, utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME)
			Expect(utils.DeleteAddOnDeploymentConfig(testOptions, utils.MCOA_CLUSTER_MANAGEMENT_ADDON_NAME, utils.MCO_NAMESPACE)).NotTo(HaveOccurred())
			Expect(utils.DisableUWLMonitoringOnManagedClusters(testOptions, accessibleOCPClusters)).NotTo(HaveOccurred())

			By("Deleting COO subscription if it exists and cleaning up CRDs", func() {
				Expect(utils.DeleteCOOSubscription(accessibleOCPClusters)).NotTo(HaveOccurred())
				Expect(utils.DeleteMonitoringCRDs(context.Background(), accessibleOCPClusters)).NotTo(HaveOccurred())
			})

			// Re-enable legacy alert forwarding after MCOA teardown and CRD cleanup complete
			Expect(utils.SetLegacyAlertForwardingDisabled(testOptions, false)).NotTo(HaveOccurred())
			legacyAlertForwardingRestored = true

			// Wait for the metrics collector to be up to avoid race conditions with other tests setups
			utils.CheckDeploymentAvailability(testOptions.HubCluster, metricsCollectorDeploymentName, utils.MCO_NAMESPACE, true)
			utils.CheckDeploymentAvailabilityOnClusters(managedClusters, metricsCollectorDeploymentName, utils.MCO_ADDON_NAMESPACE, true)

			By("Waiting for ObservabilityAddon to be available and healthy on managed clusters")
			Eventually(func() error {
				return utils.CheckAllOBAsEnabled(testOptions)
			}, EventuallyTimeoutMinute*10, EventuallyIntervalSecond*10).Should(Succeed(), "ObservabilityAddon should become available and healthy on all managed clusters after MCOA teardown")
		})
		afterAllFailed = false
	})
})

func waitForEndpointMonitoringOperatorRollout(clusters []utils.Cluster, platformAlertsEnabled bool) {
	expectedArg := fmt.Sprintf("--enable-platform-alert-forwarding=%t", platformAlertsEnabled)
	for _, cluster := range clusters {
		Eventually(func() error {
			dep, err := utils.GetDeploymentWithCluster(cluster, endpointMonitoringOperatorDeploymentName, utils.MCO_AGENT_ADDON_NAMESPACE)
			if err != nil {
				return fmt.Errorf("failed to get deployment %s/%s on cluster %s: %w",
					utils.MCO_AGENT_ADDON_NAMESPACE, endpointMonitoringOperatorDeploymentName, cluster.Name, err)
			}
			argFound := false
			for _, container := range dep.Spec.Template.Spec.Containers {
				if container.Name == endpointMonitoringOperatorDeploymentName && slices.Contains(container.Args, expectedArg) {
					argFound = true
					break
				}
			}
			if !argFound {
				return fmt.Errorf("deployment %s/%s on cluster %s does not have arg %q yet",
					utils.MCO_AGENT_ADDON_NAMESPACE, endpointMonitoringOperatorDeploymentName, cluster.Name, expectedArg)
			}
			expectedReplicas := int32(1)
			if dep.Spec.Replicas != nil {
				expectedReplicas = *dep.Spec.Replicas
			}
			if dep.Status.ObservedGeneration < dep.Generation ||
				dep.Status.UpdatedReplicas != expectedReplicas ||
				dep.Status.ReadyReplicas != expectedReplicas ||
				dep.Status.AvailableReplicas != expectedReplicas ||
				dep.Status.UnavailableReplicas != 0 {
				return fmt.Errorf("deployment %s/%s on cluster %s rollout not complete (generation: %d/%d, updated: %d/%d, ready: %d/%d, available: %d/%d, unavailable: %d)",
					utils.MCO_AGENT_ADDON_NAMESPACE, endpointMonitoringOperatorDeploymentName, cluster.Name,
					dep.Status.ObservedGeneration, dep.Generation,
					dep.Status.UpdatedReplicas, expectedReplicas,
					dep.Status.ReadyReplicas, expectedReplicas,
					dep.Status.AvailableReplicas, expectedReplicas,
					dep.Status.UnavailableReplicas)
			}
			return nil
		}, 300, 5).Should(Succeed())
	}
}
