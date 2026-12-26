// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package multiclusterobservability

import (
	"bytes"
	"context"
	"errors"
	"path"
	"reflect"
	"slices"
	"testing"

	routev1 "github.com/openshift/api/route/v1"
	mcoshared "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/shared"
	mcov1beta2 "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/api/v1beta2"
	mcoconfig "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/config"
	"github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/rendering"
	mcoutil "github.com/stolostron/multicluster-observability-operator/operators/multiclusterobservability/pkg/util"
	tlsutil "github.com/stolostron/multicluster-observability-operator/operators/pkg/util"
	"github.com/stolostron/multicluster-observability-operator/operators/pkg/util/tlstesting"
	observatoriumv1alpha1 "github.com/stolostron/observatorium-operator/api/v1alpha1"
	"gopkg.in/yaml.v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var storageClassName = ""

func alertmanagerCABundleConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mcoconfig.AlertmanagersDefaultCaBundleName,
			Namespace: mcoconfig.GetDefaultNamespace(),
		},
		Data: map[string]string{
			mcoconfig.AlertmanagersDefaultCaBundleKey: "dummy-ca",
		},
	}
}

func TestNewVolumeClaimTemplate(t *testing.T) {
	vct := newVolumeClaimTemplate("10Gi", "test")
	if vct.Spec.AccessModes[0] != corev1.ReadWriteOnce ||
		vct.Spec.Resources.Requests[corev1.ResourceStorage] != resource.MustParse("10Gi") {
		t.Errorf("Failed to newVolumeClaimTemplate")
	}
}

func TestNewDefaultObservatoriumSpec(t *testing.T) {
	statefulSetSize := "1Gi"
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
			Annotations: map[string]string{
				mcoconfig.AnnotationKeyImageRepository: "quay.io:443/acm-d",
				mcoconfig.AnnotationKeyImageTagSuffix:  "tag",
			},
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:           "key",
					Name:          "name",
					TLSSecretName: "secret",
				},
				WriteStorage: []*mcoshared.PreConfiguredStorage{
					{
						Key:  "write_key",
						Name: "write_name",
					},
				},
				StorageClass:            storageClassName,
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
				Interval:      300,
			},
		},
	}

	writeStorageS := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "write_name",
			Namespace: mcoconfig.GetDefaultNamespace(),
		},
		Type: "Opaque",
		Data: map[string][]byte{
			"write_key": []byte(`url: http://remotewrite/endpoint`),
		},
	}

	s := runtime.NewScheme()
	scheme.AddToScheme(s)
	mcov1beta2.SchemeBuilder.AddToScheme(s)
	observatoriumv1alpha1.SchemeBuilder.AddToScheme(s)

	objs := []runtime.Object{mco, writeStorageS, alertmanagerCABundleConfigMap()}
	// Create a fake client to mock API calls.
	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(objs...).Build()

	obs, _ := newDefaultObservatoriumSpec(cl, mco, storageClassName, "", observatoriumv1alpha1.TLSProfileSpec{})

	receiversStorage := obs.Thanos.Receivers.VolumeClaimTemplate.Spec.Resources.Requests["storage"]
	ruleStorage := obs.Thanos.Rule.VolumeClaimTemplate.Spec.Resources.Requests["storage"]
	storeStorage := obs.Thanos.Store.VolumeClaimTemplate.Spec.Resources.Requests["storage"]
	compactStorage := obs.Thanos.Compact.VolumeClaimTemplate.Spec.Resources.Requests["storage"]
	obs, _ = newDefaultObservatoriumSpec(cl, mco, storageClassName, "", observatoriumv1alpha1.TLSProfileSpec{})
	if *obs.Thanos.Receivers.VolumeClaimTemplate.Spec.StorageClassName != storageClassName ||
		*obs.Thanos.Rule.VolumeClaimTemplate.Spec.StorageClassName != storageClassName ||
		*obs.Thanos.Store.VolumeClaimTemplate.Spec.StorageClassName != storageClassName ||
		*obs.Thanos.Compact.VolumeClaimTemplate.Spec.StorageClassName != storageClassName ||
		receiversStorage.String() != statefulSetSize ||
		ruleStorage.String() != statefulSetSize ||
		storeStorage.String() != statefulSetSize ||
		compactStorage.String() != statefulSetSize ||
		obs.ObjectStorageConfig.Thanos.Key != "key" ||
		obs.ObjectStorageConfig.Thanos.Name != "name" ||
		obs.ObjectStorageConfig.Thanos.TLSSecretName != "secret" ||
		obs.Thanos.Query.LookbackDelta != "600s" ||
		obs.API.AdditionalWriteEndpoints.EndpointsConfigSecret != endpointsConfigName {
		t.Errorf("Failed to newDefaultObservatorium")
	}

	endpointS := &corev1.Secret{}
	err := cl.Get(context.TODO(), types.NamespacedName{
		Name:      endpointsConfigName,
		Namespace: mcoconfig.GetDefaultNamespace(),
	}, endpointS)
	if err != nil {
		t.Errorf("Failed to get endpoint config secret due to %v", err)
	}
	endpointConfig := []mcoutil.RemoteWriteEndpointWithSecret{}
	err = yaml.Unmarshal(endpointS.Data[endpointsKey], &endpointConfig)
	if err != nil {
		t.Errorf("Failed to unmarshal endpoint secret due to %v", err)
	}
	if endpointConfig[0].Name != "write_name" || endpointConfig[0].URL.String() != "http://remotewrite/endpoint" {
		t.Errorf("Wrong endpoint config: %s, %s", endpointConfig[0].Name, endpointConfig[0].URL.String())
	}
}

func TestNewAPISpecRejectsMissingTLSSecret(t *testing.T) {
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
			Annotations: map[string]string{
				mcoconfig.AnnotationKeyImageRepository: "quay.io:443/acm-d",
				mcoconfig.AnnotationKeyImageTagSuffix:  "tag",
			},
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "key",
					Name: "name",
				},
				WriteStorage: []*mcoshared.PreConfiguredStorage{
					{Key: "write_key", Name: "write_name"},
				},
				StorageClass:            storageClassName,
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
				Interval:      300,
			},
		},
	}

	writeStorageS := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "write_name",
			Namespace: mcoconfig.GetDefaultNamespace(),
		},
		Type: "Opaque",
		Data: map[string][]byte{
			"write_key": []byte(`url: https://remotewrite/endpoint
http_client_config:
  tls_config:
    secret_name: "nonexistent-ca-secret"
    ca_file_key: "ca.crt"
`),
		},
	}

	s := runtime.NewScheme()
	scheme.AddToScheme(s)
	mcov1beta2.SchemeBuilder.AddToScheme(s)
	observatoriumv1alpha1.SchemeBuilder.AddToScheme(s)

	objs := []runtime.Object{mco, writeStorageS, alertmanagerCABundleConfigMap()}
	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(objs...).Build()

	_, err := newDefaultObservatoriumSpec(cl, mco, storageClassName, "", observatoriumv1alpha1.TLSProfileSpec{})
	if err == nil {
		t.Fatal("expected error when TLS secret does not exist, got nil")
	}
	want := `writeStorage endpoint "write_name" references secret "nonexistent-ca-secret" which does not exist`
	if err.Error() != want {
		t.Errorf("unexpected error message:\n got: %s\nwant: %s", err.Error(), want)
	}
}

