// Package repository makes a site's git repository from a release.
//
// The files of the release are the same at every site. What differs is in the
// folder site, as variables that Flux puts into the other files.
package repository

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/site"
)

// parts are the folders of a release. Anything else in it stays behind.
var parts = []string{"clusters", "platform"}

// Variables returns the values of the site, by the names that a release uses.
// What the site doesn't have is not there.
func Variables(s *site.Site) map[string]string {
	values := map[string]string{
		"SITE_NAME":    s.Name,
		"SITE_ZONE":    s.Zone,
		"SITE_ADMIN":   s.Admin.User,
		"SITE_HOST":    s.Host.Address.String(),
		"SITE_NETWORK": s.Network.Machines.String(),
	}
	if s.Services.Gateway.IsValid() {
		values["SITE_GATEWAY"] = s.Services.Gateway.String()
	}
	if s.Services.Keeper.IsValid() {
		values["SITE_KEEPER"] = s.Services.Keeper.String()
	}
	if storage := s.Network.Storage; storage.Network.IsValid() {
		values["SITE_STORAGE_NETWORK"] = storage.Network.String()
		addRange(values, "SITE_STORAGE_NETWORK_PODS", storage.Pods)
		if storage.Fixed.IsValid() {
			values["SITE_STORAGE_NETWORK_FIXED"] = storage.Fixed.String()
		}
	}
	for _, c := range s.InOrder() {
		cluster := "SITE_" + variable(c.Name) + "_"
		values[cluster+"API"] = c.API.String()
		values[cluster+"PODS"] = c.Pods.String()
		values[cluster+"SERVICES"] = c.Services.String()
		addRange(values, cluster+"POOL", c.LoadBalancers)
		nodes := make([]string, len(c.Machines))
		for i, m := range c.Machines {
			nodes[i] = m.Address.String()
			if m.Role == site.File {
				values[cluster+"FILES_"+variable(m.Tier)] = m.StorageAddress.String()
			}
		}
		values[cluster+"NODES"] = strings.Join(nodes, ",")
		for name, address := range c.Addresses {
			values[cluster+"ADDRESS_"+variable(name)] = address.String()
		}
	}
	return values
}

func addRange(values map[string]string, name string, r site.Range) {
	if r.IsValid() {
		values[name+"_FIRST"], values[name+"_LAST"] = r.First.String(), r.Last.String()
	}
}

func variable(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// Write makes the folder to, with the files of the release and the site's
// values. If it fails, it leaves nothing behind.
func Write(s *site.Site, release, to string) (err error) {
	if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("%s exists already, and nautikon never writes into a folder that is there", to)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, part := range parts {
		if info, err := os.Stat(filepath.Join(release, part)); err != nil || !info.IsDir() {
			return fmt.Errorf("%s has no folder %s, so it is not a release", release, part)
		}
	}

	// Made beside its place and then renamed, so half a repository never
	// looks like a whole one.
	draft, err := os.MkdirTemp(filepath.Dir(to), ".nautikon-")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(draft))
		}
	}()
	values := Variables(s)
	var missing []error
	for _, part := range parts {
		found, err := copyPart(release, part, draft, values)
		if err != nil {
			return err
		}
		missing = append(missing, found...)
	}
	if len(missing) > 0 {
		return errors.Join(missing...)
	}
	if err := writeSite(filepath.Join(draft, "site"), values); err != nil {
		return err
	}
	// MkdirTemp lets only its owner in.
	if err := os.Chmod(draft, 0o755); err != nil {
		return err
	}
	return os.Rename(draft, to)
}

// copyPart copies one folder of the release. It returns an error for every
// variable in it that has no value: Flux would put in an empty text instead.
func copyPart(release, part, draft string, values map[string]string) (missing []error, err error) {
	err = filepath.WalkDir(filepath.Join(release, part), func(from string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(release, from)
		if err != nil {
			return err
		}
		to := filepath.Join(draft, name)
		if d.IsDir() {
			return os.Mkdir(to, 0o755)
		}
		name = filepath.ToSlash(name)
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not an ordinary file, and a release has only those", name)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		missing = append(missing, check(name, string(data), values)...)
		// Git keeps only whether a file can be run.
		mode := fs.FileMode(0o644)
		if info.Mode()&0o100 != 0 {
			mode = 0o755
		}
		return os.WriteFile(to, data, mode)
	})
	return missing, err
}

// reference is a variable of the site as Flux reads it. With a second $ it is
// plain text, and after the name there can be a default.
var reference = regexp.MustCompile(`\$?\$\{(SITE_\w*)([^}]*)\}`)

func check(name, text string, values map[string]string) []error {
	if strings.HasSuffix(name, ".md") {
		return nil
	}
	var missing []error
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, m := range reference.FindAllStringSubmatch(line, -1) {
			if _, ok := values[m[1]]; ok || strings.HasPrefix(m[0], "$$") || m[2] != "" {
				continue
			}
			missing = append(missing, fmt.Errorf("%s:%d: the release needs %s, and the site file gives no such value", name, i+1, m[1]))
		}
	}
	return missing
}

const header = "# Written by nautikon from the site file. Change the site file instead.\n"

// writeSite writes the folder that Flux reads the site's values from.
func writeSite(dir string, values map[string]string) error {
	type metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	}
	documents := map[string]any{
		"kustomization.yaml": struct {
			APIVersion string   `yaml:"apiVersion"`
			Kind       string   `yaml:"kind"`
			Resources  []string `yaml:"resources"`
		}{"kustomize.config.k8s.io/v1beta1", "Kustomization", []string{"site.yaml"}},
		"site.yaml": struct {
			APIVersion string            `yaml:"apiVersion"`
			Kind       string            `yaml:"kind"`
			Metadata   metadata          `yaml:"metadata"`
			Data       map[string]string `yaml:"data"`
		}{"v1", "ConfigMap", metadata{"site", "flux-system"}, values},
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	for name, document := range documents {
		data, err := yaml.Dump(document)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), append([]byte(header), data...), 0o644); err != nil {
			return err
		}
	}
	return nil
}
