package secret

import (
	"fmt"
	"reflect"
	"testing"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/cluster"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
)

var (
	errDefault  = fmt.Errorf("error")
	errNotFound = apierrors.NewNotFound(schema.GroupResource{}, "error")
)

func Test_namespaceHandler_getNamespacesFromSecret(t *testing.T) {
	tests := []struct {
		name                string
		secret              *corev1.Secret
		clusterName         string
		setupProjectCache   func(*fake.MockCacheInterface[*v3.Project])
		setupNamespaceCache func(*fake.MockNonNamespacedCacheInterface[*corev1.Namespace])
		want                []*corev1.Namespace
		wantErr             bool
	}{
		{
			name: "secret has no labels",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:   "test-secret",
					Labels: nil,
				},
			},
			want: nil,
		},
		{
			name: "secret has no project scoped secret label",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-secret",
					Labels: map[string]string{
						"fake-label": "fake-value",
					},
				},
			},
			want: nil,
		},
		{
			name: "project not in right cluster",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-secret",
					Labels: map[string]string{
						ProjectScopedSecretLabel: "p-abc",
					},
				},
			},
			clusterName: "c-abc",
			setupProjectCache: func(f *fake.MockCacheInterface[*v3.Project]) {
				f.EXPECT().Get("c-abc", "p-abc").Return(nil, errNotFound)
			},
			want: nil,
		},
		{
			name: "error getting project",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-secret",
					Labels: map[string]string{
						ProjectScopedSecretLabel: "p-abc",
					},
				},
			},
			clusterName: "c-abc",
			setupProjectCache: func(f *fake.MockCacheInterface[*v3.Project]) {
				f.EXPECT().Get("c-abc", "p-abc").Return(nil, errDefault)
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "secret not in project backing namespace",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-secret",
					Namespace: "wrong-namespace",
					Labels: map[string]string{
						ProjectScopedSecretLabel: "p-abc",
					},
				},
			},
			clusterName: "c-abc",
			setupProjectCache: func(f *fake.MockCacheInterface[*v3.Project]) {
				f.EXPECT().Get("c-abc", "p-abc").Return(&v3.Project{
					Status: v3.ProjectStatus{
						BackingNamespace: "c-xyz",
					},
				}, nil)
			},
			want: nil,
		},
		{
			name: "error listing namespaces",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-secret",
					Namespace: "c-xyz",
					Labels: map[string]string{
						ProjectScopedSecretLabel: "p-abc",
					},
				},
			},
			clusterName: "c-xyz",
			setupProjectCache: func(f *fake.MockCacheInterface[*v3.Project]) {
				f.EXPECT().Get("c-xyz", "p-abc").Return(&v3.Project{
					Status: v3.ProjectStatus{
						BackingNamespace: "c-xyz",
					},
				}, nil)
			},
			setupNamespaceCache: func(f *fake.MockNonNamespacedCacheInterface[*corev1.Namespace]) {
				f.EXPECT().List(gomock.Any()).Return(nil, errDefault)
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "return list of namespaces",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-secret",
					Namespace: "c-xyz",
					Labels: map[string]string{
						ProjectScopedSecretLabel: "p-abc",
					},
				},
			},
			clusterName: "c-xyz",
			setupProjectCache: func(f *fake.MockCacheInterface[*v3.Project]) {
				f.EXPECT().Get("c-xyz", "p-abc").Return(&v3.Project{
					Status: v3.ProjectStatus{
						BackingNamespace: "c-xyz",
					},
				}, nil)
			},
			setupNamespaceCache: func(f *fake.MockNonNamespacedCacheInterface[*corev1.Namespace]) {
				f.EXPECT().List(gomock.Any()).Return([]*corev1.Namespace{{ObjectMeta: metav1.ObjectMeta{Name: "namespace"}}}, nil)
			},
			want: []*corev1.Namespace{
				{ObjectMeta: metav1.ObjectMeta{Name: "namespace"}},
			},
		},
	}
	ctrl := gomock.NewController(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			projectCache := fake.NewMockCacheInterface[*v3.Project](ctrl)
			if tt.setupProjectCache != nil {
				tt.setupProjectCache(projectCache)
			}
			namespaceCache := fake.NewMockNonNamespacedCacheInterface[*corev1.Namespace](ctrl)
			if tt.setupNamespaceCache != nil {
				tt.setupNamespaceCache(namespaceCache)
			}
			n := &namespaceHandler{
				clusterNamespaceCache: namespaceCache,
				projectCache:          projectCache,
				clusterName:           tt.clusterName,
			}
			got, err := n.getNamespacesFromSecret(tt.secret)
			if (err != nil) != tt.wantErr {
				t.Errorf("namespaceHandler.getNamespacesFromSecret() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("namespaceHandler.getNamespacesFromSecret() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_namespaceHandler_getProjectScopedSecretsFromNamespace(t *testing.T) {
	tests := []struct {
		name                 string
		project              *v3.Project
		setupManagementCache func(*fake.MockCacheInterface[*corev1.Secret])
		wantSecrets          []*corev1.Secret
		wantErr              bool
	}{
		{
			name: "successfully retrieve project scoped secrets",
			project: &v3.Project{
				ObjectMeta: metav1.ObjectMeta{Name: "p-test"},
				Status:     v3.ProjectStatus{BackingNamespace: "c-abc123-p-test"},
			},
			setupManagementCache: func(f *fake.MockCacheInterface[*corev1.Secret]) {
				expectedSelector, _ := labels.NewRequirement(ProjectScopedSecretLabel, selection.Equals, []string{"p-test"})
				f.EXPECT().List("c-abc123-p-test", labels.NewSelector().Add(*expectedSelector)).Return([]*corev1.Secret{
					{ObjectMeta: metav1.ObjectMeta{Name: "secret1", Namespace: "c-abc123-p-test"}},
					{ObjectMeta: metav1.ObjectMeta{Name: "secret2", Namespace: "c-abc123-p-test"}},
				}, nil)
			},
			wantSecrets: []*corev1.Secret{
				{ObjectMeta: metav1.ObjectMeta{Name: "secret1", Namespace: "c-abc123-p-test"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "secret2", Namespace: "c-abc123-p-test"}},
			},
			wantErr: false,
		},
		{
			name: "no secrets found",
			project: &v3.Project{
				ObjectMeta: metav1.ObjectMeta{Name: "p-test"},
				Status:     v3.ProjectStatus{BackingNamespace: "c-abc123-p-test"},
			},
			setupManagementCache: func(f *fake.MockCacheInterface[*corev1.Secret]) {
				expectedSelector, _ := labels.NewRequirement(ProjectScopedSecretLabel, selection.Equals, []string{"p-test"})
				f.EXPECT().List("c-abc123-p-test", labels.NewSelector().Add(*expectedSelector)).Return([]*corev1.Secret{}, nil)
			},
			wantSecrets: []*corev1.Secret{},
			wantErr:     false,
		},
		{
			name: "error listing secrets from cache",
			project: &v3.Project{
				ObjectMeta: metav1.ObjectMeta{Name: "p-test"},
				Status:     v3.ProjectStatus{BackingNamespace: "c-abc123-p-test"},
			},
			setupManagementCache: func(f *fake.MockCacheInterface[*corev1.Secret]) {
				expectedSelector, _ := labels.NewRequirement(ProjectScopedSecretLabel, selection.Equals, []string{"p-test"})
				f.EXPECT().List("c-abc123-p-test", labels.NewSelector().Add(*expectedSelector)).Return(nil, errDefault)
			},
			wantSecrets: nil,
			wantErr:     true,
		},
	}
	ctrl := gomock.NewController(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			managementSecretCacheMock := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			if tt.setupManagementCache != nil {
				tt.setupManagementCache(managementSecretCacheMock)
			}

			n := &namespaceHandler{
				managementSecretCache: managementSecretCacheMock,
			}

			gotSecrets, err := n.getProjectScopedSecretsFromNamespace(tt.project)

			if (err != nil) != tt.wantErr {
				t.Errorf("namespaceHandler.getProjectScopedSecretsFromNamespace() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(gotSecrets, tt.wantSecrets) {
				t.Errorf("namespaceHandler.getProjectScopedSecretsFromNamespace() gotSecrets = %v, want %v", gotSecrets, tt.wantSecrets)
			}
		})
	}
}

const (
	projectName = "p-testproject"
	clusterName = "c-testcluster"
	backingNS   = "test-backing-ns"
)

var (
	secretToMigrate = &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "s1",
			Namespace: backingNS,
			Labels:    map[string]string{normanCreatorLabel: "norman", "otherLabel": "val"},
			Annotations: map[string]string{
				oldPSSAnnotation + clusterName: "true",
				"otherAnno":                    "val",
			},
			Finalizers: []string{oldPSSFinalizer + clusterName, "otherFinalizer"},
		},
	}
	migratedSecret = &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "s1",
			Namespace: backingNS,
			Labels: map[string]string{
				"otherLabel":                    "val",
				ProjectScopedSecretLabel:        projectName,
				ProjectScopedSecretClusterLabel: clusterName,
			},
			Annotations: map[string]string{
				"otherAnno": "val",
			},
			Finalizers: []string{"otherFinalizer"},
		},
	}

	testProject = &v3.Project{
		ObjectMeta: metav1.ObjectMeta{Name: projectName},
		Spec:       v3.ProjectSpec{ClusterName: clusterName},
		Status:     v3.ProjectStatus{BackingNamespace: backingNS},
	}
)