func TestNewDefaultObservatoriumSpecWithTShirtSize(t *testing.T) {
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
			Annotations: map[string]string{
				mcoconfig.AnnotationKeyImageRepository: "quay.io:443/acm-d",
				mcoconfig.AnnotationKeyImageTagSuffix:  "tag",
			},
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			InstanceSize: mcoconfig.FourXLarge,
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:           "key",
					Name:          "name",
					TLSSecretName: "secret",
				},
				WriteStorage: []*mcoshared.PreConfiguredStorage{
					{
						Key:  "write_key",
						Name: "write_name",
					},
				},
				StorageClass:            storageClassName,
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
				Interval:      300,
			},
		},
	}

	writeStorageS := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "write_name",
			Namespace: mcoconfig.GetDefaultNamespace(),
		},
		Type: "Opaque",
		Data: map[string][]byte{
			"write_key": []byte(`url: http://remotewrite/endpoint`),
		},
	}
	s := runtime.NewScheme()
	scheme.AddToScheme(s)
	mcov1beta2.SchemeBuilder.AddToScheme(s)
	observatoriumv1alpha1.SchemeBuilder.AddToScheme(s)

	objs := []runtime.Object{mco, writeStorageS, alertmanagerCABundleConfigMap()}
	// Create a fake client to mock API calls.
	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(objs...).Build()

	obs, err := newDefaultObservatoriumSpec(cl, mco, storageClassName, "", observatoriumv1alpha1.TLSProfileSpec{})
	if err != nil {
		t.Errorf("failed to create obs spec")
	}

	if obs.Thanos.Receivers.Resources.Requests.Cpu().String() != "10" ||
		obs.Thanos.Receivers.Resources.Requests.Memory().String() != "128Gi" ||
		*obs.Thanos.Receivers.Replicas != 12 ||
		obs.Thanos.Query.Resources.Requests.Cpu().String() != "7" ||
		obs.Thanos.Query.Resources.Requests.Memory().String() != "18Gi" ||
		*obs.Thanos.Query.Replicas != 10 ||
		obs.Thanos.QueryFrontend.Resources.Requests.Cpu().String() != "4" ||
		obs.Thanos.QueryFrontend.Resources.Requests.Memory().String() != "12Gi" ||
		*obs.Thanos.QueryFrontend.Replicas != 10 ||
		obs.Thanos.Compact.Resources.Requests.Cpu().String() != "6" ||
		obs.Thanos.Compact.Resources.Requests.Memory().String() != "18Gi" ||
		*obs.Thanos.Compact.Replicas != 1 ||
		obs.Thanos.Rule.Resources.Requests.Cpu().String() != "6" ||
		obs.Thanos.Rule.Resources.Requests.Memory().String() != "15Gi" ||
		*obs.Thanos.Rule.Replicas != 3 ||
		obs.Thanos.Store.Resources.Requests.Cpu().String() != "6" ||
		obs.Thanos.Store.Resources.Requests.Memory().String() != "20Gi" ||
		*obs.Thanos.Store.Shards != 6 {
		t.Errorf("Failed t-shirt size for Obs Spec")
	}
}

func TestUpdateObservatoriumCR(t *testing.T) {
	namespace := mcoconfig.GetDefaultNamespace()

	// A MultiClusterObservability object with metadata and spec.
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{
			Name: mcoconfig.GetDefaultCRName(),
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "test",
					Name: "test",
				},
				StorageClass:            storageClassName,
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
				Interval:      300,
			},
		},
	}
	// Register operator types with the runtime scheme.
	s := runtime.NewScheme()
	scheme.AddToScheme(s)
	mcov1beta2.SchemeBuilder.AddToScheme(s)
	observatoriumv1alpha1.AddToScheme(s)

	objs := []runtime.Object{mco}
	objs = append(objs, []runtime.Object{
		&corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{Name: mcoconfig.GetOperandNamePrefix() + mcoconfig.ObservatoriumAPI, Namespace: namespace},
			Data: map[string]string{
				"config.yaml": "test",
			},
		},
		alertmanagerCABundleConfigMap(),
	}...)

	// Create a fake client to mock API calls.
	// This should have no extra objects beyond the CMO CRD.
	noConfigCl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(mco, alertmanagerCABundleConfigMap()).Build()
	mcoconfig.SetOperandNames(noConfigCl)
	tlstesting.NewFakeTLSClientBuilder().Build(t)

	_, err := GenerateObservatoriumCR(context.TODO(), noConfigCl, s, mco)
	if err != nil {
		t.Errorf("Failed to create observatorium due to %v", err)
	}

	// Check if this Observatorium CR already exists
	createdObservatoriumCR := &observatoriumv1alpha1.Observatorium{}
	noConfigCl.Get(context.TODO(), types.NamespacedName{
		Name:      mcoconfig.GetDefaultCRName(),
		Namespace: namespace,
	}, createdObservatoriumCR)
	hash, configHashFound := createdObservatoriumCR.Labels[obsCRConfigHashLabelName]
	if !configHashFound {
		t.Errorf("config-hash label not found in Observatorium CR")
	}
	const observatoriumEmptyConfigHash = "8a80554c91d9fca8acb82f023de02f11"
	if hash != observatoriumEmptyConfigHash {
		t.Errorf("config-hash label contains unexpected hash. Want: '%s', got '%s'", observatoriumEmptyConfigHash, hash)
	}

	// Create a fake client to mock API calls.
	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(append(objs, createdObservatoriumCR)...).Build()
	mcoconfig.SetOperandNames(cl)

	_, err = GenerateObservatoriumCR(context.TODO(), cl, s, mco)
	if err != nil {
		t.Errorf("Failed to update observatorium due to %v", err)
	}
	objs = append(objs, []runtime.Object{createdObservatoriumCR}...)
	updatedObservatorium := &observatoriumv1alpha1.Observatorium{}
	cl.Get(context.TODO(), types.NamespacedName{
		Name:      mcoconfig.GetDefaultCRName(),
		Namespace: namespace,
	}, updatedObservatorium)
	updatedHash, updatedHashFound := updatedObservatorium.Labels[obsCRConfigHashLabelName]
	if !updatedHashFound {
		t.Errorf("config-hash label not found in Observatorium CR")
	}

	const expectedConfigHash = "321c72e32663033537aa77c56d90834b"
	if updatedHash != expectedConfigHash {
		t.Errorf("config-hash label contains unexpected hash. Want: '%s', got '%s'", expectedConfigHash, updatedHash)
	}

	createdSpecBytes, _ := yaml.Marshal(createdObservatoriumCR.Spec)
	updatedSpecBytes, _ := yaml.Marshal(updatedObservatorium.Spec)
	if res := bytes.Compare(updatedSpecBytes, createdSpecBytes); res != 0 {
		t.Errorf("%v should be equal to %v", string(createdSpecBytes), string(updatedSpecBytes))
	}
}

