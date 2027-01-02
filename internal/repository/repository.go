// Package repository makes a site's git repository from a release.
//
// The files of the release are the same at every site. What differs is in the
// folder site, as variables that Flux puts into the other files.
package repository

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jwillson/nautikon/internal/site"
)

// Machines is the folder of a release with what the machines need beside Kubernetes. ktistes
// adds it to their image.
const Machines = "node-image"

// parts are the folders of a release. Anything else in it stays behind.
var parts = []string{"clusters", "platform", Machines}

// Variables returns the values of the site, by the names that a release uses.
// What the site doesn't have is not there.
func Variables(s *site.Site) map[string]string {
	values := map[string]string{
		"SITE_NAME":    s.Name,
		"SITE_ZONE":    s.Zone,
		"SITE_ADMIN":   s.Admin.User,
		"SITE_HOST":    s.Host.Address.String(),
		"SITE_NETWORK": s.Network.Machines.String(),

		"SITE_GIT_URL":     s.URL("git"),
		"SITE_UNSEAL_URL":  s.URL("unseal"),
		"SITE_ALERTS_URL":  s.URL("watchdog"),
		"SITE_NTFY_URL":    s.URL("alerts"),
		"SITE_NTFY_PREFIX": s.AlertsPrefix(),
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
		values[cluster+"NAME"] = c.DisplayName()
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
		addAddresses(values, cluster, c)
	}
	// Scratch files can be lost at any time, so a tier that keeps them is fine.
	const home, scratch = "SITE_STORAGE_FILES_HOME", "SITE_STORAGE_FILES_SCRATCH"
	if values[scratch] == "" && values[home] != "" {
		values[scratch] = values[home]
	}
	return values
}

// TemporaryVariables returns the ones that have another value on the temporary cluster. It
// gets the files of the management cluster, whose addresses have to be free for that one.
func TemporaryVariables(s *site.Site) map[string]string {
	values := map[string]string{}
	addAddresses(values, "SITE_MANAGEMENT_", s.Temporary())
	return values
}

func addAddresses(values map[string]string, cluster string, c site.NamedCluster) {
	for name, address := range c.Addresses {
		values[cluster+"ADDRESS_"+variable(name)] = address.String()
	}
}

func addRange(values map[string]string, name string, r site.Range) {
	if r.IsValid() {
		values[name+"_FIRST"], values[name+"_LAST"] = r.First.String(), r.Last.String()
	}
}

func variable(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// Write makes the folder to, with the files of the release, the site's values
// and the files from the site's secrets. If it fails, it leaves nothing behind.
// It returns the files of the site that the release reads and nobody has made.
func Write(s *site.Site, release string, secrets map[string][]byte, to string) (missing []string, err error) {
	if _, err := os.Lstat(to); err == nil {
		return nil, fmt.Errorf("%s exists already, and nautikon never writes into a folder that is there", to)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	folders := slices.Clone(parts)
	for _, c := range s.InOrder() {
		folders = append(folders, "clusters/"+c.Name)
	}
	for _, part := range folders {
		if info, err := os.Stat(filepath.Join(release, filepath.FromSlash(part))); err != nil || !info.IsDir() {
			return nil, fmt.Errorf("%s has no folder %s, so it is not a release", release, part)
		}
	}

	// Made beside its place and then renamed, so half a repository never
	// looks like a whole one.
	draft, err := os.MkdirTemp(filepath.Dir(to), ".nautikon-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(draft))
		}
	}()
	values := Variables(s)
	c := copier{release, draft, values, nil, map[string]bool{}}
	for _, part := range parts {
		if err := c.copy(part); err != nil {
			return nil, err
		}
	}
	if len(c.unknown) > 0 {
		return nil, errors.Join(c.unknown...)
	}
	if err := writeSite(draft, s, values, secrets); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(c.reads)) {
		if _, err := os.Stat(filepath.Join(draft, filepath.FromSlash(name))); err != nil {
			missing = append(missing, name)
		}
	}
	// MkdirTemp lets only its owner in.
	if err := os.Chmod(draft, 0o755); err != nil {
		return nil, err
	}
	return missing, os.Rename(draft, to)
}

// siteOwned is a file among those of the release that nautikon writes for the
// site. A site's own repository has one, so it can serve as a release too.
var siteOwned = regexp.MustCompile(`^clusters/[^/]+/seed/gitrepository\.yaml$`)

// copier copies a release, and collects what its files need from the site.
type copier struct {
	release, draft string
	values         map[string]string
	unknown        []error         // variables without a value: Flux would put in an empty text
	reads          map[string]bool // files of the site
}

// copy copies one folder of the release.
func (c *copier) copy(part string) error {
	return filepath.WalkDir(filepath.Join(c.release, part), func(from string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(c.release, from)
		if err != nil {
			return err
		}
		to := filepath.Join(c.draft, name)
		if d.IsDir() {
			return os.Mkdir(to, 0o755)
		}
		name = filepath.ToSlash(name)
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not an ordinary file, and a release has only those", name)
		}
		if siteOwned.MatchString(name) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		c.check(name, string(data))
		// Git keeps only whether a file can be run.
		mode := fs.FileMode(0o644)
		if info.Mode()&0o100 != 0 {
			mode = 0o755
		}
		return os.WriteFile(to, data, mode)
	})
}

// reference is a variable of the site as Flux reads it. With a second $ it is
// plain text, and after the name there can be a default.
var reference = regexp.MustCompile(`\$?\$\{(SITE_\w*)([^}]*)\}`)

// siteFile is a file of the site, as a directory of the release reads it.
var siteFile = regexp.MustCompile(`\.\./\.\./(site/[\w./-]+)`)

func (c *copier) check(name, text string) {
	if strings.HasSuffix(name, ".md") {
		return
	}
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, m := range siteFile.FindAllStringSubmatch(line, -1) {
			c.reads[m[1]] = true
		}
		for _, m := range reference.FindAllStringSubmatch(line, -1) {
			if _, ok := c.values[m[1]]; ok || strings.HasPrefix(m[0], "$$") || m[2] != "" {
				continue
			}
			c.unknown = append(c.unknown, fmt.Errorf("%s:%d: the release needs %s, and the site file gives no such value", name, i+1, m[1]))
		}
	}
}
