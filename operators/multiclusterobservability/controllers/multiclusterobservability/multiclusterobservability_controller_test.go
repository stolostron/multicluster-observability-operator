// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package multiclusterobservability

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	imagev1 "github.com/openshift/api/image/v1"
	oauthv1 "github.com/openshift/api/oauth/v1"
	operatorv1 "github.com/openshift/api/operator/v1"
	routev1 "github.com/openshift/api/route/v1"
	fakeimageclient "github.com/openshift/client-go/image/clientset/versioned/fake"
	fakeimagev1client "github.com/openshift/client-go/image/clientset/versioned/typed/image/v1/fake"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	mcoshared "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/shared"
	oav1beta1 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta1"
	mcov1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	rsutility "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/controllers/analytics/rightsizing/rs-utility"
	mcostatusctrl "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/controllers/status"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/rendering"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/rendering/templates"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/util"
	"github.com/stolostron/multicluster-observability-operator/operators/pkg/deploying"
	"github.com/stolostron/multicluster-observability-operator/operators/pkg/util/tlstesting"
	observatoriumv1alpha1 "github.com/stolostron/observatorium-operator/api/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	storev1 "k8s.io/api/storage/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	_ "k8s.io/client-go/plugin/pkg/client/auth/gcp"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	addonv1alpha1 "open-cluster-management.io/api/addon/v1alpha1"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	clusterv1beta1 "open-cluster-management.io/api/cluster/v1beta1"
	workv1 "open-cluster-management.io/api/work/v1"
	policyv1 "open-cluster-management.io/governance-policy-propagator/api/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	migrationv1alpha1 "sigs.k8s.io/kube-storage-version-migrator/pkg/apis/migration/v1alpha1"
)

func init() {
	ctrl.SetLogger(zap.New(zap.UseDevMode(true), zap.WriteTo(os.Stdout)))
	os.Setenv("UNIT_TEST", "true")
}

func setupTest(t *testing.T) func() {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get work dir: (%v)", err)
	}
	t.Log("begin setupTest")
	os.MkdirAll(path.Join(wd, "../../tests"), 0o755)
	testManifestsPath := path.Join(wd, "../../tests/manifests")
	manifestsPath := path.Join(wd, "../../manifests")
	os.Setenv("TEMPLATES_PATH", testManifestsPath)
	templates.ResetTemplates()
	// clean up the manifest path if left over from previous test
	if fi, err := os.Lstat(testManifestsPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		if err = os.Remove(testManifestsPath); err != nil {
			t.Logf("Failed to delete symlink(%s) for the test manifests: (%v)", testManifestsPath, err)
		}
	}
	err = os.Symlink(manifestsPath, testManifestsPath)
	if err != nil {
		t.Fatalf("Failed to create symbollink(%s) to(%s) for the test manifests: (%v)", testManifestsPath, manifestsPath, err)
	}
	t.Log("setupTest done")

	return func() {
		t.Log("begin teardownTest")
		if err = os.Remove(testManifestsPath); err != nil {
			t.Logf("Failed to delete symbollink(%s) for the test manifests: (%v)", testManifestsPath, err)
		}
		os.Remove(path.Join(wd, "../../tests"))
		os.Unsetenv("TEMPLATES_PATH")
		t.Log("teardownTest done")
	}
}

func newTestCert(name string, namespace string) *corev1.Secret {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	serialNumber, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		panic(err)
	}
	cert := &x509.Certificate{
		SerialNumber: serialNumber,
		Subject:      pkix.Name{CommonName: "test"},
		NotBefore:    time.Now(),
		NotAfter:     time.Now().Add(1 * time.Hour),
		KeyUsage:     x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IsCA:         true,
	}

	certBytes, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certBytes})

	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Data: map[string][]byte{
			"ca.crt":  certPEM,
			"tls.crt": certPEM,
			"tls.key": keyPEM,
		},
	}
}

var testImagemanifestsMap = map[string]string{
	"endpoint_monitoring_operator":     "test.io/endpoint-monitoring:test",
	"grafana":                          "test.io/origin-grafana:test",
	"grafana_dashboard_loader":         "test.io/grafana-dashboard-loader:test",
	"management_ingress":               "test.io/management-ingress:test",
	"observatorium":                    "test.io/observatorium:test",
	"observatorium_operator":           "test.io/observatorium-operator:test",
	"prometheus_alertmanager":          "test.io/prometheus-alertmanager:test",
	"configmap_reloader":               "test.io/configmap-reloader:test",
	"rbac_query_proxy":                 "test.io/rbac-query-proxy:test",
	"thanos":                           "test.io/thanos:test",
	"thanos_receive_controller":        "test.io/thanos_receive_controller:test",
	"kube_rbac_proxy":                  "test.io/kube-rbac-proxy:test",
	"multicluster_observability_addon": "test.io/multicluster-observability-addon:test",
}

func newTestImageManifestsConfigMap(namespace, version string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.ImageManifestConfigMapNamePrefix + version,
			Namespace: namespace,
			Labels: map[string]string{
				config.OCMManifestConfigMapTypeLabelKey:    config.OCMManifestConfigMapTypeLabelValue,
				config.OCMManifestConfigMapVersionLabelKey: version,
			},
		},
		Data: testImagemanifestsMap,
	}
}

func newMCHInstanceWithVersion(namespace, version string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": config.MCHGroup + "/" + config.MCHVersion,
			"kind":       config.MCHKind,
			"metadata": map[string]interface{}{
				"name":      "test",
				"namespace": namespace,
			},
			"status": map[string]interface{}{
				"currentVersion": version,
				"desiredVersion": version,
			},
		},
	}
}

func createObservatoriumAPIService(name, namespace string) *corev1.Service {
	return &corev1.Service{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "Service",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name + "-observatorium-api",
			Namespace: namespace,
			Labels: map[string]string{
				"app.kubernetes.io/component": "api",
				"app.kubernetes.io/instance":  name,
			},
		},
		Spec: corev1.ServiceSpec{},
	}
}

func newClusterManagementAddon() *addonv1beta1.ClusterManagementAddOn {
	return &addonv1beta1.ClusterManagementAddOn{
		TypeMeta: metav1.TypeMeta{
			APIVersion: addonv1beta1.SchemeGroupVersion.String(),
			Kind:       "ClusterManagementAddOn",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: "ObservabilityController",
		},
		Spec: addonv1beta1.ClusterManagementAddOnSpec{
			AddOnMeta: addonv1beta1.AddOnMeta{
				DisplayName: "ObservabilityController",
				Description: "ObservabilityController Description",
			},
			DefaultConfigs: []addonv1beta1.AddOnConfig{
				{
					ConfigGroupResource: addonv1beta1.ConfigGroupResource{
						Group:    "observability.open-cluster-management.io",
						Resource: "observabilityaddons",
					},
				},
			},
		},
	}
}

func createReadyStatefulSet(name, namespace, statefulSetName string) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "apps/v1",
			Kind:       "StatefulSet",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      statefulSetName,
			Namespace: namespace,
			Labels: map[string]string{
				"observability.open-cluster-management.io/name": name,
			},
		},
		Status: appsv1.StatefulSetStatus{
			ReadyReplicas: 1,
			Replicas:      1,
		},
	}
}

func createFailedStatefulSet(name, namespace, statefulSetName string) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "apps/v1",
			Kind:       "StatefulSet",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      statefulSetName,
			Namespace: namespace,
			Labels: map[string]string{
				"observability.open-cluster-management.io/name": name,
			},
		},
		Status: appsv1.StatefulSetStatus{
			ReadyReplicas: 0,
			Replicas:      1,
		},
	}
}

func createReadyDeployment(name, namespace string) *appsv1.Deployment {
	return &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "apps/v1",
			Kind:       "Deployment",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				"app.kubernetes.io/component":                   "api",
				"app.kubernetes.io/instance":                    name,
				"observability.open-cluster-management.io/name": name,
			},
		},
		Status: appsv1.DeploymentStatus{
			ReadyReplicas:     1,
			AvailableReplicas: 1,
			Replicas:          1,
		},
	}
}

func createFailedDeployment(name, namespace string) *appsv1.Deployment {
	return &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "apps/v1",
			Kind:       "Deployment",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				"app.kubernetes.io/component":                   "api",
				"app.kubernetes.io/instance":                    name,
				"observability.open-cluster-management.io/name": name,
			},
		},
		Status: appsv1.DeploymentStatus{
			ReadyReplicas: 0,
			Replicas:      1,
		},
	}
}

