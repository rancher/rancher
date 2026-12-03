package autoscaler

import (
	"context"
	"fmt"
	"strings"

	fleet "github.com/rancher/fleet/pkg/apis/fleet.cattle.io/v1alpha1"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	provv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	rke "github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/settings"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// Test cases for ensureFleetHelmOp method
// Test helper functions

func (s *autoscalerSuite) createTestCluster(name, namespace string) *capi.Cluster {
	return &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
	}
}

func (s *autoscalerSuite) createTestClusterWithControlPlane(name, namespace, apiGroup, kind, cpName string) *capi.Cluster {
	cluster := s.createTestCluster(name, namespace)
	cluster.Spec.ControlPlaneRef = capi.ContractVersionedObjectReference{
		APIGroup: apiGroup,
		Kind:     kind,
		Name:     cpName,
	}
	return cluster
}

func (s *autoscalerSuite) setupClientForControlPlane(apiVersion, kind, kubernetesVersion string, isRKE bool) {
	// Mock the controller-runtime client's Get method to return an unstructured object
	s.client.SetGetFunc(func(ctx context.Context, key any, obj any, opts ...any) error {
		// Handle PartialObjectMetadata requests for CRD discovery
		if pom, ok := obj.(*metav1.PartialObjectMetadata); ok {
			// Set up a minimal CRD metadata response
			pom.APIVersion = "apiextensions.k8s.io/v1"
			pom.Kind = "CustomResourceDefinition"
			pom.Name = kind + "s." + apiVersion[:strings.LastIndex(apiVersion, "/")]

			// Set the contract version label that CAPI needs to discover the version
			// Extract the version from the apiVersion (e.g., "rke.cattle.io/v1" -> "v1")
			version := apiVersion[strings.LastIndex(apiVersion, "/")+1:]
			pom.Labels = map[string]string{
				"cluster.x-k8s.io/v1beta2": version,
			}

			// Set the versions in the CRD
			pom.SetGroupVersionKind(schema.GroupVersionKind{
				Group:   "apiextensions.k8s.io",
				Version: "v1",
				Kind:    "CustomResourceDefinition",
			})
			return nil
		}

		// Handle Unstructured requests for the actual control plane object
		u, ok := obj.(*unstructured.Unstructured)
		if !ok {
			return fmt.Errorf("expected *unstructured.Unstructured or *metav1.PartialObjectMetadata, got %T", obj)
		}

		// Initialize the object map if it's nil
		if u.Object == nil {
			u.Object = make(map[string]interface{})
		}

		// Set the GVK on both the object and its TypeMeta
		u.SetAPIVersion(apiVersion)
		u.SetKind(kind)
		gvk := schema.FromAPIVersionAndKind(apiVersion, kind)
		u.GetObjectKind().SetGroupVersionKind(gvk)

		// Also set metadata
		u.Object["apiVersion"] = apiVersion
		u.Object["kind"] = kind
		u.Object["metadata"] = map[string]interface{}{
			"name":      "test-control-plane",
			"namespace": "default",
		}

		// Set the kubernetes version field based on control plane type
		if isRKE {
			u.Object["spec"] = map[string]interface{}{
				"kubernetesVersion": kubernetesVersion,
			}
		} else {
			u.Object["spec"] = map[string]interface{}{
				"version": kubernetesVersion,
			}
		}

		return nil
	})
}

func (s *autoscalerSuite) setupDynamicClientForRKEControlPlane(kubernetesVersion string) {
	rkeCP := &rke.RKEControlPlane{
		TypeMeta: metav1.TypeMeta{
			Kind:       "RKEControlPlane",
			APIVersion: "rke.cattle.io/v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-control-plane",
			Namespace: "default",
		},
		Spec: rke.RKEControlPlaneSpec{
			KubernetesVersion: kubernetesVersion,
		},
	}

	s.dynamicClient.SetGetFunc(func(gvk schema.GroupVersionKind, namespace string, name string) (runtime.Object, error) {
		if gvk.Group == "rke.cattle.io" && gvk.Kind == "RKEControlPlane" {
			return rkeCP, nil
		}
		return nil, fmt.Errorf("not found")
	})
}

func (s *autoscalerSuite) setupDynamicClientForCAPIControlPlane(kubernetesVersion string) {
	unstructuredCP := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"spec": map[string]interface{}{
				"version": kubernetesVersion,
			},
		},
	}

	s.dynamicClient.SetGetFunc(func(gvk schema.GroupVersionKind, namespace string, name string) (runtime.Object, error) {
		if gvk.Group == "controlplane.cluster.x-k8s.io" && gvk.Kind == "KubeadmControlPlane" {
			return unstructuredCP, nil
		}
		return nil, fmt.Errorf("not found")
	})
}

func (s *autoscalerSuite) expectHelmOpGet(namespace, name string, helmOp *fleet.HelmOp, err error) {
	s.helmOpCache.EXPECT().Get(namespace, name).Return(helmOp, err)
}