func TestTShirtSizeUpdateObservatoriumCR(t *testing.T) {
	namespace := mcoconfig.GetDefaultNamespace()

	// A MultiClusterObservability object with metadata and spec.
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{
			Name: mcoconfig.GetDefaultCRName(),
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			InstanceSize: mcoconfig.Large,
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "test",
					Name: "test",
				},
				StorageClass:            storageClassName,
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
				Interval:      300,
			},
		},
	}
	// Register operator types with the runtime scheme.
	s := runtime.NewScheme()
	scheme.AddToScheme(s)
	mcov1beta2.SchemeBuilder.AddToScheme(s)
	observatoriumv1alpha1.AddToScheme(s)

	// Create a fake client to mock API calls.
	// This should have no extra objects beyond the CMO CRD.
	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(mco, alertmanagerCABundleConfigMap()).Build()
	mcoconfig.SetOperandNames(cl)
	tlstesting.NewFakeTLSClientBuilder().Build(t)

	_, err := GenerateObservatoriumCR(context.TODO(), cl, s, mco)
	if err != nil {
		t.Errorf("Failed to create observatorium due to %v", err)
	}

	// Check if this Observatorium CR already exists
	createdObservatoriumCR := &observatoriumv1alpha1.Observatorium{}
	cl.Get(context.TODO(), types.NamespacedName{
		Name:      mcoconfig.GetDefaultCRName(),
		Namespace: namespace,
	}, createdObservatoriumCR)

	if createdObservatoriumCR.Spec.Thanos.Receivers.Resources.Requests.Cpu().String() != "5" ||
		createdObservatoriumCR.Spec.Thanos.Receivers.Resources.Requests.Memory().String() != "24Gi" ||
		*createdObservatoriumCR.Spec.Thanos.Receivers.Replicas != 6 {
		t.Errorf("t-shirt size values for receive not correct")
	}

	mco.Spec.InstanceSize = mcoconfig.TwoXLarge
	_, err = GenerateObservatoriumCR(context.TODO(), cl, s, mco)
	if err != nil {
		t.Errorf("Failed to update observatorium due to %v", err)
	}

	updatedObservatorium := &observatoriumv1alpha1.Observatorium{}
	cl.Get(context.TODO(), types.NamespacedName{
		Name:      mcoconfig.GetDefaultCRName(),
		Namespace: namespace,
	}, updatedObservatorium)

	if updatedObservatorium.Spec.Thanos.Receivers.Resources.Requests.Cpu().String() != "6" ||
		updatedObservatorium.Spec.Thanos.Receivers.Resources.Requests.Memory().String() != "52Gi" ||
		*updatedObservatorium.Spec.Thanos.Receivers.Replicas != 12 {
		t.Errorf("updated t-shirt size values for receive not correct")
	}
}

func TestNoUpdateObservatoriumCR(t *testing.T) {
	namespace := mcoconfig.GetDefaultNamespace()

	// A MultiClusterObservability object with metadata and spec.
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{
			Name: mcoconfig.GetDefaultCRName(),
			Annotations: map[string]string{
				mcoconfig.AnnotationKeyImageTagSuffix: "tag",
			},
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "test",
					Name: "test",
				},
				StorageClass:            storageClassName,
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
				Interval:      300,
			},
		},
	}
	// Register operator types with the runtime scheme.
	s := runtime.NewScheme()
	scheme.AddToScheme(s)
	mcov1beta2.SchemeBuilder.AddToScheme(s)
	observatoriumv1alpha1.AddToScheme(s)

	objs := []runtime.Object{mco}
	objs = append(objs, []runtime.Object{
		&corev1.Secret{
			TypeMeta:   metav1.TypeMeta{Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: mcoconfig.ServerCerts, Namespace: namespace},
			Data: map[string][]byte{
				"tls.crt": []byte("server-cert"),
				"tls.key": []byte("server-key"),
			},
		},
		&corev1.Secret{
			TypeMeta:   metav1.TypeMeta{Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: mcoconfig.ClientCACerts, Namespace: namespace},
			Data: map[string][]byte{
				"tls.crt": []byte("client-ca-cert"),
			},
		},
		&corev1.Secret{
			TypeMeta:   metav1.TypeMeta{Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: mcoconfig.GetOperandNamePrefix() + mcoconfig.ObservatoriumAPI, Namespace: namespace},
			Data: map[string][]byte{
				"tls.crt": []byte("test"),
			},
		},
		&corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{Name: mcoconfig.GetOperandNamePrefix() + mcoconfig.ObservatoriumAPI, Namespace: namespace},
			Data: map[string]string{
				"config.yaml": "test",
			},
		},
		alertmanagerCABundleConfigMap(),
	}...)

	// Create a fake client to mock API calls.
	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(objs...).Build()
	mcoconfig.SetOperandNames(cl)

	tlstesting.NewFakeTLSClientBuilder().Build(t)

	_, err := GenerateObservatoriumCR(context.TODO(), cl, s, mco)
	if err != nil {
		t.Errorf("Failed to create observatorium due to %v", err)
	}

	// Check if this Observatorium CR already exists
	createdObservatoriumCR := &observatoriumv1alpha1.Observatorium{}
	cl.Get(
		context.TODO(),
		types.NamespacedName{
			Name:      mcoconfig.GetDefaultCRName(),
			Namespace: namespace,
		},
		createdObservatoriumCR,
	)

	hash, configHashFound := createdObservatoriumCR.Labels["config-hash"]
	if !configHashFound {
		t.Errorf("config-hash label not found in Observatorium CR")
	}
	const expectedConfigHash = "321c72e32663033537aa77c56d90834b"
	if hash != expectedConfigHash {
		t.Errorf("config-hash label contains unexpected hash. Want: '%s', got '%s'", expectedConfigHash, hash)
	}

	oldSpecBytes, _ := yaml.Marshal(createdObservatoriumCR.Spec)
	tlsMinVersion, tlsCipherSuites, tlsCurvePreferences, _ := tlsutil.GetTLSSecurityConfiguration(context.TODO())
	newSpec, _ := newDefaultObservatoriumSpec(cl, mco, storageClassName, "", observatoriumv1alpha1.TLSProfileSpec{
		CipherSuites:     tlsCipherSuites,
		MinVersion:       tlsMinVersion,
		CurvePreferences: tlsCurvePreferences,
	})
	newSpecBytes, _ := yaml.Marshal(newSpec)

	if res := bytes.Compare(newSpecBytes, oldSpecBytes); res != 0 {
		t.Errorf("%v should be equal to %v", string(oldSpecBytes), string(newSpecBytes))
	}

	_, err = GenerateObservatoriumCR(context.TODO(), cl, s, mco)
	if err != nil {
		t.Errorf("Failed to update observatorium due to %v", err)
	}
}