func TestMultiClusterMonitoringCRUpdate(t *testing.T) {
	var (
		name      = "monitoring"
		namespace = config.GetDefaultNamespace()
	)

	defer setupTest(t)()
	tlstesting.NewFakeTLSClientBuilder().Build(t)
	// A MultiClusterObservability object with metadata and spec.
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Annotations: map[string]string{
				config.AnnotationKeyImageTagSuffix: "tag",
			},
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "test",
					Name: "test",
				},
				StorageClass:            "gp2",
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
			},
		},
	}

	// Register operator types with the runtime scheme.
	s := runtime.NewScheme()
	require.NoError(t, scheme.AddToScheme(s))
	require.NoError(t, mcov1beta2.SchemeBuilder.AddToScheme(s))
	require.NoError(t, oav1beta1.AddToScheme(s))
	require.NoError(t, observatoriumv1alpha1.AddToScheme(s))
	require.NoError(t, routev1.Install(s))
	require.NoError(t, oauthv1.AddToScheme(s))
	require.NoError(t, clusterv1.Install(s))
	require.NoError(t, clusterv1beta1.Install(s))
	require.NoError(t, policyv1.AddToScheme(s))
	require.NoError(t, addonv1beta1.Install(s))
	require.NoError(t, workv1.Install(s))
	require.NoError(t, migrationv1alpha1.SchemeBuilder.AddToScheme(s))
	require.NoError(t, operatorv1.AddToScheme(s))
	require.NoError(t, storev1.AddToScheme(s))

	svc := createObservatoriumAPIService(name, namespace)
	serverCACerts := newTestCert(config.ServerCACerts, namespace)
	clientCACerts := newTestCert(config.ClientCACerts, namespace)
	grafanaCert := newTestCert(config.GrafanaCerts, namespace)
	serverCert := newTestCert(config.ServerCerts, namespace)
	// byo case for proxy
	proxyRouteBYOCACerts := newTestCert(config.ProxyRouteBYOCAName, namespace)
	proxyRouteBYOCert := newTestCert(config.ProxyRouteBYOCERTName, namespace)
	clustermgmtAddon := newClusterManagementAddon()
	extensionApiserverAuthenticationCM := &corev1.ConfigMap{ // required by alertmanager
		ObjectMeta: metav1.ObjectMeta{
			Name:      "extension-apiserver-authentication",
			Namespace: "kube-system",
		},
		Data: map[string]string{
			"client-ca-file": "test",
		},
	}
	gp2StorageClass := newStorageClass("gp2", true)
	objs := []runtime.Object{
		mco, svc, serverCACerts, clientCACerts, proxyRouteBYOCACerts, grafanaCert, serverCert,
		proxyRouteBYOCert, clustermgmtAddon, extensionApiserverAuthenticationCM,
		gp2StorageClass,
	}
	// Create a fake client to mock API calls.
	cl := fake.NewClientBuilder().
		WithScheme(s).
		WithRuntimeObjects(objs...).
		WithStatusSubresource(
			&addonv1beta1.ManagedClusterAddOn{},
			&mcov1beta2.MultiClusterObservability{},
			&oav1beta1.ObservabilityAddon{},
		).
		Build()

	// Create fake imagestream client
	imageClient := &fakeimagev1client.FakeImageV1{Fake: &(fakeimageclient.NewSimpleClientset().Fake)}
	_, err := imageClient.ImageStreams(config.OauthProxyImageStreamNamespace).Create(t.Context(),
		&imagev1.ImageStream{
			ObjectMeta: metav1.ObjectMeta{
				Name:      config.OauthProxyImageStreamName,
				Namespace: config.OauthProxyImageStreamNamespace,
			},
			Spec: imagev1.ImageStreamSpec{
				Tags: []imagev1.TagReference{
					{
						Name: "v4.4",
						From: &corev1.ObjectReference{
							Kind: "DockerImage",
							Name: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
						},
					},
				},
			},
		}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Create a ReconcileMemcached object with the scheme and fake client.
	r := &MultiClusterObservabilityReconciler{
		Client:      cl,
		Scheme:      s,
		CRDMap:      map[string]bool{config.IngressControllerCRD: true},
		ImageClient: imageClient,
	}
	sr := &mcostatusctrl.StatusReconciler{
		Client: cl,
		Log:    log,
	}
	config.SetMonitoringCRName(name)
	// Mock request to simulate Reconcile() being called on an event for a
	// watched resource .
	req := ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name: name,
		},
	}

	// Create empty client. The test secret specified in MCO is not yet created.
	t.Log("Reconcile empty client")
	_, err = r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("reconcile: (%v)", err)
	}
	// wait for update status
	_, _ = sr.Reconcile(t.Context(), req)

	// verify openshiftcluster monitoring label is set to true in namespace
	updatedNS := &corev1.Namespace{}
	err = cl.Get(t.Context(), types.NamespacedName{
		Name: namespace,
	}, updatedNS)
	if err != nil {
		t.Fatalf("Failed to get namespace: (%v)", err)
	}
	if val, ok := updatedNS.ObjectMeta.Labels[config.OpenShiftClusterMonitoringlabel]; !ok || val != "true" {
		t.Fatalf("Failed to get correct namespace label, expect true")
	}

	updatedMCO := &mcov1beta2.MultiClusterObservability{}
	err = cl.Get(t.Context(), req.NamespacedName, updatedMCO)
	if err != nil {
		t.Fatalf("Failed to get MultiClusterObservability: (%v)", err)
	}

	status := mcostatusctrl.FindStatusCondition(updatedMCO.Status.Conditions, mcostatusctrl.ConditionTypeFailed)
	if status == nil || status.Reason != mcostatusctrl.ReasonObjectStorageNotFound {
		t.Errorf("Failed to get correct MCO status, expect Failed with ReasonObjectStorageNotFound")
	}

	err = cl.Create(t.Context(), createSecret("test", "test", namespace))
	if err != nil {
		t.Fatalf("Failed to create secret: (%v)", err)
	}

	// backup label test for Secret
	req2 := ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      "test",
			Namespace: namespace,
		},
	}

	t.Log("---- Reconcile secret, verify backup label ---- ")
	_, err = r.Reconcile(t.Context(), req2)
	if err != nil {
		t.Fatalf("reconcile: (%v)", err)
	}
	// wait for update status
	_, _ = sr.Reconcile(t.Context(), req)

	updatedObjectStoreSecret := &corev1.Secret{}
	err = r.Client.Get(t.Context(), req2.NamespacedName, updatedObjectStoreSecret)
	if err != nil {
		t.Fatalf("backup Failed to get ObjectStore secret (%v)", err)
	}

	if _, ok := updatedObjectStoreSecret.Labels[config.BackupLabelName]; !ok {
		t.Fatalf("Missing backup label on: (%v)", updatedObjectStoreSecret)
	}

	// backup label test for Configmap
	err = cl.Create(t.Context(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.AlertRuleCustomConfigMapName,
			Namespace: namespace,
		},
	})
	if err != nil {
		t.Fatalf("Failed to create configmap: (%v)", err)
	}

	req2 = ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      config.AlertRuleCustomConfigMapName,
			Namespace: namespace,
		},
	}

	t.Log("---- Reconcile configmap, verify backup label ---- ")
	_, err = r.Reconcile(t.Context(), req2)
	if err != nil {
		t.Fatalf("reconcile: (%v)", err)
	}
	// wait for update status
	_, _ = sr.Reconcile(t.Context(), req)

	updatedConfigmap := &corev1.ConfigMap{}
	err = r.Client.Get(t.Context(), req2.NamespacedName, updatedConfigmap)
	if err != nil {
		t.Fatalf("backup Failed to get configmap (%v)", err)
	}

	if _, ok := updatedConfigmap.Labels[config.BackupLabelName]; !ok {
		t.Fatalf("Missing backup label on: (%v)", updatedConfigmap)
	}

	updatedMCO = &mcov1beta2.MultiClusterObservability{}
	err = r.Client.Get(t.Context(), req.NamespacedName, updatedMCO)
	if err != nil {
		t.Fatalf("Failed to get MultiClusterObservability: (%v)", err)
	}
	status = mcostatusctrl.FindStatusCondition(updatedMCO.Status.Conditions, mcostatusctrl.ConditionTypeFailed)
	if status == nil || status.Reason != mcostatusctrl.ReasonDeploymentNotFound {
		t.Errorf("Failed to get correct MCO status, expect Failed with ReasonDeploymentNotFound")
	}
	expectedDeploymentNames := config.GetExpectedDeploymentNames()
	for _, deployName := range expectedDeploymentNames {
		deploy := createReadyDeployment(deployName, namespace)
		err = cl.Get(t.Context(), types.NamespacedName{Name: deploy.Name, Namespace: deploy.Namespace}, deploy)
		if errors.IsNotFound(err) {
			err = cl.Create(t.Context(), deploy)
			if err != nil {
				t.Fatalf("Failed to create deployment %s: %v", deployName, err)
			}
		}
	}

	// The right-sizing ScrapeConfig deployed by earlier MCO versions is removed on reconcile.
	vestigialRSScrapeConfig := &unstructured.Unstructured{}
	vestigialRSScrapeConfig.SetAPIVersion("monitoring.rhobs/v1alpha1")
	vestigialRSScrapeConfig.SetKind("ScrapeConfig")
	vestigialRSScrapeConfig.SetName(rightSizingScrapeConfigName)
	vestigialRSScrapeConfig.SetNamespace(namespace)
	vestigialRSScrapeConfig.SetOwnerReferences([]metav1.OwnerReference{
		*metav1.NewControllerRef(updatedMCO, mcov1beta2.GroupVersion.WithKind("MultiClusterObservability")),
	})
	require.NoError(t, cl.Create(t.Context(), vestigialRSScrapeConfig))

	_, err = r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("reconcile: (%v)", err)
	}
	// wait for update status
	_, _ = sr.Reconcile(t.Context(), req)

	err = cl.Get(t.Context(), types.NamespacedName{Name: rightSizingScrapeConfigName, Namespace: namespace}, vestigialRSScrapeConfig)
	assert.True(t, errors.IsNotFound(err), "the vestigial right-sizing ScrapeConfig should be deleted, got %v", err)

	updatedMCO = &mcov1beta2.MultiClusterObservability{}
	err = r.Client.Get(t.Context(), req.NamespacedName, updatedMCO)
	if err != nil {
		t.Fatalf("Failed to get MultiClusterObservability: (%v)", err)
	}
	status = mcostatusctrl.FindStatusCondition(updatedMCO.Status.Conditions, mcostatusctrl.ConditionTypeFailed)
	if status == nil || status.Reason != mcostatusctrl.ReasonStatefulSetNotFound {
		t.Errorf("Failed to get correct MCO status, expect Failed with ReasonStatefulSetNotFound")
	}

	expectedStatefulSetNames := config.GetExpectedStatefulSetNames()
	for _, statefulName := range expectedStatefulSetNames {
		deploy := createReadyStatefulSet(name, namespace, statefulName)
		err = cl.Get(t.Context(), types.NamespacedName{Name: deploy.Name, Namespace: deploy.Namespace}, deploy)
		if errors.IsNotFound(err) {
			err = cl.Create(t.Context(), deploy)
			if err != nil {
				t.Fatalf("Failed to create stateful set %s: %v", statefulName, err)
			}
		}
	}

	result, err := r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("reconcile: (%v)", err)
	}

	if result.Requeue {
		_, err = r.Reconcile(t.Context(), req)
		if err != nil {
			t.Fatalf("reconcile: (%v)", err)
		}
	}
	// wait for update status
	_, _ = sr.Reconcile(t.Context(), req)

	updatedMCO = &mcov1beta2.MultiClusterObservability{}
	err = r.Client.Get(t.Context(), req.NamespacedName, updatedMCO)
	if err != nil {
		t.Fatalf("Failed to get MultiClusterObservability: (%v)", err)
	}

	status = mcostatusctrl.FindStatusCondition(updatedMCO.Status.Conditions, mcostatusctrl.ConditionTypeReady)
	if status == nil || status.Reason != mcostatusctrl.ConditionTypeReady {
		t.Errorf("Failed to get correct MCO status, expect Ready")
	}

	status = mcostatusctrl.FindStatusCondition(updatedMCO.Status.Conditions, mcostatusctrl.ConditionTypeMetricsDisabled)
	if status != nil {
		t.Errorf("Expected no MetricsDisabled condition when EnableMetrics is true, got: %v", status)
	}

	err = cl.Delete(t.Context(), mco)
	if err != nil {
		t.Fatalf("Failed to delete mco: (%v)", err)
	}
	// reconcile to make sure the finalizer of the mco cr is deleted
	_, err = r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("reconcile: (%v)", err)
	}

	// wait for the stop status update channel is closed
	_, _ = sr.Reconcile(t.Context(), req)

	mco.Spec.ObservabilityAddonSpec.EnableMetrics = true
	mco.ObjectMeta.ResourceVersion = ""
	err = cl.Create(t.Context(), mco)
	if err != nil {
		t.Fatalf("Failed to create mco: (%v)", err)
	}
	_, err = r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("reconcile: (%v)", err)
	}
	// wait for update status
	_, _ = sr.Reconcile(t.Context(), req)

	updatedMCO = &mcov1beta2.MultiClusterObservability{}
	err = r.Client.Get(t.Context(), req.NamespacedName, updatedMCO)
	if err != nil {
		t.Fatalf("Failed to get MultiClusterObservability: (%v)", err)
	}

	status = mcostatusctrl.FindStatusCondition(updatedMCO.Status.Conditions, mcostatusctrl.ConditionTypeMetricsDisabled)
	if status != nil {
		t.Errorf("Should have not MetricsDisabled status")
	}

	// test StatefulSetNotReady status
	err = cl.Delete(t.Context(), createReadyStatefulSet(
		name,
		namespace,
		config.GetOperandNamePrefix()+"alertmanager"))
	if err != nil {
		t.Fatalf("Failed to delete alertmanager: (%v)", err)
	}
	failedAlertManager := createFailedStatefulSet(
		name,
		namespace,
		config.GetOperandNamePrefix()+"alertmanager")
	err = cl.Create(t.Context(), failedAlertManager)
	if err != nil {
		t.Fatalf("Failed to create alertmanager: (%v)", err)
	}
	_, err = r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("reconcile: (%v)", err)
	}
	// wait for update status
	_, _ = sr.Reconcile(t.Context(), req)

	updatedMCO = &mcov1beta2.MultiClusterObservability{}
	err = r.Client.Get(t.Context(), req.NamespacedName, updatedMCO)
	if err != nil {
		t.Fatalf("Failed to get MultiClusterObservability: (%v)", err)
	}

	status = mcostatusctrl.FindStatusCondition(updatedMCO.Status.Conditions, mcostatusctrl.ConditionTypeFailed)
	if status == nil || status.Reason != mcostatusctrl.ReasonStatefulSetNotReady {
		t.Errorf("Failed to get correct MCO status, expect Failed with ReasonStatefulSetNotReady, got %v", status)
	}

	// test DeploymentNotReady status
	err = cl.Delete(t.Context(), createReadyDeployment(config.GetOperandNamePrefix()+"rbac-query-proxy", namespace))
	if err != nil {
		t.Fatalf("Failed to delete rbac-query-proxy: (%v)", err)
	}
	err = cl.Delete(t.Context(), failedAlertManager)
	if err != nil {
		t.Fatalf("Failed to delete alertmanager: (%v)", err)
	}
	err = cl.Create(t.Context(), createReadyStatefulSet(
		name,
		namespace,
		config.GetOperandNamePrefix()+"alertmanager"))
	if err != nil {
		t.Fatalf("Failed to delete alertmanager: (%v)", err)
	}

	failedRbacProxy := createFailedDeployment(config.GetOperandNamePrefix()+config.RBACQueryProxy, namespace)
	err = cl.Create(t.Context(), failedRbacProxy)
	if err != nil {
		t.Fatalf("Failed to create rbac-query-proxy: (%v)", err)
	}
	_, err = r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("reconcile: (%v)", err)
	}
	// wait for update status
	_, _ = sr.Reconcile(t.Context(), req)

	updatedMCO = &mcov1beta2.MultiClusterObservability{}
	err = r.Client.Get(t.Context(), req.NamespacedName, updatedMCO)
	if err != nil {
		t.Fatalf("Failed to get MultiClusterObservability: (%v)", err)
	}

	status = mcostatusctrl.FindStatusCondition(updatedMCO.Status.Conditions, mcostatusctrl.ConditionTypeFailed)
	if status == nil || status.Reason != mcostatusctrl.ReasonDeploymentNotReady {
		t.Errorf("Failed to get correct MCO status, expect Failed with ReasonDeploymentNotReady, got %v", status)
	}

	// Test finalizer
	mco.ObjectMeta.Finalizers = []string{resFinalizer, "test-finalizerr"}
	mco.ObjectMeta.ResourceVersion = updatedMCO.ObjectMeta.ResourceVersion
	err = cl.Update(t.Context(), mco)
	if err != nil {
		t.Fatalf("Failed to update MultiClusterObservability: (%v)", err)
	}
	err = cl.Delete(t.Context(), mco)
	if err != nil {
		t.Fatalf("Failed to delete MultiClusterObservability: (%v)", err)
	}
	_, err = r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("reconcile for finalizer: (%v)", err)
	}
}