func (s *autoscalerSuite) expectHelmOpCreate() {
	s.helmOp.EXPECT().Create(gomock.Any()).Do(func(helmOp *fleet.HelmOp) {
		s.Equal("default", helmOp.Namespace)
		s.Equal("autoscaler-default-test-cluster", helmOp.Name)
	}).Return(&fleet.HelmOp{}, nil)
}

func (s *autoscalerSuite) expectHelmOpUpdate(expectedNamespace, expectedName string) {
	s.helmOp.EXPECT().Update(gomock.Any()).Do(func(helmOp *fleet.HelmOp) {
		s.Equal(expectedNamespace, helmOp.Namespace)
		s.Equal(expectedName, helmOp.Name)
	}).Return(&fleet.HelmOp{}, nil)
}

func (s *autoscalerSuite) expectHelmOpDelete(namespace, name string, err error) {
	s.helmOp.EXPECT().Delete(namespace, name, &metav1.DeleteOptions{}).Return(err)
}

// expectManageHelmOpSecrets sets up the mock expectations that manageHelmOpSecrets produces
// when the cluster has no per-cluster registry auth configured (the common test scenario).
func (s *autoscalerSuite) expectManageHelmOpSecrets(clusterName, clusterNamespace string) {
	provCluster := &provv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: clusterNamespace}}
	s.clusterCache.EXPECT().Get(clusterNamespace, clusterName).Return(provCluster, nil)

	notFound := errors.NewNotFound(schema.GroupResource{}, "")
	// cleanupClusterScopedSecrets
	s.secretClient.EXPECT().Delete(clusterNamespace, helmOpSecretName(clusterName), gomock.Any()).Return(notFound)
	s.secretClient.EXPECT().Delete(clusterNamespace, autoscalerClusterScopedImagePullSecretName(clusterName), gomock.Any()).Return(notFound)
	// ensureRootHelmOpSecrets — no global registry → attempt to delete both root secrets
	s.secretClient.EXPECT().Delete("fleet-default", autoscalerHelmSecretResourceName, gomock.Any()).Return(notFound)
	s.secretClient.EXPECT().Delete("fleet-default", autoscalerChartImagePullSecretName, gomock.Any()).Return(notFound)
}

func (s *autoscalerSuite) expectCleanupFleetProvisioningClusterNotFound(clusterNamespace, clusterName string) {
	s.clusterCache.EXPECT().Get(clusterNamespace, clusterName).Return(nil, errors.NewNotFound(schema.GroupResource{}, "cluster"))
}

// Test cases for ensureFleetHelmOp method

func (s *autoscalerSuite) TestEnsureFleetHelmOp_HappyPath_CreateNewHelmOp() {
	cluster := s.createTestCluster("test-cluster", "default")

	s.expectManageHelmOpSecrets("test-cluster", "default")
	s.expectHelmOpGet("default", "autoscaler-default-test-cluster", nil, errors.NewNotFound(schema.GroupResource{}, ""))
	s.expectHelmOpCreate()

	err := s.h.ensureFleetHelmOp(cluster, "v1", 3)
	s.NoError(err)
}

func (s *autoscalerSuite) TestEnsureFleetHelmOp_HappyPath_UpdateExistingHelmOp() {
	cluster := s.createTestCluster("test-cluster", "default")

	existingHelmOp := &fleet.HelmOp{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cluster-autoscaler-test-cluster",
			Namespace: "default",
		},
		Spec: fleet.HelmOpSpec{
			BundleSpec: fleet.BundleSpec{
				Targets: []fleet.BundleTarget{},
			},
		},
	}

	s.expectManageHelmOpSecrets("test-cluster", "default")
	s.expectHelmOpGet("default", "autoscaler-default-test-cluster", existingHelmOp, nil)
	s.expectHelmOpUpdate("default", "cluster-autoscaler-test-cluster")

	err := s.h.ensureFleetHelmOp(cluster, "v1", 3)
	s.NoError(err)
}