func TestHashObservatoriumCRWithConfig(t *testing.T) {
	namespace := mcoconfig.GetDefaultNamespace()

	tt := []struct {
		name         string
		objs         []runtime.Object
		expectedHash string
		expectedErr  error
	}{
		{
			name:         "With Observatorium's secrets and configmap present",
			expectedHash: "321c72e32663033537aa77c56d90834b",
			objs: []runtime.Object{
				&corev1.ConfigMap{
					TypeMeta:   metav1.TypeMeta{Kind: "ConfigMap"},
					ObjectMeta: metav1.ObjectMeta{Name: mcoconfig.GetOperandNamePrefix() + mcoconfig.ObservatoriumAPI, Namespace: namespace},
					Data: map[string]string{
						"config.yaml": "test",
					},
				},
			},
		},
		{
			name: "Without Observatorium's secrets and configmap present",
			// The hash is still calculated when the configmap isn't present, because the implementation
			// is hashing an empty object if it isn't found.
			expectedHash: "8a80554c91d9fca8acb82f023de02f11",
			objs:         []runtime.Object{},
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			// Create a fake client to mock API calls.
			cl := fake.NewClientBuilder().WithRuntimeObjects(tc.objs...).Build()
			hash, err := hashObservatoriumCRConfig(cl)

			if !errors.Is(err, tc.expectedErr) {
				t.Errorf("unexpected error: %v\nwant: %v", err, tc.expectedErr)
			}

			if hash != tc.expectedHash {
				t.Errorf("config-hash label contains unexpected hash. Want: '%s', got '%s'", tc.expectedHash, hash)
			}
		})
	}
}

func TestGetTLSSecretMountPath(t *testing.T) {
	testCaseList := []struct {
		name        string
		secret      *corev1.Secret
		storeConfig *mcoshared.PreConfiguredStorage
		expected    string
	}{
		{
			"no tls secret defined",
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: mcoconfig.GetDefaultNamespace(),
				},
				Type: "Opaque",
				Data: map[string][]byte{
					"thanos.yaml": []byte(`type: s3
config:
  bucket: s3
  endpoint: s3.amazonaws.com
`),
				},
			},
			&mcoshared.PreConfiguredStorage{
				Key:  "thanos.yaml",
				Name: "test",
			},
			"",
		},
		{
			"has tls config defined",
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-1",
					Namespace: mcoconfig.GetDefaultNamespace(),
				},
				Type: "Opaque",
				Data: map[string][]byte{
					"thanos.yaml": []byte(`type: s3
config:
  bucket: s3
  endpoint: s3.amazonaws.com
  insecure: true
  http_config:
    tls_config:
      ca_file: /etc/seaweedfs/certs/ca.crt
      cert_file: /etc/seaweedfs/certs/public.crt
      key_file: /etc/seaweedfs/certs/private.key
      insecure_skip_verify: true
`),
				},
			},
			&mcoshared.PreConfiguredStorage{
				Key:  "thanos.yaml",
				Name: "test-1",
			},
			"/etc/seaweedfs/certs",
		},
		{
			"has tls config defined in root path",
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-2",
					Namespace: mcoconfig.GetDefaultNamespace(),
				},
				Type: "Opaque",
				Data: map[string][]byte{
					"thanos.yaml": []byte(`type: s3
config:
  bucket: s3
  endpoint: s3.amazonaws.com
  insecure: true
  http_config:
    tls_config:
      ca_file: /ca.crt
      cert_file: /etc/seaweedfs/certs/public.crt
      key_file: /etc/seaweedfs/certs/private.key
      insecure_skip_verify: true
`),
				},
			},
			&mcoshared.PreConfiguredStorage{
				Key:  "thanos.yaml",
				Name: "test-2",
			},
			"/",
		},
	}

	client := fake.NewClientBuilder().Build()
	for _, c := range testCaseList {
		err := client.Create(context.TODO(), c.secret)
		if err != nil {
			t.Errorf("failed to create object storage secret, due to %v", err)
		}
		path, err := getTLSSecretMountPath(client, c.storeConfig)
		if err != nil {
			t.Errorf("failed to get tls secret mount path, due to %v", err)
		}
		if path != c.expected {
			t.Errorf("case (%v) output: (%v) is not the expected: (%v)", c.name, path, c.expected)
		}
	}
}

func TestObservatoriumCustomArgs(t *testing.T) {
	receiveTestArgs := []string{"receive", "--arg1", "--args2"}
	storeTestArgs := []string{"store", "--arg1", "--args2"}
	queryTestArgs := []string{"query", "--arg1", "--args2"}
	ruleTestArgs := []string{"rule", "--arg1", "--args2"}
	compactTestArgs := []string{"compact", "--arg1", "--args2"}
	queryFrontendTestArgs := []string{"queryfrontend", "--arg1", "--args2"}
	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
			Annotations: map[string]string{
				mcoconfig.AnnotationKeyImageRepository: "quay.io:443/acm-d",
				mcoconfig.AnnotationKeyImageTagSuffix:  "tag",
			},
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:           "key",
					Name:          "name",
					TLSSecretName: "secret",
				},
				WriteStorage: []*mcoshared.PreConfiguredStorage{
					{
						Key:  "write_key",
						Name: "write_name",
					},
				},
				StorageClass:            storageClassName,
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
				Interval:      300,
			},
			AdvancedConfig: &mcov1beta2.AdvancedConfig{
				Receive: &mcov1beta2.ReceiveSpec{
					Containers: []corev1.Container{
						{
							Args: receiveTestArgs,
						},
					},
				},
				Store: &mcov1beta2.StoreSpec{
					Containers: []corev1.Container{
						{
							Args: storeTestArgs,
						},
					},
				},
				Query: &mcov1beta2.QuerySpec{
					Containers: []corev1.Container{
						{
							Args: queryTestArgs,
						},
					},
				},
				Rule: &mcov1beta2.RuleSpec{
					Containers: []corev1.Container{
						{
							Args: ruleTestArgs,
						},
					},
				},
				Compact: &mcov1beta2.CompactSpec{
					Containers: []corev1.Container{
						{
							Args: compactTestArgs,
						},
					},
				},
				QueryFrontend: &mcov1beta2.QueryFrontendSpec{
					Containers: []corev1.Container{
						{
							Args: queryFrontendTestArgs,
						},
					},
				},
			},
		},
	}

	writeStorageS := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "write_name",
			Namespace: mcoconfig.GetDefaultNamespace(),
		},
		Type: "Opaque",
		Data: map[string][]byte{
			"write_key": []byte(`url: http://remotewrite/endpoint
`),
		},
	}

	objs := []runtime.Object{mco, writeStorageS, alertmanagerCABundleConfigMap()}
	// Create a fake client to mock API calls.
	cl := fake.NewClientBuilder().WithRuntimeObjects(objs...).Build()

	obs, _ := newDefaultObservatoriumSpec(cl, mco, storageClassName, "", observatoriumv1alpha1.TLSProfileSpec{})
	if !reflect.DeepEqual(obs.Thanos.Receivers.Containers[0].Args, receiveTestArgs) {
		t.Errorf("Failed to propagate custom args to Receive Observatorium spec")
	}
	if !reflect.DeepEqual(obs.Thanos.Store.Containers[0].Args, storeTestArgs) {
		t.Errorf("Failed to propagate custom args to Store Observatorium spec")
	}
	if !reflect.DeepEqual(obs.Thanos.Query.Containers[0].Args, queryTestArgs) {
		t.Errorf("Failed to propagate custom args to Query Observatorium spec")
	}
	if !reflect.DeepEqual(obs.Thanos.Rule.Containers[0].Args, ruleTestArgs) {
		t.Errorf("Failed to propagate custom args to Rule Observatorium spec")
	}
	if !reflect.DeepEqual(obs.Thanos.Compact.Containers[0].Args, compactTestArgs) {
		t.Errorf("Failed to propagate custom args to Compact Observatorium spec")
	}
	if !reflect.DeepEqual(obs.Thanos.QueryFrontend.Containers[0].Args, queryFrontendTestArgs) {
		t.Errorf("Failed to propagate custom args to QueryFrontend Observatorium spec")
	}
}

