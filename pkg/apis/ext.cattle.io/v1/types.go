// +kubebuilder:skip
package v1

import (
	apiv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// UserActivity keeps tracks user activity in the UI.
// If the user doesn't perform certain actions for a while e.g. cursor moved, key pressed, etc.,
// this will lead to the user being logged out of the session.
type UserActivity struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Spec is the desired state of the UserActivity.
	// +optional
	Spec UserActivitySpec `json:"spec,omitempty"`

	// Status is the most recently observed status of the UserActivity.
	Status UserActivityStatus `json:"status"`
}

// UserActivitySpec contains the data about the user activity.
type UserActivitySpec struct {
	// SeenAt is the timestamp of the last user activity.
	// +optional
	SeenAt *metav1.Time `json:"seenAt,omitempty"`
}

// UserActivityStatus defines the most recently observed status of the UserActivity.
type UserActivityStatus struct {
	// ExpiresAt is the timestamp at which the user's session expires if it stays idle, invalidating the corresponding session token.
	// It is calculated by adding the duration specified in the auth-user-session-idle-ttl-minutes setting to the time of the request.
	// +optional
	ExpiresAt string `json:"expiresAt"`
}

// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Token is used to authenticate requests to Rancher.
type Token struct {
	metav1.TypeMeta `json:",inline"`

	// Standard object's metadata.
	// More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#metadata
	// Note: Name and GenerateName are not respected. A name is always generated with a predefined prefix.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Spec is the desired state of the Token.
	Spec TokenSpec `json:"spec"`
	// Status is the most recently observed status of the Token.
	Status TokenStatus `json:"status"`
}

// TokenSpec defines the desired state of the Token.
type TokenSpec struct {
	// UserID is the kube resource id of the user owning the token. By
	// default that is the user who owned the token making the request
	// creating this token. Currently this default is enforced, i.e. using a
	// different user is rejected as forbidden.
	// +optional
	UserID string `json:"userID,omitempty"`
	// UserPrincipal holds the information about the ext auth provider
	// managed user (principal) owning the token.
	UserPrincipal TokenPrincipal `json:"userPrincipal"`
	// Kind describes the nature of the token. The value "session" indicates
	// a login/session token. Any other value, including the empty string,
	// which is the default, stands for some kind of derived token.
	// The value "session" is reserved for Rancher and is rejected on create.
	// +optional
	Kind string `json:"kind"`
	// Human readable free-form description of the token. For example, its purpose.
	// +optional
	Description string `json:"description,omitempty"`
	// TTL is the time-to-live of the token, in milliseconds.
	// Setting a value < 0 represents +infinity, i.e. a token which does not expire.
	// The default is indicated by the value `0`.
	// This default is provided by the `auth-token-default-ttl-minutes` setting.
	// A value < 0 there enables non-expiring tokens, if not disallowed by the max.
	// That is, both the ttl here and the default are subject to the
	// `auth-token-max-ttl-minutes` setting, i.e. will be clamped to it if they
	// represent a larger value than that.
	// For tokens of kind "session" the `auth-user-session-ttl-minutes` setting provides both the
	// default and the max instead. For tokens of kind "kubeconfig" the default comes from the
	// `kubeconfig-default-token-ttl-minutes` setting, and the max is the smaller of the
	// `kubeconfig-max-token-ttl-minutes` and `auth-token-max-ttl-minutes` settings, where `0` is no
	// limit.
	// +optional
	TTL int64 `json:"ttl"`
	// Enabled indicates an active token. The default (`null`) indicates an
	// enabled token.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
	// ClusterName holds the name of the cluster the token is scoped to, if any.
	// An empty string indicates that the token is not scoped to a specific cluster.
	// +optional
	ClusterName string `json:"clusterName,omitempty"`
}

// TokenPrincipal contains the data about the user principal owning the token.
type TokenPrincipal struct {
	// Name is the name unique to the authentication provider.
	Name string `json:"name"`
	// DisplayName is the human readable name/description of the principal.
	// +optional
	DisplayName string `json:"displayName,omitempty"`
	// LoginName is the account name of the principal in the managing auth provider.
	LoginName string `json:"loginName,omitempty"`
	// ProfilePicture is an url to a picture to use when displaying the principal.
	// +optional
	ProfilePicture string `json:"profilePicture,omitempty"`
	// ProfileURL is not used by the system
	// +optional
	ProfileURL string `json:"profileURL,omitempty"`
	// PrincipalType is the kind of principal. Legal values are "user" and "group".
	PrincipalType string `json:"principalType,omitempty"`
	// Me is a virtual flag for use with the dashboard.
	Me bool `json:"me,omitempty"`
	// MemberOf is a virtual flag for use with the dashboard.
	MemberOf bool `json:"memberOf,omitempty"`
	// Provider is the name of the auth provider managing the principal
	Provider string `json:"provider,omitempty"`
	// ExtraInfo contains additional information about the principal.
	ExtraInfo map[string]string `json:"extraInfo,omitempty"`
}

