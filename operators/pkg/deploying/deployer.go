// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package deploying

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	monitoringv1alpha1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1alpha1"
	mcoconfig "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/operators/pkg/config"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

var log = logf.Log.WithName("deploying")

type deployerFn func(context.Context, *unstructured.Unstructured, *unstructured.Unstructured) error

// Deployer is used create or update the resources.
type Deployer struct {
	client      client.Client
	deployerFns map[string]deployerFn
	fieldOwner  string
}

// NewDeployer inits the deployer.
func NewDeployer(client client.Client, fieldOwner string) *Deployer {
	deployer := &Deployer{
		client:     client,
		fieldOwner: fieldOwner,
	}
	deployer.deployerFns = map[string]deployerFn{
		"Deployment":               deployer.updateDeployment,
		"StatefulSet":              deployer.updateStatefulSet,
		"Service":                  deployer.updateService,
		"ConfigMap":                deployer.updateConfigMap,
		"Secret":                   deployer.updateSecret,
		"ClusterRole":              deployer.updateClusterRole,
		"ClusterRoleBinding":       deployer.updateClusterRoleBinding,
		"CustomResourceDefinition": deployer.updateCRD,
		"Prometheus":               deployer.updatePrometheus,
		"PrometheusRule":           deployer.updatePrometheusRule,
		"Ingress":                  deployer.updateIngress,
		"Role":                     deployer.updateRole,
		"RoleBinding":              deployer.updateRoleBinding,
		"ServiceAccount":           deployer.updateServiceAccount,
		"DaemonSet":                deployer.updateDaemonSet,
		"ServiceMonitor":           deployer.updateServiceMonitor,
		"ClusterManagementAddOn":   deployer.updateClusterManagementAddOn,
		"ScrapeConfig":             deployer.updateScrapeConfig,
	}
	return deployer
}

// Deploy is used to create or update the resources.
func (d *Deployer) Deploy(ctx context.Context, obj *unstructured.Unstructured) error {
	// AddOnDeploymentConfig uses a dedicated Server-Side Apply (SSA) workflow.
	// We bypass the generic create/update logic so we can cleanly merge and
	// preserve user-provided customizations.
	if obj.GetKind() == "AddOnDeploymentConfig" {
		return d.applyAddOnDeploymentConfig(ctx, obj)
	}

	// Create the resource if it doesn't exist
	found := &unstructured.Unstructured{}
	found.SetGroupVersionKind(obj.GroupVersionKind())
	err := d.client.Get(
		ctx,
		types.NamespacedName{Name: obj.GetName(), Namespace: obj.GetNamespace()},
		found,
	)
	if err != nil {
		if errors.IsNotFound(err) {
			log.Info("Create", "Kind", obj.GroupVersionKind(), "Name", obj.GetName())
			if obj.GetKind() == "CustomResourceDefinition" && mcoconfig.GetMCOASupportedCRDVersion(obj.GetName()) != "" {
				log.Info("Creating MCOA CRD with SSA", "name", obj.GetName())
				return d.client.Apply(ctx, client.ApplyConfigurationFromUnstructured(obj), client.FieldOwner(mcoconfig.GetMonitoringCRName()))
			}
			return d.client.Create(ctx, obj)
		}
		return err
	}

	// if resource has annotation skip-creation-if-exist: true, don't update it to keep customized changes from users
	metadata, ok := obj.Object["metadata"].(map[string]any)
	if ok {
		annotations, ok := metadata["annotations"].(map[string]any)
		if ok && annotations != nil && annotations[config.AnnotationSkipCreation] != nil {
			if strings.ToLower(annotations[config.AnnotationSkipCreation].(string)) == "true" {
				log.Info("Skip creation", "Kind", obj.GroupVersionKind(), "Name", obj.GetName())
				return nil
			}
		}
	}

	// The resource exists, update it
	deployerFn, ok := d.deployerFns[found.GetKind()]
	if ok {
		return deployerFn(ctx, obj, found)
	} else {
		log.Info("deployerFn not found", "kind", found.GetKind())
	}
	return nil
}