func TestGenerateAPIGatewayRoute(t *testing.T) {
	ctx := context.Background()
	s := runtime.NewScheme()
	scheme.AddToScheme(s)
	s.AddKnownTypes(mcov1beta2.GroupVersion)
	if err := mcov1beta2.AddToScheme(s); err != nil {
		t.Fatalf("Unable to add scheme: (%v)", err)
	}

	clientScheme := runtime.NewScheme()
	if err := routev1.AddToScheme(clientScheme); err != nil {
		t.Fatalf("Unable to add route scheme: (%v)", err)
	}

	want := routev1.Route{
		ObjectMeta: metav1.ObjectMeta{
			Name:      obsAPIGateway,
			Namespace: mcoconfig.GetDefaultNamespace(),
		},
		Spec: routev1.RouteSpec{
			Port: &routev1.RoutePort{
				TargetPort: intstr.FromString(obsApiGatewayTargetPort),
			},
			To: routev1.RouteTargetReference{
				Kind: "Service",
				Name: mcoconfig.GetOperandNamePrefix() + obsAPIGateway,
			},
			TLS: &routev1.TLSConfig{
				Termination:                   routev1.TLSTerminationPassthrough,
				InsecureEdgeTerminationPolicy: routev1.InsecureEdgeTerminationPolicyNone,
			},
		},
	}

	tests := []struct {
		name     string
		want     routev1.Route
		c        client.WithWatch
		instance *mcov1beta2.MultiClusterObservability
	}{
		{
			name:     "Test create a Route if it does not exist",
			want:     want,
			c:        fake.NewClientBuilder().WithScheme(clientScheme).Build(),
			instance: &mcov1beta2.MultiClusterObservability{},
		},
		{
			name:     "Test update a Route if it has been modified",
			want:     want,
			instance: &mcov1beta2.MultiClusterObservability{},
			c: fake.NewClientBuilder().WithScheme(clientScheme).WithObjects(&routev1.Route{
				ObjectMeta: metav1.ObjectMeta{
					Name:      obsAPIGateway,
					Namespace: mcoconfig.GetDefaultNamespace(),
				},
				Spec: routev1.RouteSpec{
					Port: &routev1.RoutePort{
						TargetPort: intstr.FromString("oauth-proxy"),
					},
					To: routev1.RouteTargetReference{
						Kind: "Service",
						Name: "modified",
					},
					TLS: &routev1.TLSConfig{
						Termination:                   routev1.TLSTerminationReencrypt,
						InsecureEdgeTerminationPolicy: routev1.InsecureEdgeTerminationPolicyRedirect,
					},
				},
			}).Build(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := GenerateAPIGatewayRoute(ctx, tt.c, s, tt.instance)
			if err != nil {
				t.Errorf("GenerateAPIGatewayRoute() error = %v", err)
				return
			}
			list := &routev1.RouteList{}
			if err := tt.c.List(context.Background(), list); err != nil {
				t.Fatalf("Unable to list routes: (%v)", err)
			}
			if len(list.Items) != 1 {
				t.Fatalf("Expected 1 route, got %d", len(list.Items))
			}
			if !reflect.DeepEqual(list.Items[0].Spec, tt.want.Spec) {
				t.Fatalf("Expected route spec: %v, got %v", tt.want.Spec, list.Items[0].Spec)
			}
		})
	}
}

func TestNewRuleSpec(t *testing.T) {
	tests := []struct {
		name                 string
		mcoaEnabled          bool
		customRulesConfig    bool
		expectedRulesConfigs []string
	}{
		{
			name:                 "MCOA disabled, no custom rules",
			mcoaEnabled:          false,
			customRulesConfig:    false,
			expectedRulesConfigs: []string{mcoconfig.AlertRuleDefaultConfigMapName, mcoconfig.AlertRuleHubMetricsConfigMapName},
		},
		{
			name:                 "MCOA disabled, with custom rules",
			mcoaEnabled:          false,
			customRulesConfig:    true,
			expectedRulesConfigs: []string{mcoconfig.AlertRuleCustomConfigMapName, mcoconfig.AlertRuleDefaultConfigMapName, mcoconfig.AlertRuleHubMetricsConfigMapName},
		},
		{
			name:                 "MCOA enabled, no custom rules",
			mcoaEnabled:          true,
			customRulesConfig:    false,
			expectedRulesConfigs: []string{mcoconfig.AlertRuleHubMetricsConfigMapName},
		},
		{
			name:                 "MCOA enabled, with custom rules",
			mcoaEnabled:          true,
			customRulesConfig:    true,
			expectedRulesConfigs: []string{mcoconfig.AlertRuleCustomConfigMapName, mcoconfig.AlertRuleHubMetricsConfigMapName},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mco := &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					EnableDownsampling: true,
					InstanceSize:       mcoconfig.Default,
					StorageConfig: &mcov1beta2.StorageConfig{
						RuleStorageSize: "1Gi",
					},
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
						Interval:      60,
					},
				},
			}

			if tt.mcoaEnabled {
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

			mcoconfig.SetCustomRuleConfigMap(tt.customRulesConfig)

			ruleSpec := newRuleSpec(mco, "test-sc")

			actualRuleConfigNames := []string{}
			for _, rc := range ruleSpec.RulesConfig {
				actualRuleConfigNames = append(actualRuleConfigNames, rc.Name)
			}

			if len(actualRuleConfigNames) != len(tt.expectedRulesConfigs) {
				t.Fatalf("expected %d rule configs, got %d", len(tt.expectedRulesConfigs), len(actualRuleConfigNames))
			}

			for i, expectedName := range tt.expectedRulesConfigs {
				if actualRuleConfigNames[i] != expectedName {
					t.Errorf("expected rule config %s at index %d, got %s", expectedName, i, actualRuleConfigNames[i])
				}
			}
		})
	}
}