func TestInitFinalizationAddsResFinalizer(t *testing.T) {
	s := scheme.Scheme
	require.NoError(t, mcov1beta2.SchemeBuilder.AddToScheme(s))

	mco := &mcov1beta2.MultiClusterObservability{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "test",
			Finalizers: []string{certFinalizer},
		},
	}

	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(mco).Build()
	r := &MultiClusterObservabilityReconciler{
		Client: cl,
		Scheme: s,
		CRDMap: map[string]bool{},
	}

	res, err := r.initFinalization(t.Context(), mco)
	assert.NoError(t, err)
	assert.Zero(t, res)

	updated := &mcov1beta2.MultiClusterObservability{}
	err = cl.Get(t.Context(), types.NamespacedName{Name: "test"}, updated)
	assert.NoError(t, err)
	assert.Contains(t, updated.Finalizers, resFinalizer)
	assert.NotContains(t, updated.Finalizers, certFinalizer)
}

func TestInitFinalizationRemovesResFinalizerOnDelete(t *testing.T) {
	t.Skip("Delete-path sends on stopStatusUpdate channel; keep unit tests non-blocking")
}

func TestImageReplaceForMCO(t *testing.T) {
	var (
		name      = "test-monitoring"
		namespace = config.GetDefaultNamespace()
		version   = "2.3.0"
	)

	defer setupTest(t)()
	tlstesting.NewFakeTLSClientBuilder().Build(t)

	// A MultiClusterObservability object with metadata and spec.
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "test",
					Name: "test",
				},
				StorageClass:            "gp2",
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
			},
		},
	}

	// Register operator types with the runtime scheme.
	s := runtime.NewScheme()
	require.NoError(t, scheme.AddToScheme(s))
	require.NoError(t, mcov1beta2.SchemeBuilder.AddToScheme(s))
	require.NoError(t, observatoriumv1alpha1.AddToScheme(s))
	require.NoError(t, routev1.Install(s))
	require.NoError(t, oauthv1.AddToScheme(s))
	require.NoError(t, clusterv1.Install(s))
	require.NoError(t, clusterv1beta1.Install(s))
	require.NoError(t, policyv1.AddToScheme(s))
	require.NoError(t, addonv1beta1.Install(s))
	require.NoError(t, workv1.Install(s))
	require.NoError(t, migrationv1alpha1.SchemeBuilder.AddToScheme(s))
	require.NoError(t, operatorv1.AddToScheme(s))
	require.NoError(t, storev1.AddToScheme(s))

	observatoriumAPIsvc := createObservatoriumAPIService(name, namespace)
	serverCACerts := newTestCert(config.ServerCACerts, namespace)
	clientCACerts := newTestCert(config.ClientCACerts, namespace)
	grafanaCert := newTestCert(config.GrafanaCerts, namespace)
	serverCert := newTestCert(config.ServerCerts, namespace)
	// create the image manifest configmap
	testMCHInstance := newMCHInstanceWithVersion(config.GetMCONamespace(), version)
	imageManifestsCM := newTestImageManifestsConfigMap(config.GetMCONamespace(), version)
	clustermgmtAddon := newClusterManagementAddon()
	extensionApiserverAuthenticationCM := &corev1.ConfigMap{ // required by alertmanager
		ObjectMeta: metav1.ObjectMeta{
			Name:      "extension-apiserver-authentication",
			Namespace: "kube-system",
		},
		Data: map[string]string{
			"client-ca-file": "test",
		},
	}

	gp2StorageClass := newStorageClass("gp2", true)

	objs := []runtime.Object{
		mco, observatoriumAPIsvc, serverCACerts, clientCACerts, grafanaCert, serverCert,
		testMCHInstance, imageManifestsCM, clustermgmtAddon, extensionApiserverAuthenticationCM,
		gp2StorageClass,
	}
	// Create a fake client to mock API calls.
	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(objs...).Build()

	// Create fake imagestream client
	imageClient := &fakeimagev1client.FakeImageV1{Fake: &(fakeimageclient.NewSimpleClientset().Fake)}
	_, err := imageClient.ImageStreams(config.OauthProxyImageStreamNamespace).Create(t.Context(),
		&imagev1.ImageStream{
			ObjectMeta: metav1.ObjectMeta{
				Name:      config.OauthProxyImageStreamName,
				Namespace: config.OauthProxyImageStreamNamespace,
			},
			Spec: imagev1.ImageStreamSpec{
				Tags: []imagev1.TagReference{
					{
						Name: "v4.4",
						From: &corev1.ObjectReference{
							Kind: "DockerImage",
							Name: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
						},
					},
				},
			},
		}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Create a ReconcileMemcached object with the scheme and fake client.
	r := &MultiClusterObservabilityReconciler{
		Client:      cl,
		Scheme:      s,
		CRDMap:      map[string]bool{config.MCHCrdName: true, config.IngressControllerCRD: true},
		ImageClient: imageClient,
	}
	sr := &mcostatusctrl.StatusReconciler{
		Client: cl,
		Log:    log,
	}
	config.SetMonitoringCRName(name)

	// Mock request to simulate Reconcile() being called on an event for a watched resource .
	req := ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      config.MCHUpdatedRequestName,
			Namespace: config.GetMCONamespace(),
		},
	}

	// set the image manifests map for testing
	config.SetImageManifests(testImagemanifestsMap)

	// trigger another reconcile for MCH update event
	_, err = r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("reconcile: (%v)", err)
	}

	// wait for update status
	_, _ = sr.Reconcile(t.Context(), req)

	expectedDeploymentNames := []string{
		config.GetOperandNamePrefix() + config.Grafana,
		config.GetOperandNamePrefix() + config.ObservatoriumOperator,
		config.GetOperandNamePrefix() + config.RBACQueryProxy,
	}
	for _, deployName := range expectedDeploymentNames {
		deploy := &appsv1.Deployment{}
		err = cl.Get(t.Context(), types.NamespacedName{
			Name:      deployName,
			Namespace: namespace,
		}, deploy)
		if err != nil {
			t.Fatalf("Failed to get deployment %s: %v", deployName, err)
		}
		for _, container := range deploy.Spec.Template.Spec.Containers {
			imageKey := strings.ReplaceAll(container.Name, "-", "_")
			switch container.Name {
			case "oauth-proxy":
				// TODO: add oauth-proxy image to image manifests
				continue
			case "grafana-proxy":
				continue
			case "config-reloader":
				imageKey = "configmap_reloader"
			}
			imageValue, exists := testImagemanifestsMap[imageKey]
			if !exists {
				t.Fatalf("The image key(%s) for the container(%s) doesn't exist in the deployment(%s)", imageKey, container.Name, deployName)
			}
			if imageValue != container.Image {
				t.Fatalf(
					"The image(%s) for the container(%s) in the deployment(%s) should be replaced with the one(%s) in the image manifests",
					container.Image,
					container.Name,
					deployName,
					imageValue,
				)
			}
		}
	}

	expectedStatefulSetNames := []string{
		config.GetOperandNamePrefix() + config.Alertmanager,
	}
	for _, statefulName := range expectedStatefulSetNames {
		sts := &appsv1.StatefulSet{}
		err = cl.Get(t.Context(), types.NamespacedName{
			Name:      statefulName,
			Namespace: namespace,
		}, sts)
		if err != nil {
			t.Fatalf("Failed to get statefulset %s: %v", statefulName, err)
		}
		for _, container := range sts.Spec.Template.Spec.Containers {
			imageKey := strings.ReplaceAll(container.Name, "-", "_")
			switch container.Name {
			case "oauth-proxy", "alertmanager-proxy":
				// TODO: add oauth-proxy image to image manifests
				continue
			case "alertmanager":
				imageKey = "prometheus_alertmanager"
			case "config-reloader":
				imageKey = "configmap_reloader"
			}
			imageValue, exists := testImagemanifestsMap[imageKey]
			if !exists {
				t.Fatalf("The image key(%s) for the container(%s) doesn't exist in the statefulset(%s)", imageKey, container.Name, statefulName)
			}
			if imageValue != container.Image {
				t.Fatalf("The image(%s) for the container(%s) in the statefulset(%s) should not replace with the one in the image manifests", imageValue, container.Name, statefulName)
			}
		}
	}

	// wait for update status
	_, _ = sr.Reconcile(t.Context(), req)
}