func (s *autoscalerSuite) TestEnsureFleetHelmOp_HappyPath_NoUpdateNeeded() {
	cluster := s.createTestCluster("test-cluster", "default")
	repository, err := s.h.getChartRepository(cluster)
	s.Require().NoError(err)

	existingHelmOp := &fleet.HelmOp{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "autoscaler-default-test-cluster",
			Namespace: "default",
		},
		Spec: fleet.HelmOpSpec{
			BundleSpec: fleet.BundleSpec{
				Targets: []fleet.BundleTarget{
					{
						ClusterName: "test-cluster",
					},
				},
				BundleDeploymentOptions: fleet.BundleDeploymentOptions{
					DefaultNamespace: "kube-system",
					Helm: &fleet.HelmOptions{
						Chart:       getChartName(repository),
						Version:     s.h.chartVersionsForCluster(cluster).chartVersion,
						Repo:        repository,
						ReleaseName: "cluster-autoscaler",
						Values: &fleet.GenericMap{
							Data: map[string]any{
								"replicaCount": 3,
								"image":        s.h.getChartImageSettings(cluster, ""),
								"autoDiscovery": map[string]any{
									"clusterName": cluster.Name,
									"namespace":   cluster.Namespace,
								},
								"cloudProvider":             "clusterapi",
								"clusterAPIMode":            "incluster-kubeconfig",
								"clusterAPICloudConfigPath": "/etc/kubernetes/mgmt-cluster/value",
								"extraVolumeSecrets": map[string]any{
									"local-cluster": map[string]any{
										"name":      "mgmt-kubeconfig",
										"mountPath": "/etc/kubernetes/mgmt-cluster",
									},
								},
								"extraArgs": map[string]any{
									"v": 2,
								},
								"extraEnv": map[string]any{
									"RANCHER_AUTOSCALER_KUBECONFIG_VERSION": "v1",
								},
							},
						},
					},
				},
			},
		},
	}

	s.expectManageHelmOpSecrets("test-cluster", "default")
	s.expectHelmOpGet("default", "autoscaler-default-test-cluster", existingHelmOp, nil)
	s.helmOp.EXPECT().Update(gomock.Any()).Times(0)

	err = s.h.ensureFleetHelmOp(cluster, "v1", 3)
	s.NoError(err)
}

// Test cases for resolveImageTagVersion method

func (s *autoscalerSuite) TestResolveImageTagVersion_HappyPath_KnownVersion() {
	cluster := s.createTestClusterWithControlPlane("test-cluster", "default", "rke.cattle.io", "RKEControlPlane", "test-control-plane")

	for _, tt := range []struct {
		version      string
		imageTag     string
		chartVersion string
	}{
		{"v1.37.0+k3s1", "1.37.0-2.1", "9.61.0"},
		{"v1.36.0+k3s1", "1.36.2-8.1", "9.59.0"},
		{"v1.35.0+k3s1", "1.35.3-16.1", "9.59.0"},
		{"v1.34.0+k3s1", "1.34.5-20.1", "9.53.0"},
		{"v1.33.0+k3s1", "1.33.4-20.1", "9.51.0"},
		{"v1.32.0+k3s1", "1.32.7-18.1", "9.50.1"},
	} {
		s.Run(tt.version, func() {
			s.setupClientForControlPlane("rke.cattle.io/v1", "RKEControlPlane", tt.version, true)
			result := s.h.chartVersionsForCluster(cluster)
			s.Equal(tt.imageTag, result.imageTag)
			s.Equal(tt.chartVersion, result.chartVersion)
		})
	}
}

func (s *autoscalerSuite) TestResolveImageTagVersion_EdgeCase_UnknownVersion() {
	cluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
		},
	}

	result := s.h.chartVersionsForCluster(cluster)
	s.Equal("1.35.3-16.1", result.imageTag)
	s.Equal("9.59.0", result.chartVersion)

	cluster = s.createTestClusterWithControlPlane("test-cluster", "default", "rke.cattle.io", "RKEControlPlane", "test-control-plane")
	s.setupClientForControlPlane("rke.cattle.io/v1", "RKEControlPlane", "v1.38.0+k3s1", true)
	result = s.h.chartVersionsForCluster(cluster)
	s.Equal("1.35.3-16.1", result.imageTag)
	s.Equal("9.59.0", result.chartVersion)
}

// Test cases for getChartImageSettings method

func (s *autoscalerSuite) TestGetChartImageSettings_HappyPath_NoOverride() {
	cluster := s.createTestCluster("test-cluster", "default")

	result := s.h.getChartImageSettings(cluster, "autoscaler-pull-secret")
	s.Equal(map[string]any{
		"pullSecrets": []string{"autoscaler-pull-secret"},
		"repository":  "rancher/appco-kubernetes-cluster-autoscaler",
		"registry":    "docker.io",
		"tag":         defaultChartVersionConfigs.imageTag,
	}, result)
}

func (s *autoscalerSuite) TestGetChartImageSettings_HappyPath_WithValidImage() {
	s.withSettings(map[settings.Setting]string{
		settings.ClusterAutoscalerImage: "registry.example.com/cluster-autoscaler:1.2.3",
	})

	cluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "provisioning.cattle.io/v1",
					Kind:       "Cluster",
					Name:       "test-cluster",
				},
			},
		},
	}

	result := s.h.getChartImageSettings(cluster, "")
	expected := map[string]any{
		"repository": "cluster-autoscaler",
		"registry":   "registry.example.com",
		"tag":        "1.2.3",
	}
	s.Equal(expected, result)
}

