package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/run"
)

// build returns what Flux makes out of a folder in the repository.
func (c Cluster) build(ctx context.Context, folder string) (string, error) {
	var out bytes.Buffer
	err := c.kubectl(ctx, nil, &out, "kustomize", "--load-restrictor=LoadRestrictionsNone", filepath.Join(c.Repository, filepath.FromSlash(folder)))
	if exit, ok := errors.AsType[*run.ExitError](err); ok {
		// Nobody knows the folder with the copy.
		return "", fmt.Errorf("%s: %s", folder, strings.ReplaceAll(exit.Message, c.Repository+string(filepath.Separator), ""))
	}
	return out.String(), err
}

// file returns the object in a file that somebody has to apply once, before Flux can read
// the repository.
func (c Cluster) file(name string) (map[string]any, error) {
	path := c.files() + "/seed/" + name
	data, err := os.ReadFile(filepath.Join(c.Repository, filepath.FromSlash(path)))
	if err != nil {
		return nil, err
	}
	var object map[string]any
	if err := yaml.Load(data, &object); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return object, nil
}

func parse(files string) (objects []any, err error) {
	err = yaml.Load([]byte(files), &objects, yaml.WithAllDocuments())
	return objects, err
}

// find returns an object by its kind and its name, or nil.
func find(objects []any, kind, name string) any {
	for _, o := range objects {
		if text(o, "kind") == kind && text(o, "metadata", "name") == name {
			return o
		}
	}
	return nil
}

// at returns a field of an object, or nil.
func at(o any, path ...string) any {
	for _, name := range path {
		fields, _ := o.(map[string]any)
		o = fields[name]
	}
	return o
}

func text(o any, path ...string) string {
	s, _ := at(o, path...).(string)
	return s
}

func number(o any, path ...string) int {
	n, _ := at(o, path...).(float64)
	return int(n)
}

func list(o any, path ...string) []any {
	l, _ := at(o, path...).([]any)
	return l
}

// lacks says what is missing until a condition of an object is true, or nothing.
func lacks(who string, o any, condition string) string {
	if o == nil {
		return who + " is not there"
	}
	for _, c := range list(o, "status", "conditions") {
		if text(c, "type") != condition || at(o, "status", "observedGeneration") != at(o, "metadata", "generation") {
			continue
		}
		if text(c, "status") == "True" {
			return ""
		}
		return who + " is not ready: " + text(c, "message")
	}
	return who + " is not ready yet"
}

// merge returns an object in which some fields have another value.
func merge(o any, changes map[string]any) map[string]any {
	merged := map[string]any{}
	fields, _ := o.(map[string]any)
	maps.Copy(merged, fields)
	for name, value := range changes {
		if inner, ok := value.(map[string]any); ok {
			value = merge(merged[name], inner)
		}
		merged[name] = value
	}
	return merged
}