func createSecret(key, name, namespace string) *corev1.Secret {
	s3Conf := &config.ObjectStorgeConf{
		Type: "s3",
		Config: config.Config{
			Bucket:    "bucket",
			Endpoint:  "endpoint",
			Insecure:  true,
			AccessKey: "access_key",
			SecretKey: "secret_key`",
		},
	}
	configYaml, _ := yaml.Marshal(s3Conf)

	configYamlMap := map[string][]byte{}
	configYamlMap[key] = configYaml

	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Type: "Opaque",
		Data: configYamlMap,
	}
}

func TestCheckObjStorageStatus(t *testing.T) {
	name := "monitoring"
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta:   metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "test",
					Name: "test",
				},
			},
		},
	}

	s := scheme.Scheme
	require.NoError(t, mcov1beta2.SchemeBuilder.AddToScheme(s))
	objs := []runtime.Object{mco}
	c := fake.NewClientBuilder().
		WithScheme(s).
		WithRuntimeObjects(objs...).
		WithStatusSubresource(&mcov1beta2.MultiClusterObservability{}).
		Build()
	sr := &mcostatusctrl.StatusReconciler{
		Client: c,
		Log:    ctrl.Log.WithName("test"),
	}
	req := reconcile.Request{
		NamespacedName: types.NamespacedName{Name: name},
	}

	// 1. Initial State: Secret missing
	_, err := sr.Reconcile(t.Context(), req)
	assert.NoError(t, err)
	_ = c.Get(t.Context(), req.NamespacedName, mco)
	failed := mcostatusctrl.FindStatusCondition(mco.Status.Conditions, mcostatusctrl.ConditionTypeFailed)
	assert.NotNil(t, failed)
	assert.Equal(t, mcostatusctrl.ReasonObjectStorageNotFound, failed.Reason)

	// 2. Secret created: Should transition out of failure (or at least different reason)
	err = c.Create(t.Context(), createSecret("test", "test", config.GetDefaultNamespace()))
	assert.NoError(t, err)

	_, err = sr.Reconcile(t.Context(), req)
	assert.NoError(t, err)
	_ = c.Get(t.Context(), req.NamespacedName, mco)
	failed = mcostatusctrl.FindStatusCondition(mco.Status.Conditions, mcostatusctrl.ConditionTypeFailed)
	// Might still be failed due to missing deployments, but shouldn't be ReasonObjectStorageNotFound
	if failed != nil {
		assert.NotEqual(t, mcostatusctrl.ReasonObjectStorageNotFound, failed.Reason)
	}

	// 3. Update secret to be invalid
	updateSecret := createSecret("error", "test", config.GetDefaultNamespace())
	updateSecret.ObjectMeta.ResourceVersion = "1"
	err = c.Update(t.Context(), updateSecret)
	assert.NoError(t, err)

	_, err = sr.Reconcile(t.Context(), req)
	assert.NoError(t, err)
	_ = c.Get(t.Context(), req.NamespacedName, mco)
	failed = mcostatusctrl.FindStatusCondition(mco.Status.Conditions, mcostatusctrl.ConditionTypeFailed)
	assert.NotNil(t, failed)
	assert.Equal(t, mcostatusctrl.ReasonObjectStorageInvalid, failed.Reason)
}

func TestHandleStorageSizeChange(t *testing.T) {
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta:   metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "test",
					Name: "test",
				},
				AlertmanagerStorageSize: "2Gi",
			},
		},
	}

	s := scheme.Scheme
	require.NoError(t, mcov1beta2.SchemeBuilder.AddToScheme(s))
	objs := []runtime.Object{
		mco,
		createStatefulSet(mco.Name, config.GetDefaultNamespace(), "test"),
		createPersistentVolumeClaim(mco.Name, config.GetDefaultNamespace(), "test"),
	}
	c := fake.NewClientBuilder().WithRuntimeObjects(objs...).Build()
	r := &MultiClusterObservabilityReconciler{
		Client: c,
		Scheme: s,
		LastStorageConfig: &mcov1beta2.StorageConfig{
			AlertmanagerStorageSize: "1Gi",
		},
	}
	r.HandleStorageSizeChange(context.TODO(), mco)

	pvc := &corev1.PersistentVolumeClaim{}
	err := c.Get(t.Context(), types.NamespacedName{
		Name:      "test",
		Namespace: config.GetDefaultNamespace(),
	}, pvc)

	if err == nil {
		if !pvc.Spec.Resources.Requests.Storage().Equal(resource.MustParse("2Gi")) {
			t.Errorf("update pvc failed: got %v, expected 2Gi", pvc.Spec.Resources.Requests.Storage())
		}
	} else {
		t.Errorf("update pvc failed: %v", err)
	}
}

func TestGetStorageClass(t *testing.T) {
	s := scheme.Scheme
	require.NoError(t, mcov1beta2.SchemeBuilder.AddToScheme(s))
	require.NoError(t, storev1.SchemeBuilder.AddToScheme(s))

	tests := []struct {
		name           string
		mcoSC          string
		storageClasses []runtime.Object
		expectedSC     string
	}{
		{
			name:  "configured SC exists on cluster",
			mcoSC: "fast-storage",
			storageClasses: []runtime.Object{
				&storev1.StorageClass{
					ObjectMeta: metav1.ObjectMeta{Name: "fast-storage"},
				},
				&storev1.StorageClass{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "standard",
						Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"},
					},
				},
			},
			expectedSC: "fast-storage",
		},
		{
			name:  "configured SC does not exist, falls back to cluster default",
			mcoSC: "gp2",
			storageClasses: []runtime.Object{
				&storev1.StorageClass{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "standard",
						Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"},
					},
				},
			},
			expectedSC: "standard",
		},
		{
			name:           "empty SC and no cluster default",
			mcoSC:          "",
			storageClasses: []runtime.Object{},
			expectedSC:     "",
		},
		{
			name:  "empty SC resolves to cluster default",
			mcoSC: "",
			storageClasses: []runtime.Object{
				&storev1.StorageClass{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "gp3",
						Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"},
					},
				},
			},
			expectedSC: "gp3",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mco := &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					StorageConfig: &mcov1beta2.StorageConfig{
						StorageClass: tt.mcoSC,
					},
				},
			}
			objs := append([]runtime.Object{mco}, tt.storageClasses...)
			c := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(objs...).Build()
			got, err := getStorageClass(context.TODO(), mco, c)
			assert.NoError(t, err)
			assert.Equal(t, tt.expectedSC, got)
		})
	}
}

func TestHandleStorageClassChange(t *testing.T) {
	s := scheme.Scheme
	require.NoError(t, mcov1beta2.SchemeBuilder.AddToScheme(s))

	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta:   metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "test",
					Name: "test",
				},
				StorageClass:            "gp3",
				AlertmanagerStorageSize: "1Gi",
			},
		},
	}

	receiveSts := &appsv1.StatefulSet{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "thanos-receive-default",
			Namespace: config.GetDefaultNamespace(),
			Labels: map[string]string{
				"app.kubernetes.io/instance": mco.GetName(),
				"app.kubernetes.io/name":     "thanos-receive",
			},
		},
	}

	storageName := "gp2"
	receivePVC := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "data-thanos-receive-default-0",
			Namespace: config.GetDefaultNamespace(),
			Labels: map[string]string{
				"app.kubernetes.io/instance": mco.GetName(),
				"app.kubernetes.io/name":     "thanos-receive",
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: &storageName,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse("1Gi"),
				},
			},
		},
	}

	objs := []runtime.Object{mco, receiveSts, receivePVC}
	c := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(objs...).Build()
	r := &MultiClusterObservabilityReconciler{
		Client: c,
		Scheme: s,
		LastStorageConfig: &mcov1beta2.StorageConfig{
			StorageClass:            "gp2",
			AlertmanagerStorageSize: "1Gi",
		},
	}

	// HandleStorageSizeChange detects storage class changed from gp2 -> gp3
	result, err := r.HandleStorageSizeChange(context.TODO(), mco)
	assert.NoError(t, err)
	assert.Nil(t, result)

	// Verify the StatefulSet was deleted
	sts := &appsv1.StatefulSet{}
	err = c.Get(context.TODO(), types.NamespacedName{
		Name:      "thanos-receive-default",
		Namespace: config.GetDefaultNamespace(),
	}, sts)
	assert.True(t, errors.IsNotFound(err), "StatefulSet should have been deleted")

	// Verify the PVC was deleted
	pvc := &corev1.PersistentVolumeClaim{}
	err = c.Get(context.TODO(), types.NamespacedName{
		Name:      "data-thanos-receive-default-0",
		Namespace: config.GetDefaultNamespace(),
	}, pvc)
	assert.True(t, errors.IsNotFound(err), "PVC should have been deleted")
}

func createStatefulSet(name, namespace, statefulSetName string) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "apps/v1",
			Kind:       "StatefulSet",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      statefulSetName,
			Namespace: namespace,
			Labels: map[string]string{
				"observability.open-cluster-management.io/name": name,
				"alertmanager": "observability",
			},
		},
	}
}

func createPersistentVolumeClaim(name, namespace, pvcName string) *corev1.PersistentVolumeClaim {
	storage := "gp2"
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pvcName,
			Namespace: namespace,
			Labels: map[string]string{
				"observability.open-cluster-management.io/name": name,
				"alertmanager": "observability",
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: &storage,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse("1Gi"),
				},
			},
		},
	}
}

func newStorageClass(name string, isDefault bool) *storev1.StorageClass {
	sc := &storev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Provisioner: "kubernetes.io/no-provisioner",
	}
	if isDefault {
		sc.Annotations = map[string]string{
			"storageclass.kubernetes.io/is-default-class": "true",
		}
	}
	return sc
}

