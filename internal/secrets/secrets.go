// Package secrets keeps the secrets of a site, in one folder.
//
// The folder has the keys of the site, and the files that go into its git
// repository. The secret ones are encrypted, so that only the cluster that needs
// them can read them. So the keys are all that has to stay secret, and whoever has
// a copy of the folder can build the site again.
package secrets

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"filippo.io/age"
	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
)

// owner is the file with the name of the site that the folder belongs to.
const owner = "site-name"

// The storage cluster's own CA signs the certificates of its object store.
const (
	caSecret = "site/storage/san-ca.sops.yaml"
	caPublic = "site/storage/san-ca.crt"
)

// encrypted are the files that a cluster decrypts, by their cluster.
var encrypted = map[string][]string{
	"storage":  {caSecret, "site/storage/rustfs-root.sops.yaml", "site/storage/consumers.sops.yaml"},
	"platform": {platformToken},
}

// public are the files that everybody may read, and what they have to be.
var public = map[string]string{
	caPublic:     "CERTIFICATE",
	platformCA:   "CERTIFICATE",
	managementCA: "CERTIFICATE",
	verifyingBy:  "PUBLIC KEY",
}

// Make writes the secrets that the folder doesn't have yet, and returns their
// names. It never changes one that is there.
func Make(ctx context.Context, dir string, s *site.Site) ([]string, error) {
	isNew, err := open(dir, s.Name)
	if err != nil {
		return nil, err
	}
	m := maker{dir, s, map[string][]byte{}, map[string]string{}}
	if !isNew {
		if err := m.complete(); err != nil {
			return nil, err
		}
	}
	// Everything is made before the first file is written.
	for _, part := range []func(context.Context) error{m.clusters, m.own, m.ssh, m.storage, m.keeper, m.power, m.images} {
		if err := part(ctx); err != nil {
			return nil, err
		}
	}

	if isNew {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		for name, text := range map[string]string{
			".gitignore": "# The keys in this folder must never get into git.\n*\n",
			owner:        s.Name + "\n",
		} {
			if err := write(dir, name, []byte(text)); err != nil {
				return nil, err
			}
		}
	}
	// The keys come first. What is made from them can be made again.
	made := slices.Sorted(maps.Keys(m.files))
	for _, name := range made {
		if err := write(dir, name, m.files[name]); err != nil {
			return nil, err
		}
	}
	return made, nil
}

// maker collects the files that a folder lacks.
type maker struct {
	dir        string
	site       *site.Site
	files      map[string][]byte
	recipients map[string]string // who can read what nautikon encrypts for a cluster
}

func (m *maker) there(name string) bool {
	_, err := os.Lstat(filepath.Join(m.dir, filepath.FromSlash(name)))
	return err == nil
}

// get returns a file of the folder, or makes it.
func (m *maker) get(name string, generate func() ([]byte, error)) ([]byte, error) {
	if m.there(name) {
		return os.ReadFile(filepath.Join(m.dir, filepath.FromSlash(name)))
	}
	data, err := generate()
	m.files[name] = data
	return data, err
}

func (m *maker) clusters(context.Context) error {
	for cluster := range encrypted {
		name := keyFile(cluster)
		key, err := m.get(name, func() ([]byte, error) { return newKey(cluster, m.site.Name) })
		if err != nil {
			return err
		}
		if m.recipients[cluster], err = recipient(filepath.Join(m.dir, filepath.FromSlash(name)), key); err != nil {
			return err
		}
	}
	return nil
}

func (m *maker) ssh(context.Context) error {
	for name, purpose := range sshKeys {
		if _, err := m.get(sshFile(name), func() ([]byte, error) { return newSSHKey(fmt.Sprintf(purpose, m.site.Name)) }); err != nil {
			return err
		}
	}
	return nil
}

func (m *maker) storage(ctx context.Context) error {
	for name, generate := range generators {
		if _, err := m.get(name, func() ([]byte, error) {
			secret, err := generate(m.site.Name)
			if err != nil {
				return nil, err
			}
			if name == caSecret {
				m.files[caPublic] = []byte(secret.Data["tls.crt"])
			}
			return encrypt(ctx, name, secret, m.recipients["storage"])
		}); err != nil {
			return err
		}
	}
	return nil
}

func keyFile(cluster string) string { return "keys/" + cluster + ".agekey" }

// open checks that the folder is the site's, or that there is none yet.
func open(dir, site string) (isNew bool, err error) {
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return false, fmt.Errorf("others can read %s: chmod 700 %[1]s", dir)
	}
	if len(entries) == 0 {
		return true, nil
	}
	name, err := os.ReadFile(filepath.Join(dir, owner))
	if errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("%s is not a folder that nautikon made for secrets", dir)
	} else if err != nil {
		return false, err
	}
	if is := strings.TrimSpace(string(name)); is != site {
		return false, fmt.Errorf("%s belongs to the site %s, not to %s", dir, is, site)
	}
	return false, nil
}

// complete refuses a folder that has lost something which can't be made again.
func (m *maker) complete() error {
	const advice = "take it from the backup, because a new one wouldn't fit a site that is running"
	for cluster, names := range encrypted {
		for _, name := range names {
			if key := keyFile(cluster); m.there(name) && !m.there(key) {
				return fmt.Errorf("%s is missing, and only it can decrypt %s: %s", key, name, advice)
			}
		}
	}
	pairs := [][2]string{{caPublic, caSecret}, {caSecret, caPublic}, {powerCA, managementCA}}
	for _, c := range m.site.InOrder() {
		ca, key := clusterCA(c.Name), clusterKey(c.Name)
		pairs = append(pairs, [2]string{ca, key}, [2]string{key, ca})
	}
	if m.site.Runs("unseal") {
		pairs = append(pairs, [2]string{unsealerFile, platformToken}, [2]string{keeperCA, platformCA})
	}
	for _, pair := range pairs {
		if !m.there(pair[0]) && m.there(pair[1]) {
			return fmt.Errorf("%s is missing, and it belongs to %s: %s", pair[0], pair[1], advice)
		}
	}
	return nil
}

