// Package selfread holds the shared code of the SelfCluster, SelfProject and SelfNamespace stores.
// Each store serves a fixed set of fields from Rancher's caches, and returns only the objects the
// caller may get or list.
package selfread

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/rancher/steve/pkg/accesscontrol"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/tools/cache"
)

const (
	// RetryAfterSeconds is the Retry-After sent with a 503 for a state that ends on its own.
	RetryAfterSeconds = 5

	// FieldName, FieldNamespace, FieldDisplayName and FieldClusterName are the field labels the
	// stores support in field selectors.
	FieldName        = "metadata.name"
	FieldNamespace   = "metadata.namespace"
	FieldDisplayName = "spec.displayName"
	FieldClusterName = "spec.clusterName"
)

// ClustersGR, ProjectsGR and namespacesGR are the resources whose grants the stores check.
var (
	ClustersGR   = schema.GroupResource{Group: "management.cattle.io", Resource: "clusters"}
	ProjectsGR   = schema.GroupResource{Group: "management.cattle.io", Resource: "projects"}
	namespacesGR = schema.GroupResource{Resource: "namespaces"}
)

// Unavailable returns a 503 error. With retry, it carries Retry-After.
func Unavailable(message string, retry bool) error {
	status := metav1.Status{
		Status:  metav1.StatusFailure,
		Code:    http.StatusServiceUnavailable,
		Reason:  metav1.StatusReasonServiceUnavailable,
		Message: message,
	}
	if retry {
		status.Details = &metav1.StatusDetails{RetryAfterSeconds: RetryAfterSeconds}
	}
	return &apierrors.StatusError{ErrStatus: status}
}

// ReadRequest holds what every read needs: the caller and the access set of the caller.
type ReadRequest struct {
	User      user.Info
	AccessSet *accesscontrol.AccessSet
}

// Begin starts a request on a store: it checks that the caches the store reads have synced, and
// finds the caller and the caller's access set.
func Begin(ctx context.Context, gr schema.GroupResource, synced []cache.InformerSynced,
	asl accesscontrol.AccessSetLookup) (*ReadRequest, error) {
	for _, hasSynced := range synced {
		if !hasSynced() {
			return nil, Unavailable(fmt.Sprintf("%s: caches are not synced yet", gr.String()), true)
		}
	}

	userInfo, ok := request.UserFrom(ctx)
	if !ok {
		return nil, apierrors.NewInternalError(errors.New("no user in the request context"))
	}

	return &ReadRequest{User: userInfo, AccessSet: asl.AccessFor(userInfo)}, nil
}

// Grants is the set of objects of one resource an access set grants get or list on.
type Grants struct {
	all        bool
	names      map[string]bool
	namespaces map[string]*Grants
}

func newGrants() *Grants {
	return &Grants{names: map[string]bool{}, namespaces: map[string]*Grants{}}
}

func (g *Grants) add(name string) {
	if name == accesscontrol.All {
		g.all = true
		return
	}
	g.names[name] = true
}

func (g *Grants) namespace(namespace string) *Grants {
	ns, ok := g.namespaces[namespace]
	if !ok {
		ns = newGrants()
		g.namespaces[namespace] = ns
	}
	return ns
}

// Allows reports whether the object namespace/name is in the set. Grants in every namespace apply
// to all namespaces.
func (g *Grants) Allows(namespace, name string) bool {
	if g.all || g.names[name] {
		return true
	}
	if ns, ok := g.namespaces[namespace]; ok {
		return ns.all || ns.names[name]
	}
	return false
}

// ReadGrants returns the objects of gr that accessSet grants get or list on, named or not. For a
// cluster-scoped resource only grants in every namespace count.
func ReadGrants(accessSet *accesscontrol.AccessSet, gr schema.GroupResource, namespaced bool) *Grants {
	result := newGrants()
	for _, verb := range []string{"get", "list"} {
		for _, access := range accessSet.AccessListFor(verb, gr) {
			switch {
			case access.Namespace == accesscontrol.All:
				result.add(access.ResourceName)
			case namespaced:
				result.namespace(access.Namespace).add(access.ResourceName)
			}
		}
	}
	return result
}

// namespaceVerbs are the verbs discovery lists for core namespaces.
var namespaceVerbs = []string{"create", "delete", "get", "list", "patch", "update", "watch"}

