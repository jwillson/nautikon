package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type machine struct {
	Name  string `yaml:"name"`
	Runs  bool   `yaml:"runs,omitempty"`
	Count int    `yaml:"count,omitempty"`
}

type config struct {
	Secret   string            `yaml:"secret"`
	Machines []machine         `yaml:"machines"`
	Names    map[string]string `yaml:"names"`
}

func TestReadGivesWhatTextHas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	want := config{"-----BEGIN KEY-----\nAA==\n-----END KEY-----\n", []machine{{"a", true, 3}, {"on", false, 0}}, map[string]string{"no": "1e3", "b": "192.0.2.1"}}
	if err := os.WriteFile(path, Text(want), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Read[config](path); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, want)
	}
}

// The file has secrets, and the log of a service is no place for them.
func TestAnotherFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, text := range []string{"secert: tk_1\n", "machines: [{runs: tk_1}]\n", "secret: [tk_1\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read[config](path); err == nil || strings.Contains(err.Error(), "tk_1") || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: got %v", text, err)
		}
	}
	if _, err := Read[config](path + "x"); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("got %v", err)
	}
}
