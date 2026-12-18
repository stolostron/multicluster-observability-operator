// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

//go:build integration

package mcoa

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	hyperv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	promv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/stolostron/multicluster-observability-operator/operators/endpointmetrics/pkg/hypershift"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kubescheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func TestHCPMonitoringIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	scheme := runtime.NewScheme()
	require.NoError(t, kubescheme.AddToScheme(scheme))
	require.NoError(t, hyperv1.AddToScheme(scheme))
	require.NoError(t, promv1.AddToScheme(scheme))
	addRhobsToScheme(t, scheme)

	const addonNamespace = "test-hcp-addon"
	hc := &hyperv1.HostedCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "myhc", Namespace: "clusters"},
		Spec: hyperv1.HostedClusterSpec{
			ClusterID: "0ecda14c-0583-4ad3-b38e-d925694078cb",
			Release:   hyperv1.Release{Image: "quay.io/openshift-release-dev/ocp-release:4.17.0-x86_64"},
			Platform:  hyperv1.PlatformSpec{Type: hyperv1.NonePlatform},
			Etcd:      hyperv1.EtcdSpec{ManagementType: hyperv1.Managed},
			Services:  []hyperv1.ServicePublishingStrategyMapping{},
		},
	}
	hcpNamespace := hypershift.HostedClusterNamespace(hc)

	directClient, err := client.New(cfg, client.Options{Scheme: scheme})
	require.NoError(t, err)

	for _, ns := range []string{addonNamespace, hc.Namespace, hcpNamespace, "clusters-deleted"} {
		require.NoError(t, client.IgnoreAlreadyExists(directClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})))
	}
	require.NoError(t, directClient.Create(ctx, hc))
	require.NoError(t, directClient.Create(ctx, newHCPScrapeConfigIn(addonNamespace, etcdHcpComponentLabel, "etcd_server_has_leader")))
	require.NoError(t, directClient.Create(ctx, newHCPScrapeConfigIn(addonNamespace, apiserverHcpComponentLabel, "apiserver_request_total")))
	etcdSourceRule := newTestHCPRule(etcdHcpComponentLabel, `sum(grpc_server_started_total{job="etcd"})`)
	etcdSourceRule.Namespace = addonNamespace
	require.NoError(t, directClient.Create(ctx, etcdSourceRule))
	// Leftover from a deleted hosted cluster.
	leftover := newTestManagedSM(mcoaEtcdSmName, "clusters-deleted")
	leftover.Spec.Endpoints = []promv1.Endpoint{{Port: "metrics"}}
	require.NoError(t, directClient.Create(ctx, leftover))

	cacheOpts := GetCacheOptions()
	maps.Copy(cacheOpts.ByObject, HCPCacheByObject(addonNamespace))
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:  scheme,
		Cache:   cacheOpts,
		Metrics: server.Options{BindAddress: "0"},
	})
	require.NoError(t, err)

	require.NoError(t, (&HCPMonitoringReconciler{
		Client:      mgr.GetClient(),
		APIReader:   mgr.GetAPIReader(),
		Log:         mgr.GetLogger(),
		Namespace:   addonNamespace,
		ClusterID:   "spoke-id",
		ClusterName: "spoke-name",
	}).SetupWithManager(mgr))

	mgrCtx, mgrCancel := context.WithCancel(ctx)
	mgrStopped := make(chan struct{})
	go func() {
		defer close(mgrStopped)
		if err := mgr.Start(mgrCtx); err != nil && mgrCtx.Err() == nil {
			fmt.Printf("Manager failed: %v\n", err)
		}
	}()
	t.Cleanup(func() {
		mgrCancel()
		<-mgrStopped
	})

	smExists := func(namespace, name string) func() bool {
		return func() bool {
			err := directClient.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &promv1.ServiceMonitor{})
			return err == nil
		}
	}
	smAbsent := func(namespace, name string) func() bool {
		return func() bool {
			err := directClient.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &promv1.ServiceMonitor{})
			return apierrors.IsNotFound(err)
		}
	}
	ruleExists := func(namespace, name string) func() bool {
		return func() bool {
			rule := &promv1.PrometheusRule{}
			if err := directClient.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, rule); err != nil {
				return false
			}
			return rule.Labels[ManagedByLabelKey] == ManagedByLabelValue &&
				rule.Labels[ruleEvaluationScopeLabelKey] == ruleEvaluationScopeLeafValue
		}
	}
	ruleAbsent := func(namespace, name string) func() bool {
		return func() bool {
			err := directClient.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &promv1.PrometheusRule{})
			return apierrors.IsNotFound(err)
		}
	}
	etcdRuleCopy := hcpRuleNamePrefix + etcdSourceRule.Name

	t.Run("stale ServiceMonitors are pruned at startup", func(t *testing.T) {
		require.Eventually(t, smAbsent("clusters-deleted", mcoaEtcdSmName), 10*time.Second, 100*time.Millisecond)
	})

	t.Run("ServiceMonitors are created when HyperShift's appear", func(t *testing.T) {
		require.Never(t, smExists(hcpNamespace, mcoaEtcdSmName), time.Second, 100*time.Millisecond)

		require.NoError(t, directClient.Create(ctx, newHyperShiftSMIn(hcpNamespace, hypershift.EtcdSmName, "metrics")))
		require.NoError(t, directClient.Create(ctx, newHyperShiftSMIn(hcpNamespace, hypershift.ApiServerSmName, "client")))

		require.Eventually(t, smExists(hcpNamespace, mcoaEtcdSmName), 10*time.Second, 100*time.Millisecond)
		require.Eventually(t, smExists(hcpNamespace, mcoaApiServerSmName), 10*time.Second, 100*time.Millisecond)
		require.Eventually(t, ruleExists(hcpNamespace, etcdRuleCopy), 10*time.Second, 100*time.Millisecond)
	})

	t.Run("deleted rule copy is recreated", func(t *testing.T) {
		require.NoError(t, directClient.Delete(ctx, newTestManagedRule(etcdRuleCopy, hcpNamespace)))
		require.Eventually(t, ruleExists(hcpNamespace, etcdRuleCopy), 10*time.Second, 100*time.Millisecond)
	})

	t.Run("rule copy whose label is removed is restored", func(t *testing.T) {
		rule := &promv1.PrometheusRule{}
		require.NoError(t, directClient.Get(ctx, types.NamespacedName{Namespace: hcpNamespace, Name: etcdRuleCopy}, rule))
		delete(rule.Labels, ManagedByLabelKey)
		rule.Spec.Groups[0].Name = "tampered"
		require.NoError(t, directClient.Update(ctx, rule))

		require.Eventually(t, func() bool {
			rule := &promv1.PrometheusRule{}
			if err := directClient.Get(ctx, types.NamespacedName{Namespace: hcpNamespace, Name: etcdRuleCopy}, rule); err != nil {
				return false
			}
			return ruleExists(hcpNamespace, etcdRuleCopy)() && rule.Spec.Groups[0].Name == "g"
		}, 10*time.Second, 100*time.Millisecond)
	})

	t.Run("rule copy is deleted when the source rule is removed", func(t *testing.T) {
		require.NoError(t, directClient.Delete(ctx, etcdSourceRule))
		require.Eventually(t, ruleAbsent(hcpNamespace, etcdRuleCopy), 10*time.Second, 100*time.Millisecond)
	})

	t.Run("deleted ServiceMonitor is recreated", func(t *testing.T) {
		require.NoError(t, directClient.Delete(ctx, newTestManagedSM(mcoaEtcdSmName, hcpNamespace)))
		require.Eventually(t, smExists(hcpNamespace, mcoaEtcdSmName), 10*time.Second, 100*time.Millisecond)
	})

	t.Run("changes to HyperShift's ServiceMonitor are propagated", func(t *testing.T) {
		source := &promv1.ServiceMonitor{}
		require.NoError(t, directClient.Get(ctx, types.NamespacedName{Namespace: hcpNamespace, Name: hypershift.EtcdSmName}, source))
		source.Spec.Endpoints[0].Port = "new-port"
		require.NoError(t, directClient.Update(ctx, source))

		require.Eventually(t, func() bool {
			sm := &promv1.ServiceMonitor{}
			if err := directClient.Get(ctx, types.NamespacedName{Namespace: hcpNamespace, Name: mcoaEtcdSmName}, sm); err != nil {
				return false
			}
			return len(sm.Spec.Endpoints) == 1 && sm.Spec.Endpoints[0].Port == "new-port"
		}, 10*time.Second, 100*time.Millisecond)
	})

	t.Run("ServiceMonitors are deleted when the HCP ScrapeConfig is removed", func(t *testing.T) {
		require.NoError(t, directClient.Delete(ctx, newHCPScrapeConfigIn(addonNamespace, apiserverHcpComponentLabel, "")))
		require.Eventually(t, smAbsent(hcpNamespace, mcoaApiServerSmName), 10*time.Second, 100*time.Millisecond)
		require.Never(t, smAbsent(hcpNamespace, mcoaEtcdSmName), time.Second, 100*time.Millisecond)
	})
}

func newHCPScrapeConfigIn(namespace, component, metric string) client.Object {
	sc := newTestHCPScrapeConfig(component, metric)
	sc.Namespace = namespace
	return sc
}

func newHyperShiftSMIn(namespace, name, port string) *promv1.ServiceMonitor {
	sm := newTestHyperShiftSM(name, port)
	sm.Namespace = namespace
	return sm
}