func (s *autoscalerSuite) TestGetChartImageSettings_DefaultImageUsesClusterRegistry() {
	cluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "provisioning.cattle.io/v1",
					Kind:       "Cluster",
					Name:       "test-cluster",
				},
			},
		},
	}
	provCluster := &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
		Spec: provv1.ClusterSpec{
			RKEConfig: &provv1.RKEConfig{
				ClusterConfiguration: rke.ClusterConfiguration{
					MachineGlobalConfig: rke.GenericMap{
						Data: map[string]interface{}{"system-default-registry": "cluster-registry.local"},
					},
				},
			},
		},
	}
	s.clusterCache.EXPECT().Get("default", "test-cluster").Return(provCluster, nil)

	result := s.h.getChartImageSettings(cluster, "")
	s.Equal(map[string]any{
		"repository": "rancher/appco-kubernetes-cluster-autoscaler",
		"registry":   "cluster-registry.local",
		"tag":        defaultChartVersionConfigs.imageTag,
	}, result)
}

func (s *autoscalerSuite) TestGetChartImageSettings_DefaultImageUsesClusterRegistryWithPath() {
	cluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "provisioning.cattle.io/v1",
					Kind:       "Cluster",
					Name:       "test-cluster",
				},
			},
		},
	}
	provCluster := &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
		Spec: provv1.ClusterSpec{
			RKEConfig: &provv1.RKEConfig{
				ClusterConfiguration: rke.ClusterConfiguration{
					MachineGlobalConfig: rke.GenericMap{
						Data: map[string]interface{}{"system-default-registry": "cluster-registry.local/subpath"},
					},
				},
			},
		},
	}
	s.clusterCache.EXPECT().Get("default", "test-cluster").Return(provCluster, nil)

	result := s.h.getChartImageSettings(cluster, "")
	s.Equal(map[string]any{
		"repository": "subpath/rancher/appco-kubernetes-cluster-autoscaler",
		"registry":   "cluster-registry.local",
		"tag":        defaultChartVersionConfigs.imageTag,
	}, result)
}

func (s *autoscalerSuite) TestGetChartImageSettings_DefaultImageFallsBackToGlobalRegistry() {
	cluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "provisioning.cattle.io/v1",
					Kind:       "Cluster",
					Name:       "test-cluster",
				},
			},
		},
	}
	provCluster := &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
		Spec:       provv1.ClusterSpec{RKEConfig: &provv1.RKEConfig{}},
	}
	s.clusterCache.EXPECT().Get("default", "test-cluster").Return(provCluster, nil)
	s.withSettings(map[settings.Setting]string{
		settings.SystemDefaultRegistry: "global-registry.local",
	})

	result := s.h.getChartImageSettings(cluster, "")
	s.Equal(map[string]any{
		"repository": "rancher/appco-kubernetes-cluster-autoscaler",
		"registry":   "global-registry.local",
		"tag":        defaultChartVersionConfigs.imageTag,
	}, result)
}

// Test cases for getKubernetesMinorVersion method

func (s *autoscalerSuite) TestGetKubernetesMinorVersion_HappyPath_RKEControlPlane() {
	cluster := s.createTestClusterWithControlPlane("test-cluster", "default", "rke.cattle.io", "RKEControlPlane", "test-control-plane")

	s.setupClientForControlPlane("rke.cattle.io/v1", "RKEControlPlane", "v1.34.0+k3s1", true)

	result := s.h.getKubernetesMinorVersion(cluster)
	s.Equal(34, result)
}

func (s *autoscalerSuite) TestGetKubernetesMinorVersion_HappyPath_CAPIControlPlane() {
	cluster := s.createTestClusterWithControlPlane("test-cluster", "default", "controlplane.cluster.x-k8s.io", "KubeadmControlPlane", "test-control-plane")

	s.setupClientForControlPlane("controlplane.cluster.x-k8s.io/v1beta1", "KubeadmControlPlane", "v1.33.0+k3s1", false)

	result := s.h.getKubernetesMinorVersion(cluster)
	s.Equal(33, result)
}

func (s *autoscalerSuite) TestGetKubernetesMinorVersion_EdgeCase_ErrorGettingControlPlane() {
	cluster := s.createTestClusterWithControlPlane("test-cluster", "default", "rke.cattle.io", "RKEControlPlane", "non-existent")

	s.client.SetGetFunc(func(ctx context.Context, key any, obj any, opts ...any) error {
		return fmt.Errorf("not found")
	})

	result := s.h.getKubernetesMinorVersion(cluster)
	s.Equal(0, result)
}

func (s *autoscalerSuite) TestGetKubernetesMinorVersion_EdgeCase_InvalidVersion() {
	cluster := s.createTestClusterWithControlPlane("test-cluster", "default", "rke.cattle.io", "RKEControlPlane", "test-control-plane")

	s.setupClientForControlPlane("rke.cattle.io/v1", "RKEControlPlane", "invalid-version", true)

	result := s.h.getKubernetesMinorVersion(cluster)
	s.Equal(0, result)
}