func TestNewReceiversSpec(t *testing.T) {
	tests := []struct {
		name             string
		mcoaEnabled      bool
		hasContainer     bool
		debug            *mcov1beta2.ReceiveDebugSpec
		expectedArgs     []string
		expectedLogLevel string
	}{
		{
			name:         "MCOA disabled, no custom containers",
			mcoaEnabled:  false,
			hasContainer: false,
			expectedArgs: nil,
		},
		{
			name:         "MCOA enabled, no custom containers",
			mcoaEnabled:  true,
			hasContainer: false,
			expectedArgs: []string{"--tsdb.out-of-order.time-window=1h"},
		},
		{
			name:         "MCOA enabled, with custom containers",
			mcoaEnabled:  true,
			hasContainer: true,
			expectedArgs: nil,
		},
		{
			name: "receive debug with log level",
			debug: &mcov1beta2.ReceiveDebugSpec{
				LogLevel: "debug",
			},
			expectedArgs:     nil,
			expectedLogLevel: "debug",
		},
		{
			name:        "MCOA enabled with receive debug log level",
			mcoaEnabled: true,
			debug: &mcov1beta2.ReceiveDebugSpec{
				LogLevel: "info",
			},
			expectedArgs: []string{
				"--tsdb.out-of-order.time-window=1h",
			},
			expectedLogLevel: "info",
		},
		{
			name:             "receive debug with empty log level",
			debug:            &mcov1beta2.ReceiveDebugSpec{},
			expectedArgs:     nil,
			expectedLogLevel: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mco := &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					InstanceSize: mcoconfig.Default,
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
					StorageConfig: &mcov1beta2.StorageConfig{
						ReceiveStorageSize: "1Gi",
					},
				},
			}

			if tt.mcoaEnabled {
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

			if tt.hasContainer || tt.debug != nil {
				if mco.Spec.AdvancedConfig == nil {
					mco.Spec.AdvancedConfig = &mcov1beta2.AdvancedConfig{
						Receive: &mcov1beta2.ReceiveSpec{},
					}
				}
				if tt.hasContainer {
					mco.Spec.AdvancedConfig.Receive.Containers = []corev1.Container{{Name: "test"}}
				}
				if tt.debug != nil {
					mco.Spec.AdvancedConfig.Receive.Debug = tt.debug
				}
			}

			receiveSpec := newReceiversSpec(mco, "test-sc")

			if len(receiveSpec.Args) != len(tt.expectedArgs) {
				t.Fatalf("expected %d args, got %d: %v", len(tt.expectedArgs), len(receiveSpec.Args), receiveSpec.Args)
			}

			for i, expectedArg := range tt.expectedArgs {
				if receiveSpec.Args[i] != expectedArg {
					t.Errorf("expected arg %s at index %d, got %s", expectedArg, i, receiveSpec.Args[i])
				}
			}

			if receiveSpec.LogLevel != tt.expectedLogLevel {
				t.Errorf("expected logLevel %q, got %q", tt.expectedLogLevel, receiveSpec.LogLevel)
			}
		})
	}
}

func TestNewCompactSpec(t *testing.T) {
	tests := []struct {
		name         string
		mcoaEnabled  bool
		hasContainer bool
		debug        *mcov1beta2.CompactDebugSpec
		expectedArgs []string
	}{
		{
			name:         "MCOA disabled, no custom containers",
			mcoaEnabled:  false,
			hasContainer: false,
			expectedArgs: nil,
		},
		{
			name:         "MCOA enabled, no custom containers",
			mcoaEnabled:  true,
			hasContainer: false,
			expectedArgs: []string{"--compact.enable-vertical-compaction"},
		},
		{
			name:         "MCOA enabled, with custom containers",
			mcoaEnabled:  true,
			hasContainer: true,
			expectedArgs: nil,
		},
		{
			name: "compact debug with all fields at default wait interval",
			debug: &mcov1beta2.CompactDebugSpec{
				LogLevel:                  "debug",
				WaitInterval:              "5m",
				BlockMetaFetchConcurrency: ptr.To(int32(64)),
				DownsampleConcurrency:     ptr.To(int32(4)),
			},
			expectedArgs: []string{
				"--wait-interval=5m",
				"--compact.cleanup-interval=5m",
				"--compact.progress-interval=5m",
				"--log.level=debug",
				"--block-meta-fetch-concurrency=64",
				"--downsample.concurrency=4",
			},
		},
		{
			name: "compact debug with wait interval above 5m adds web disable",
			debug: &mcov1beta2.CompactDebugSpec{
				WaitInterval:              "10m",
				BlockMetaFetchConcurrency: ptr.To(int32(32)),
			},
			expectedArgs: []string{
				"--wait-interval=10m",
				"--compact.cleanup-interval=10m",
				"--compact.progress-interval=10m",
				"--web.disable",
				"--block-meta-fetch-concurrency=32",
			},
		},
		{
			name:        "MCOA enabled with compact debug",
			mcoaEnabled: true,
			debug: &mcov1beta2.CompactDebugSpec{
				LogLevel: "info",
			},
			expectedArgs: []string{
				"--compact.enable-vertical-compaction",
				"--log.level=info",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mco := &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					InstanceSize: mcoconfig.Default,
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
					StorageConfig: &mcov1beta2.StorageConfig{
						CompactStorageSize: "1Gi",
					},
				},
			}

			if tt.mcoaEnabled {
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

			if tt.hasContainer || tt.debug != nil {
				mco.Spec.AdvancedConfig = &mcov1beta2.AdvancedConfig{
					Compact: &mcov1beta2.CompactSpec{},
				}
				if tt.hasContainer {
					mco.Spec.AdvancedConfig.Compact.Containers = []corev1.Container{{Name: "test"}}
				}
				if tt.debug != nil {
					mco.Spec.AdvancedConfig.Compact.Debug = tt.debug
				}
			}

			compactSpec := newCompactSpec(mco, "test-sc")

			if len(compactSpec.Args) != len(tt.expectedArgs) {
				t.Fatalf("expected %d args, got %d: %v", len(tt.expectedArgs), len(compactSpec.Args), compactSpec.Args)
			}

			for i, expectedArg := range tt.expectedArgs {
				if compactSpec.Args[i] != expectedArg {
					t.Errorf("expected arg %s at index %d, got %s", expectedArg, i, compactSpec.Args[i])
				}
			}
		})
	}
}

func buildObsSpec(t *testing.T, mco *mcov1beta2.MultiClusterObservability) *observatoriumv1alpha1.ObservatoriumSpec {
	t.Helper()
	writeStorageS := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "write_name",
			Namespace: mcoconfig.GetDefaultNamespace(),
		},
		Type: "Opaque",
		Data: map[string][]byte{
			"write_key": []byte(`url: http://remotewrite/endpoint`),
		},
	}
	s := runtime.NewScheme()
	scheme.AddToScheme(s)
	mcov1beta2.SchemeBuilder.AddToScheme(s)
	observatoriumv1alpha1.SchemeBuilder.AddToScheme(s)
	objs := []runtime.Object{mco, writeStorageS, alertmanagerCABundleConfigMap()}
	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(objs...).Build()
	if err := mcoconfig.SetOperandNames(cl); err != nil {
		t.Fatalf("SetOperandNames: %v", err)
	}
	obs, err := newDefaultObservatoriumSpec(cl, mco, storageClassName, "", observatoriumv1alpha1.TLSProfileSpec{})
	if err != nil {
		t.Fatalf("newDefaultObservatoriumSpec: %v", err)
	}
	return obs
}

func newBaseMCO() *mcov1beta2.MultiClusterObservability {
	return &mcov1beta2.MultiClusterObservability{
		TypeMeta: metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
			Annotations: map[string]string{
				mcoconfig.AnnotationKeyImageRepository: "quay.io:443/acm-d",
				mcoconfig.AnnotationKeyImageTagSuffix:  "tag",
			},
		},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:           "key",
					Name:          "name",
					TLSSecretName: "secret",
				},
				WriteStorage: []*mcoshared.PreConfiguredStorage{
					{Key: "write_key", Name: "write_name"},
				},
				StorageClass:            storageClassName,
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
				Interval:      300,
			},
		},
	}
}

