// Package settings is how nautikon tells its own services what they need to know.
package settings

import (
	"fmt"
	"os"

	"go.yaml.in/yaml/v4"
)

// Text returns the file for a service.
func Text(config any) []byte {
	text, err := yaml.Dump(config)
	if err != nil {
		panic(err) // there is nothing in it that YAML doesn't have
	}
	return text
}

// Read reads such a file.
func Read[T any](path string) (T, error) {
	var config T
	text, err := os.ReadFile(path)
	if err != nil {
		return config, err
	}
	if err := yaml.Load(text, &config, yaml.WithKnownFields()); err != nil {
		return config, fmt.Errorf("%s is not as nautikon wrote it", path) // without the reason, which could show a secret
	}
	return config, nil
}
