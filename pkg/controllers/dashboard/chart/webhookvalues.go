package chart

import (
	"encoding/json"
	"fmt"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
)

// webhookDefaultResetValues holds explicit chart-default overrides emitted when
// WebhookDeploymentCustomization is cleared.  The system chart manager compares
// desired values against the currently-installed release config using JSON merge
// patch.  Because merge patch can only ADD or OVERWRITE keys (it cannot express
// "revert to chart default"), we must emit explicit defaults for every key our
// code may have previously set.  Without these, the merge produces the same JSON
// as the current release config and the manager incorrectly skips the upgrade.
var webhookDefaultResetValues = map[string]interface{}{
	"replicaCount":        1,
	"tolerations":         []interface{}{},
	"affinity":            nil,
	"resources":           map[string]interface{}{"requests": nil, "limits": nil},
	"podDisruptionBudget": map[string]interface{}{"enabled": false, "minAvailable": nil, "maxUnavailable": nil},
}

// WebhookHelmValues translates a WebhookDeploymentCustomization into a Helm values map
// suitable for passing to the rancher-webhook chart. The keys correspond directly to
// the values defined in the chart's values.yaml.
// When customization is nil, returns explicit default overrides so the system chart
// manager detects the change and resets any previously-customized fields.
func WebhookHelmValues(wdc *v3.WebhookDeploymentCustomization) (map[string]interface{}, error) {
	if wdc == nil {
		return webhookDefaultResetValues, nil
	}

	// Start with a copy of the defaults so that clearing a field (e.g.
	// dropping PodDisruptionBudget) always produces a diff against the
	// currently-installed release config.
	values := make(map[string]interface{}, len(webhookDefaultResetValues))
	for k, v := range webhookDefaultResetValues {
		values[k] = v
	}

	if wdc.ReplicaCount != nil {
		values["replicaCount"] = *wdc.ReplicaCount
	}

	if len(wdc.AppendTolerations) > 0 {
		v, err := marshalToInterface(wdc.AppendTolerations)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal webhook tolerations: %w", err)
		}
		values["tolerations"] = v
	}

	if wdc.OverrideAffinity != nil {
		v, err := marshalToInterface(wdc.OverrideAffinity)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal webhook affinity: %w", err)
		}
		values["affinity"] = v
	}

	if wdc.OverrideResourceRequirements != nil {
		v, err := marshalToInterface(wdc.OverrideResourceRequirements)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal webhook resources: %w", err)
		}
		// Seed explicit nulls so merge patch deletes a previously-installed
		// requests/limits value when the override only sets the other side.
		resources := map[string]interface{}{"requests": nil, "limits": nil}
		if res, ok := v.(map[string]interface{}); ok {
			for k, val := range res {
				resources[k] = val
			}
		}
		values["resources"] = resources
	}

	if wdc.PodDisruptionBudget != nil {
		// Seed explicit nulls so merge patch deletes a previously-installed
		// minAvailable/maxUnavailable when the override only sets one side.
		pdb := map[string]interface{}{
			"enabled":        true,
			"minAvailable":   nil,
			"maxUnavailable": nil,
		}
		if wdc.PodDisruptionBudget.MinAvailable != "" {
			pdb["minAvailable"] = wdc.PodDisruptionBudget.MinAvailable
		}
		if wdc.PodDisruptionBudget.MaxUnavailable != "" {
			pdb["maxUnavailable"] = wdc.PodDisruptionBudget.MaxUnavailable
		}
		values["podDisruptionBudget"] = pdb
	}

	return values, nil
}

// marshalToInterface round-trips a value through JSON encoding to produce a
// map[string]interface{} or []interface{} representation suitable for Helm values.
func marshalToInterface(v interface{}) (interface{}, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out interface{}
	if err = json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}
