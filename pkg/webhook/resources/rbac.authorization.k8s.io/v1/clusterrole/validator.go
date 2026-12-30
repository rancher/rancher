package clusterrole

import (
	"fmt"

	"github.com/rancher/rancher/pkg/webhook/admission"
	objectsv1 "github.com/rancher/rancher/pkg/generated/objects/rbac.authorization.k8s.io/v1"
	"github.com/rancher/rancher/pkg/webhook/resources/common"
	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/trace"
)

const (
	grOwnerLabel                     = "authz.management.cattle.io/gr-owner"
	clusterRoleOwnerInstallUUIDLabel = "authz.cluster.cattle.io/clusterrole-owner-install-uuid"
)

// Validator implements admission.ValidatingAdmissionHandler.
type Validator struct {
	admitter admitter
}

// NewValidator returns a new validator for roles.
func NewValidator() *Validator {
	return &Validator{
		admitter: admitter{},
	}
}

// GVR returns the GroupVersionKind for this CRD.
func (v *Validator) GVR() schema.GroupVersionResource {
	return schema.GroupVersionResource{
		Group:    "rbac.authorization.k8s.io",
		Version:  "v1",
		Resource: "clusterroles",
	}
}

// Operations returns list of operations handled by this validator.
func (v *Validator) Operations() []admissionregistrationv1.OperationType {
	return []admissionregistrationv1.OperationType{
		admissionregistrationv1.Update,
	}
}

// ValidatingWebhook returns the ValidatingWebhook used for this CRD.
func (v *Validator) ValidatingWebhook(clientConfig admissionregistrationv1.WebhookClientConfig) []admissionregistrationv1.ValidatingWebhook {
	// grOwnerWebhook routes requests to this handler only if the gr-owner label is present.
	grOwnerWebhook := admission.NewDefaultValidatingWebhook(v, clientConfig, admissionregistrationv1.ClusterScope, v.Operations())
	grOwnerWebhook.Name = admission.CreateWebhookName(v, "gr-owner")
	grOwnerWebhook.ObjectSelector = &metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{
			{
				Key:      grOwnerLabel,
				Operator: metav1.LabelSelectorOpExists,
			},
		},
	}

	// installUUIDWebhook is a separate webhook configuration that routes to this handler only if the
	// clusterrole-owner-install-uuid label is present. It is kept separate from grOwnerWebhook because
	// label selectors AND their match expressions together, and these two labels are not always both present.
	installUUIDWebhook := admission.NewDefaultValidatingWebhook(v, clientConfig, admissionregistrationv1.ClusterScope, v.Operations())
	installUUIDWebhook.Name = admission.CreateWebhookName(v, "install-uuid")
	installUUIDWebhook.ObjectSelector = &metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{
			{
				Key:      clusterRoleOwnerInstallUUIDLabel,
				Operator: metav1.LabelSelectorOpExists,
			},
		},
	}

	return []admissionregistrationv1.ValidatingWebhook{*grOwnerWebhook, *installUUIDWebhook}
}

// Admitters returns the admitter objects used to validate roles.
func (v *Validator) Admitters() []admission.Admitter {
	return []admission.Admitter{&v.admitter}
}

type admitter struct {
}

// Admit is the entrypoint for the validator. Admit will return an error if it's unable to process the request.
func (a *admitter) Admit(request *admission.Request) (*admissionv1.AdmissionResponse, error) {
	listTrace := trace.New("clusterRoleValidator Admit", trace.Field{Key: "user", Value: request.UserInfo.Username})
	defer listTrace.LogIfLong(admission.SlowTraceDuration)

	oldRole, newRole, err := objectsv1.ClusterRoleOldAndNewFromRequest(&request.AdmissionRequest)
	if err != nil {
		return nil, err
	}

	if common.IsModifyingLabel(oldRole.Labels, newRole.Labels, grOwnerLabel) {
		return admission.ResponseBadRequest(fmt.Sprintf("cannot modify or remove label %s", grOwnerLabel)), nil
	}

	if common.IsModifyingLabel(oldRole.Labels, newRole.Labels, clusterRoleOwnerInstallUUIDLabel) {
		return admission.ResponseBadRequest(fmt.Sprintf("cannot modify or remove label %s",
			clusterRoleOwnerInstallUUIDLabel)), nil
	}

	return admission.ResponseAllowed(), nil
}
