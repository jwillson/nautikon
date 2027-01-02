package kube

import (
	"maps"

	"go.yaml.in/yaml/v4"
)

// Parse returns the objects in a text with one or more YAML documents.
func Parse(files string) (objects []any, err error) {
	err = yaml.Load([]byte(files), &objects, yaml.WithAllDocuments())
	return objects, err
}

// Find returns an object by its kind and its name, or nil.
func Find(objects []any, kind, name string) any {
	for _, o := range objects {
		if Text(o, "kind") == kind && Text(o, "metadata", "name") == name {
			return o
		}
	}
	return nil
}

// At returns a field of an object, or nil.
func At(o any, path ...string) any {
	for _, name := range path {
		fields, _ := o.(map[string]any)
		o = fields[name]
	}
	return o
}

// Text returns a field that is a text, or nothing.
func Text(o any, path ...string) string {
	s, _ := At(o, path...).(string)
	return s
}

// Number returns a field that is a number, or 0.
func Number(o any, path ...string) int {
	n, _ := At(o, path...).(float64)
	return int(n)
}

// List returns a field that is a list, or nil.
func List(o any, path ...string) []any {
	l, _ := At(o, path...).([]any)
	return l
}

// Lacks says what is missing until a condition of an object is true, or nothing.
func Lacks(who string, o any, condition string) string {
	if o == nil {
		return who + " is not there"
	}
	for _, c := range List(o, "status", "conditions") {
		if Text(c, "type") != condition || At(o, "status", "observedGeneration") != At(o, "metadata", "generation") {
			continue
		}
		if Text(c, "status") == "True" {
			return ""
		}
		return who + " is not ready: " + Text(c, "message")
	}
	return who + " is not ready yet"
}

// Merge returns an object in which some fields have another value.
func Merge(o any, changes map[string]any) map[string]any {
	merged := map[string]any{}
	fields, _ := o.(map[string]any)
	maps.Copy(merged, fields)
	for name, value := range changes {
		if inner, ok := value.(map[string]any); ok {
			value = Merge(merged[name], inner)
		}
		merged[name] = value
	}
	return merged
}
