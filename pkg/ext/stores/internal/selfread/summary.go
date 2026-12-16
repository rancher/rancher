package selfread

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	"github.com/rancher/wrangler/v3/pkg/summary"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// statusAnnotation holds conditions that wrangler's summarizers read with the object's own.
const statusAnnotation = "cattle.io/status"

// Summary returns the summary of a management Cluster or Project, with the result wrangler's
// summary.Summarize gives on the whole object, as Steve does for metadata.state. gvk is the source
// object's kind, meta its metadata and conditions its status conditions as the store returns them.
//
// summary.Summarize turns a typed object into a map through JSON. Summary builds that map from only
// the fields wrangler v3.8.1, with kstatus, reads for these kinds: apiVersion and kind; the status
// conditions and the conditions in the cattle.io/status annotation; metadata.deletionTimestamp and
// metadata.generation. The other fields wrangler reads (status.summary, status.display, spec.active,
// status.phase, status.observedGeneration and Norman's metadata.removed and metadata.created) don't
// exist on these types. Each value has the form the JSON round trip gives it, so the result is the
// same. The summary fuzz tests of the stores compare the two results.
func Summary(gvk schema.GroupVersionKind, meta *metav1.ObjectMeta, conditions []ext.SelfCondition) ext.SelfSummary {
	metadata := map[string]any{}
	if meta.DeletionTimestamp != nil {
		// metav1.Time encodes a zero time as null.
		var deleted any
		if !meta.DeletionTimestamp.IsZero() {
			deleted = meta.DeletionTimestamp.UTC().Format(time.RFC3339)
		}
		metadata["deletionTimestamp"] = deleted
	}
	if meta.Generation != 0 {
		// summary.Summarize decodes numbers as json.Number. kstatus then can't read the generation
		// as an int64 and leaves the state to the other summarizers; the input keeps that form so the
		// result is the same.
		metadata["generation"] = json.Number(strconv.FormatInt(meta.Generation, 10))
	}
	if value, ok := meta.Annotations[statusAnnotation]; ok {
		metadata["annotations"] = map[string]any{statusAnnotation: value}
	}

	obj := map[string]any{
		"apiVersion": gvk.GroupVersion().String(),
		"kind":       gvk.Kind,
		"metadata":   metadata,
	}
	if len(conditions) > 0 {
		list := make([]any, 0, len(conditions))
		for _, condition := range conditions {
			// type and status are always encoded; reason and message are left out when empty.
			item := map[string]any{"type": condition.Type, "status": condition.Status}
			if condition.Reason != "" {
				item["reason"] = condition.Reason
			}
			if condition.Message != "" {
				item["message"] = condition.Message
			}
			list = append(list, item)
		}
		obj["status"] = map[string]any{"conditions": list}
	}

	s := summary.Summarize(&unstructured.Unstructured{Object: obj})
	return ext.SelfSummary{
		State:         s.State,
		Error:         s.Error,
		Transitioning: s.Transitioning,
		Message:       strings.Join(s.Message, ":"),
	}
}