// TokenStatus defines the most recently observed status of the Token.
type TokenStatus struct {
	// Value is the access key. It is shown only on token creation and not saved.
	Value string `json:"value,omitempty"`
	// Hash is the hash of the Value.
	Hash string `json:"hash,omitempty"`
	// Current indicates whether the token was used to authenticate the current request.
	Current bool `json:"current"`
	// Expired indicates whether the token has exceeded its TTL.
	Expired bool `json:"expired"`
	// ExpiresAt is the token's expiration timestamp or an empty string if the token doesn't expire.
	ExpiresAt string `json:"expiresAt"`
	// LastUpdateTime is the timestamp of the last change to the token.
	LastUpdateTime string `json:"lastUpdateTime"`
	// LastUsedAt is the timestamp of the last time the token was used to authenticate.
	LastUsedAt *metav1.Time `json:"lastUsedAt,omitempty"`
	// LastActivitySeen is the timestamp of the last time user activity
	// (mouse movement, interaction, ...) was reported for the token.
	LastActivitySeen *metav1.Time `json:"lastActivitySeen,omitempty"`
	// Fully formed bearer token that is ready to use in the Authorization header to authenticate to Rancher.
	BearerToken string `json:"bearerToken,omitempty"`
}

// Implement the TokenAccessor interface

func (t *Token) GetLabels() map[string]string {
	return t.ObjectMeta.Labels
}

func (t *Token) GetName() string {
	return t.Name
}

func (t *Token) GetFullName() string {
	return "ext/" + t.Name
}

func (t *Token) GetKind() string {
	return "ext"
}

func (t *Token) GetIsEnabled() bool {
	return t.Spec.Enabled == nil || *t.Spec.Enabled
}

func (t *Token) GetIsDerived() bool {
	// session is the kind of login tokens, the only kind of non-derived tokens.
	return t.Spec.Kind != "session"
}

func (t *Token) GetUserID() string {
	return t.Spec.UserID
}

func (t *Token) ObjClusterName() string {
	return ""
}

// Deprecated: GetAuthProvider is deprecated in favour of parsing the
// AuthConfig name from the Principal's ID and using that AuthConfig's type.
func (t *Token) GetAuthProvider() string {
	return t.Spec.UserPrincipal.Provider
}
func (t *Token) GetUserPrincipal() apiv3.Principal {
	return apiv3.Principal{
		TypeMeta:       metav1.TypeMeta{},
		ObjectMeta:     metav1.ObjectMeta{Name: t.Spec.UserPrincipal.Name},
		DisplayName:    t.Spec.UserPrincipal.DisplayName,
		LoginName:      t.Spec.UserPrincipal.LoginName,
		ProfilePicture: t.Spec.UserPrincipal.ProfilePicture,
		ProfileURL:     t.Spec.UserPrincipal.ProfileURL,
		PrincipalType:  t.Spec.UserPrincipal.PrincipalType,
		Me:             t.Spec.UserPrincipal.Me,
		MemberOf:       t.Spec.UserPrincipal.MemberOf,
		Provider:       t.Spec.UserPrincipal.Provider,
		ExtraInfo:      t.Spec.UserPrincipal.ExtraInfo,
	}
}

func (t *Token) GetGroupPrincipals() []apiv3.Principal {
	// Not supported by ext tokens.
	return []apiv3.Principal{}
}

func (t *Token) GetProviderInfo() map[string]string {
	// Not supported by ext tokens.
	return map[string]string{}
}

func (t *Token) GetLastUsedAt() *metav1.Time {
	return t.Status.LastUsedAt
}

func (t *Token) GetLastActivitySeen() *metav1.Time {
	return t.Status.LastActivitySeen
}

func (t *Token) GetCreationTime() metav1.Time {
	return t.CreationTimestamp
}

func (t *Token) GetExpiresAt() string {
	return t.Status.ExpiresAt
}