func TestPrometheusRulesRemovedFromOpenshiftMonitoringNamespace(t *testing.T) {
	promRule := &monitoringv1.PrometheusRule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "acm-observability-alert-rules",
			Namespace: "openshift-monitoring",
		},
		// Sample rules
		Spec: monitoringv1.PrometheusRuleSpec{
			Groups: []monitoringv1.RuleGroup{
				{
					Name: "test",
					Rules: []monitoringv1.Rule{
						{
							Alert: "test",
						},
					},
				},
			},
		},
	}
	s := scheme.Scheme
	require.NoError(t, monitoringv1.SchemeBuilder.AddToScheme(s))
	objs := []runtime.Object{promRule}
	c := fake.NewClientBuilder().WithRuntimeObjects(objs...).Build()
	r := &MultiClusterObservabilityReconciler{Client: c, Scheme: s}
	err := r.deleteSpecificPrometheusRule(t.Context())
	if err != nil {
		t.Fatalf("Failed to delete PrometheusRule: (%v)", err)
	}
}

func TestServiceMonitorRemovedFromOpenshiftMonitoringNamespace(t *testing.T) {
	sm := &monitoringv1.ServiceMonitor{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "observability-sm-test",
			Namespace: "openshift-monitoring",
		},
		Spec: monitoringv1.ServiceMonitorSpec{
			Endpoints: []monitoringv1.Endpoint{
				{
					Port: "test",
				},
			},
		},
	}
	s := scheme.Scheme
	require.NoError(t, monitoringv1.AddToScheme(s))
	objs := []runtime.Object{sm}
	c := fake.NewClientBuilder().WithRuntimeObjects(objs...).Build()
	r := &MultiClusterObservabilityReconciler{Client: c, Scheme: s}
	err := r.deleteServiceMonitorInOpenshiftMonitoringNamespace(t.Context())
	if err != nil {
		t.Fatalf("Failed to delete ServiceMonitor: (%v)", err)
	}
}

func TestUndeployMCOAGrafanaResources(t *testing.T) {
	defer setupTest(t)()

	namespace := config.GetDefaultNamespace()
	mcoName := "monitoring"
	mcoUID := types.UID("mco-uid-test")

	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{
			APIVersion: mcov1beta2.GroupVersion.String(),
			Kind:       "MultiClusterObservability",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: mcoName,
			UID:  mcoUID,
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
			},
		},
	}
	mcoWithPlatformMetrics := &mcov1beta2.MultiClusterObservability{
		TypeMeta:   mco.TypeMeta,
		ObjectMeta: mco.ObjectMeta,
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			Capabilities: &mcov1beta2.CapabilitiesSpec{
				Platform: &mcov1beta2.PlatformCapabilitiesSpec{
					Metrics: mcov1beta2.PlatformMetricsSpec{
						Default: mcov1beta2.PlatformMetricsDefaultSpec{
							Enabled: ptr.To(true),
						},
					},
				},
			},
		},
	}

	s := runtime.NewScheme()
	require.NoError(t, scheme.AddToScheme(s))
	require.NoError(t, mcov1beta2.AddToScheme(s))
	require.NoError(t, monitoringv1.AddToScheme(s))

	controllerRef := metav1.NewControllerRef(mco, mcov1beta2.GroupVersion.WithKind("MultiClusterObservability"))
	scrapeConfig := &unstructured.Unstructured{}
	scrapeConfig.SetAPIVersion("monitoring.rhobs/v1alpha1")
	scrapeConfig.SetKind("ScrapeConfig")
	scrapeConfig.SetName("platform-metrics")
	scrapeConfig.SetNamespace(namespace)
	scrapeConfig.SetOwnerReferences([]metav1.OwnerReference{*controllerRef})
	promRule := &monitoringv1.PrometheusRule{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "platform-rules-default",
			Namespace:       namespace,
			OwnerReferences: []metav1.OwnerReference{*controllerRef},
		},
	}

	tests := []struct {
		name           string
		mco            *mcov1beta2.MultiClusterObservability
		existingObjs   []runtime.Object
		expectDeletion bool
	}{
		{
			name:           "undeploys MCOA Grafana resources when platform metrics disabled",
			mco:            mco,
			existingObjs:   []runtime.Object{mco, scrapeConfig, promRule},
			expectDeletion: true,
		},
		{
			name:           "skips undeploy when platform metrics enabled",
			mco:            mcoWithPlatformMetrics,
			existingObjs:   []runtime.Object{mcoWithPlatformMetrics, scrapeConfig, promRule},
			expectDeletion: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(tt.existingObjs...).Build()
			r := &MultiClusterObservabilityReconciler{Client: c, Scheme: s}
			renderer := rendering.NewMCORenderer(tt.mco, c, nil)
			deployer := deploying.NewDeployer(c, tt.mco.Name)

			err := r.undeployMCOAGrafanaResources(t.Context(), tt.mco, renderer, deployer)
			require.NoError(t, err)

			gotScrapeConfig := &unstructured.Unstructured{}
			gotScrapeConfig.SetAPIVersion("monitoring.rhobs/v1alpha1")
			gotScrapeConfig.SetKind("ScrapeConfig")
			err = c.Get(t.Context(), types.NamespacedName{Name: "platform-metrics", Namespace: namespace}, gotScrapeConfig)
			if tt.expectDeletion {
				assert.True(t, errors.IsNotFound(err), "ScrapeConfig should have been deleted")
			} else {
				require.NoError(t, err, "ScrapeConfig should still exist")
			}

			gotPromRule := &monitoringv1.PrometheusRule{}
			err = c.Get(t.Context(), types.NamespacedName{Name: "platform-rules-default", Namespace: namespace}, gotPromRule)
			if tt.expectDeletion {
				assert.True(t, errors.IsNotFound(err), "PrometheusRule should have been deleted")
			} else {
				require.NoError(t, err, "PrometheusRule should still exist")
			}
		})
	}
}

// noMatchScrapeConfigClient simulates production apiserver behavior when the
// scrapeconfigs.monitoring.rhobs CRD is not installed. This is not about the Go
// scheme: monitoring/v1 is registered for PrometheusRule, but MCO ScrapeConfigs
// use monitoring.rhobs/v1alpha1 (a separate API group). The fake client cannot
// reproduce NoMatch on its own—it returns NotFound for missing unstructured
// objects—so this wrapper injects the error the real cluster returns.
type noMatchScrapeConfigClient struct {
	client.Client
}

func (c *noMatchScrapeConfigClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		gvk := u.GroupVersionKind()
		if gvk.Group == "monitoring.rhobs" && gvk.Kind == "ScrapeConfig" {
			return &meta.NoKindMatchError{
				GroupKind:        schema.GroupKind{Group: gvk.Group, Kind: gvk.Kind},
				SearchedVersions: []string{gvk.Version},
			}
		}
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// TestUndeployMCOAGrafanaResourcesSkipsMissingScrapeConfigCRD verifies cleanup
// continues when the ScrapeConfig CRD is absent (legacy install without MCOA).
func TestUndeployMCOAGrafanaResourcesSkipsMissingScrapeConfigCRD(t *testing.T) {
	defer setupTest(t)()

	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{
			APIVersion: mcov1beta2.GroupVersion.String(),
			Kind:       "MultiClusterObservability",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: "monitoring",
		},
	}

	s := runtime.NewScheme()
	require.NoError(t, scheme.AddToScheme(s))
	require.NoError(t, mcov1beta2.AddToScheme(s))
	require.NoError(t, monitoringv1.AddToScheme(s))

	baseClient := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(mco).Build()
	c := &noMatchScrapeConfigClient{Client: baseClient}

	r := &MultiClusterObservabilityReconciler{Client: c, Scheme: s}
	renderer := rendering.NewMCORenderer(mco, c, nil)
	deployer := deploying.NewDeployer(c, mco.Name)

	err := r.undeployMCOAGrafanaResources(t.Context(), mco, renderer, deployer)
	require.NoError(t, err)
}

func TestNewMCOACRDEventHandler(t *testing.T) {
	// Register the necessary schemes
	s := runtime.NewScheme()
	require.NoError(t, scheme.AddToScheme(s))
	require.NoError(t, mcov1beta2.AddToScheme(s))

	existingObjs := []runtime.Object{
		&mcov1beta2.MultiClusterObservability{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-mco",
				Namespace: "default",
			},
		},
	}

	tests := []struct {
		name         string
		crdName      string
		expectedReqs []reconcile.Request
	}{
		{
			name:         "CRD created is not a dependency",
			crdName:      "non-supported-crd",
			expectedReqs: []reconcile.Request{},
		},
		{
			name:    "CRD created is a dependency",
			crdName: "clusterlogforwarders.observability.openshift.io",
			expectedReqs: []reconcile.Request{
				{
					NamespacedName: types.NamespacedName{
						Name:      "test-mco",
						Namespace: "default",
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(existingObjs...).Build()
			handler := newMCOACRDEventHandler(client)

			obj := &apiextensionsv1.CustomResourceDefinition{
				ObjectMeta: metav1.ObjectMeta{
					Name: tt.crdName,
				},
			}

			createEvent := event.CreateEvent{
				Object: obj,
			}

			// Create a workqueue
			queue := workqueue.NewTypedRateLimitingQueueWithConfig(
				workqueue.DefaultTypedControllerRateLimiter[reconcile.Request](),
				workqueue.TypedRateLimitingQueueConfig[reconcile.Request]{Name: "testQueue"},
			)
			handler.Create(t.Context(), createEvent, queue)

			reqs := []reconcile.Request{}
			for queue.Len() > 0 {
				item, _ := queue.Get()
				reqs = append(reqs, item)
				queue.Done(item)
			}

			assert.Equal(t, tt.expectedReqs, reqs)
		})
	}
}

func TestDeleteVestigialProxyIngress(t *testing.T) {
	s := scheme.Scheme

	tests := []struct {
		name           string
		existingObjs   []runtime.Object
		expectDeletion bool
	}{
		{
			name: "deletes existing ingress",
			existingObjs: []runtime.Object{
				&networkingv1.Ingress{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "rbac-query-proxy-ingress",
						Namespace: config.GetDefaultNamespace(),
					},
				},
			},
			expectDeletion: true,
		},
		{
			name:           "no-op when ingress does not exist",
			existingObjs:   []runtime.Object{},
			expectDeletion: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(tt.existingObjs...).Build()
			r := &MultiClusterObservabilityReconciler{Client: c, Scheme: s}

			err := r.deleteVestigialProxyIngress(t.Context())
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			ingress := &networkingv1.Ingress{}
			err = c.Get(t.Context(), types.NamespacedName{
				Name:      "rbac-query-proxy-ingress",
				Namespace: config.GetDefaultNamespace(),
			}, ingress)

			if tt.expectDeletion {
				assert.True(t, errors.IsNotFound(err), "ingress should have been deleted")
			} else {
				assert.True(t, errors.IsNotFound(err), "ingress should not exist")
			}
		})
	}
}