func (s *autoscalerSuite) TestGetKubernetesMinorVersion_EdgeCase_NilControlPlaneRef() {
	cluster := s.createTestCluster("test-cluster", "default")

	result := s.h.getKubernetesMinorVersion(cluster)
	s.Equal(0, result)
}

// Test cases for cleanupFleet method

func (s *autoscalerSuite) TestCleanupFleet_HappyPath_HelmOpExists() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)

	s.expectHelmOpGet(cluster.Namespace, helmOpName, &fleet.HelmOp{}, nil)
	s.expectHelmOpDelete(cluster.Namespace, helmOpName, nil)
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.NoError(err)
}

func (s *autoscalerSuite) TestCleanupFleet_HappyPath_HelmOpDoesNotExist() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)

	s.expectHelmOpGet(cluster.Namespace, helmOpName, nil, errors.NewNotFound(schema.GroupResource{}, ""))
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.NoError(err)
}

func (s *autoscalerSuite) TestCleanupFleet_EdgeCase_DeleteError() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)

	s.expectHelmOpGet(cluster.Namespace, helmOpName, &fleet.HelmOp{}, nil)
	s.expectHelmOpDelete(cluster.Namespace, helmOpName, fmt.Errorf("delete failed"))
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.Error(err)
	if err != nil {
		s.Contains(err.Error(), "failed to delete Helm operation")
	}
}

func (s *autoscalerSuite) TestCleanupFleet_EdgeCase_GetError() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)

	s.expectHelmOpGet(cluster.Namespace, helmOpName, nil, fmt.Errorf("get failed"))
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.Error(err)
	if err != nil {
		s.Contains(err.Error(), "failed to check existence of Helm operation")
	}
}

func (s *autoscalerSuite) TestCleanupFleet_HappyPath_SuccessfulHelmOpDeletion() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)

	s.expectHelmOpGet(cluster.Namespace, helmOpName, &fleet.HelmOp{}, nil)
	s.expectHelmOpDelete(cluster.Namespace, helmOpName, nil)
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.NoError(err, "Expected no error when successfully cleaning up HelmOp")
}

func (s *autoscalerSuite) TestCleanupFleet_HappyPath_NoHelmOpExists() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)

	s.expectHelmOpGet(cluster.Namespace, helmOpName, nil, errors.NewNotFound(schema.GroupResource{}, "helmop"))
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.NoError(err, "Expected no error when HelmOp doesn't exist")
}

func (s *autoscalerSuite) TestCleanupFleet_HappyPath_CleansClusterScopedSecrets() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)
	provCluster := &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cluster.Name,
			Namespace: cluster.Namespace,
		},
	}
	notFound := errors.NewNotFound(schema.GroupResource{}, "")

	// HelmOp does not exist, so only cluster-scoped secret cleanup should run.
	s.expectHelmOpGet(cluster.Namespace, helmOpName, nil, notFound)
	s.clusterCache.EXPECT().Get(cluster.Namespace, cluster.Name).Return(provCluster, nil)
	s.secretClient.EXPECT().Delete(cluster.Namespace, helmOpSecretName(cluster.Name), gomock.Any()).Return(notFound)
	s.secretClient.EXPECT().Delete(provCluster.Namespace, autoscalerClusterScopedImagePullSecretName(provCluster.Name), gomock.Any()).Return(notFound)

	err := s.h.cleanupFleet(cluster)
	s.NoError(err, "Expected no error when cluster-scoped cleanup secrets are absent")
}

func (s *autoscalerSuite) TestCleanupFleet_Error_FailedToDeleteHelmOp() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)
	deleteError := fmt.Errorf("failed to delete HelmOp: access denied")

	s.expectHelmOpGet(cluster.Namespace, helmOpName, &fleet.HelmOp{}, nil)
	s.expectHelmOpDelete(cluster.Namespace, helmOpName, deleteError)
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.Error(err, "Expected error when HelmOp deletion fails")
	if err != nil {
		s.Contains(err.Error(), "encountered 1 errors during fleet cleanup")
		s.Contains(err.Error(), "failed to delete Helm operation "+helmOpName+" in namespace "+cluster.Namespace)
		s.Contains(err.Error(), "access denied")
	}
}

func (s *autoscalerSuite) TestCleanupFleet_Error_FailedToCheckHelmOpExistence() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)
	checkError := fmt.Errorf("failed to check HelmOp existence: network timeout")

	s.expectHelmOpGet(cluster.Namespace, helmOpName, nil, checkError)
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.Error(err, "Expected error when HelmOp existence check fails")
	if err != nil {
		s.Contains(err.Error(), "encountered 1 errors during fleet cleanup", "Error should mention count of errors")
		s.Contains(err.Error(), "failed to check existence of Helm operation "+helmOpName+" in namespace "+cluster.Namespace, "Error should include HelmOp name and namespace")
		s.Contains(err.Error(), "network timeout", "Original error should be preserved")
	}
}