func (t *Token) GetIsExpired() bool {
	return t.Status.Expired
}

// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Kubeconfig allows creating v1.Config kubeconfig files for interacting with Rancher and clusters managed by Rancher.
//
// Name generation: the server always assigns a name with the "kubeconfig-" prefix. Any
// metadata.name or metadata.generateName supplied by the client is silently ignored — it
// is not rejected, but it has no effect.
//
// Token requirement: Create must be called by a Rancher user authenticated with a Rancher
// token — a UI session token or a user-created API token both work; the derived kubeconfig
// tokens are minted against the authenticating token. Requests authenticated by other
// means (for example, a service account) return Forbidden (403).
//
// Value availability: status.value is populated only in the Create response. It is empty
// on all subsequent Get or List reads. Clients must capture the value from the Create
// response; it cannot be retrieved again.
type Kubeconfig struct {
	metav1.TypeMeta `json:",inline"`
	// Standard object metadata; More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#metadata.
	// Note: Name and GenerateName are not respected. A name is always generated with a predefined prefix.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Spec is the desired state of the Kubeconfig.
	// +optional
	Spec KubeconfigSpec `json:"spec,omitempty"`
	// Status is the most recently observed status of the Kubeconfig.
	// +optional
	Status KubeconfigStatus `json:"status,omitempty"`
}

// KubeconfigSpec defines the desired state of Kubeconfig.
type KubeconfigSpec struct {
	// Clusters is a list of cluster names.
	// +listType=set
	// +optional
	Clusters []string `json:"clusters,omitempty"`
	// CurrentContext is the cluster ID default context for which will be set as the current context.
	// If omitted, the first cluster in the list is considered for setting the current context.
	// +optional
	CurrentContext string `json:"currentContext,omitempty"`
	// Description is a human readable description of the Kubeconfig.
	// +optional
	Description string `json:"description,omitempty"`
	// TTL is the time-to-live of the kubeconfig tokens, in seconds.
	// +optional
	TTL int64 `json:"ttl,omitempty"`
	// IncludeDefaultEntry controls whether the default "rancher" cluster/user/context entry
	// pointing directly to the Rancher server URL is included in the generated kubeconfig.
	// When nil or true (the default), the entry is included for backward compatibility.
	// When false, the entry is omitted.
	// It can't be changed after create. If omitted on update, the stored value is kept.
	// +optional
	IncludeDefaultEntry *bool `json:"includeDefaultEntry,omitempty"`
	// PreferRancherProxy controls the current-context of the generated kubeconfig when the cluster
	// selected by CurrentContext has the Authorized Cluster Endpoint (ACE) enabled.
	// When true, the current-context is the context that points to the cluster through the Rancher
	// server proxy. When false, it's the ACE context: the FQDN if set, otherwise the first ready
	// control plane node, or the Rancher proxy context if no control plane node is ready.
	// It has no effect for clusters without ACE, which always use the Rancher proxy context.
	// If omitted on create, the value of the kubeconfig-prefer-rancher-proxy setting is used and
	// stored. It's not set for kubeconfigs created before this field was added; those use the ACE
	// context. It can't be changed after create. If omitted on update, the stored value is kept.
	// +optional
	PreferRancherProxy *bool `json:"preferRancherProxy,omitempty"`
}

// KubeconfigStatus defines the most recently observed status of the Kubeconfig.
type KubeconfigStatus struct {
	// Conditions indicate state for particular aspects of the Kubeconfig.
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" protobuf:"bytes,1,rep,name=conditions"`
	// Summary of the Kubeconfig status. Can be "Pending", "Complete", or "Error".
	// +optional
	Summary string `json:"summary,omitempty"`
	// Tokens is a list of Kubeconfig tokens.
	// +listType=atomic
	// +optional
	Tokens []string `json:"tokens,omitempty"`
	// Value contains the generated content of the kubeconfig.
	Value string `json:"value,omitempty"`
}

// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// GroupMembershipRefreshRequest is used to initiate a user refresh action.
type GroupMembershipRefreshRequest struct {
	metav1.TypeMeta `json:",inline"`
	// Standard object metadata; More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Spec is the desired state of the GroupMembershipRefreshRequestSpec.
	// +optional
	Spec GroupMembershipRefreshRequestSpec `json:"spec,omitempty"`
	// Status is the most recently observed status of the GroupMembershipRefreshRequestSpec.
	// +optional
	Status GroupMembershipRefreshRequestStatus `json:"status,omitempty"`
}