// TestSyncMCOACMAGrafanaLink verifies that syncMCOACMAGrafanaLink correctly adds,
// removes, or leaves unchanged the Grafana launch-link annotation on the MCOA CMA
// based on whether platform metrics collection is enabled.
func TestSyncMCOACMAGrafanaLink(t *testing.T) {
	s := runtime.NewScheme()
	require.NoError(t, routev1.Install(s))
	require.NoError(t, addonv1beta1.Install(s))
	require.NoError(t, workv1.Install(s))

	grafanaRoute := &routev1.Route{
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.GrafanaRouteName,
			Namespace: config.GetDefaultNamespace(),
		},
		Spec: routev1.RouteSpec{
			Host: "grafana.apps.test.example.com",
		},
	}

	tests := []struct {
		name            string
		metricsEnabled  bool
		existingLink    bool
		expectUpdate    bool
		expectLinkAfter bool
	}{
		{
			name:            "Platform metrics ON, link absent - should add link",
			metricsEnabled:  true,
			existingLink:    false,
			expectUpdate:    true,
			expectLinkAfter: true,
		},
		{
			name:            "Platform metrics OFF, link present - should remove link",
			metricsEnabled:  false,
			existingLink:    true,
			expectUpdate:    true,
			expectLinkAfter: false,
		},
		{
			name:            "Platform metrics ON, link present - no-op",
			metricsEnabled:  true,
			existingLink:    true,
			expectUpdate:    false,
			expectLinkAfter: true,
		},
		{
			name:            "Platform metrics OFF, link absent - no-op",
			metricsEnabled:  false,
			existingLink:    false,
			expectUpdate:    false,
			expectLinkAfter: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mco := &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{Name: "test-mco"},
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
				},
			}
			if tt.metricsEnabled {
				mco.Spec.Capabilities = &mcov1beta2.CapabilitiesSpec{
					Platform: &mcov1beta2.PlatformCapabilitiesSpec{
						Metrics: mcov1beta2.PlatformMetricsSpec{
							Default: mcov1beta2.PlatformMetricsDefaultSpec{
								Enabled: ptr.To(true),
							},
						},
					},
				}
			}

			cmao := &addonv1beta1.ClusterManagementAddOn{
				ObjectMeta: metav1.ObjectMeta{
					Name: config.MultiClusterObservabilityAddon,
				},
			}
			if tt.existingLink {
				cmao.Annotations = map[string]string{
					util.GrafanaLaunchLinkKey:     "https://grafana.old.example.com/d/old-dashboard/overview",
					util.GrafanaLaunchLinkTextKey: "Grafana",
				}
			}

			c := fake.NewClientBuilder().WithScheme(s).WithObjects(cmao, grafanaRoute).Build()

			err := syncMCOACMAGrafanaLink(t.Context(), c, mco, cmao)
			assert.NoError(t, err)

			updated := &addonv1beta1.ClusterManagementAddOn{}
			err = c.Get(t.Context(), types.NamespacedName{Name: config.MultiClusterObservabilityAddon}, updated)
			assert.NoError(t, err)

			_, hasLink := updated.Annotations[util.GrafanaLaunchLinkKey]
			assert.Equal(t, tt.expectLinkAfter, hasLink, "Grafana link presence mismatch")

			if tt.expectLinkAfter && tt.expectUpdate {
				assert.Contains(t, updated.Annotations[util.GrafanaLaunchLinkKey], "grafana.apps.test.example.com")
				assert.Equal(t, "Grafana", updated.Annotations[util.GrafanaLaunchLinkTextKey])
			}

			if tt.expectLinkAfter && !tt.expectUpdate && tt.existingLink {
				assert.Equal(t, "https://grafana.old.example.com/d/old-dashboard/overview",
					updated.Annotations[util.GrafanaLaunchLinkKey])
			}
		})
	}
}

func TestMCOAWaitForManifestWorks(t *testing.T) {
	s := scheme.Scheme
	require.NoError(t, routev1.Install(s))
	require.NoError(t, workv1.Install(s))
	require.NoError(t, addonv1beta1.Install(s))
	require.NoError(t, clusterv1.Install(s))
	require.NoError(t, mcov1beta2.SchemeBuilder.AddToScheme(s))

	mw := &workv1.ManifestWork{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-mw",
			Namespace: "test-ns",
			Labels: map[string]string{
				addonv1beta1.AddonLabelKey: config.MultiClusterObservabilityAddon,
			},
		},
		Spec: workv1.ManifestWorkSpec{
			Workload: workv1.ManifestsTemplate{
				Manifests: []workv1.Manifest{
					{RawExtension: runtime.RawExtension{
						Raw: []byte(`{"apiVersion":"monitoring.rhobs/v1","kind":"PrometheusAgent","metadata":{"name":"test"}}`),
					}},
				},
			},
		},
	}

	mc := &clusterv1.ManagedCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-ns",
		},
		Status: clusterv1.ManagedClusterStatus{
			Conditions: []metav1.Condition{
				{
					Type:   clusterv1.ManagedClusterConditionAvailable,
					Status: metav1.ConditionTrue,
				},
			},
		},
	}

	t.Run("initFinalization delay", func(t *testing.T) {
		now := metav1.Now()
		mcoToDelete1 := &mcov1beta2.MultiClusterObservability{
			TypeMeta: metav1.TypeMeta{
				Kind:       "MultiClusterObservability",
				APIVersion: "observability.open-cluster-management.io/v1beta2",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:              "test-mco",
				Finalizers:        []string{resFinalizer},
				DeletionTimestamp: &now,
			},
		}

		clientWithWork := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(mw, mc, mcoToDelete1).Build()
		r1 := &MultiClusterObservabilityReconciler{
			Client: clientWithWork,
			Scheme: s,
		}
		res, err := r1.initFinalization(t.Context(), mcoToDelete1)
		assert.NoError(t, err)
		assert.Equal(t, mcoaCleanupRequeueInterval, res.RequeueAfter)
		assert.Contains(t, mcoToDelete1.Finalizers, resFinalizer) // Finalizer should not be removed

		mcoToDelete2 := &mcov1beta2.MultiClusterObservability{
			TypeMeta: metav1.TypeMeta{
				Kind:       "MultiClusterObservability",
				APIVersion: "observability.open-cluster-management.io/v1beta2",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:              "test-mco",
				Finalizers:        []string{resFinalizer},
				DeletionTimestamp: &now,
			},
		}

		clientEmpty := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(mcoToDelete2).Build()
		r2 := &MultiClusterObservabilityReconciler{
			Client: clientEmpty,
			Scheme: s,
		}
		res, err = r2.initFinalization(t.Context(), mcoToDelete2)
		assert.NoError(t, err)
		assert.Zero(t, res.RequeueAfter)

		// Assert on the API-side state by fetching it from the client.
		// Since DeletionTimestamp was set and the final finalizer was removed,
		// the resource should be completely deleted (not found) from the client database.
		fetchedMCO := &mcov1beta2.MultiClusterObservability{}
		err = r2.Client.Get(t.Context(), types.NamespacedName{Name: mcoToDelete2.Name}, fetchedMCO)
		assert.True(t, errors.IsNotFound(err)) // The object is successfully garbage collected on the API-side
	})
}