func (s *autoscalerSuite) TestCleanupFleet_Error_FailedToCheckProvisioningClusterExistence() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)
	checkError := fmt.Errorf("failed to check provisioning cluster existence: network timeout")

	s.expectHelmOpGet(cluster.Namespace, helmOpName, nil, errors.NewNotFound(schema.GroupResource{}, "helmop"))
	s.clusterCache.EXPECT().Get(cluster.Namespace, cluster.Name).Return(nil, checkError)

	err := s.h.cleanupFleet(cluster)
	s.Error(err, "Expected error when provisioning cluster existence check fails")
	if err != nil {
		s.Contains(err.Error(), "encountered 1 errors during fleet cleanup")
		s.Contains(err.Error(), "failed to check existence of Cluster "+cluster.Name+" in namespace "+cluster.Namespace)
		s.Contains(err.Error(), "network timeout")
	}
}

func (s *autoscalerSuite) TestCleanupFleet_Error_FailedToCleanupClusterScopedSecrets() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)
	provCluster := &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cluster.Name,
			Namespace: cluster.Namespace,
		},
	}
	cleanupError := fmt.Errorf("failed to delete cluster-scoped helm secret")

	s.expectHelmOpGet(cluster.Namespace, helmOpName, nil, errors.NewNotFound(schema.GroupResource{}, "helmop"))
	s.clusterCache.EXPECT().Get(cluster.Namespace, cluster.Name).Return(provCluster, nil)
	s.secretClient.EXPECT().Delete(cluster.Namespace, helmOpSecretName(cluster.Name), gomock.Any()).Return(cleanupError)

	err := s.h.cleanupFleet(cluster)
	s.Error(err, "Expected error when cluster-scoped secret cleanup fails")
	if err != nil {
		s.Contains(err.Error(), "encountered 1 errors during fleet cleanup")
		s.Contains(err.Error(), "failed to delete cluster-scoped helm secret")
	}
}

func (s *autoscalerSuite) TestCleanupFleet_Error_FailedToDeleteClusterScopedImagePullSecret() {
	cluster := s.createTestCluster("test-cluster", "default")
	helmOpName := helmOpName(cluster)
	provCluster := &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cluster.Name,
			Namespace: cluster.Namespace,
		},
	}
	notFound := errors.NewNotFound(schema.GroupResource{}, "")
	cleanupError := fmt.Errorf("failed to delete cluster-scoped image pull secret")

	s.expectHelmOpGet(cluster.Namespace, helmOpName, nil, notFound)
	s.clusterCache.EXPECT().Get(cluster.Namespace, cluster.Name).Return(provCluster, nil)
	s.secretClient.EXPECT().Delete(cluster.Namespace, helmOpSecretName(cluster.Name), gomock.Any()).Return(notFound)
	s.secretClient.EXPECT().Delete(provCluster.Namespace, autoscalerClusterScopedImagePullSecretName(provCluster.Name), gomock.Any()).Return(cleanupError)

	err := s.h.cleanupFleet(cluster)
	s.Error(err, "Expected error when cluster-scoped image pull secret cleanup fails")
	if err != nil {
		s.Contains(err.Error(), "encountered 1 errors during fleet cleanup")
		s.Contains(err.Error(), "failed to delete cluster-scoped image pull secret")
	}
}

func (s *autoscalerSuite) TestCleanupFleet_EdgeCase_ClusterWithEmptyName() {
	cluster := s.createTestCluster("", "default")
	helmOpName := helmOpName(cluster)

	s.expectHelmOpGet(cluster.Namespace, helmOpName, nil, errors.NewNotFound(schema.GroupResource{}, "helmop"))
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.NoError(err, "Expected no error when cluster has empty name")
}

func (s *autoscalerSuite) TestCleanupFleet_EdgeCase_ClusterWithEmptyNamespace() {
	cluster := s.createTestCluster("test-cluster", "")
	helmOpName := helmOpName(cluster)

	s.expectHelmOpGet(cluster.Namespace, helmOpName, nil, errors.NewNotFound(schema.GroupResource{}, "helmop"))
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.NoError(err, "Expected no error when cluster has empty namespace")
}