// GroupMembershipRefreshRequestSpec contains the data about the user refresh request.
type GroupMembershipRefreshRequestSpec struct {
	// UserID specifies the user ID. Use '*' for all users.
	UserID string `json:"userId,omitempty"`
}

// GroupMembershipRefreshRequestStatus defines the most recently observed status of the GroupMembershipRefreshRequest.
type GroupMembershipRefreshRequestStatus struct {
	// Conditions indicate state for particular aspects of the GroupMembershipRefreshRequest.
	Conditions []metav1.Condition `json:"conditions"`
	// Summary of the GroupMembershipRefreshRequest status.
	Summary string `json:"summary,omitempty"`
}

// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// PasswordChangeRequest is used to change the password for a local user.
type PasswordChangeRequest struct {
	metav1.TypeMeta `json:",inline"`
	// Standard object metadata; More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Spec is the desired state of the PasswordChangeRequest.
	// +optional
	Spec PasswordChangeRequestSpec `json:"spec,omitempty"`
	// Status is the most recently observed status of the PasswordChangeRequest.
	// +optional
	Status PasswordChangeRequestStatus `json:"status,omitempty"`
}

// PasswordChangeRequestSpec contains the data about the password change request.
type PasswordChangeRequestSpec struct {
	// UserID specifies the user ID for which the password is to be changed.
	UserID string `json:"userID,omitempty"`
	// CurrentPassword is the user's current password.
	CurrentPassword string `json:"currentPassword,omitempty"`
	// NewPassword is the new password to set for the user.
	NewPassword string `json:"newPassword,omitempty"`
}

// PasswordChangeRequestStatus defines the most recently observed status of the PasswordChangeRequest.
type PasswordChangeRequestStatus struct {
	// Conditions indicate state for particular aspects of the GroupMembershipRefreshRequest.
	Conditions []metav1.Condition `json:"conditions"`
	// Summary of the GroupMembershipRefreshRequest status.
	Summary string `json:"summary,omitempty"`
}

// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// SelfUser is used to retrieve the current user information.
type SelfUser struct {
	metav1.TypeMeta `json:",inline"`
	// Standard object metadata; More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Status is the most recently observed state of the Self User.
	// +optional
	Status SelfUserStatus `json:"status,omitempty"`
}

// SelfUserStatus defines the most recently observed status of the SelfUser
type SelfUserStatus struct {
	UserID string `json:"userID,omitempty"`
}

// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// SelfCluster is a read-only view of a management cluster the caller can get or list. Its name is the
// cluster ID. It carries a fixed set of fields, copied from the management cluster.
type SelfCluster struct {
	metav1.TypeMeta `json:",inline"`
	// Standard object metadata; More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Spec holds the fields copied from the cluster's spec.
	// +optional
	Spec SelfClusterSpec `json:"spec,omitempty"`
	// Status holds the fields copied from the cluster's status, and its summary.
	// +optional
	Status SelfClusterStatus `json:"status,omitempty"`
}

// SelfClusterSpec holds the fields of the cluster's spec that SelfCluster returns.
type SelfClusterSpec struct {
	// DisplayName is the human-readable name of the cluster.
	// +optional
	DisplayName string `json:"displayName,omitempty"`
	// Description is the human-readable description of the cluster.
	// +optional
	Description string `json:"description,omitempty"`
	// FleetWorkspaceName is the Fleet workspace of the cluster.
	// +optional
	FleetWorkspaceName string `json:"fleetWorkspaceName,omitempty"`
	// Internal is true for the cluster Rancher runs in.
	// +optional
	Internal bool `json:"internal,omitempty"`
	// LocalClusterAuthEndpoint is the authorized cluster endpoint configuration.
	// +optional
	LocalClusterAuthEndpoint SelfClusterAuthEndpoint `json:"localClusterAuthEndpoint,omitempty"`
	// ImportedConfig holds the private registry URL of an imported cluster.
	// +optional
	ImportedConfig *SelfClusterImportedConfig `json:"importedConfig,omitempty"`
	// ClusterSecrets holds the private registry URL of the cluster.
	// +optional
	ClusterSecrets *SelfClusterSecrets `json:"clusterSecrets,omitempty"`
}