func (d *Deployer) updateDeployment(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredDeploy, runtimeDeploy, err := unstructuredPairToTyped[appsv1.Deployment](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	// Compare using unstructured maps for the Spec field.
	// Typed Go structs zero-initialize missing fields (e.g., timeoutSeconds: 0),
	// which causes DeepDerivative to fail against cluster-side defaults (e.g., timeoutSeconds: 1).
	// Unstructured maps preserve the "missing key" state, allowing DeepDerivative to correctly
	// ignore defaulted fields that aren't explicitly set in our manifest.
	if !equality.Semantic.DeepDerivative(desiredObj.Object["spec"], runtimeObj.Object["spec"]) ||
		!isMapSubset(runtimeObj.GetLabels(), desiredObj.GetLabels()) ||
		!isMapSubset(runtimeObj.GetAnnotations(), desiredObj.GetAnnotations()) {
		logUpdateInfo(runtimeObj)
		// Merge desired labels/annotations into runtime to preserve user-added entries.
		desiredDeploy.Labels, desiredDeploy.Annotations = mergeMetadata(
			runtimeDeploy.Labels, runtimeDeploy.Annotations,
			desiredDeploy.Labels, desiredDeploy.Annotations,
		)
		desiredDeploy.ResourceVersion = runtimeDeploy.ResourceVersion
		return d.client.Update(ctx, desiredDeploy)
	}

	return nil
}

func (d *Deployer) updateStatefulSet(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredSTS, runtimeSTS, err := unstructuredPairToTyped[appsv1.StatefulSet](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	// volumeClaimTemplates is immutable in StatefulSets; storage-size changes are handled
	// separately by HandleStorageSizeChange (PVC resize + STS delete/recreate). Exclude it
	// from the comparison to avoid triggering an Update that Kubernetes will reject or silently ignore.
	desiredSpec := maps.Clone(desiredObj.Object["spec"].(map[string]any))
	runtimeSpec := maps.Clone(runtimeObj.Object["spec"].(map[string]any))
	delete(desiredSpec, "volumeClaimTemplates")
	delete(runtimeSpec, "volumeClaimTemplates")

	if !equality.Semantic.DeepDerivative(desiredSpec, runtimeSpec) ||
		!isMapSubset(runtimeObj.GetLabels(), desiredObj.GetLabels()) ||
		!isMapSubset(runtimeObj.GetAnnotations(), desiredObj.GetAnnotations()) {
		logUpdateInfo(runtimeObj)
		// Merge desired labels/annotations into runtime to preserve user-added entries.
		runtimeSTS.Labels, runtimeSTS.Annotations = mergeMetadata(
			runtimeSTS.Labels, runtimeSTS.Annotations,
			desiredSTS.Labels, desiredSTS.Annotations,
		)
		// Only update the mutable Spec fields; volumeClaimTemplates is immutable.
		runtimeSTS.Spec.Replicas = desiredSTS.Spec.Replicas
		runtimeSTS.Spec.Template = desiredSTS.Spec.Template
		runtimeSTS.Spec.UpdateStrategy = desiredSTS.Spec.UpdateStrategy
		runtimeSTS.Spec.MinReadySeconds = desiredSTS.Spec.MinReadySeconds
		runtimeSTS.Spec.PersistentVolumeClaimRetentionPolicy = desiredSTS.Spec.PersistentVolumeClaimRetentionPolicy
		runtimeSTS.Spec.Ordinals = desiredSTS.Spec.Ordinals
		return d.client.Update(ctx, runtimeSTS)
	}

	return nil
}

func (d *Deployer) updateService(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredService, runtimeService, err := unstructuredPairToTyped[corev1.Service](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	// Use unstructured Spec comparison to avoid Go zero-value conflicts with cluster defaults.
	if !equality.Semantic.DeepDerivative(desiredObj.Object["spec"], runtimeObj.Object["spec"]) ||
		!isMapSubset(runtimeObj.GetLabels(), desiredObj.GetLabels()) ||
		!isMapSubset(runtimeObj.GetAnnotations(), desiredObj.GetAnnotations()) {
		desiredService.ResourceVersion = runtimeService.ResourceVersion
		desiredService.Spec.ClusterIP = runtimeService.Spec.ClusterIP
		desiredService.Spec.ClusterIPs = runtimeService.Spec.ClusterIPs
		logUpdateInfo(runtimeObj)
		return d.client.Update(ctx, desiredService)
	}

	return nil
}

func (d *Deployer) updateConfigMap(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredConfigMap, runtimeConfigMap, err := unstructuredPairToTyped[corev1.ConfigMap](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	if !equality.Semantic.DeepDerivative(desiredConfigMap.Data, runtimeConfigMap.Data) ||
		!isMapSubset(runtimeConfigMap.Labels, desiredConfigMap.Labels) ||
		!isMapSubset(runtimeConfigMap.Annotations, desiredConfigMap.Annotations) {
		logUpdateInfo(runtimeObj)
		return d.client.Update(ctx, desiredConfigMap)
	}

	return nil
}

func (d *Deployer) updateSecret(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredSecret, runtimeSecret, err := unstructuredPairToTyped[corev1.Secret](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	// Handle StringData by converting it to Data for comparison.
	// This prevents an infinite loop where the operator constantly tries to update secrets
	// defined with StringData because the Kube API converts it to Data on the server side,
	// causing DeepDerivative(nil, runtime.Data) to return true (if ignoring nil).
	if len(desiredSecret.StringData) > 0 {
		if desiredSecret.Data == nil {
			desiredSecret.Data = make(map[string][]byte)
		}
		for k, v := range desiredSecret.StringData {
			desiredSecret.Data[k] = []byte(v)
		}
	}

	// Changes to Secret.Type are not handled here (they typically require delete/recreate),
	// so only Data is compared.
	if !equality.Semantic.DeepDerivative(desiredSecret.Data, runtimeSecret.Data) {
		logUpdateInfo(desiredObj)
		desiredSecret.ResourceVersion = runtimeSecret.ResourceVersion
		return d.client.Update(ctx, desiredSecret)
	}
	return nil
}

func (d *Deployer) updateClusterRole(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredClusterRole, runtimeClusterRole, err := unstructuredPairToTyped[rbacv1.ClusterRole](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	if !equality.Semantic.DeepDerivative(desiredClusterRole.Rules, runtimeClusterRole.Rules) ||
		!equality.Semantic.DeepDerivative(desiredClusterRole.AggregationRule, runtimeClusterRole.AggregationRule) {
		logUpdateInfo(desiredObj)
		return d.client.Update(ctx, desiredClusterRole)
	}
	return nil
}

func (d *Deployer) updateClusterRoleBinding(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredClusterRoleBinding, runtimeClusterRoleBinding, err := unstructuredPairToTyped[rbacv1.ClusterRoleBinding](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	if !equality.Semantic.DeepDerivative(desiredClusterRoleBinding.Subjects, runtimeClusterRoleBinding.Subjects) ||
		!equality.Semantic.DeepDerivative(desiredClusterRoleBinding.RoleRef, runtimeClusterRoleBinding.RoleRef) {
		logUpdateInfo(desiredObj)
		return d.client.Update(ctx, desiredClusterRoleBinding)
	}
	return nil
}

func hasMCOControllerOwner(ownerRefs []metav1.OwnerReference) bool {
	for _, ownerRef := range ownerRefs {
		if ownerRef.Kind == "MultiClusterObservability" &&
			strings.HasPrefix(ownerRef.APIVersion, "observability.open-cluster-management.io/") &&
			ownerRef.Controller != nil && *ownerRef.Controller {
			return true
		}
	}
	return false
}

func (d *Deployer) updateCRD(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredCRD, runtimeCRD, err := unstructuredPairToTyped[apiextensionsv1.CustomResourceDefinition](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	desiredCRD.ResourceVersion = runtimeCRD.ResourceVersion

	if !equality.Semantic.DeepDerivative(desiredCRD.Spec, runtimeCRD.Spec) {
		logUpdateInfo(runtimeObj)
		if mcoconfig.GetMCOASupportedCRDVersion(desiredCRD.Name) != "" {
			log.V(1).Info("Applying MCOA CRD with SSA", "name", desiredCRD.Name)
			applyOpts := []client.ApplyOption{
				client.FieldOwner(mcoconfig.GetMonitoringCRName()),
			}
			if hasMCOControllerOwner(runtimeCRD.GetOwnerReferences()) {
				log.V(1).Info("Forcing ownership on MCO-controlled CRD", "name", desiredCRD.Name)
				applyOpts = append(applyOpts, client.ForceOwnership)
			}
			err := d.client.Apply(ctx, client.ApplyConfigurationFromUnstructured(desiredObj), applyOpts...)
			if err != nil {
				if errors.IsConflict(err) {
					log.V(1).Info("Conflict applying MCOA CRD, likely managed by another operator, skipping update", "name", desiredCRD.Name, "error", err.Error())
					return nil
				}
				return fmt.Errorf("failed to apply MCOA CRD with SSA for %s: %w", desiredCRD.Name, err)
			}
			return nil
		}
		return d.client.Update(ctx, desiredCRD)
	}

	return nil
}

func (d *Deployer) updatePrometheus(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredPrometheus, runtimePrometheus, err := unstructuredPairToTyped[prometheusv1.Prometheus](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	// On GKE clusters, it was observed that the runtime object was not in sync with the object attributes
	// seen via kube client. There may be an issue with caching inside the operator that may need to be
	// investigated. For now, if the Prometheus attributes are not picked up by operator, by performing the
	// the two operations, the object will be correctly regenetated.
	// 1. delete Prometheus object
	// 2. delete endpoint operator pod

	// inherit resource version if not specified
	if desiredPrometheus.ResourceVersion != runtimePrometheus.ResourceVersion {
		desiredPrometheus.ResourceVersion = runtimePrometheus.ResourceVersion
	}

	if runtimePrometheus.Spec.AdditionalAlertManagerConfigs != nil {
		log.Info("Runtime Prometheus: AdditionalAlertManagerConfig", "object",
			fmt.Sprintf("%v", runtimePrometheus.Spec.AdditionalAlertManagerConfigs))
	} else {
		log.Info("Runtime Prometheus: AdditionalAlertManagerConfig is null")
	}

	if desiredPrometheus.Spec.AdditionalAlertManagerConfigs != nil {
		log.Info("Desired Prometheus: AdditionalAlertManagerConfig", "object:",
			fmt.Sprintf("%v", desiredPrometheus.Spec.AdditionalAlertManagerConfigs))
	} else {
		log.Info("Desired Prometheus: AdditionalAlertManagerConfig is null")
	}

	if !equality.Semantic.DeepDerivative(desiredPrometheus.Spec, runtimePrometheus.Spec) {
		logUpdateInfo(runtimeObj)
		return d.client.Update(ctx, desiredPrometheus)
	} else {
		log.Info("Runtime Prometheus and Desired Prometheus are semantically equal!")
	}
	return nil
}

func (d *Deployer) updatePrometheusRule(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredPrometheusRule, runtimePrometheusRule, err := unstructuredPairToTyped[prometheusv1.PrometheusRule](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	// Use ssa if MCOA
	if mcoconfig.MultiClusterObservabilityAddon == desiredPrometheusRule.Labels["app.kubernetes.io/part-of"] {
		// Merge labels
		desiredLabels := maps.Clone(runtimePrometheusRule.GetLabels())
		maps.Copy(desiredLabels, desiredPrometheusRule.Labels)
		desiredPrometheusRule.Labels = desiredLabels

		desiredObj.SetLabels(desiredLabels)

		if !equality.Semantic.DeepDerivative(desiredPrometheusRule.Spec, runtimePrometheusRule.Spec) || !maps.Equal(desiredPrometheusRule.Labels, runtimePrometheusRule.Labels) {
			logUpdateInfo(runtimeObj)
			return d.client.Apply(ctx, client.ApplyConfigurationFromUnstructured(desiredObj), client.ForceOwnership, client.FieldOwner(mcoconfig.GetMonitoringCRName()))
		}
	} else if !equality.Semantic.DeepDerivative(desiredPrometheusRule.Spec, runtimePrometheusRule.Spec) {
		logUpdateInfo(runtimeObj)
		if desiredPrometheusRule.ResourceVersion != runtimePrometheusRule.ResourceVersion {
			desiredPrometheusRule.ResourceVersion = runtimePrometheusRule.ResourceVersion
		}

		return d.client.Update(ctx, desiredPrometheusRule)
	}

	return nil
}

func (d *Deployer) updateIngress(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredIngress, runtimeIngress, err := unstructuredPairToTyped[networkingv1.Ingress](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	if !equality.Semantic.DeepDerivative(desiredIngress.Spec, runtimeIngress.Spec) {
		logUpdateInfo(runtimeObj)
		return d.client.Update(ctx, desiredIngress)
	}

	return nil
}

func (d *Deployer) updateRole(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredRole, runtimeRole, err := unstructuredPairToTyped[rbacv1.Role](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	if !equality.Semantic.DeepDerivative(desiredRole.Rules, runtimeRole.Rules) {
		logUpdateInfo(runtimeObj)
		return d.client.Update(ctx, desiredRole)
	}

	return nil
}

func (d *Deployer) updateRoleBinding(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredRoleBinding, runtimeRoleBinding, err := unstructuredPairToTyped[rbacv1.RoleBinding](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	if !equality.Semantic.DeepDerivative(desiredRoleBinding.Subjects, runtimeRoleBinding.Subjects) ||
		!equality.Semantic.DeepDerivative(desiredRoleBinding.RoleRef, runtimeRoleBinding.RoleRef) {
		logUpdateInfo(runtimeObj)
		return d.client.Update(ctx, desiredRoleBinding)
	}

	return nil
}

func (d *Deployer) updateServiceAccount(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredServiceAccount, runtimeServiceAccount, err := unstructuredPairToTyped[corev1.ServiceAccount](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	if !equality.Semantic.DeepDerivative(desiredServiceAccount.ImagePullSecrets, runtimeServiceAccount.ImagePullSecrets) ||
		!equality.Semantic.DeepDerivative(desiredServiceAccount.Secrets, runtimeServiceAccount.Secrets) ||
		!isMapSubset(runtimeServiceAccount.Annotations, desiredServiceAccount.Annotations) {
		logUpdateInfo(runtimeObj)
		runtimeServiceAccount.Labels, runtimeServiceAccount.Annotations = mergeMetadata(
			runtimeServiceAccount.Labels, runtimeServiceAccount.Annotations,
			desiredServiceAccount.Labels, desiredServiceAccount.Annotations,
		)
		if len(desiredServiceAccount.ImagePullSecrets) > 0 {
			runtimeServiceAccount.ImagePullSecrets = desiredServiceAccount.ImagePullSecrets
		}
		if len(desiredServiceAccount.Secrets) > 0 {
			runtimeServiceAccount.Secrets = desiredServiceAccount.Secrets
		}
		return d.client.Update(ctx, runtimeServiceAccount)
	}

	return nil
}

func (d *Deployer) updateDaemonSet(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredDaemonSet, runtimeDaemonSet, err := unstructuredPairToTyped[appsv1.DaemonSet](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	if !equality.Semantic.DeepDerivative(desiredDaemonSet.Spec, runtimeDaemonSet.Spec) {
		logUpdateInfo(runtimeObj)
		return d.client.Update(ctx, desiredDaemonSet)
	}

	return nil
}

func (d *Deployer) updateServiceMonitor(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredServiceMonitor, runtimeServiceMonitor, err := unstructuredPairToTyped[prometheusv1.ServiceMonitor](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	if !equality.Semantic.DeepDerivative(desiredServiceMonitor.Spec, runtimeServiceMonitor.Spec) {
		logUpdateInfo(runtimeObj)
		return d.client.Update(ctx, desiredServiceMonitor)
	}

	return nil
}

func (d *Deployer) applyAddOnDeploymentConfig(
	ctx context.Context,
	desiredObj *unstructured.Unstructured,
) error {
	desiredAODC := &addonv1beta1.AddOnDeploymentConfig{}
	if err := unstructuredToType(desiredObj, desiredAODC); err != nil {
		return fmt.Errorf("failed to convert desiredObj %s/%s/%s: %w", desiredObj.GetKind(), desiredObj.GetNamespace(), desiredObj.GetName(), err)
	}

	// 1. Get the current object to check for legacy ownership
	runtimeObj := &unstructured.Unstructured{}
	runtimeObj.SetGroupVersionKind(desiredObj.GroupVersionKind())
	err := d.client.Get(ctx, types.NamespacedName{Name: desiredObj.GetName(), Namespace: desiredObj.GetNamespace()}, runtimeObj)
	if err != nil {
		if errors.IsNotFound(err) {
			log.Info("Apply (Create)", "kind", desiredObj.GroupVersionKind().Kind, "kindVersion", desiredObj.GroupVersionKind().Version, "name", desiredObj.GetName())
			return d.client.Apply(ctx, client.ApplyConfigurationFromUnstructured(desiredObj), client.ForceOwnership, client.FieldOwner(d.fieldOwner))
		}
		return err
	}

	runtimeAODC := &addonv1beta1.AddOnDeploymentConfig{}
	if err := unstructuredToType(runtimeObj, runtimeAODC); err != nil {
		return fmt.Errorf("failed to convert runtimeObj %s/%s/%s: %w", runtimeObj.GetKind(), runtimeObj.GetNamespace(), runtimeObj.GetName(), err)
	}

	// 2. Detect Legacy Ownership
	// SSA cannot delete slice elements previously owned by an Update operation.
	// We parse the raw JSON to check if customizedVariables is still owned by an Update.
	hasLegacyOwnership := false
	for _, mf := range runtimeAODC.ManagedFields {
		if (mf.Manager == config.MCOOperatorManagerName || mf.Manager == d.fieldOwner) && mf.Operation == metav1.ManagedFieldsOperationUpdate {
			if mf.FieldsV1 != nil {
				var fields map[string]any
				if err := json.Unmarshal(mf.FieldsV1.GetRawBytes(), &fields); err == nil {
					if spec, ok := fields["f:spec"].(map[string]any); ok {
						if _, ok := spec["f:customizedVariables"]; ok {
							hasLegacyOwnership = true
							break
						}
					}
				}
			}
		}
	}

	// 3. Migration Path: Perform a destructive Update to clear zombie fields
	if hasLegacyOwnership {
		var newManagedFields []metav1.ManagedFieldsEntry
		for _, mf := range runtimeAODC.ManagedFields {
			if mf.Manager != config.MCOOperatorManagerName && mf.Manager != d.fieldOwner {
				newManagedFields = append(newManagedFields, mf)
			}
		}

		// Preserve metadata while clearing zombie fields in Spec/Labels/Annotations
		runtimeAODC.ManagedFields = newManagedFields
		runtimeAODC.Spec = desiredAODC.Spec
		runtimeAODC.Labels = desiredAODC.Labels
		runtimeAODC.Annotations = desiredAODC.Annotations

		logUpdateInfo(runtimeObj)
		if err := d.client.Update(ctx, runtimeAODC, client.FieldOwner(config.LegacyCleanerManagerName)); err != nil {
			return err
		}
	}

	log.Info("Apply", "kind", desiredObj.GroupVersionKind().Kind, "kindVersion", desiredObj.GroupVersionKind().Version, "name", desiredObj.GetName())
	return d.client.Apply(ctx, client.ApplyConfigurationFromUnstructured(desiredObj), client.ForceOwnership, client.FieldOwner(d.fieldOwner))
}

func (d *Deployer) updateClusterManagementAddOn(
	ctx context.Context,
	desiredObj, runtimeObj *unstructured.Unstructured,
) error {
	desiredCMAO, runtimeCMAO, err := unstructuredPairToTyped[addonv1beta1.ClusterManagementAddOn](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	if !equality.Semantic.DeepEqual(desiredCMAO.Spec, runtimeCMAO.Spec) || !maps.Equal(desiredCMAO.Annotations, runtimeCMAO.Annotations) {
		logUpdateInfo(runtimeObj)
		if desiredCMAO.ResourceVersion != runtimeCMAO.ResourceVersion {
			desiredCMAO.ResourceVersion = runtimeCMAO.ResourceVersion
		}
		return d.client.Update(ctx, desiredCMAO)
	}

	return nil
}

func (d *Deployer) updateScrapeConfig(ctx context.Context, desiredObj, runtimeObj *unstructured.Unstructured) error {
	desiredSC, runtimeSC, err := unstructuredPairToTyped[monitoringv1alpha1.ScrapeConfig](desiredObj, runtimeObj)
	if err != nil {
		return err
	}

	// Merge labels
	desiredLabels := maps.Clone(runtimeSC.GetLabels())
	if desiredLabels == nil {
		desiredLabels = make(map[string]string)
	}
	maps.Copy(desiredLabels, desiredSC.Labels)

	// Set the merged labels on the unstructured object to preserve the original apiVersion
	// We MUST patch using the unstructured object (desiredObj) rather than the typed object (desiredSC).
	// The typed object (monitoringv1alpha1.ScrapeConfig) comes from the prometheus-operator package,
	// which registers its scheme as 'monitoring.coreos.com/v1alpha1'.
	// Using the typed object would cause the controller-runtime client to issue a patch to the wrong API group,
	// resulting in a NoMatchError because our templates use the 'monitoring.rhobs/v1alpha1' API group.
	desiredObj.SetLabels(desiredLabels)

	if !equality.Semantic.DeepDerivative(desiredSC.Spec, runtimeSC.Spec) || !maps.Equal(desiredLabels, runtimeSC.Labels) {
		logUpdateInfo(runtimeObj)
		return d.client.Apply(ctx, client.ApplyConfigurationFromUnstructured(desiredObj), client.ForceOwnership, client.FieldOwner(d.fieldOwner))
	}

	return nil
}

// unstructuredToType converts an unstructured.Unstructured object to a specified type.
// It marshals the object to JSON and then unmarshals it into the target type.
// The target parameter must be a pointer to the type T.
func unstructuredToType[T any](obj *unstructured.Unstructured, target T) error {
	jsonData, err := obj.MarshalJSON()
	if err != nil {
		return err
	}
	return json.Unmarshal(jsonData, target)
}

// unstructuredPairToTyped converts a pair of unstructured.Unstructured objects to a specified type.
func unstructuredPairToTyped[T any](obja, objb *unstructured.Unstructured) (*T, *T, error) {
	a := new(T)
	if err := unstructuredToType(obja, a); err != nil {
		return nil, nil, fmt.Errorf("failed to convert obja %s/%s/%s: %w", obja.GetKind(), obja.GetNamespace(), obja.GetName(), err)
	}
	if ro, ok := any(a).(runtime.Object); ok {
		ro.GetObjectKind().SetGroupVersionKind(obja.GroupVersionKind())
	}

	b := new(T)
	if err := unstructuredToType(objb, b); err != nil {
		return nil, nil, fmt.Errorf("failed to convert objb %s/%s/%s: %w", objb.GetKind(), objb.GetNamespace(), objb.GetName(), err)
	}
	if ro, ok := any(b).(runtime.Object); ok {
		ro.GetObjectKind().SetGroupVersionKind(objb.GroupVersionKind())
	}

	return a, b, nil
}

func logUpdateInfo(obj *unstructured.Unstructured) {
	log.Info("Update", "kind", obj.GroupVersionKind().Kind, "kindVersion", obj.GroupVersionKind().Version, "name", obj.GetName())
}

func (d *Deployer) Undeploy(ctx context.Context, obj *unstructured.Unstructured, mco client.Object) error {
	found := &unstructured.Unstructured{}
	found.SetGroupVersionKind(obj.GroupVersionKind())
	err := d.client.Get(
		ctx,
		types.NamespacedName{Name: obj.GetName(), Namespace: obj.GetNamespace()},
		found,
	)
	if err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return err
	}

	// Only delete resources that are explicitly controlled by the passed MCO CR.
	// This is a safety measure to prevent deleting shared resources such as some MCOA CRDs that are deployed using server-side apply.
	if !isControllerOwner(found.GetOwnerReferences(), mco) {
		log.V(1).Info("Skipping deletion of resource not controlled by MCO", "Kind", found.GetKind(), "Name", found.GetName(), "Namespace", found.GetNamespace())
		return nil
	}

	log.Info("Deleting controlled resource", "Kind", found.GetKind(), "Name", found.GetName(), "Namespace", found.GetNamespace())
	return d.client.Delete(ctx, found)
}

func isMapSubset(superset, subset map[string]string) bool {
	if len(subset) > len(superset) {
		return false
	}

	for key, value := range subset {
		if val, ok := superset[key]; !ok || val != value {
			return false
		}
	}
	return true
}

func isControllerOwner(ownerRefs []metav1.OwnerReference, obj client.Object) bool {
	for _, ownerRef := range ownerRefs {
		if ownerRef.UID == obj.GetUID() && ownerRef.Controller != nil && *ownerRef.Controller {
			return true
		}
	}

	return false
}

// mergeMetadata returns merged label and annotation maps where desired values override
// runtime values on conflict, but runtime-only entries (user additions) are preserved.
func mergeMetadata(runtimeLabels, runtimeAnnotations, desiredLabels, desiredAnnotations map[string]string) (map[string]string, map[string]string) {
	merged := maps.Clone(runtimeLabels)
	if merged == nil {
		merged = make(map[string]string)
	}
	maps.Copy(merged, desiredLabels)

	mergedAnnotations := maps.Clone(runtimeAnnotations)
	if mergedAnnotations == nil {
		mergedAnnotations = make(map[string]string)
	}
	maps.Copy(mergedAnnotations, desiredAnnotations)

	return merged, mergedAnnotations
}