func (s *autoscalerSuite) TestManageHelmOpSecrets_GSDREqualsChartHost_ClusterHasOwnSDR() {
	const (
		chartHost      = "charts.example.com"
		chartRepo      = "https://charts.example.com/helm/charts"
		pullSecretName = "autoscaler-pull-secret"
		clusterName    = "test-cluster"
		clusterNS      = "fleet-default"
	)

	s.withSettings(map[settings.Setting]string{
		settings.ClusterAutoscalerChartRepository: chartRepo,
		settings.SystemDefaultRegistry:            chartHost,
		settings.SystemDefaultRegistryPullSecrets: pullSecretName,
	})

	provCluster := &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: clusterNS},
	}
	capiCluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: clusterNS},
	}
	s.clusterCache.EXPECT().Get(clusterNS, clusterName).Return(provCluster, nil)

	notFound := errors.NewNotFound(schema.GroupResource{}, "")

	s.secretClient.EXPECT().Delete(clusterNS, helmOpSecretName(clusterName), gomock.Any()).Return(notFound)
	s.secretClient.EXPECT().Delete(clusterNS, autoscalerClusterScopedImagePullSecretName(clusterName), gomock.Any()).Return(notFound)

	pullSecretData, err := dockerConfigSecretData(chartHost, "user", "pass")
	s.Require().NoError(err)
	globalPullSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: pullSecretName, Namespace: "cattle-system"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       pullSecretData,
	}
	s.secretCache.EXPECT().Get("cattle-system", pullSecretName).Return(globalPullSecret, nil)

	s.secretCache.EXPECT().Get("fleet-default", autoscalerHelmSecretResourceName).Return(nil, notFound)
	s.secretClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(sec *corev1.Secret) (*corev1.Secret, error) {
		return sec, nil
	})

	s.secretCache.EXPECT().Get("fleet-default", autoscalerChartImagePullSecretName).Return(nil, notFound)
	s.secretClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(sec *corev1.Secret) (*corev1.Secret, error) {
		return sec, nil
	})

	helmOpSec, imagePullSec, err := s.h.manageHelmOpSecrets(capiCluster)
	s.NoError(err)
	s.Equal(autoscalerHelmSecretResourceName, helmOpSec)
	s.Equal(autoscalerChartImagePullSecretName, imagePullSec,
		"root image pull secret must be propagated even when GSDR equals the autoscaler chart host, "+
			"because clusters with their own SDR do not get GSDR credentials in their containerd config")
}

func (s *autoscalerSuite) TestEnsureRootHelmOpSecrets_UsesProvidedChartHost() {
	const (
		chartRepository = "oci://charts.example.com/rancher/cluster-autoscaler"
		globalRegistry  = "registry.example.com"
		pullSecretName  = "autoscaler-pull-secret"
	)

	s.withSettings(map[settings.Setting]string{
		settings.ClusterAutoscalerChartRepository: chartRepository,
		settings.SystemDefaultRegistry:            globalRegistry,
		settings.SystemDefaultRegistryPullSecrets: pullSecretName,
	})

	pullSecretData, err := dockerConfigSecretData(globalRegistry, "user", "pass")
	s.Require().NoError(err)
	globalPullSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: pullSecretName, Namespace: "cattle-system"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       pullSecretData,
	}
	s.secretCache.EXPECT().Get("cattle-system", pullSecretName).Return(globalPullSecret, nil)

	notFound := errors.NewNotFound(schema.GroupResource{}, "")
	s.secretCache.EXPECT().Get("fleet-default", autoscalerHelmSecretResourceName).Return(nil, notFound)
	s.secretCache.EXPECT().Get("fleet-default", autoscalerChartImagePullSecretName).Return(nil, notFound)

	created := map[string]*corev1.Secret{}
	s.secretClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
		created[secret.Name] = secret
		return secret, nil
	}).Times(2)

	helmOpSec, imagePullSec, err := s.h.ensureRootHelmOpSecrets(globalRegistry)
	s.NoError(err)
	s.Equal(autoscalerHelmSecretResourceName, helmOpSec)
	s.Equal(autoscalerChartImagePullSecretName, imagePullSec)
	s.Contains(string(created[autoscalerChartImagePullSecretName].Data[corev1.DockerConfigJsonKey]), globalRegistry)
}

func (s *autoscalerSuite) TestSyncRootHelmOpSecret_UsesSystemDefaultRegistry() {
	const (
		globalRegistry = "registry.example.com"
		chartRepo      = "oci://charts.example.com/rancher/cluster-autoscaler"
		pullSecretName = "autoscaler-pull-secret"
	)

	s.withSettings(map[settings.Setting]string{
		settings.ClusterAutoscalerChartRepository: chartRepo,
		settings.SystemDefaultRegistry:            globalRegistry,
		settings.SystemDefaultRegistryPullSecrets: pullSecretName,
	})

	pullSecretData, err := dockerConfigSecretData(globalRegistry, "user", "pass")
	s.Require().NoError(err)
	globalPullSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: pullSecretName, Namespace: "cattle-system"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       pullSecretData,
	}
	s.secretCache.EXPECT().Get("cattle-system", pullSecretName).Return(globalPullSecret, nil)

	notFound := errors.NewNotFound(schema.GroupResource{}, "")
	s.secretCache.EXPECT().Get("fleet-default", autoscalerHelmSecretResourceName).Return(nil, notFound)
	s.secretCache.EXPECT().Get("fleet-default", autoscalerChartImagePullSecretName).Return(nil, notFound)

	created := map[string]*corev1.Secret{}
	s.secretClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
		created[secret.Name] = secret
		return secret, nil
	}).Times(2)

	setting := &v3.Setting{ObjectMeta: metav1.ObjectMeta{Name: settings.SystemDefaultRegistryPullSecrets.Name}}
	result, err := s.h.syncRootHelmOpSecret("", setting)
	s.NoError(err)
	s.Same(setting, result)
	s.Contains(string(created[autoscalerChartImagePullSecretName].Data[corev1.DockerConfigJsonKey]), globalRegistry)
}

