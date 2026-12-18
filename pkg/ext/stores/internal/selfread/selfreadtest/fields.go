package selfreadtest

import (
	"reflect"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// FieldPaths returns the JSON paths of the leaf fields of typ, leaving out the object metadata.
// Maps are leaves.
func FieldPaths(typ reflect.Type, prefix string) []string {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
		if typ.Kind() == reflect.Slice {
			prefix = strings.TrimSuffix(prefix, ".") + "[]."
		}
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return []string{strings.TrimSuffix(prefix, ".")}
	}
	var paths []string
	for i := range typ.NumField() {
		field := typ.Field(i)
		if field.Type == reflect.TypeOf(metav1.TypeMeta{}) || field.Type == reflect.TypeOf(metav1.ObjectMeta{}) {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		paths = append(paths, FieldPaths(field.Type, prefix+name+".")...)
	}
	return paths
}

// Prefixed returns names with prefix added to each.
func Prefixed(prefix string, names []string) []string {
	result := make([]string, 0, len(names))
	for _, name := range names {
		result = append(result, prefix+name)
	}
	return result
}

// Concat returns the items of every list in one list.
func Concat(lists ...[]string) []string {
	var result []string
	for _, list := range lists {
		result = append(result, list...)
	}
	return result
}

// SecretValue is set on every source field the types must not return.
const SecretValue = "must-not-be-returned"