// VisibleNamespaces returns the namespaces Steve lists for accessSet. When accessSet has a grant on
// namespaces for any verb, in every namespace, those are what list covers: all of them for an
// unnamed list, else the names of named list and get grants. Otherwise they are the namespaces the
// caller has a get or list grant in, for any resource.
func VisibleNamespaces(accessSet *accesscontrol.AccessSet) *Grants {
	byVerb := accesscontrol.AccessListByVerb{}
	for _, verb := range namespaceVerbs {
		var list accesscontrol.AccessList
		for _, access := range accessSet.AccessListFor(verb, namespacesGR) {
			if access.Namespace == accesscontrol.All {
				list = append(list, access)
			}
		}
		if len(list) > 0 {
			byVerb[verb] = list
		}
	}

	result := newGrants()
	if len(byVerb) == 0 {
		for _, name := range accessSet.Namespaces() {
			result.add(name)
		}
		return result
	}
	for _, resources := range byVerb.Granted("list") {
		if resources.All {
			result.all = true
		}
		for name := range resources.Names {
			result.add(name)
		}
	}
	return result
}

// GettableNamespaces returns the namespaces accessSet grants get on, as Steve's namespace formatter
// checks it.
func GettableNamespaces(accessSet *accesscontrol.AccessSet) *Grants {
	result := newGrants()
	for _, access := range accessSet.AccessListFor("get", namespacesGR) {
		if access.Namespace == accesscontrol.All || access.Namespace == "" {
			result.add(access.ResourceName)
		}
	}
	return result
}

// ListOptions are the parts of a list request the stores apply.
type ListOptions struct {
	Labels labels.Selector
	Fields fields.Selector
	// Limit is the most items a page holds. 0 means no limit.
	Limit int64
	// After is the key of the last item the previous page returned, from the continue token, or nil
	// for the first page.
	After *Key
}

// ParseListOptions checks a list request. The stores serve lists from caches only, and have no list
// resource version, so they refuse a version other than "" and "0", with or without a match: a
// version without a match means "not older than". namespace is the request's namespace.
func ParseListOptions(options *metainternalversion.ListOptions, namespaced bool, namespace string) (ListOptions, error) {
	result := ListOptions{Labels: labels.Everything(), Fields: fields.Everything()}
	if options == nil {
		return result, nil
	}
	if err := checkResourceVersion("list", options.ResourceVersion); err != nil {
		return result, err
	}
	if options.LabelSelector != nil {
		result.Labels = options.LabelSelector
	}
	if options.FieldSelector != nil {
		result.Fields = options.FieldSelector
	}
	if options.Limit > 0 {
		result.Limit = options.Limit
	}
	if options.Continue != "" {
		after, err := decodeContinue(options.Continue, namespaced, namespace)
		if err != nil {
			return result, err
		}
		result.After = after
	}
	return result, nil
}

// CheckGetOptions checks a get request. The stores serve objects from caches only, so they refuse a
// version other than "" and "0": any other version asks for an object not older than that version.
// Getters call it before any lookup, so the error doesn't depend on whether the object exists or
// the caller can see it.
func CheckGetOptions(options *metav1.GetOptions) error {
	if options == nil {
		return nil
	}
	return checkResourceVersion("get", options.ResourceVersion)
}

// checkResourceVersion returns a BadRequest error when a get or list request, given by verb, asks
// for a resourceVersion other than "" and "0".
func checkResourceVersion(verb, version string) error {
	if version == "" || version == "0" {
		return nil
	}
	return apierrors.NewBadRequest(fmt.Sprintf(`%s requests support only resourceVersion "" or "0", not %q`,
		verb, version))
}

// ConvertFieldLabel converts a field label as a field label conversion function does: it accepts
// metadata.name, metadata.namespace and the supported fields.
func ConvertFieldLabel(label, value string, supported ...string) (string, string, error) {
	switch label {
	case FieldName, FieldNamespace:
		return label, value, nil
	}
	for _, field := range supported {
		if label == field {
			return label, value, nil
		}
	}
	return "", "", fmt.Errorf("field label not supported: %s", label)
}

// Age returns how long ago timestamp was, as kubectl prints it.
func Age(timestamp metav1.Time) string {
	if timestamp.IsZero() {
		return "<unknown>"
	}
	return duration.HumanDuration(time.Since(timestamp.Time))
}
