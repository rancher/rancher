package roletemplates

import (
	"fmt"
	"slices"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/features"
	"github.com/rancher/rancher/pkg/rbac"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/rancher/pkg/types/config"
	crbacv1 "github.com/rancher/wrangler/v3/pkg/generated/controllers/rbac/v1"
	"github.com/sirupsen/logrus"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

const (
	projectContext = "project"
)

func newRoleTemplateHandler(uc *config.UserContext) *roleTemplateHandler {
	return &roleTemplateHandler{
		crController: uc.RBACw.ClusterRole(),
		clusterName:  uc.ClusterName,
		installUUID:  settings.InstallUUID.Get,
	}
}

type roleTemplateHandler struct {
	crController crbacv1.ClusterRoleController
	clusterName  string
	// installUUID returns the UUID of this Rancher install, to tell apart ClusterRoles stamped by another install.
	// It is a func and not a value because the setting is created by the leader and may not exist yet when
	// the handler is built.
	installUUID func() string
}

// OnChange ensures that the following Cluster Roles exist:
//  1. A ClusterRole with the same name as the RoleTemplate (unless RoleTemplate is External)
//  2. An Aggregating ClusterRole that aggregates all inherited RoleTemplates with the name "RoleTemplateName-aggregator"
//
// For RoleTemplates with the Context == "Project", the additional cluster roles are created:
//  1. If the RoleTemplate has any rules for Global Resources, make a ClusterRole with those named "RoleTemplateName-promoted"
//  2. An Aggregating ClusterRole that aggregates all inherited RoleTemplates' promoted Cluster Roles named "RoleTemplateName-promoted-aggregator"
func (rth *roleTemplateHandler) OnChange(_ string, rt *v3.RoleTemplate) (*v3.RoleTemplate, error) {
	if rt == nil || rt.DeletionTimestamp != nil || !features.AggregatedRoleTemplates.Enabled() {
		return nil, nil
	}

	clusterRoles, err := rth.clusterRolesForRoleTemplate(rt)
	if err != nil {
		return nil, err
	}
	// add aggregation feature label to all ClusterRoles for this RoleTemplate, so we can easily find them later when we need to clean them up
	for _, cr := range clusterRoles {
		AddAggregationFeatureLabel(cr)
	}

	if err := rth.ensureOnlyDesiredClusterRolesExist(rt, clusterRoles); err != nil {
		return nil, err
	}

	// add aggregation label to external cluster role
	if err := rth.addLabelToExternalRole(rt); err != nil {
		return nil, err
	}

	return rt, nil
}

// ensureOnlyDesiredClusterRolesExist ensures that only the given list of Cluster Roles exist for the RoleTemplate.
func (rth *roleTemplateHandler) ensureOnlyDesiredClusterRolesExist(rt *v3.RoleTemplate, desiredCRs []*rbacv1.ClusterRole) error {
	// ensure only desired Cluster Roles exist
	desiredCRNames := make(map[string]any)
	for _, cr := range desiredCRs {
		desiredCRNames[cr.Name] = nil
	}

	// List all existing Cluster Roles using the RoleTemplate owner label and aggregation feature label.
	labelSelector := labels.Set{
		rbac.ClusterRoleOwnerLabel:   rt.Name,
		rbac.AggregationFeatureLabel: "true",
	}
	currentCRs, err := rth.crController.List(metav1.ListOptions{LabelSelector: labelSelector.AsSelector().String()})
	if err != nil {
		return fmt.Errorf("failed to list cluster roles for role template %s: %w", rt.Name, err)
	}

	for _, currentCR := range currentCRs.Items {
		if _, ok := desiredCRNames[currentCR.Name]; !ok {
			if ownerUUID, ok := currentCR.Labels[rbac.ClusterRoleOwnerInstallUUIDLabel]; ok && ownerUUID != rth.installUUID() {
				logrus.Warnf("[cluster-roletemplate-change-handler] installUUID=%s cluster=%s: clusterRole %q is owned by another Rancher install (installUUID=%s), not deleting",
					rth.installUUID(), rth.clusterName, currentCR.Name, ownerUUID)
				continue
			}
			// This ClusterRole is not part of the desired Cluster Role list, delete it
			logrus.Tracef("[cluster-roletemplate-change-handler] installUUID=%s cluster=%s: clusterRole %q no longer desired for roleTemplate %q, deleting",
				rth.installUUID(), rth.clusterName, currentCR.Name, rt.Name)
			if err := rbac.DeleteResource(currentCR.Name, rth.crController); err != nil {
				return fmt.Errorf("failed to delete cluster role %s: %w", currentCR.Name, err)
			}
		}
	}

	// Make sure the desired Cluster Roles exist and have the right contents
	for _, cr := range desiredCRs {
		logrus.Tracef("[cluster-roletemplate-change-handler] installUUID=%s cluster=%s: ensuring clusterRole %q exists for roleTemplate %q",
			rth.installUUID(), rth.clusterName, cr.Name, rt.Name)
		if err := rbac.CreateOrUpdateClusterRole(cr, rth.crController, rth.installUUID()); err != nil {
			return fmt.Errorf("failed to create or update cluster role %s: %w", cr.Name, err)
		}
	}
	return nil
}

// clusterRolesForRoleTemplate builds and returns all needed Cluster Roles for the RoleTemplate using the given rules.
func (rth *roleTemplateHandler) clusterRolesForRoleTemplate(rt *v3.RoleTemplate) ([]*rbacv1.ClusterRole, error) {
	res := []*rbacv1.ClusterRole{}
	// We extract the promoted rules from the RoleTemplate, so we don't want to modify the original object
	rtCopy := rt.DeepCopy()

	if rtCopy.Context == projectContext {
		promotedClusterRoles, err := rth.buildAdditionalClusterRoles(rtCopy, ExtractPromotedRules(rtCopy.Rules), rbac.PromotedClusterRoleNameFor)
		if err != nil {
			return nil, err
		}

		clusterScopedClusterRoles, err := rth.buildAdditionalClusterRoles(rtCopy, rtCopy.ClusterScopedRules, rbac.ClusterScopedClusterRoleNameFor)
		if err != nil {
			return nil, err
		}

		res = append(res, clusterScopedClusterRoles...)
		res = append(res, promotedClusterRoles...)
	}

	// If the RoleTemplate refers to an external cluster role, don't modify/create it. Instead we will aggregate it.
	if !rtCopy.External {
		res = append(res, rbac.BuildClusterRole(rbac.ClusterRoleNameFor(rtCopy.Name), rtCopy.Name, rtCopy.Rules))
	}
	res = append(res, rbac.BuildAggregatingClusterRole(rtCopy, rbac.ClusterRoleNameFor))

	return res, nil
}

// buildAdditionalClusterRoles builds the cluster role plus its aggregating cluster role for a set of rules that are
// applied at cluster scope (either promoted or cluster scoped rules), keyed by clusterRoleNameFunc. It returns an empty
// slice when there are no such rules and no inherited RoleTemplate contributes any.
func (rth *roleTemplateHandler) buildAdditionalClusterRoles(rt *v3.RoleTemplate, rules []rbacv1.PolicyRule, clusterRoleNameFunc func(string) string) ([]*rbacv1.ClusterRole, error) {
	clusterRoles := []*rbacv1.ClusterRole{}
	inheritedRules, err := rth.areThereInheritedRules(rt.RoleTemplateNames, clusterRoleNameFunc)
	if err != nil {
		return nil, err
	}

	if len(rules) == 0 && !inheritedRules {
		return clusterRoles, nil
	}
	if len(rules) != 0 {
		clusterRoles = append(clusterRoles, rbac.BuildClusterRole(clusterRoleNameFunc(rt.Name), rt.Name, rules))
	}
	clusterRoles = append(clusterRoles, rbac.BuildAggregatingClusterRole(rt, clusterRoleNameFunc))

	return clusterRoles, nil
}

// areThereInheritedRules checks if any of the inherited RoleTemplates have the cluster role specified by clusterRoleNameFunc.
// That indicates that one of the inherited RoleTemplates contains the specified cluster role in its rules.
// It returns true if at least one inherited RoleTemplate has the cluster role, otherwise false.
func (rth *roleTemplateHandler) areThereInheritedRules(inheritedRoleTemplates []string, clusterRoleNameFunc func(string) string) (bool, error) {
	for _, rt := range inheritedRoleTemplates {
		_, err := rth.crController.Get(rbac.AggregatedClusterRoleNameFor(clusterRoleNameFunc(rt)), metav1.GetOptions{})
		if err == nil {
			return true, nil
		} else if !apierrors.IsNotFound(err) {
			return false, err
		}
	}
	return false, nil
}

var promotedRulesForProjects = map[string]string{
	"navlinks":          "ui.cattle.io",
	"nodes":             "",
	"persistentvolumes": "",
	"storageclasses":    "storage.k8s.io",
	"apiservices":       "apiregistration.k8s.io",
	"clusterrepos":      "catalog.cattle.io",
	"clusters":          "management.cattle.io",
}

// ExtractPromotedRules filters a list of PolicyRules for promoted rules for projects and returns the list of promoted rules.
func ExtractPromotedRules(rules []rbacv1.PolicyRule) []rbacv1.PolicyRule {
	promotedRules := []rbacv1.PolicyRule{}
	for _, rule := range rules {
		for resource, apigroup := range promotedRulesForProjects {
			// Check if the rule contains the resource and apigroup of a global resource
			resourceMatch := slices.Contains(rule.Resources, resource) || slices.Contains(rule.Resources, rbacv1.ResourceAll)
			apiGroupMatch := slices.Contains(rule.APIGroups, apigroup) || slices.Contains(rule.APIGroups, rbacv1.APIGroupAll)

			if resourceMatch && apiGroupMatch {
				// Create our promoted rule for the specific global resource
				promotedRule := rbacv1.PolicyRule{
					Resources:     []string{resource},
					APIGroups:     []string{apigroup},
					Verbs:         rule.Verbs,
					ResourceNames: rule.ResourceNames,
				}

				// the only cluster that can be provided is the local cluster
				if resource == "clusters" {
					// we only care about the ResourceName "local"
					if len(rule.ResourceNames) != 0 && !slices.Contains(rule.ResourceNames, "local") {
						continue
					}
					promotedRule.ResourceNames = []string{"local"}
				}
				promotedRules = append(promotedRules, promotedRule)
				continue
			}
		}
	}
	return promotedRules
}

// addLabelToExternalRole ensures the external role has the right aggregation label.
// It is a no-op if the RoleTemplate does not have an external role.
func (rth *roleTemplateHandler) addLabelToExternalRole(rt *v3.RoleTemplate) error {
	if !rt.External {
		return nil
	}

	externalRole, err := rth.crController.Get(rt.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	if externalRole.Labels == nil {
		externalRole.Labels = map[string]string{}
	}

	if val, ok := externalRole.Labels[rbac.AggregationLabel]; !ok || val != rbac.ClusterRoleNameFor(rt.Name) {
		externalRole.Labels[rbac.AggregationLabel] = rbac.ClusterRoleNameFor(rt.Name)
		if _, err := rth.crController.Update(externalRole); err != nil {
			return fmt.Errorf("failed to update external cluster role %s: %w", externalRole.Name, err)
		}
	}

	return nil
}