// TestMCOACleanupADCPreservation drives the full Reconcile into the MCOA cleanup
// block (entered when !MCOAEnabled && !RightSizingEnabled) and verifies the fate
// of the AddOnDeploymentConfig:
//   - When right-sizing has been configured (Capabilities.Platform != nil) but all
//     features are disabled, the ADC must SURVIVE cleanup so this
//     controller can sync its RS variables to "disabled" (e2e rightsizing/g2
//     "Should set both ADC RS variables to 'disabled'").
//   - The kept ADC is re-applied from the CR on every pass, even mid-teardown. A missing
//     ADC is not re-created; a failed read is returned before the MCOA undeploy.
//   - When capabilities were never configured, the ADC is undeployed with the
//     rest of the MCOA resources (fresh-install cleanup unchanged).
//   - With Capabilities.Platform set, the stored CR decides: RS flags omitted there count as
//     their defaults (on), so MCOA stays. A failed read of it stops the pass.
func TestMCOACleanupADCPreservation(t *testing.T) {
	var (
		name      = "monitoring"
		namespace = config.GetDefaultNamespace()
		mcoUID    = types.UID("mco-uid-adc-cleanup-test")
		rsKeys    = []string{
			util.ADCKeyPlatformNamespaceRightSizing,
			util.ADCKeyPlatformVirtualizationRightSizing,
			util.ADCKeyPlatformWorkloadRightSizing,
			util.ADCKeyPlatformPodRightSizing,
		}
	)

	// Platform != nil => RightSizingConfigured == true; every feature false
	// => MCOAEnabled == false && RightSizingEnabled == false => cleanup runs.
	rightSizingConfiguredAllOff := func() *mcov1beta2.CapabilitiesSpec {
		return &mcov1beta2.CapabilitiesSpec{
			Platform: &mcov1beta2.PlatformCapabilitiesSpec{
				Analytics: mcov1beta2.PlatformAnalyticsSpec{
					WorkloadRightSizingRecommendation: mcov1beta2.PlatformRightSizingRecommendationSpec{Enabled: false},
					PodRightSizingRecommendation:      mcov1beta2.PlatformRightSizingRecommendationSpec{Enabled: false},
				},
			},
		}
	}

	newMCO := func(caps *mcov1beta2.CapabilitiesSpec, enableMetrics bool) *mcov1beta2.MultiClusterObservability {
		return &mcov1beta2.MultiClusterObservability{
			TypeMeta: metav1.TypeMeta{
				APIVersion: mcov1beta2.GroupVersion.String(),
				Kind:       "MultiClusterObservability",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				UID:  mcoUID,
			},
			Spec: mcov1beta2.MultiClusterObservabilitySpec{
				Capabilities: caps,
				StorageConfig: &mcov1beta2.StorageConfig{
					MetricObjectStorage: &mcoshared.PreConfiguredStorage{
						Key:  "test",
						Name: "test",
					},
					StorageClass:            "gp2",
					AlertmanagerStorageSize: "1Gi",
					CompactStorageSize:      "1Gi",
					RuleStorageSize:         "1Gi",
					ReceiveStorageSize:      "1Gi",
					StoreStorageSize:        "1Gi",
				},
				ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
					EnableMetrics: enableMetrics,
				},
			},
		}
	}

	tests := []struct {
		name          string
		capabilities  *mcov1beta2.CapabilitiesSpec
		enableMetrics bool
		// seedADC seeds the ADC before the reconcile.
		seedADC bool
		// seedRSValue, when set, seeds the ADC with every RS variable at this value.
		seedRSValue string
		// blockTeardown keeps an MCOA ManagedClusterAddOn, so the teardown wait requeues.
		blockTeardown bool
		// failADCGet makes the reconcile's read of the ADC fail.
		failADCGet bool
		expectADC  bool
		// expectRSValue is the value of every RS variable in the kept ADC.
		expectRSValue string
		// rsOn turns namespace right-sizing on, so MCOA stays.
		rsOn bool
		// storedRS sets RS flags in the stored CR that the cached CR reads as false; nil leaves one omitted.
		// Each such case turns right-sizing on, so MCOA stays.
		storedRS map[string]*bool
		// failMCOGet makes the reconcile's read of the stored MCO CR fail.
		failMCOGet bool
	}{
		{
			name: "ADC preserved when right-sizing configured but all features disabled",
			// The delete loop keeps the ADC. It is seeded with the values the refresh
			// writes, so this case does not depend on the refresh.
			capabilities:  rightSizingConfiguredAllOff(),
			enableMetrics: true,
			seedADC:       true,
			seedRSValue:   "disabled",
			expectADC:     true,
			expectRSValue: "disabled",
		},
		{
			name: "ADC undeployed on legacy upgrade with no capabilities",
			// enableMetrics true (legacy) + capabilities nil → MCOAEnabled == false.
			capabilities:  nil,
			enableMetrics: true,
			seedADC:       true,
			expectADC:     false,
		},
		{
			name: "stale RS variables in the kept ADC are reset to disabled",
			// A pass that read the CR before right-sizing went off left "enabled".
			capabilities:  rightSizingConfiguredAllOff(),
			enableMetrics: true,
			seedADC:       true,
			seedRSValue:   "enabled",
			expectADC:     true,
			expectRSValue: "disabled",
		},
		{
			name: "kept ADC is refreshed while the teardown is still running",
			// The teardown can take minutes; the ADC must not say "enabled" meanwhile.
			capabilities:  rightSizingConfiguredAllOff(),
			enableMetrics: true,
			seedADC:       true,
			seedRSValue:   "enabled",
			blockTeardown: true,
			expectADC:     true,
			expectRSValue: "disabled",
		},
		{
			name: "missing ADC is not re-created while MCOA is off",
			// Like the analytics controller, the refresh only updates an existing ADC.
			capabilities:  rightSizingConfiguredAllOff(),
			enableMetrics: true,
			seedADC:       false,
			expectADC:     false,
		},
		{
			name: "never-configured ADC is left alone while the teardown is still running",
			// Without capabilities the refresh does not run; the ADC goes with the
			// other MCOA resources once the teardown is done.
			capabilities:  nil,
			enableMetrics: true,
			seedADC:       true,
			seedRSValue:   "enabled",
			blockTeardown: true,
			expectADC:     true,
			expectRSValue: "enabled",
		},
		{
			name: "teardown starts even when the ADC read fails",
			// The reconcile returns the error, so the refresh is retried.
			capabilities:  rightSizingConfiguredAllOff(),
			enableMetrics: true,
			seedADC:       true,
			seedRSValue:   "enabled",
			failADCGet:    true,
		},
		{
			name: "right-sizing ConfigMaps are kept while right-sizing is on",
			// MCOA stays, and it deletes the ConfigMaps of the kinds that are off.
			capabilities:  rightSizingConfiguredAllOff(),
			enableMetrics: true,
			rsOn:          true,
		},
		{
			name: "omitted right-sizing flags do not tear MCOA down",
			// The cached CR reads them as false; the stored CR's defaults turn right-sizing on.
			capabilities:  rightSizingConfiguredAllOff(),
			enableMetrics: true,
			seedADC:       true,
			seedRSValue:   "enabled",
			storedRS:      map[string]*bool{"namespace": nil, "virtualization": nil, "workload": nil, "pod": nil},
		},
		{
			name: "persisted defaults the cache does not have yet do not tear MCOA down",
			// The order seen live: the analytics controller saved the defaults before this pass.
			capabilities:  rightSizingConfiguredAllOff(),
			enableMetrics: true,
			seedADC:       true,
			seedRSValue:   "enabled",
			storedRS: map[string]*bool{
				"namespace": ptr.To(true), "virtualization": ptr.To(true), "workload": ptr.To(true), "pod": ptr.To(true),
			},
		},
		{
			name:          "an omitted virtualization flag alone keeps MCOA",
			capabilities:  rightSizingConfiguredAllOff(),
			enableMetrics: true,
			storedRS:      map[string]*bool{"virtualization": nil},
		},
		{
			name:          "a failed read of the stored CR does not start the teardown",
			capabilities:  rightSizingConfiguredAllOff(),
			enableMetrics: true,
			failMCOGet:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer setupTest(t)()
			tlstesting.NewFakeTLSClientBuilder().Build(t)

			mco := newMCO(tt.capabilities, tt.enableMetrics)
			if tt.rsOn {
				mco.Spec.Capabilities.Platform.Analytics.NamespaceRightSizingRecommendation.Enabled = true
			}

			// Seed the ADC exactly as the operator deploys it: rendered from
			// manifests/base/multicluster-observability-addon (v1alpha1 GVK) and
			// controller-owned by the MCO CR (SetControllerReference in Reconcile).
			adc := &unstructured.Unstructured{}
			adc.SetAPIVersion(addonv1alpha1.SchemeGroupVersion.String())
			adc.SetKind("AddOnDeploymentConfig")
			adc.SetName(config.MultiClusterObservabilityAddon)
			adc.SetNamespace(namespace)
			controllerRef := metav1.NewControllerRef(mco, mcov1beta2.GroupVersion.WithKind("MultiClusterObservability"))
			adc.SetOwnerReferences([]metav1.OwnerReference{*controllerRef})
			if tt.seedRSValue != "" {
				vars := make([]any, 0, 1+len(rsKeys))
				vars = append(vars, map[string]any{"name": util.ADCKeyRightSizingDelegated, "value": "true"})
				for _, key := range rsKeys {
					vars = append(vars, map[string]any{"name": key, "value": tt.seedRSValue})
				}
				require.NoError(t, unstructured.SetNestedSlice(adc.Object, vars, "spec", "customizedVariables"))
			}

			s := runtime.NewScheme()
			require.NoError(t, scheme.AddToScheme(s))
			require.NoError(t, mcov1beta2.SchemeBuilder.AddToScheme(s))
			require.NoError(t, oav1beta1.AddToScheme(s))
			require.NoError(t, observatoriumv1alpha1.AddToScheme(s))
			require.NoError(t, routev1.Install(s))
			require.NoError(t, oauthv1.AddToScheme(s))
			require.NoError(t, clusterv1.Install(s))
			require.NoError(t, clusterv1beta1.Install(s))
			require.NoError(t, policyv1.AddToScheme(s))
			require.NoError(t, addonv1beta1.Install(s))
			require.NoError(t, addonv1alpha1.Install(s))
			require.NoError(t, workv1.Install(s))
			require.NoError(t, migrationv1alpha1.SchemeBuilder.AddToScheme(s))
			require.NoError(t, operatorv1.AddToScheme(s))
			require.NoError(t, storev1.AddToScheme(s))

			objs := []runtime.Object{
				mco,
				createObservatoriumAPIService(name, namespace),
				newTestCert(config.ServerCACerts, namespace),
				newTestCert(config.ClientCACerts, namespace),
				newTestCert(config.GrafanaCerts, namespace),
				newTestCert(config.ServerCerts, namespace),
				newTestCert(config.ProxyRouteBYOCAName, namespace),
				newTestCert(config.ProxyRouteBYOCERTName, namespace),
				newClusterManagementAddon(),
				// The MCOA ClusterManagementAddOn: the teardown deletes it first.
				&addonv1beta1.ClusterManagementAddOn{
					ObjectMeta: metav1.ObjectMeta{Name: config.MultiClusterObservabilityAddon},
				},
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "extension-apiserver-authentication",
						Namespace: "kube-system",
					},
					Data: map[string]string{"client-ca-file": "test"},
				},
				newStorageClass("gp2", true),
				// MCOA's right-sizing ConfigMap, and a ConfigMap without the right-sizing label.
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "rs-namespace-config",
						Namespace: namespace,
						Labels:    map[string]string{rsutility.RSManagedByLabel: rsutility.RSManagedByValue},
					},
				},
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: "unrelated-config", Namespace: namespace},
				},
			}
			if tt.blockTeardown {
				objs = append(objs, &addonv1beta1.ManagedClusterAddOn{
					ObjectMeta: metav1.ObjectMeta{
						Name:      config.MultiClusterObservabilityAddon,
						Namespace: "cluster1",
					},
				})
			}

			cl := fake.NewClientBuilder().
				WithScheme(s).
				WithRuntimeObjects(objs...).
				WithStatusSubresource(
					&addonv1beta1.ManagedClusterAddOn{},
					&mcov1beta2.MultiClusterObservability{},
					&oav1beta1.ObservabilityAddon{},
				).
				WithInterceptorFuncs(interceptor.Funcs{
					// The fake client drops explicit false flags (omitempty); the API server keeps them.
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if err := c.Get(ctx, key, obj, opts...); err != nil {
							return err
						}
						u, ok := obj.(*unstructured.Unstructured)
						if !ok || u.GetKind() != "MultiClusterObservability" || tt.capabilities == nil {
							return nil
						}
						if tt.failMCOGet {
							return errors.NewServiceUnavailable("injected MCO read failure")
						}
						for _, kind := range []string{"namespace", "virtualization", "workload", "pod"} {
							path := []string{"spec", "capabilities", "platform", "analytics", kind + "RightSizingRecommendation", "enabled"}
							stored, set := tt.storedRS[kind]
							if !set {
								stored = ptr.To(false)
							}
							if _, found, _ := unstructured.NestedBool(u.Object, path...); !found && stored != nil {
								if err := unstructured.SetNestedField(u.Object, *stored, path...); err != nil {
									return err
								}
							}
						}
						return nil
					},
				}).
				Build()
			if tt.seedADC {
				// Apply it through the deployer, with the field owner Reconcile uses, so
				// that the apply owns the RS variables and the owner reference.
				require.NoError(t, deploying.NewDeployer(cl, name).Deploy(t.Context(), adc))
			}

			imageClient := &fakeimagev1client.FakeImageV1{Fake: &(fakeimageclient.NewSimpleClientset().Fake)}
			_, err := imageClient.ImageStreams(config.OauthProxyImageStreamNamespace).Create(t.Context(),
				&imagev1.ImageStream{
					ObjectMeta: metav1.ObjectMeta{
						Name:      config.OauthProxyImageStreamName,
						Namespace: config.OauthProxyImageStreamNamespace,
					},
					Spec: imagev1.ImageStreamSpec{
						Tags: []imagev1.TagReference{
							{
								Name: "v4.4",
								From: &corev1.ObjectReference{
									Kind: "DockerImage",
									Name: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
								},
							},
						},
					},
				}, metav1.CreateOptions{})
			require.NoError(t, err)

			var reconcileClient client.Client = cl
			if tt.failADCGet {
				// Fail the refresh's unstructured read of the ADC.
				reconcileClient = interceptor.NewClient(cl, interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if u, ok := obj.(*unstructured.Unstructured); ok && u.GetKind() == "AddOnDeploymentConfig" {
							return errors.NewServiceUnavailable("injected ADC read failure")
						}
						return c.Get(ctx, key, obj, opts...)
					},
				})
			}
			r := &MultiClusterObservabilityReconciler{
				Client:      reconcileClient,
				Scheme:      s,
				CRDMap:      map[string]bool{config.IngressControllerCRD: true},
				ImageClient: imageClient,
			}
			config.SetMonitoringCRName(name)
			req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}

			result, err := r.Reconcile(t.Context(), req)
			if tt.failMCOGet {
				require.ErrorContains(t, err, "failed to read the MCO CR")
				assert.NoError(t, cl.Get(t.Context(), types.NamespacedName{Name: config.MultiClusterObservabilityAddon}, &addonv1beta1.ClusterManagementAddOn{}),
					"a failed read must not start the teardown")
				return
			}
			if tt.rsOn || tt.storedRS != nil {
				require.NoError(t, err)
				assert.NoError(t, cl.Get(t.Context(), types.NamespacedName{Name: config.MultiClusterObservabilityAddon}, &addonv1beta1.ClusterManagementAddOn{}),
					"the MCOA ClusterManagementAddOn must be kept while right-sizing is on")
				assert.NoError(t, cl.Get(t.Context(), types.NamespacedName{Name: "rs-namespace-config", Namespace: namespace}, &corev1.ConfigMap{}),
					"the right-sizing ConfigMap must be kept while right-sizing is on")
				if tt.seedRSValue != "" {
					// The cached all-off must not reach the kept ADC either.
					kept := &unstructured.Unstructured{}
					kept.SetGroupVersionKind(addonv1alpha1.SchemeGroupVersion.WithKind("AddOnDeploymentConfig"))
					require.NoError(t, cl.Get(t.Context(), types.NamespacedName{Name: config.MultiClusterObservabilityAddon, Namespace: namespace}, kept))
					vars, _, _ := unstructured.NestedSlice(kept.Object, "spec", "customizedVariables")
					for _, key := range rsKeys {
						assert.Contains(t, vars, map[string]any{"name": key, "value": tt.seedRSValue}, "ADC variable %s", key)
					}
				}
				return
			}

			cmaErr := cl.Get(t.Context(), types.NamespacedName{Name: config.MultiClusterObservabilityAddon},
				&addonv1beta1.ClusterManagementAddOn{})
			assert.True(t, errors.IsNotFound(cmaErr), "the teardown must delete the MCOA ClusterManagementAddOn, got %v", cmaErr)

			// The right-sizing ConfigMaps go only once the teardown is done, and stay without a platform block.
			rsCMErr := cl.Get(t.Context(), types.NamespacedName{Name: "rs-namespace-config", Namespace: namespace}, &corev1.ConfigMap{})
			if tt.blockTeardown || tt.failADCGet || tt.capabilities == nil {
				assert.NoError(t, rsCMErr, "the right-sizing ConfigMap must be kept")
			} else {
				assert.True(t, errors.IsNotFound(rsCMErr), "the right-sizing ConfigMap must be deleted, got %v", rsCMErr)
			}
			assert.NoError(t, cl.Get(t.Context(), types.NamespacedName{Name: "unrelated-config", Namespace: namespace}, &corev1.ConfigMap{}),
				"a ConfigMap without the right-sizing label must be kept")

			if tt.failADCGet {
				require.Error(t, err)
				assert.True(t, errors.IsServiceUnavailable(err), "Reconcile must return the ADC read error, got %v", err)
				return
			}
			require.NoError(t, err)
			if tt.blockTeardown {
				assert.Equal(t, mcoaCleanupRequeueInterval, result.RequeueAfter,
					"the teardown wait must requeue while an MCOA ManagedClusterAddOn remains")
			} else {
				assert.Zero(t, result.RequeueAfter, "the reconcile must get past the teardown wait")
			}

			got := &unstructured.Unstructured{}
			got.SetAPIVersion(addonv1alpha1.SchemeGroupVersion.String())
			got.SetKind("AddOnDeploymentConfig")
			err = cl.Get(t.Context(), types.NamespacedName{
				Name:      config.MultiClusterObservabilityAddon,
				Namespace: namespace,
			}, got)
			if !tt.expectADC {
				assert.True(t, errors.IsNotFound(err), "AddOnDeploymentConfig must not exist after the reconcile")
				return
			}
			require.NoError(t, err, "AddOnDeploymentConfig must still exist after the reconcile")

			vars, found, err := unstructured.NestedSlice(got.Object, "spec", "customizedVariables")
			require.NoError(t, err)
			require.True(t, found, "the kept ADC must carry the right-sizing variables")
			values := make(map[string]string, len(vars))
			for _, v := range vars {
				variable, ok := v.(map[string]any)
				require.True(t, ok)
				varName, _ := variable["name"].(string)
				varValue, _ := variable["value"].(string)
				values[varName] = varValue
			}
			for _, key := range rsKeys {
				assert.Equal(t, tt.expectRSValue, values[key], "ADC variable %s", key)
			}
			assert.Equal(t, "true", values[util.ADCKeyRightSizingDelegated])

			owners := got.GetOwnerReferences()
			require.Len(t, owners, 1, "the kept ADC must stay owned by the MCO CR")
			assert.Equal(t, mcoUID, owners[0].UID)
			assert.True(t, ptr.Deref(owners[0].Controller, false))
		})
	}
}