// SelfClusterAuthEndpoint is the authorized cluster endpoint configuration of a cluster.
type SelfClusterAuthEndpoint struct {
	// Enabled is true when the authorized cluster endpoint is enabled.
	// +optional
	Enabled bool `json:"enabled"`
	// FQDN is the fully qualified domain name of the endpoint.
	// +optional
	FQDN string `json:"fqdn,omitempty"`
	// CACerts are the CA certificates of the endpoint.
	// +optional
	CACerts string `json:"caCerts,omitempty"`
}

// SelfClusterImportedConfig holds the private registry URL of an imported cluster.
type SelfClusterImportedConfig struct {
	// PrivateRegistryURL is the URL of the cluster's private registry.
	// +optional
	PrivateRegistryURL string `json:"privateRegistryURL,omitempty"`
}

// SelfClusterSecrets holds the private registry URL of a cluster.
type SelfClusterSecrets struct {
	// PrivateRegistryURL is the URL of the cluster's private registry.
	// +optional
	PrivateRegistryURL string `json:"privateRegistryURL,omitempty"`
}

// SelfClusterStatus holds the fields of the cluster's status that SelfCluster returns.
type SelfClusterStatus struct {
	// Driver is the driver of the cluster.
	// +optional
	Driver string `json:"driver,omitempty"`
	// Provider is the Kubernetes distribution of the cluster.
	// +optional
	Provider string `json:"provider,omitempty"`
	// Version is the Kubernetes version the cluster reports.
	// +optional
	Version *SelfClusterVersion `json:"version,omitempty"`
	// Info holds aggregated cluster metadata.
	// +optional
	Info *SelfClusterInfo `json:"info,omitempty"`
	// NodeCount is the number of nodes.
	// +optional
	NodeCount int `json:"nodeCount,omitempty"`
	// LinuxWorkerCount is the number of Linux worker nodes.
	// +optional
	LinuxWorkerCount int `json:"linuxWorkerCount,omitempty"`
	// WindowsWorkerCount is the number of Windows worker nodes.
	// +optional
	WindowsWorkerCount int `json:"windowsWorkerCount,omitempty"`
	// Capacity is the total capacity of the cluster's nodes.
	// +optional
	Capacity corev1.ResourceList `json:"capacity,omitempty"`
	// Allocatable is the total allocatable resources of the cluster's nodes.
	// +optional
	Allocatable corev1.ResourceList `json:"allocatable,omitempty"`
	// Requested is the total resources requested by the cluster's pods.
	// +optional
	Requested corev1.ResourceList `json:"requested,omitempty"`
	// Limits is the total resource limits of the cluster's pods.
	// +optional
	Limits corev1.ResourceList `json:"limits,omitempty"`
	// CACert is the CA certificate of the cluster's API endpoint.
	// +optional
	CACert string `json:"caCert,omitempty"`
	// Conditions are the conditions of the cluster.
	// +optional
	Conditions []SelfCondition `json:"conditions,omitempty"`
	// Summary is the state of the cluster, computed from its conditions.
	// +optional
	Summary SelfSummary `json:"summary,omitempty"`
}

// SelfClusterVersion is the Kubernetes version a cluster reports.
type SelfClusterVersion struct {
	// GitVersion is the full Kubernetes version, such as v1.31.4+rke2r1.
	// +optional
	GitVersion string `json:"gitVersion,omitempty"`
	// Major is the major Kubernetes version, such as 1.
	// +optional
	Major string `json:"major,omitempty"`
	// Minor is the minor Kubernetes version, such as 31.
	// +optional
	Minor string `json:"minor,omitempty"`
	// Platform is the operating system and architecture of the cluster's API server, such as
	// linux/amd64.
	// +optional
	Platform string `json:"platform,omitempty"`
}

// SelfClusterInfo holds aggregated metadata of a cluster.
type SelfClusterInfo struct {
	// MachineProvider is the infrastructure provider or the cluster type.
	// +optional
	MachineProvider string `json:"machineProvider,omitempty"`
	// KubernetesVersion is the Kubernetes version of the cluster.
	// +optional
	KubernetesVersion string `json:"kubernetesVersion,omitempty"`
	// NodeCount is the number of nodes.
	// +optional
	NodeCount int `json:"nodeCount,omitempty"`
	// Arch is the node architecture, or "mixed".
	// +optional
	Arch string `json:"arch,omitempty"`
	// ProvisioningClusterRef refers to the provisioning.cattle.io cluster of the cluster.
	// +optional
	ProvisioningClusterRef *SelfObjectReference `json:"provisioningClusterRef,omitempty"`
}