func Test_namespaceHandler_migrateExistingProjectScopedSecrets(t *testing.T) {
	ctrl := gomock.NewController(t)

	validSelectorReq, _ := labels.NewRequirement(normanCreatorLabel, selection.Equals, []string{"norman"})
	validSelector := labels.NewSelector().Add(*validSelectorReq)

	tests := []struct {
		name                  string
		project               *v3.Project
		setupManagementCache  func(m *fake.MockCacheInterface[*corev1.Secret])
		setupManagementClient func(m *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList], t *testing.T, project *v3.Project)
		wantErr               bool
	}{
		{
			name:    "no secrets found with norman label",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{}, nil)
			},
			wantErr: false,
		},
		{
			name:    "error listing secrets from cache",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return(nil, errDefault)
			},
			wantErr: true,
		},
		{
			name:    "one migrated secret",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{secretToMigrate}, nil)
			},
			setupManagementClient: func(m *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList], t *testing.T, project *v3.Project) {
				m.EXPECT().Update(migratedSecret).Return(nil, nil)
			},
			wantErr: false,
		},
		{
			name:    "multiple migrated secrets",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{secretToMigrate.DeepCopy(), secretToMigrate.DeepCopy()}, nil)
			},
			setupManagementClient: func(m *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList], t *testing.T, project *v3.Project) {
				m.EXPECT().Update(migratedSecret).Return(nil, nil).Times(2)
			},
			wantErr: false,
		},
		{
			name:    "secret update fails",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{secretToMigrate}, nil)
			},
			setupManagementClient: func(m *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList], t *testing.T, project *v3.Project) {
				m.EXPECT().Update(migratedSecret).Return(nil, errDefault)
			},
			wantErr: true,
		},
		{
			name:    "multiple migrated secrets, failures not blocking",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{secretToMigrate.DeepCopy(), secretToMigrate.DeepCopy()}, nil)
			},
			setupManagementClient: func(m *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList], t *testing.T, project *v3.Project) {
				m.EXPECT().Update(migratedSecret).Return(nil, errDefault).Times(2)
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			managementSecretCacheMock := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			managementSecretClientMock := fake.NewMockClientInterface[*corev1.Secret, *corev1.SecretList](ctrl)

			if tt.setupManagementCache != nil {
				tt.setupManagementCache(managementSecretCacheMock)
			}
			if tt.setupManagementClient != nil {
				tt.setupManagementClient(managementSecretClientMock, t, tt.project)
			}

			n := &namespaceHandler{
				managementSecretCache:  managementSecretCacheMock,
				managementSecretClient: managementSecretClientMock,
			}

			err := n.migrateExistingNormanProjectScopedSecrets(tt.project)

			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func Test_namespaceHandler_ensureProjectScopeSecretClusterLabel(t *testing.T) {
	ctrl := gomock.NewController(t)

	validSelectorReq, _ := labels.NewRequirement(ProjectScopedSecretLabel, selection.Exists, nil)
	validSelector := labels.NewSelector().Add(*validSelectorReq)

	secretWithoutClusterLabel := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "s1",
			Namespace: backingNS,
			Labels: map[string]string{
				ProjectScopedSecretLabel: projectName,
			},
		},
	}

	secretWithClusterLabel := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "s1",
			Namespace: backingNS,
			Labels: map[string]string{
				ProjectScopedSecretLabel:        projectName,
				ProjectScopedSecretClusterLabel: clusterName,
			},
		},
	}

	tests := []struct {
		name                  string
		project               *v3.Project
		setupManagementCache  func(m *fake.MockCacheInterface[*corev1.Secret])
		setupManagementClient func(m *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList])
		wantErr               bool
	}{
		{
			name:    "no secrets found with project scoped secret label",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{}, nil)
			},
			wantErr: false,
		},
		{
			name:    "error listing secrets from cache",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return(nil, errDefault)
			},
			wantErr: true,
		},
		{
			name:    "secret already has cluster label",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{secretWithClusterLabel}, nil)
			},
			wantErr: false,
		},
		{
			name:    "secret missing cluster label, add it",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{secretWithoutClusterLabel}, nil)
			},
			setupManagementClient: func(m *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				m.EXPECT().Update(secretWithClusterLabel).Return(nil, nil)
			},
			wantErr: false,
		},
		{
			name:    "multiple secrets, some needing cluster label",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{
					secretWithoutClusterLabel,
					secretWithClusterLabel,
					secretWithoutClusterLabel,
				}, nil)
			},
			setupManagementClient: func(m *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				m.EXPECT().Update(secretWithClusterLabel).Return(nil, nil).Times(2)
			},
			wantErr: false,
		},
		{
			name:    "error updating secret",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{secretWithoutClusterLabel}, nil)
			},
			setupManagementClient: func(m *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				m.EXPECT().Update(secretWithClusterLabel).Return(nil, errDefault)
			},
			wantErr: true,
		},
		{
			name:    "multiple secrets with update failures",
			project: testProject,
			setupManagementCache: func(m *fake.MockCacheInterface[*corev1.Secret]) {
				m.EXPECT().List(backingNS, validSelector).Return([]*corev1.Secret{
					secretWithoutClusterLabel,
					secretWithoutClusterLabel,
				}, nil)
			},
			setupManagementClient: func(m *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				m.EXPECT().Update(secretWithClusterLabel).Return(nil, errDefault).Times(2)
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			managementSecretCacheMock := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			managementSecretClientMock := fake.NewMockClientInterface[*corev1.Secret, *corev1.SecretList](ctrl)

			if tt.setupManagementCache != nil {
				tt.setupManagementCache(managementSecretCacheMock)
			}
			if tt.setupManagementClient != nil {
				tt.setupManagementClient(managementSecretClientMock)
			}

			n := &namespaceHandler{
				managementSecretCache:  managementSecretCacheMock,
				managementSecretClient: managementSecretClientMock,
			}

			err := n.ensureProjectScopeSecretClusterLabel(tt.project)

			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func Test_namespaceHandler_getProjectFromNamespace(t *testing.T) {
	tests := []struct {
		name              string
		namespace         *corev1.Namespace
		setupProjectCache func(*fake.MockCacheInterface[*v3.Project])
		want              *v3.Project
		wantErr           bool
	}{
		{
			name: "namespace is not part of a project",
			namespace: &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						"fake-label": "fake-value",
					},
				},
			},
			want: nil,
		},
		{
			name: "projectID is malformed",
			namespace: &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						projectIDLabel: "c-abc123-p-abc123",
					},
				},
			},
			want: nil,
		},
		{
			name: "error getting project",
			namespace: &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						projectIDLabel: "c-abc123:p-abc123",
					},
				},
			},
			setupProjectCache: func(f *fake.MockCacheInterface[*v3.Project]) {
				f.EXPECT().Get("c-abc123", "p-abc123").Return(nil, errDefault)
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "project not found",
			namespace: &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						projectIDLabel: "c-abc123:p-abc123",
					},
				},
			},
			setupProjectCache: func(f *fake.MockCacheInterface[*v3.Project]) {
				f.EXPECT().Get("c-abc123", "p-abc123").Return(nil, errNotFound)
			},
			want: nil,
		},
		{
			name: "get a project",
			namespace: &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						projectIDLabel: "c-abc123:p-abc123",
					},
				},
			},
			setupProjectCache: func(f *fake.MockCacheInterface[*v3.Project]) {
				f.EXPECT().Get("c-abc123", "p-abc123").Return(&v3.Project{
					Status: v3.ProjectStatus{
						BackingNamespace: "c-abc123-p-abc123",
					},
				}, nil)
			},
			want: &v3.Project{
				Status: v3.ProjectStatus{
					BackingNamespace: "c-abc123-p-abc123",
				},
			},
		},
	}
	ctrl := gomock.NewController(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			projectCache := fake.NewMockCacheInterface[*v3.Project](ctrl)
			if tt.setupProjectCache != nil {
				tt.setupProjectCache(projectCache)
			}
			n := &namespaceHandler{
				clusterName:  "c-abc123",
				projectCache: projectCache,
			}
			got, err := n.getProjectFromNamespace(tt.namespace)
			if (err != nil) != tt.wantErr {
				t.Errorf("namespaceHandler.getProjectScopedSecretsFromNamespace() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("namespaceHandler.getProjectScopedSecretsFromNamespace() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_namespaceHandler_removeUndesiredProjectScopedSecrets(t *testing.T) {
	type args struct {
		namespace      *corev1.Namespace
		desiredSecrets sets.Set[types.NamespacedName]
	}
	tests := []struct {
		name              string
		args              args
		setupSecretClient func(*fake.MockClientInterface[*corev1.Secret, *corev1.SecretList])
		wantErr           bool
	}{
		{
			name: "error listing pss secrets",
			args: args{
				namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{
					{Name: "secret1", Namespace: "ns1"}: {},
					{Name: "secret2", Namespace: "ns1"}: {},
				},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{},
				}, errDefault)
			},
			wantErr: true,
		},
		{
			name: "error listing global pull secrets",
			args: args{
				namespace:      &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{},
				}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(nil, errDefault)
			},
			wantErr: true,
		},
		{
			name: "desired pss secrets match existing, no deletion",
			args: args{
				namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{
					{Name: "secret1", Namespace: "ns1"}: {},
					{Name: "secret2", Namespace: "ns1"}: {},
				},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "secret1",
								Namespace:   "ns1",
								Annotations: map[string]string{pssCopyAnnotation: "true"},
							},
						},
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "secret2",
								Namespace:   "ns1",
								Annotations: map[string]string{pssCopyAnnotation: "true"},
							},
						},
					},
				}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)
			},
		},
		{
			name: "no downstream secrets",
			args: args{
				namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{
					{Name: "secret1", Namespace: "ns1"}: {},
					{Name: "secret2", Namespace: "ns1"}: {},
				},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{},
				}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)
			},
		},
		{
			name: "remove undesired pss copy",
			args: args{
				namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{
					{Name: "secret1", Namespace: "ns1"}: {},
				},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "secret1",
								Namespace:   "ns1",
								Annotations: map[string]string{pssCopyAnnotation: "true"},
							},
						},
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "secret2",
								Namespace:   "ns1",
								Annotations: map[string]string{pssCopyAnnotation: "true"},
							},
						},
					},
				}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)
				f.EXPECT().Delete("ns1", "secret2", &metav1.DeleteOptions{}).Return(nil)
			},
		},
		{
			name: "remove multiple pss copies",
			args: args{
				namespace:      &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "secret1",
								Namespace:   "ns1",
								Annotations: map[string]string{pssCopyAnnotation: "true"},
							},
						},
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "secret2",
								Namespace:   "ns1",
								Annotations: map[string]string{pssCopyAnnotation: "true"},
							},
						},
					},
				}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)
				f.EXPECT().Delete("ns1", "secret1", &metav1.DeleteOptions{}).Return(nil)
				f.EXPECT().Delete("ns1", "secret2", &metav1.DeleteOptions{}).Return(nil)
			},
		},
		{
			name: "error deleting pss copy",
			args: args{
				namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{
					{Name: "secret1", Namespace: "ns1"}: {},
				},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "secret1",
								Namespace:   "ns1",
								Annotations: map[string]string{pssCopyAnnotation: "true"},
							},
						},
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "secret2",
								Namespace:   "ns1",
								Annotations: map[string]string{pssCopyAnnotation: "true"},
							},
						},
					},
				}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)
				f.EXPECT().Delete("ns1", "secret2", &metav1.DeleteOptions{}).Return(errDefault)
			},
			wantErr: true,
		},
		{
			name: "pss secret without copy annotation is not tracked for deletion",
			args: args{
				namespace:      &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:      "no-annotation-secret",
								Namespace: "ns1",
								// no pssCopyAnnotation — not a managed copy
							},
						},
					},
				}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)
				// Delete should NOT be called for the secret without the copy annotation.
			},
		},
		{
			name: "remove both undesired pss and global pull secret copies",
			args: args{
				namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{
					{Name: "secret1", Namespace: "ns1"}:     {},
					{Name: "pullsecret1", Namespace: "ns1"}: {},
				},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "secret1",
								Namespace:   "ns1",
								Annotations: map[string]string{pssCopyAnnotation: "true"},
							},
						},
						{
							ObjectMeta: metav1.ObjectMeta{
								Name:        "secret2",
								Namespace:   "ns1",
								Annotations: map[string]string{pssCopyAnnotation: "true"},
							},
						},
					},
				}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "pullsecret1",
							Namespace: "ns1",
							Labels:    map[string]string{cluster.CopiedPullSecretLabel: "true"},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "pullsecret2",
							Namespace: "ns1",
							Labels:    map[string]string{cluster.CopiedPullSecretLabel: "true"},
						},
					},
				}}, nil)
				f.EXPECT().Delete("ns1", "secret2", &metav1.DeleteOptions{}).Return(nil)
				f.EXPECT().Delete("ns1", "pullsecret2", &metav1.DeleteOptions{}).Return(nil)
			},
		},
		{
			name: "global pull secret not in desired set is deleted",
			args: args{
				namespace:      &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{
						{
							ObjectMeta: metav1.ObjectMeta{Name: "global-pull-secret", Namespace: "ns1"},
						},
					},
				}, nil)
				f.EXPECT().Delete("ns1", "global-pull-secret", &metav1.DeleteOptions{}).Return(nil)
			},
		},
		{
			name: "multiple global pull secrets not in desired set are deleted",
			args: args{
				namespace:      &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "secret1",
							Namespace: "ns1",
							Labels:    map[string]string{cluster.CopiedPullSecretLabel: "true"},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "secret2",
							Namespace: "ns1",
							Labels:    map[string]string{cluster.CopiedPullSecretLabel: "true"},
						},
					},
				}}, nil)
				f.EXPECT().Delete("ns1", "secret1", &metav1.DeleteOptions{}).Return(nil)
				f.EXPECT().Delete("ns1", "secret2", &metav1.DeleteOptions{}).Return(nil)
			},
		},
		{
			name: "global pull secret in desired set is not deleted",
			args: args{
				namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{
					{Name: "global-pull-secret", Namespace: "ns1"}: {},
				},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{
						{
							ObjectMeta: metav1.ObjectMeta{Name: "global-pull-secret", Namespace: "ns1"},
						},
					},
				}, nil)
				// Delete should NOT be called — global-pull-secret is desired.
			},
		},
		{
			name: "mix of pss and global pull secrets, only undesired deleted",
			args: args{
				namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns1"}},
				desiredSecrets: sets.Set[types.NamespacedName]{
					{Name: "pss1", Namespace: "ns1"}:               {},
					{Name: "global-pull-secret", Namespace: "ns1"}: {},
				},
			},
			setupSecretClient: func(f *fake.MockClientInterface[*corev1.Secret, *corev1.SecretList]) {
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{
						{ObjectMeta: metav1.ObjectMeta{Name: "pss1", Namespace: "ns1", Annotations: map[string]string{pssCopyAnnotation: "true"}}},
						{ObjectMeta: metav1.ObjectMeta{Name: "pss2", Namespace: "ns1", Annotations: map[string]string{pssCopyAnnotation: "true"}}},
					},
				}, nil)
				f.EXPECT().List("ns1", metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{
					Items: []corev1.Secret{
						{ObjectMeta: metav1.ObjectMeta{Name: "global-pull-secret", Namespace: "ns1"}},
						{ObjectMeta: metav1.ObjectMeta{Name: "global-pull-secret-3", Namespace: "ns1"}},
					},
				}, nil)
				f.EXPECT().Delete("ns1", "pss2", &metav1.DeleteOptions{}).Return(nil)
				f.EXPECT().Delete("ns1", "global-pull-secret-3", &metav1.DeleteOptions{}).Return(nil)
			},
		},
	}

	ctrl := gomock.NewController(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secretClient := fake.NewMockClientInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			if tt.setupSecretClient != nil {
				tt.setupSecretClient(secretClient)
			}
			n := &namespaceHandler{
				secretClient: secretClient,
			}
			if err := n.removeUndesiredProjectScopedSecrets(tt.args.namespace, tt.args.desiredSecrets); (err != nil) != tt.wantErr {
				t.Errorf("namespaceHandler.removeUndesiredProjectScopedSecrets() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func Test_areSecretsSame(t *testing.T) {
	baseData := map[string][]byte{"key": []byte("value")}

	tests := []struct {
		name string
		s1   *corev1.Secret
		s2   *corev1.Secret
		want bool
	}{
		{
			name: "identical secrets",
			s1: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{pssCopyAnnotation: "true"},
				},
				Data: baseData,
			},
			s2: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{pssCopyAnnotation: "true"},
				},
				Data: baseData,
			},
			want: true,
		},
		{
			name: "different data",
			s1: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{pssCopyAnnotation: "true"},
				},
				Data: map[string][]byte{"key": []byte("value1")},
			},
			s2: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{pssCopyAnnotation: "true"},
				},
				Data: map[string][]byte{"key": []byte("value2")},
			},
			want: false,
		},
		{
			name: "different pssCopyAnnotation",
			s1: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{pssCopyAnnotation: "true"},
				},
				Data: baseData,
			},
			s2: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{pssCopyAnnotation: "false"},
				},
				Data: baseData,
			},
			want: false,
		},
		{
			name: "nil data on both",
			s1:   &corev1.Secret{},
			s2:   &corev1.Secret{},
			want: true,
		},
		{
			name: "nil annotations are handled safely",
			s1:   &corev1.Secret{Data: baseData},
			s2:   &corev1.Secret{Data: baseData},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := areSecretsSame(tt.s1, tt.s2)
			assert.Equal(t, tt.want, got)
		})
	}
}