func TestDeleteVestigialRightSizingScrapeConfig(t *testing.T) {
	defer setupTest(t)()

	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{
			APIVersion: mcov1beta2.GroupVersion.String(),
			Kind:       "MultiClusterObservability",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: "monitoring",
			UID:  types.UID("mco-uid-test"),
		},
	}

	s := runtime.NewScheme()
	require.NoError(t, scheme.AddToScheme(s))
	require.NoError(t, mcov1beta2.AddToScheme(s))

	newScrapeConfig := func(owners ...metav1.OwnerReference) *unstructured.Unstructured {
		sc := &unstructured.Unstructured{}
		sc.SetAPIVersion("monitoring.rhobs/v1alpha1")
		sc.SetKind("ScrapeConfig")
		sc.SetName(rightSizingScrapeConfigName)
		sc.SetNamespace(config.GetDefaultNamespace())
		sc.SetOwnerReferences(owners)
		return sc
	}
	controllerRef := metav1.NewControllerRef(mco, mcov1beta2.GroupVersion.WithKind("MultiClusterObservability"))

	tests := []struct {
		name          string
		existingObjs  []runtime.Object
		crdMissing    bool
		expectPresent bool
	}{
		{
			name:         "deletes the ScrapeConfig controlled by the MCO CR",
			existingObjs: []runtime.Object{mco, newScrapeConfig(*controllerRef)},
		},
		{
			name:          "keeps a ScrapeConfig not controlled by the MCO CR",
			existingObjs:  []runtime.Object{mco, newScrapeConfig()},
			expectPresent: true,
		},
		{
			name:         "no-op when the ScrapeConfig does not exist",
			existingObjs: []runtime.Object{mco},
		},
		{
			name:         "no-op when the ScrapeConfig CRD is not installed",
			existingObjs: []runtime.Object{mco},
			crdMissing:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c client.Client = fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(tt.existingObjs...).Build()
			if tt.crdMissing {
				c = &noMatchScrapeConfigClient{Client: c}
			}
			r := &MultiClusterObservabilityReconciler{Client: c, Scheme: s}

			err := r.deleteVestigialRightSizingScrapeConfig(t.Context(), mco, deploying.NewDeployer(c, mco.Name))
			require.NoError(t, err)

			if tt.crdMissing {
				return
			}
			got := newScrapeConfig()
			err = c.Get(t.Context(), types.NamespacedName{Name: rightSizingScrapeConfigName, Namespace: config.GetDefaultNamespace()}, got)
			if tt.expectPresent {
				require.NoError(t, err, "ScrapeConfig should still exist")
			} else {
				assert.True(t, errors.IsNotFound(err), "ScrapeConfig should not exist")
			}
		})
	}
}

func TestEnsurePlatformMetricsDefault(t *testing.T) {
	s := scheme.Scheme
	require.NoError(t, mcov1beta2.SchemeBuilder.AddToScheme(s))

	tests := []struct {
		name            string
		mco             *mcov1beta2.MultiClusterObservability
		expectEnabledTo *bool
	}{
		{
			name: "new install: capabilities nil, enableMetrics false → patches enabled=true",
			mco: &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{Name: "test"},
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: false,
					},
				},
			},
			expectEnabledTo: ptr.To(true),
		},
		{
			name: "legacy upgrade: enableMetrics true → no patch",
			mco: &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{Name: "test"},
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
				},
			},
			expectEnabledTo: nil,
		},
		{
			name: "explicit enable already set → no patch",
			mco: &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{Name: "test"},
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{
							Metrics: mcov1beta2.PlatformMetricsSpec{
								Default: mcov1beta2.PlatformMetricsDefaultSpec{
									Enabled: ptr.To(true),
								},
							},
						},
					},
				},
			},
			expectEnabledTo: ptr.To(true),
		},
		{
			name: "explicit disable already set → no patch",
			mco: &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{Name: "test"},
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					Capabilities: &mcov1beta2.CapabilitiesSpec{
						Platform: &mcov1beta2.PlatformCapabilitiesSpec{
							Metrics: mcov1beta2.PlatformMetricsSpec{
								Default: mcov1beta2.PlatformMetricsDefaultSpec{
									Enabled: ptr.To(false),
								},
							},
						},
					},
				},
			},
			expectEnabledTo: ptr.To(false),
		},
		{
			name: "nil ObservabilityAddonSpec → patches enabled=true",
			mco: &mcov1beta2.MultiClusterObservability{
				ObjectMeta: metav1.ObjectMeta{Name: "test"},
				Spec:       mcov1beta2.MultiClusterObservabilitySpec{},
			},
			expectEnabledTo: ptr.To(true),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(tt.mco).Build()
			r := &MultiClusterObservabilityReconciler{Client: cl, Scheme: s}

			result, err := r.ensurePlatformMetricsDefault(t.Context(), tt.mco)
			require.NoError(t, err)

			persisted := &mcov1beta2.MultiClusterObservability{}
			require.NoError(t, cl.Get(t.Context(), types.NamespacedName{Name: "test"}, persisted))

			if tt.expectEnabledTo == nil {
				if persisted.Spec.Capabilities == nil || persisted.Spec.Capabilities.Platform == nil {
					return
				}
				assert.Nil(t, persisted.Spec.Capabilities.Platform.Metrics.Default.Enabled)
			} else {
				require.NotNil(t, persisted.Spec.Capabilities)
				require.NotNil(t, persisted.Spec.Capabilities.Platform)
				require.NotNil(t, persisted.Spec.Capabilities.Platform.Metrics.Default.Enabled)
				assert.Equal(t, *tt.expectEnabledTo, *persisted.Spec.Capabilities.Platform.Metrics.Default.Enabled)
				assert.Equal(t, *tt.expectEnabledTo, *result.Spec.Capabilities.Platform.Metrics.Default.Enabled)
			}
		})
	}
}