func TestNewObservatoriumSpecMetricsAlertmanagerEndpoints(t *testing.T) {
	t.Run("default sizing produces DNS endpoints per alertmanager replica", func(t *testing.T) {
		mco := newBaseMCO()
		obs := buildObsSpec(t, mco)
		want := []string{
			"https://observability-alertmanager-0.alertmanager-operated.open-cluster-management-observability.svc:9095",
			"https://observability-alertmanager-1.alertmanager-operated.open-cluster-management-observability.svc:9095",
			"https://observability-alertmanager-2.alertmanager-operated.open-cluster-management-observability.svc:9095",
		}
		if !reflect.DeepEqual(obs.API.MetricsAlertmanagerEndpoints, want) {
			t.Errorf("MetricsAlertmanagerEndpoints = %#v, want %#v", obs.API.MetricsAlertmanagerEndpoints, want)
		}
	})
	var amReplicas int32 = 5
	t.Run("advanced alertmanager replicas extends metrics endpoints", func(t *testing.T) {
		mco := newBaseMCO()
		mco.Spec.AdvancedConfig = &mcov1beta2.AdvancedConfig{
			Alertmanager: &mcov1beta2.AlertmanagerSpec{
				CommonSpec: mcov1beta2.CommonSpec{
					Replicas: &amReplicas,
				},
			},
		}
		obs := buildObsSpec(t, mco)
		if got := len(obs.API.MetricsAlertmanagerEndpoints); got != int(amReplicas) {
			t.Fatalf("len(MetricsAlertmanagerEndpoints) = %d, want %d", got, int(amReplicas))
		}
		if obs.API.MetricsAlertmanagerEndpoints[4] != "https://observability-alertmanager-4.alertmanager-operated.open-cluster-management-observability.svc:9095" {
			t.Errorf("last endpoint = %q", obs.API.MetricsAlertmanagerEndpoints[4])
		}
	})
}

func TestNewObservatoriumSpecAPITimeouts(t *testing.T) {
	t.Run("no advanced config leaves timeouts empty for jsonnet defaults", func(t *testing.T) {
		mco := newBaseMCO()
		obs := buildObsSpec(t, mco)
		if obs.API.QueryTimeout != "" {
			t.Errorf("QueryTimeout = %q, want empty", obs.API.QueryTimeout)
		}
		if obs.API.WriteTimeout != "" {
			t.Errorf("WriteTimeout = %q, want empty", obs.API.WriteTimeout)
		}
	})

	t.Run("both timeouts propagate from advanced config", func(t *testing.T) {
		mco := newBaseMCO()
		mco.Spec.AdvancedConfig = &mcov1beta2.AdvancedConfig{
			QueryTimeout: "10m",
			WriteTimeout: "15m",
		}
		obs := buildObsSpec(t, mco)
		if obs.API.QueryTimeout != "10m" {
			t.Errorf("QueryTimeout = %q, want %q", obs.API.QueryTimeout, "10m")
		}
		if obs.API.WriteTimeout != "15m" {
			t.Errorf("WriteTimeout = %q, want %q", obs.API.WriteTimeout, "15m")
		}
	})

	t.Run("invalid duration values are skipped", func(t *testing.T) {
		mco := newBaseMCO()
		mco.Spec.AdvancedConfig = &mcov1beta2.AdvancedConfig{
			QueryTimeout: "invalid",
			WriteTimeout: "5min",
		}
		obs := buildObsSpec(t, mco)
		if obs.API.QueryTimeout != "" {
			t.Errorf("QueryTimeout = %q, want empty for invalid input", obs.API.QueryTimeout)
		}
		if obs.API.WriteTimeout != "" {
			t.Errorf("WriteTimeout = %q, want empty for invalid input", obs.API.WriteTimeout)
		}
	})
}

func TestNewAPISpecMetricsInspectorFeatureGate(t *testing.T) {
	ctx := context.Background()
	s := runtime.NewScheme()
	if err := scheme.AddToScheme(s); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	if err := mcov1beta2.SchemeBuilder.AddToScheme(s); err != nil {
		t.Fatalf("AddToScheme mco: %v", err)
	}
	if err := observatoriumv1alpha1.SchemeBuilder.AddToScheme(s); err != nil {
		t.Fatalf("AddToScheme observatorium: %v", err)
	}

	mco := newBaseMCO()
	mco.Spec.StorageConfig.WriteStorage = nil

	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(mco, alertmanagerCABundleConfigMap()).Build()

	// 1. Default (inspector disabled): AdditionalWriteEndpoints must be nil when WriteStorage is empty.
	apiSpecDisabled, err := newAPISpec(cl, mco, observatoriumv1alpha1.TLSProfileSpec{})
	if err != nil {
		t.Fatalf("newAPISpec (disabled) failed: %v", err)
	}
	if apiSpecDisabled.AdditionalWriteEndpoints != nil {
		t.Fatalf("expected nil AdditionalWriteEndpoints when inspector is disabled and WriteStorage is empty, got %+v", apiSpecDisabled.AdditionalWriteEndpoints)
	}

	// 2. Enable spec.capabilities.platform.metrics.inspector.enabled: true.
	mco.Spec.Capabilities = &mcov1beta2.CapabilitiesSpec{
		Platform: &mcov1beta2.PlatformCapabilitiesSpec{
			Metrics: mcov1beta2.PlatformMetricsSpec{
				Inspector: mcov1beta2.MetricsInspectorSpec{
					Enabled: true,
				},
			},
		},
	}

	apiSpecEnabled, err := newAPISpec(cl, mco, observatoriumv1alpha1.TLSProfileSpec{})
	if err != nil {
		t.Fatalf("newAPISpec (enabled) failed: %v", err)
	}
	if apiSpecEnabled.AdditionalWriteEndpoints == nil || apiSpecEnabled.AdditionalWriteEndpoints.EndpointsConfigSecret != endpointsConfigName {
		t.Fatalf("expected AdditionalWriteEndpoints to be set when inspector is enabled, got %+v", apiSpecEnabled.AdditionalWriteEndpoints)
	}
	for _, wantSecret := range []string{mcoconfig.ServerCACerts, mcoconfig.GrafanaCerts} {
		if !slices.Contains(apiSpecEnabled.AdditionalWriteEndpoints.MountSecrets, wantSecret) {
			t.Errorf("expected %q in AdditionalWriteEndpoints.MountSecrets, got %v", wantSecret, apiSpecEnabled.AdditionalWriteEndpoints.MountSecrets)
		}
	}

	epSecret := &corev1.Secret{}
	if err := cl.Get(ctx, types.NamespacedName{
		Name:      endpointsConfigName,
		Namespace: mcoconfig.GetDefaultNamespace(),
	}, epSecret); err != nil {
		t.Fatalf("failed to get endpoints secret: %v", err)
	}
	var eps []mcoutil.RemoteWriteEndpointWithSecret
	if err := yaml.Unmarshal(epSecret.Data[endpointsKey], &eps); err != nil {
		t.Fatalf("failed to unmarshal endpoints.yaml: %v", err)
	}
	if len(eps) != 1 {
		t.Fatalf("expected 1 endpoint in endpoints.yaml, got %d (%+v)", len(eps), eps)
	}
	ep := eps[0]
	if ep.Name != mcoconfig.MetricsInspector || ep.URL.String() != rendering.MetricsInspectorWriteURL() {
		t.Errorf("unexpected endpoint: %+v, want URL %q", ep, rendering.MetricsInspectorWriteURL())
	}
	if ep.HttpClientConfig == nil || ep.HttpClientConfig.TLSConfig == nil {
		t.Fatalf("expected mTLS TLSConfig on metrics-inspector write endpoint, got %+v", ep.HttpClientConfig)
	}
	tlsCfg := ep.HttpClientConfig.TLSConfig
	if tlsCfg.CAFile != path.Join(mcoutil.MountPath, mcoconfig.ServerCACerts, "ca.crt") {
		t.Errorf("CAFile = %q", tlsCfg.CAFile)
	}
	if tlsCfg.CertFile != path.Join(mcoutil.MountPath, mcoconfig.GrafanaCerts, "tls.crt") {
		t.Errorf("CertFile = %q", tlsCfg.CertFile)
	}
	if tlsCfg.KeyFile != path.Join(mcoutil.MountPath, mcoconfig.GrafanaCerts, "tls.key") {
		t.Errorf("KeyFile = %q", tlsCfg.KeyFile)
	}
	if tlsCfg.ServerName != mcoconfig.ServerCertCN {
		t.Errorf("ServerName = %q, want %q", tlsCfg.ServerName, mcoconfig.ServerCertCN)
	}
}