func Test_namespaceHandler_OnChange_existingUserSecretNotOverwritten(t *testing.T) {
	const (
		testClusterName = "c-test"
		testProjectName = "p-test"
		testBackingNS   = "c-test-p-test"
		testNamespace   = "my-namespace"
	)

	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:        testNamespace,
			Annotations: map[string]string{projectIDLabel: testClusterName + ":" + testProjectName},
		},
	}
	project := &v3.Project{
		ObjectMeta: metav1.ObjectMeta{Name: testProjectName},
		Spec:       v3.ProjectSpec{ClusterName: testClusterName},
		Status:     v3.ProjectStatus{BackingNamespace: testBackingNS},
	}
	sourceSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "foo",
			Namespace: testBackingNS,
			Labels:    map[string]string{ProjectScopedSecretLabel: testProjectName},
		},
		Data: map[string][]byte{"key": []byte("project-scoped-value")},
	}
	existingUserSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "foo",
			Namespace: testNamespace,
			Labels:    map[string]string{"user-label": "user-value"},
		},
		Data: map[string][]byte{"key": []byte("user-value")},
	}

	ctrl := gomock.NewController(t)
	projectCache := fake.NewMockCacheInterface[*v3.Project](ctrl)
	projectCache.EXPECT().Get(testClusterName, testProjectName).Return(project, nil)

	managementSecretCache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
	gomock.InOrder(
		managementSecretCache.EXPECT().List(testBackingNS, gomock.Any()).Return([]*corev1.Secret{}, nil),
		managementSecretCache.EXPECT().List(testBackingNS, gomock.Any()).Return([]*corev1.Secret{}, nil),
		managementSecretCache.EXPECT().List(testBackingNS, gomock.Any()).Return([]*corev1.Secret{sourceSecret}, nil),
	)

	secretClient := fake.NewMockClientInterface[*corev1.Secret, *corev1.SecretList](ctrl)
	secretClient.EXPECT().Get(testNamespace, "foo", gomock.Any()).Return(existingUserSecret, nil)
	var updatedSecret *corev1.Secret
	secretClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(s *corev1.Secret) (*corev1.Secret, error) {
		updatedSecret = s.DeepCopy()
		return s, nil
	}).AnyTimes()
	secretClient.EXPECT().List(testNamespace, metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)
	secretClient.EXPECT().List(testNamespace, metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)

	n := &namespaceHandler{
		clusterName:           testClusterName,
		projectCache:          projectCache,
		managementSecretCache: managementSecretCache,
		secretClient:          secretClient,
	}

	_, err := n.OnChange("", namespace)
	assert.NoError(t, err)
	assert.Nil(t, updatedSecret, "an existing user-created secret with the same name must not be overwritten by a project-scoped secret copy")
	assert.Equal(t, map[string][]byte{"key": []byte("user-value")}, existingUserSecret.Data)
	assert.Empty(t, existingUserSecret.Annotations[pssCopyAnnotation])
}