func (s *autoscalerSuite) TestSyncRootHelmOpSecret_IgnoresUnrelatedSetting() {
	setting := &v3.Setting{ObjectMeta: metav1.ObjectMeta{Name: "unrelated-setting"}}

	result, err := s.h.syncRootHelmOpSecret("", setting)
	s.NoError(err)
	s.Same(setting, result)
}

func (s *autoscalerSuite) TestCleanupFleet_EdgeCase_ClusterWithSpecialCharacters() {
	cluster := s.createTestCluster("test-cluster-123", "test-namespace-456")
	helmOpName := helmOpName(cluster)

	s.expectHelmOpGet(cluster.Namespace, helmOpName, &fleet.HelmOp{}, nil)
	s.expectHelmOpDelete(cluster.Namespace, helmOpName, nil)
	s.expectCleanupFleetProvisioningClusterNotFound(cluster.Namespace, cluster.Name)

	err := s.h.cleanupFleet(cluster)
	s.NoError(err, "Expected no error when cluster has special characters in name and namespace")
}

func (s *autoscalerSuite) TestGetChartRepository_ExplicitSettingIsPreserved() {
	cluster := s.createTestCluster("test-cluster", "default")
	s.withSettings(map[settings.Setting]string{
		settings.ClusterAutoscalerChartRepository: "oci://registry.rancher.io/rancher/cluster-autoscaler",
	})
	repository, err := s.h.getChartRepository(cluster)
	s.NoError(err)
	s.Equal("oci://registry.rancher.io/rancher/cluster-autoscaler", repository)
	s.Empty(getChartName(repository))
}

func (s *autoscalerSuite) TestGetChartRepository_ExplicitHTTPSSettingIsPreserved() {
	cluster := s.createTestCluster("test-cluster", "default")
	s.withSettings(map[settings.Setting]string{
		settings.ClusterAutoscalerChartRepository: "https://charts.example.com",
	})
	repository, err := s.h.getChartRepository(cluster)
	s.NoError(err)
	s.Equal("https://charts.example.com", repository)
	s.Equal("cluster-autoscaler", getChartName(repository))
}

func (s *autoscalerSuite) TestGetChartRepository_ReturnsEmptyWithoutPrivateRegistry() {
	cluster := s.createTestCluster("test-cluster", "default")
	s.withSettings(map[settings.Setting]string{
		settings.ClusterAutoscalerChartRepository: "",
		settings.SystemDefaultRegistry:            "",
	})

	repository, err := s.h.getChartRepository(cluster)
	s.NoError(err)
	s.Empty(repository)
}

func (s *autoscalerSuite) TestGetChartRepository_ClusterRegistryTakesPrecedence() {
	cluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "provisioning.cattle.io/v1",
					Kind:       "Cluster",
					Name:       "test-cluster",
				},
			},
		},
	}

	provCluster := &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
		Spec: provv1.ClusterSpec{
			RKEConfig: &provv1.RKEConfig{
				ClusterConfiguration: rke.ClusterConfiguration{
					MachineGlobalConfig: rke.GenericMap{
						Data: map[string]interface{}{"system-default-registry": "cluster-registry.local"},
					},
				},
			},
		},
	}

	s.clusterCache.EXPECT().Get("default", "test-cluster").Return(provCluster, nil)
	s.withSettings(map[settings.Setting]string{
		settings.ClusterAutoscalerChartRepository: "",
		settings.SystemDefaultRegistry:            "global-registry.local",
	})
	repository, err := s.h.getChartRepository(cluster)
	s.NoError(err)
	s.Equal("oci://cluster-registry.local/rancher/charts/appco-kubernetes-cluster-autoscaler", repository)
}

func (s *autoscalerSuite) TestGetChartRepository_FallsBackToGlobalRegistry() {
	cluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "provisioning.cattle.io/v1",
					Kind:       "Cluster",
					Name:       "test-cluster",
				},
			},
		},
	}

	provCluster := &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
		Spec: provv1.ClusterSpec{
			RKEConfig: &provv1.RKEConfig{},
		},
	}

	s.clusterCache.EXPECT().Get("default", "test-cluster").Return(provCluster, nil)
	s.withSettings(map[settings.Setting]string{
		settings.ClusterAutoscalerChartRepository: "",
		settings.SystemDefaultRegistry:            "fallback-registry.local",
	})
	repository, err := s.h.getChartRepository(cluster)
	s.NoError(err)
	s.Equal("oci://fallback-registry.local/rancher/charts/appco-kubernetes-cluster-autoscaler", repository)
}