// SelfObjectReference refers to another object.
type SelfObjectReference struct {
	// APIVersion is the API version of the referenced object.
	// +optional
	APIVersion string `json:"apiVersion,omitempty"`
	// Kind is the kind of the referenced object.
	// +optional
	Kind string `json:"kind,omitempty"`
	// Namespace is the namespace of the referenced object.
	// +optional
	Namespace string `json:"namespace,omitempty"`
	// Name is the name of the referenced object.
	// +optional
	Name string `json:"name,omitempty"`
}

// SelfCondition is a condition copied from the source object.
type SelfCondition struct {
	// Type of the condition.
	Type string `json:"type"`
	// Status of the condition, one of True, False, Unknown.
	Status string `json:"status"`
	// Reason for the condition's last transition.
	// +optional
	Reason string `json:"reason,omitempty"`
	// Message about the last transition.
	// +optional
	Message string `json:"message,omitempty"`
	// LastUpdateTime is the last time the condition was updated.
	// +optional
	LastUpdateTime string `json:"lastUpdateTime,omitempty"`
	// LastTransitionTime is the last time the condition changed status.
	// +optional
	LastTransitionTime string `json:"lastTransitionTime,omitempty"`
}

// SelfSummary is the state of the source object, computed from its conditions.
type SelfSummary struct {
	// State is the state of the object, such as "active" or "provisioning".
	// +optional
	State string `json:"state,omitempty"`
	// Error is true when the object is in an error state.
	// +optional
	Error bool `json:"error,omitempty"`
	// Transitioning is true while the object changes state.
	// +optional
	Transitioning bool `json:"transitioning,omitempty"`
	// Message holds the messages that explain the state, joined with ":".
	// +optional
	Message string `json:"message,omitempty"`
}

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// SelfProject is a read-only view of a management project the caller can get or list. Its namespace
// is the cluster ID and its name is the project ID. It carries a fixed set of fields, copied from the
// management project.
type SelfProject struct {
	metav1.TypeMeta `json:",inline"`
	// Standard object metadata; More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Spec holds the fields copied from the project's spec.
	// +optional
	Spec SelfProjectSpec `json:"spec,omitempty"`
	// Status holds the fields copied from the project's status, and its summary.
	// +optional
	Status SelfProjectStatus `json:"status,omitempty"`
}

// SelfProjectSpec holds the fields of the project's spec that SelfProject returns.
type SelfProjectSpec struct {
	// DisplayName is the human-readable name of the project.
	// +optional
	DisplayName string `json:"displayName,omitempty"`
	// Description is the human-readable description of the project.
	// +optional
	Description string `json:"description,omitempty"`
	// ClusterName is the ID of the cluster the project belongs to.
	// +optional
	ClusterName string `json:"clusterName,omitempty"`
}

// SelfProjectStatus holds the fields of the project's status that SelfProject returns.
type SelfProjectStatus struct {
	// BackingNamespace is the namespace in the local cluster that holds the project's resources.
	// +optional
	BackingNamespace string `json:"backingNamespace,omitempty"`
	// Conditions are the conditions of the project.
	// +optional
	Conditions []SelfCondition `json:"conditions,omitempty"`
	// Summary is the state of the project, computed from its conditions.
	// +optional
	Summary SelfSummary `json:"summary,omitempty"`
}

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// SelfNamespace is a read-only view of a namespace of a downstream cluster the caller can see. Its
// namespace is the cluster ID and its name is the downstream namespace's name.
//
// Every item carries the label field.cattle.io/projectId with the project name when the namespace's
// field.cattle.io/projectId annotation is set to a project of this cluster and the project name is
// a valid label value; otherwise callers read the project from the annotation. Every item carries
// the label fleet.cattle.io/managed when present. It carries the annotations
// field.cattle.io/projectId and management.cattle.io/system-namespace when present. For a namespace
// the caller can get, it also carries every other label of the namespace and the annotation
// field.cattle.io/creatorId.
type SelfNamespace struct {
	metav1.TypeMeta `json:",inline"`
	// Standard object metadata; More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Status holds the phase of the namespace.
	// +optional
	Status SelfNamespaceStatus `json:"status,omitempty"`
}

// SelfNamespaceStatus holds the fields of the namespace's status that SelfNamespace returns.
type SelfNamespaceStatus struct {
	// Phase is the phase of the namespace, Active or Terminating.
	// +optional
	Phase string `json:"phase,omitempty"`
}