func Test_namespaceHandler_OnChange_existingManagedCopyUpdated(t *testing.T) {
	const (
		testClusterName = "c-test"
		testProjectName = "p-test"
		testBackingNS   = "c-test-p-test"
		testNamespace   = "my-namespace"
	)

	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:        testNamespace,
			Annotations: map[string]string{projectIDLabel: testClusterName + ":" + testProjectName},
		},
	}
	project := &v3.Project{
		ObjectMeta: metav1.ObjectMeta{Name: testProjectName},
		Spec:       v3.ProjectSpec{ClusterName: testClusterName},
		Status:     v3.ProjectStatus{BackingNamespace: testBackingNS},
	}
	sourceSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "foo",
			Namespace: testBackingNS,
			Labels:    map[string]string{ProjectScopedSecretLabel: testProjectName},
		},
		Data: map[string][]byte{"key": []byte("new-project-scoped-value")},
	}
	existingCopy := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "foo",
			Namespace:   testNamespace,
			Labels:      map[string]string{ProjectScopedSecretLabel: testProjectName},
			Annotations: map[string]string{pssCopyAnnotation: "true"},
		},
		Data: map[string][]byte{"key": []byte("old-value")},
	}

	ctrl := gomock.NewController(t)
	projectCache := fake.NewMockCacheInterface[*v3.Project](ctrl)
	projectCache.EXPECT().Get(testClusterName, testProjectName).Return(project, nil)

	managementSecretCache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
	gomock.InOrder(
		managementSecretCache.EXPECT().List(testBackingNS, gomock.Any()).Return([]*corev1.Secret{}, nil),
		managementSecretCache.EXPECT().List(testBackingNS, gomock.Any()).Return([]*corev1.Secret{}, nil),
		managementSecretCache.EXPECT().List(testBackingNS, gomock.Any()).Return([]*corev1.Secret{sourceSecret}, nil),
	)

	secretClient := fake.NewMockClientInterface[*corev1.Secret, *corev1.SecretList](ctrl)
	secretClient.EXPECT().Get(testNamespace, "foo", gomock.Any()).Return(existingCopy, nil)
	var updatedSecret *corev1.Secret
	secretClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(s *corev1.Secret) (*corev1.Secret, error) {
		updatedSecret = s.DeepCopy()
		return s, nil
	}).Times(1)
	secretClient.EXPECT().List(testNamespace, metav1.ListOptions{LabelSelector: ProjectScopedSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{*existingCopy}}, nil)
	secretClient.EXPECT().List(testNamespace, metav1.ListOptions{LabelSelector: cluster.CopiedPullSecretLabel}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)

	n := &namespaceHandler{
		clusterName:           testClusterName,
		projectCache:          projectCache,
		managementSecretCache: managementSecretCache,
		secretClient:          secretClient,
	}

	_, err := n.OnChange("", namespace)
	assert.NoError(t, err)
	assert.NotNil(t, updatedSecret)
	assert.Equal(t, sourceSecret.Data, updatedSecret.Data)
	assert.Equal(t, "true", updatedSecret.Annotations[pssCopyAnnotation])
}

func Test_getNamespacedSecret(t *testing.T) {
	src := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-secret",
			Namespace: "src-namespace",
			Labels:    map[string]string{"lkey": "lval"},
			Annotations: map[string]string{
				"akey":               "aval",
				userSecretAnnotation: "old-value", // should be overridden
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"data-key": []byte("data-val")},
	}

	got := getNamespacedSecret(src, "target-namespace")

	assert.Equal(t, src.Name, got.Name)
	assert.Equal(t, "target-namespace", got.Namespace)
	assert.Equal(t, src.Type, got.Type)
	assert.Equal(t, src.Data, got.Data)
	assert.Equal(t, "lval", got.Labels["lkey"])
	assert.Equal(t, "aval", got.Annotations["akey"])
	assert.Equal(t, "true", got.Annotations[userSecretAnnotation])
	assert.Equal(t, "true", got.Annotations[pssCopyAnnotation])
	// Verify the source is not mutated.
	assert.Equal(t, "old-value", src.Annotations[userSecretAnnotation])
	assert.Equal(t, "src-namespace", src.Namespace)
}
