package selfreadtest

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"regexp"
	"sort"
	"strings"
	"time"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	"github.com/rancher/wrangler/v3/pkg/summary"
	"k8s.io/apimachinery/pkg/api/apitesting/fuzzer"
	metafuzzer "k8s.io/apimachinery/pkg/apis/meta/fuzzer"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
)

// StatusAnnotation is the annotation whose conditions wrangler's summarizers read with the
// object's own conditions.
const StatusAnnotation = "cattle.io/status"

// Summarize returns the SelfSummary of summary.Summarize on obj, the whole source object. obj must
// carry its API version and kind.
func Summarize(obj runtime.Object) ext.SelfSummary {
	s := summary.Summarize(obj)
	return ext.SelfSummary{
		State:         s.State,
		Error:         s.Error,
		Transitioning: s.Transitioning,
		Message:       strings.Join(s.Message, ":"),
	}
}

// mapStringInterfaceFields are the fields of the management Cluster type that hold
// map[string]interface{} values, which the filler can't fill. Tests fill them with MapValue.
var mapStringInterfaceFields = regexp.MustCompile(
	"^(GoogleKubernetesEngineConfig|AzureKubernetesServiceConfig|AmazonElasticContainerServiceConfig|GenericEngineConfig)$")

// NewFiller returns a function that fills every field of an object with random values, from seed,
// so a fuzz test gives the same objects on each run. Fields that hold map[string]interface{} values
// are left for the test to fill.
func NewFiller(seed int64) func(obj any) {
	filler := fuzzer.FuzzerFor(metafuzzer.Funcs, rand.NewSource(seed), serializer.NewCodecFactory(runtime.NewScheme())).
		NilChance(0.2).
		NumElements(1, 2).
		SkipFieldsWithPattern(mapStringInterfaceFields)
	return filler.Fill
}

// MapValue returns a small map[string]interface{} value with random contents.
func MapValue(r *rand.Rand) map[string]any {
	return map[string]any{"driverName": randomWord(r), "count": r.Int63n(10), "enabled": r.Intn(2) == 0}
}

// RandomCondition is a condition whose values the summarizers react to more often than random
// strings would: a known condition type and a valid status nine times in ten, and the reason Error
// one time in five.
type RandomCondition struct {
	Type    string
	Status  string
	Reason  string
	Message string
}

// conditionTypes returns the condition types wrangler's summarizers and kstatus look for, sorted so
// the same seed gives the same conditions.
func conditionTypes() []string {
	set := map[string]bool{"Ready": true, "Stalled": true, "Reconciling": true, "Failed": true, "Connected": true}
	for _, types := range []map[string]string{summary.TransitioningUnknown, summary.TransitioningFalse, summary.TransitioningTrue} {
		for conditionType := range types {
			set[conditionType] = true
		}
	}
	result := make([]string, 0, len(set))
	for conditionType := range set {
		result = append(result, conditionType)
	}
	sort.Strings(result)
	return result
}

var knownConditionTypes = conditionTypes()

func randomWord(r *rand.Rand) string {
	return fmt.Sprintf("w%d", r.Intn(1000))
}

// NewRandomCondition returns a condition with values from r.
func NewRandomCondition(r *rand.Rand) RandomCondition {
	condition := RandomCondition{
		Type:    knownConditionTypes[r.Intn(len(knownConditionTypes))],
		Status:  []string{"True", "False", "Unknown"}[r.Intn(3)],
		Reason:  randomWord(r),
		Message: "message " + randomWord(r),
	}
	if r.Intn(10) == 0 {
		condition.Type = randomWord(r)
	}
	if r.Intn(10) == 0 {
		condition.Status = randomWord(r)
	}
	if r.Intn(5) == 0 {
		condition.Reason = "Error"
	}
	if r.Intn(5) == 0 {
		condition.Message = ""
	}
	return condition
}

// RandomizeSummaryMetadata sets the metadata fields the summarizers read to values from r: a
// generation that is often 0, a deletion timestamp that is often unset, and conditions in the
// cattle.io/status annotation, sometimes unset or not valid JSON. The other metadata is kept.
func RandomizeSummaryMetadata(r *rand.Rand, meta *metav1.ObjectMeta) {
	meta.Generation = 0
	if r.Intn(2) == 0 {
		meta.Generation = r.Int63n(5) + 1
	}
	meta.DeletionTimestamp = nil
	if r.Intn(4) == 0 {
		deleted := metav1.NewTime(time.Unix(r.Int63n(1<<31), 0))
		meta.DeletionTimestamp = &deleted
	}
	switch r.Intn(4) {
	case 0:
		delete(meta.Annotations, StatusAnnotation)
	case 1:
		setAnnotation(meta, "not json")
	default:
		var conditions []map[string]string
		for range r.Intn(3) {
			condition := NewRandomCondition(r)
			conditions = append(conditions, map[string]string{
				"type": condition.Type, "status": condition.Status, "reason": condition.Reason, "message": condition.Message,
			})
		}
		value, _ := json.Marshal(map[string]any{"conditions": conditions})
		setAnnotation(meta, string(value))
	}
}

func setAnnotation(meta *metav1.ObjectMeta, value string) {
	if meta.Annotations == nil {
		meta.Annotations = map[string]string{}
	}
	meta.Annotations[StatusAnnotation] = value
}