func newKey(cluster, site string) ([]byte, error) {
	// A kind of key that holds against quantum computers too: git keeps every
	// old file, and so does whoever copies it.
	key, err := age.GenerateHybridIdentity()
	if err != nil {
		return nil, err
	}
	return fmt.Appendf(nil, "# The key with which the %s cluster of %s reads its secrets.\n# public key: %s\n%s\n", cluster, site, key.Recipient(), key), nil
}

func recipient(path string, data []byte) (string, error) {
	keys, err := age.ParseIdentities(bytes.NewReader(data))
	if err != nil || len(keys) != 1 {
		// Without the error: it could show the key.
		return "", fmt.Errorf("%s doesn't hold one age key", path)
	}
	key, ok := keys[0].(*age.HybridIdentity)
	if !ok {
		return "", fmt.Errorf("%s holds another kind of age key", path)
	}
	return key.Recipient().String(), nil
}

// write makes the file at once, so half of it is never there.
func write(dir, name string, data []byte) error {
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	draft, err := os.CreateTemp(dir, ".draft-") // only its owner can read it
	if err != nil {
		return err
	}
	_, err = draft.Write(data)
	if err = errors.Join(err, draft.Sync(), draft.Close()); err == nil {
		err = os.Rename(draft.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(draft.Name()))
	}
	return nil
}

// encrypt returns the secret as a file that only the recipient can read. The
// open text goes straight to sops, and never to a disk.
func encrypt(ctx context.Context, name string, s secret, recipient string) ([]byte, error) {
	text, err := yaml.Dump(s)
	if err != nil {
		return nil, err
	}
	// Neither a file .sops.yaml nor a variable may add another reader.
	var none []string
	for _, v := range os.Environ() {
		if variable, _, _ := strings.Cut(v, "="); strings.HasPrefix(variable, "SOPS_") {
			none = append(none, variable+"=")
		}
	}
	var out bytes.Buffer
	err = run.Run(ctx, run.Cmd{
		Args: []string{"sops", "--config", os.DevNull, "encrypt", "--age", recipient, "--encrypted-regex", "^(data|stringData)$",
			"--input-type", "yaml", "--output-type", "yaml", "--filename-override", name},
		Env:    none,
		Stdin:  bytes.NewReader(text),
		Stdout: &out,
	})
	if errors.Is(err, run.ErrNotFound) {
		return nil, fmt.Errorf("nautikon encrypts with the program sops, from https://github.com/getsops/sops: %w", err)
	} else if err != nil {
		return nil, fmt.Errorf("encrypting %s: %w", name, err)
	}
	return out.Bytes(), checkEncrypted(name, out.Bytes())
}

// has says what is wrong with a folder that has to hold the secrets of the site.
func has(dir, site string) error {
	isNew, err := open(dir, site)
	if err == nil && isNew {
		return fmt.Errorf("%s has no secrets yet: make them with nautikon secrets", dir)
	}
	return err
}

// load returns a file that Make made.
func load(dir, site, name string) ([]byte, error) {
	if err := has(dir, site); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if errors.Is(err, fs.ErrNotExist) { // the folder can be older than this kind of file
		err = fmt.Errorf("%w. nautikon secrets makes what is missing", err)
	}
	return data, err
}

// Read returns the files for the site's git repository, which everybody who
// reads the repository will see.
func Read(dir, site string) (map[string][]byte, error) {
	if err := has(dir, site); err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	err := filepath.WalkDir(filepath.Join(dir, "site"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s in %s is not an ordinary file", name, dir)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[name] = data
		return check(name, data)
	})
	return files, err
}

// check makes sure that a file is no secret that everybody could read.
func check(name string, data []byte) error {
	for _, names := range encrypted {
		if slices.Contains(names, name) {
			return checkEncrypted(name, data)
		}
	}
	kind, ok := public[name]
	if !ok {
		return fmt.Errorf("nautikon doesn't know this file, and it could be a secret: %s", name)
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != kind || len(bytes.TrimSpace(rest)) != 0 || !bytes.HasPrefix(data, []byte("-----BEGIN ")) {
		return fmt.Errorf("%s has to be a %s, and nothing else", name, map[string]string{"CERTIFICATE": "certificate", "PUBLIC KEY": "public key"}[kind])
	}
	return nil
}

func checkEncrypted(name string, data []byte) error {
	var file struct {
		Data       map[string]string `yaml:"data"`
		StringData map[string]string `yaml:"stringData"`
		SOPS       struct {
			MAC string `yaml:"mac"`
		} `yaml:"sops"`
	}
	bad := fmt.Errorf("%s is not encrypted with sops, and everybody who reads the site's repository would see it", name)
	// Without yaml's error: it could show the secret.
	if err := yaml.Load(data, &file); err != nil || file.SOPS.MAC == "" || len(file.Data)+len(file.StringData) == 0 {
		return bad
	}
	for _, values := range []map[string]string{file.Data, file.StringData} {
		for _, value := range values {
			if !strings.HasPrefix(value, "ENC[AES256_GCM,") {
				return bad
			}
		}
	}
	return nil
}
