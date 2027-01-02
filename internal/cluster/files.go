package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/run"
)

// build returns what Flux makes out of a folder in the repository.
func (c Cluster) build(ctx context.Context, folder string) (string, error) {
	var out bytes.Buffer
	err := c.Do(ctx, nil, &out, "kustomize", "--load-restrictor=LoadRestrictionsNone", filepath.Join(c.Repository, filepath.FromSlash(folder)))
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
