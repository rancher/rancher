package selfread

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// continueVersion is the version of the continue token format. A token of another version is
// refused.
const continueVersion = 1

// Key is the position of an item in list order: lists are sorted by namespace, then by name.
// Names are unique within a namespace, so the order is total.
type Key struct {
	Namespace string
	Name      string
}

func (k Key) less(other Key) bool {
	if k.Namespace != other.Namespace {
		return k.Namespace < other.Namespace
	}
	return k.Name < other.Name
}

// ObjectKey returns the key of obj.
func ObjectKey[T metav1.Object](obj T) Key {
	return Key{Namespace: obj.GetNamespace(), Name: obj.GetName()}
}

// continueToken is the JSON form of a continue token: the key of the last item a page returned.
type continueToken struct {
	Version   int    `json:"v"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// encodeContinue returns the continue token for a page whose last item has key: base64url, without
// padding, of the token's JSON.
func encodeContinue(key Key) (string, error) {
	data, err := json.Marshal(continueToken{Version: continueVersion, Namespace: key.Namespace, Name: key.Name})
	if err != nil {
		return "", fmt.Errorf("encoding continue token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

// decodeContinue returns the key a continue token holds. It returns a BadRequest error, as
// kube-apiserver does for a token it can't parse, when the token is invalid or holds a key no item
// of the request can have.
func decodeContinue(value string, namespaced bool, namespace string) (*Key, error) {
	invalid := func(format string, args ...any) error {
		return apierrors.NewBadRequest("invalid continue token: " + fmt.Sprintf(format, args...))
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil, invalid("%v", err)
	}
	var token continueToken
	if err := json.Unmarshal(data, &token); err != nil {
		return nil, invalid("%v", err)
	}
	if token.Version != continueVersion {
		return nil, invalid("unknown version %d", token.Version)
	}
	if errs := validation.IsDNS1123Subdomain(token.Name); len(errs) > 0 {
		return nil, invalid("name %q: %s", token.Name, strings.Join(errs, "; "))
	}
	switch {
	case !namespaced:
		if token.Namespace != "" {
			return nil, invalid("namespace %q for a cluster-scoped resource", token.Namespace)
		}
	case namespace != "" && token.Namespace != namespace:
		return nil, invalid("namespace %q in a request for namespace %q", token.Namespace, namespace)
	default:
		if errs := validation.IsDNS1123Subdomain(token.Namespace); len(errs) > 0 {
			return nil, invalid("namespace %q: %s", token.Namespace, strings.Join(errs, "; "))
		}
	}
	return &Key{Namespace: token.Namespace, Name: token.Name}, nil
}

// Page sorts items by key and returns the page opts asks for: the items after opts.After, at most
// opts.Limit of them when it is greater than 0. When more items follow the page, it also returns the
// continue token of the next page. Items must already be the visible ones that match the selectors,
// so hidden items never count toward the limit. Page sorts the items slice in place; it doesn't
// change the items.
func Page[T any](items []T, key func(T) Key, opts ListOptions) ([]T, string, error) {
	sort.Slice(items, func(i, j int) bool { return key(items[i]).less(key(items[j])) })

	start := 0
	if opts.After != nil {
		after := *opts.After
		start = sort.Search(len(items), func(i int) bool { return after.less(key(items[i])) })
	}
	page := items[start:]
	if opts.Limit <= 0 || int64(len(page)) <= opts.Limit {
		return page, "", nil
	}
	page = page[:opts.Limit]
	token, err := encodeContinue(key(page[len(page)-1]))
	if err != nil {
		return nil, "", apierrors.NewInternalError(err)
	}
	return page, token, nil
}