// TestDeleteDelayPropagatesViaObservatoriumCR ensures that deleteDelay set in
// the MCO CR is written to the Observatorium CR's compact spec and that
// subsequent changes to deleteDelay trigger an update.
//
// Regression test for: github.com/stolostron/observatorium-operator
// CompactSpec.DeleteDelay carries json:"deleteDelay,omitempty" while the three
// sibling retention fields (retentionResolutionRaw/5m/1h) have no omitempty
// and are listed as required in the CRD.  An absent deleteDelay key in the
// Observatorium CR JSON causes locutus to fall back to the kube-thanos
// hard-coded default of 48h, silently ignoring the value the operator wrote.
func TestDeleteDelayPropagatesViaObservatoriumCR(t *testing.T) {
	namespace := mcoconfig.GetDefaultNamespace()

	mco := &mcov1beta2.MultiClusterObservability{
		TypeMeta:   metav1.TypeMeta{Kind: "MultiClusterObservability"},
		ObjectMeta: metav1.ObjectMeta{Name: mcoconfig.GetDefaultCRName()},
		Spec: mcov1beta2.MultiClusterObservabilitySpec{
			StorageConfig: &mcov1beta2.StorageConfig{
				MetricObjectStorage: &mcoshared.PreConfiguredStorage{
					Key:  "test",
					Name: "test",
				},
				StorageClass:            storageClassName,
				AlertmanagerStorageSize: "1Gi",
				CompactStorageSize:      "1Gi",
				RuleStorageSize:         "1Gi",
				ReceiveStorageSize:      "1Gi",
				StoreStorageSize:        "1Gi",
			},
			ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
				EnableMetrics: true,
				Interval:      300,
			},
			AdvancedConfig: &mcov1beta2.AdvancedConfig{
				RetentionConfig: &mcov1beta2.RetentionConfig{
					DeleteDelay: "25h",
				},
			},
		},
	}

	s := runtime.NewScheme()
	scheme.AddToScheme(s)
	mcov1beta2.SchemeBuilder.AddToScheme(s)
	observatoriumv1alpha1.AddToScheme(s)

	cl := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(mco, alertmanagerCABundleConfigMap()).Build()
	mcoconfig.SetOperandNames(cl)
	tlstesting.NewFakeTLSClientBuilder().Build(t)

	_, err := GenerateObservatoriumCR(context.TODO(), cl, s, mco)
	if err != nil {
		t.Fatalf("GenerateObservatoriumCR failed: %v", err)
	}

	createdCR := &observatoriumv1alpha1.Observatorium{}
	if err := cl.Get(context.TODO(), types.NamespacedName{
		Name: mcoconfig.GetDefaultCRName(), Namespace: namespace,
	}, createdCR); err != nil {
		t.Fatalf("failed to get Observatorium CR: %v", err)
	}

	// deleteDelay: "25h" set in MCO CR must reach the Observatorium CR compact spec.
	if createdCR.Spec.Thanos.Compact.DeleteDelay != "25h" {
		t.Errorf("compact.DeleteDelay = %q after create, want %q",
			createdCR.Spec.Thanos.Compact.DeleteDelay, "25h")
	}

	// Change to a different value and verify the Observatorium CR is updated.
	mco.Spec.AdvancedConfig.RetentionConfig.DeleteDelay = "10h"
	_, err = GenerateObservatoriumCR(context.TODO(), cl, s, mco)
	if err != nil {
		t.Fatalf("GenerateObservatoriumCR update failed: %v", err)
	}

	updatedCR := &observatoriumv1alpha1.Observatorium{}
	if err := cl.Get(context.TODO(), types.NamespacedName{
		Name: mcoconfig.GetDefaultCRName(), Namespace: namespace,
	}, updatedCR); err != nil {
		t.Fatalf("failed to get updated Observatorium CR: %v", err)
	}

	if updatedCR.Spec.Thanos.Compact.DeleteDelay != "10h" {
		t.Errorf("compact.DeleteDelay = %q after update, want %q",
			updatedCR.Spec.Thanos.Compact.DeleteDelay, "10h")
	}
}

// TestNewCompactSpecDeleteDelay verifies that newCompactSpec correctly
// propagates deleteDelay from the MCO CR's RetentionConfig, falling back to
// the package-level default when it is not set.
func TestNewCompactSpecDeleteDelay(t *testing.T) {
	tests := []struct {
		name          string
		retentionConf *mcov1beta2.RetentionConfig
		expectedDelay string
	}{
		{
			name:          "custom deleteDelay propagates to CompactSpec",
			retentionConf: &mcov1beta2.RetentionConfig{DeleteDelay: "25h"},
			expectedDelay: "25h",
		},
		{
			name:          "default deleteDelay used when RetentionConfig is nil",
			retentionConf: nil,
			expectedDelay: mcoconfig.DeleteDelay,
		},
		{
			name:          "default deleteDelay used when DeleteDelay is empty string",
			retentionConf: &mcov1beta2.RetentionConfig{DeleteDelay: ""},
			expectedDelay: mcoconfig.DeleteDelay,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mco := &mcov1beta2.MultiClusterObservability{
				Spec: mcov1beta2.MultiClusterObservabilitySpec{
					InstanceSize: mcoconfig.Default,
					StorageConfig: &mcov1beta2.StorageConfig{
						CompactStorageSize: "1Gi",
					},
					ObservabilityAddonSpec: &mcoshared.ObservabilityAddonSpec{
						EnableMetrics: true,
					},
				},
			}

			if tt.retentionConf != nil {
				mco.Spec.AdvancedConfig = &mcov1beta2.AdvancedConfig{
					RetentionConfig: tt.retentionConf,
				}
			}

			compactSpec := newCompactSpec(mco, "test-sc")

			if compactSpec.DeleteDelay != tt.expectedDelay {
				t.Errorf("DeleteDelay = %q, want %q", compactSpec.DeleteDelay, tt.expectedDelay)
			}
		})
	}
}
