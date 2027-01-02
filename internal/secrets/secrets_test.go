package secrets

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
)

// example is the site of the example, with what a test changes.
func example(t *testing.T, change ...func(*site.Site)) *site.Site {
	t.Helper()
	s, err := site.Read("../site/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range change {
		f(s)
	}
	return s
}

// first is a folder with the secrets of the example. To make one takes a while.
var first = sync.OnceValues(func() (dir string, err error) {
	s, err := site.Read("../site/example.yaml")
	if err != nil {
		return "", err
	}
	parent, err := os.MkdirTemp("", "nautikon-")
	if err != nil {
		return "", err
	}
	dir = filepath.Join(parent, "secrets")
	_, err = Make(context.Background(), dir, s)
	return dir, err
})

func TestMain(m *testing.M) {
	code := m.Run()
	if dir, err := first(); err == nil {
		err = os.RemoveAll(filepath.Dir(dir))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}
	os.Exit(code)
}

// made returns a folder with the secrets of the example: a copy of the first one, or a
// new one if the test changes the site.
func made(t *testing.T, change ...func(*site.Site)) string {
	t.Helper()
	if err := run.Run(t.Context(), run.Cmd{Args: []string{"sops", "--version"}}); errors.Is(err, run.ErrNotFound) {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("there is no sops here")
	}
	dir := filepath.Join(t.TempDir(), "secrets")
	if len(change) == 0 {
		from, err := first()
		if err == nil {
			err = run.Run(t.Context(), run.Cmd{Args: []string{"cp", "--archive", from, dir}})
		}
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	if _, err := Make(t.Context(), dir, example(t, change...)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// content returns every file in a folder.
func content(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		found[filepath.ToSlash(name)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// decrypt reads a secret as the cluster does, with the cluster's own key.
func decrypt(t *testing.T, dir, name, cluster string) (secret, error) {
	t.Helper()
	var out bytes.Buffer
	err := run.Run(t.Context(), run.Cmd{
		Args:   []string{"sops", "decrypt", filepath.Join(dir, filepath.FromSlash(name))},
		Env:    []string{"SOPS_AGE_KEY_FILE=" + filepath.Join(dir, "keys", cluster+".agekey")},
		Stdout: &out,
	})
	if err != nil {
		return secret{}, err
	}
	var s secret
	if err := yaml.Load(out.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	return s, nil
}

func TestTheStorageClusterCanReadItsSecrets(t *testing.T) {
	t.Parallel()
	dir := made(t)
	tests := []struct {
		file, namespace, name, kind string
		keys                        map[string]string // and the form of the value
	}{
		{"site/storage/san-ca.sops.yaml", "cert-manager", "san-ca", "kubernetes.io/tls", map[string]string{"tls.crt": "^-----BEGIN CERTIFICATE", "tls.key": "^-----BEGIN PRIVATE KEY"}},
		{"site/storage/rustfs-root.sops.yaml", "san-object", "rustfs-root", "Opaque", map[string]string{"RUSTFS_ACCESS_KEY": "^[0-9a-f]{20}$", "RUSTFS_SECRET_KEY": "^[A-Za-z0-9_-]{40}$"}},
		{"site/storage/consumers.sops.yaml", "san-object", "san-object-consumers", "Opaque", map[string]string{
			"PLATFORM_AK": "^[0-9a-f]{20}$", "PLATFORM_SK": "^[A-Za-z0-9_-]{40}$", "SITE_IMAGES_AK": "^[0-9a-f]{20}$", "SITE_IMAGES_SK": "^[A-Za-z0-9_-]{40}$",
		}},
	}
	values := map[string]bool{}
	for _, test := range tests {
		got, err := decrypt(t, dir, test.file, "storage")
		if err != nil {
			t.Fatalf("%s: %v", test.file, err)
		}
		if got.Kind != "Secret" || got.Type != test.kind || got.Metadata.Name != test.name || got.Metadata.Namespace != test.namespace {
			t.Errorf("%s is %s %s %v", test.file, got.Kind, got.Type, got.Metadata)
		}
		if !slices.Equal(slices.Sorted(maps.Keys(got.Data)), slices.Sorted(maps.Keys(test.keys))) {
			t.Errorf("%s has %v", test.file, slices.Sorted(maps.Keys(got.Data)))
		}
		text := content(t, dir)[test.file]
		for key, form := range test.keys {
			value := got.Data[key]
			if !regexp.MustCompile(form).MatchString(value) {
				t.Errorf("%s in %s has the wrong form", key, test.file)
			}
			if values[value] {
				t.Errorf("%s in %s is the same as another", key, test.file)
			}
			values[value] = true
			if strings.Contains(text, value) {
				t.Errorf("%s is readable in %s", key, test.file)
			}
		}
		if _, err := decrypt(t, dir, test.file, "platform"); err == nil {
			t.Errorf("the platform cluster can read %s", test.file)
		}
	}
}

func TestTheStorageCA(t *testing.T) {
	t.Parallel()
	dir := made(t)
	got, err := decrypt(t, dir, "site/storage/san-ca.sops.yaml", "storage")
	if err != nil {
		t.Fatal(err)
	}
	public := content(t, dir)["site/storage/san-ca.crt"]
	if got.Data["tls.crt"] != public {
		t.Error("the public file is another certificate")
	}
	// It fails if the key belongs to another certificate.
	if _, err := tls.X509KeyPair([]byte(public), []byte(got.Data["tls.key"])); err != nil {
		t.Error(err)
	}
	block, _ := pem.Decode([]byte(public))
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if !ca.IsCA || !ca.BasicConstraintsValid || !ca.MaxPathLenZero || ca.KeyUsage != x509.KeyUsageCertSign|x509.KeyUsageCRLSign {
		t.Errorf("it can't be a CA for servers alone: %+v", ca)
	}
	if ca.Subject.CommonName != "example storage CA" {
		t.Errorf("its name is %s", ca.Subject.CommonName)
	}
	if years := time.Until(ca.NotAfter).Hours() / 24 / 365; years < 9.9 || years > 10.1 || ca.NotBefore.After(time.Now()) {
		t.Errorf("valid from %s to %s", ca.NotBefore, ca.NotAfter)
	}
	if key, ok := ca.PublicKey.(*ecdsa.PublicKey); !ok || key.Curve != elliptic.P256() {
		t.Errorf("its key is %T", ca.PublicKey)
	}
}

func TestOnlyTheOwnerCanReadTheFolder(t *testing.T) {
	t.Parallel()
	dir := made(t)
	if got := content(t, dir)[".gitignore"]; !strings.HasSuffix(got, "\n*\n") {
		t.Errorf(".gitignore is %q", got)
	}
	for name, want := range map[string]fs.FileMode{"": 0o700, "keys/storage.agekey": 0o600, "keys/platform.agekey": 0o600, "keys/login.ssh": 0o600} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%q has the mode %o", name, info.Mode().Perm())
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Make(t.Context(), dir, example(t)); err == nil || !strings.Contains(err.Error(), "others can read") {
		t.Errorf("got %v", err)
	}
}

func TestEachMachineAndClusterHasAnSSHKey(t *testing.T) {
	t.Parallel()
	dir := made(t)
	public := map[string]bool{}
	for _, name := range []string{"login", "gateway", "keeper", "management", "storage", "platform"} {
		key, err := SSH(dir, "example", name)
		if err != nil {
			t.Fatal(err)
		}
		// ssh itself reads it too, and sees the same key.
		path := filepath.Join(dir, "keys", name+".ssh")
		var out strings.Builder
		if err := run.Run(t.Context(), run.Cmd{Args: []string{"ssh-keygen", "-y", "-P", "", "-f", path}, Stdout: &out}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Fields(out.String()); len(got) < 2 || got[0] != "ssh-ed25519" || got[0]+" "+got[1] != key.Public {
			t.Errorf("%s: nautikon reads %q, and ssh %q", name, key.Public, got)
		}
		if got := content(t, dir)["keys/"+name+".ssh"]; key.Private != got {
			t.Errorf("%s: it is not what the file has", name)
		}
		public[key.Public] = true
	}
	if len(public) != 6 {
		t.Errorf("there are only %d different keys", len(public))
	}
}

func TestTheSSHKeysOfAnotherSite(t *testing.T) {
	t.Parallel()
	if _, err := SSH(made(t), "other", "login"); err == nil || !strings.Contains(err.Error(), "belongs to the site example, not to other") {
		t.Errorf("got %v", err)
	}
	if _, err := SSH(filepath.Join(t.TempDir(), "none"), "example", "login"); err == nil || !strings.Contains(err.Error(), "make them with nautikon secrets") {
		t.Errorf("got %v", err)
	}
}

func TestAnSSHKeyThatIsNone(t *testing.T) {
	t.Parallel()
	dir := made(t)
	path := filepath.Join(dir, "keys", "login.ssh")
	if err := os.WriteFile(path, []byte("hunter2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SSH(dir, "example", "login"); err == nil || !strings.Contains(err.Error(), path+" doesn't hold an ssh key") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("got %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// The folder can be older than this kind of key.
	if _, err := SSH(dir, "example", "login"); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "nautikon secrets makes what is missing") {
		t.Errorf("got %v", err)
	}
}

func TestMakeKeepsWhatIsThere(t *testing.T) {
	t.Parallel()
	dir := made(t)
	before := content(t, dir)
	names, err := Make(t.Context(), dir, example(t))
	if err != nil || len(names) != 0 {
		t.Errorf("made %v, %v", names, err)
	}
	if !maps.Equal(content(t, dir), before) {
		t.Error("something changed")
	}

	// A later release can need more.
	const name = "site/storage/consumers.sops.yaml"
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	if names, err = Make(t.Context(), dir, example(t)); err != nil || !slices.Equal(names, []string{name}) {
		t.Errorf("made %v, %v", names, err)
	}
	after := content(t, dir)
	delete(after, name)
	delete(before, name)
	if !maps.Equal(after, before) {
		t.Error("something else changed")
	}
}

// What is lost can't be made again: a new one wouldn't fit a running site.
func TestHalfOfAPairIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ lost, want string }{
		{"keys/storage.agekey", "keys/storage.agekey is missing, and only it can decrypt site/storage/san-ca.sops.yaml"},
		{"site/storage/san-ca.crt", "site/storage/san-ca.crt is missing, and it belongs to site/storage/san-ca.sops.yaml"},
		{"site/storage/san-ca.sops.yaml", "site/storage/san-ca.sops.yaml is missing, and it belongs to site/storage/san-ca.crt"},
		{"keys/unsealer.yaml", "keys/unsealer.yaml is missing, and it belongs to site/platform/unsealer-token.sops.yaml"},
		{"keys/keeper-ca.pem", "keys/keeper-ca.pem is missing, and it belongs to site/platform/unsealer-ca.crt"},
		{"keys/power-ca.pem", "keys/power-ca.pem is missing, and it belongs to site/management/bmc-ca.crt"},
		{"keys/management-ca.pem", "keys/management-ca.pem is missing, and it belongs to keys/management-encryption"},
		{"keys/platform-encryption", "keys/platform-encryption is missing, and it belongs to keys/platform-ca.pem"},
	} {
		dir := made(t)
		if err := os.Remove(filepath.Join(dir, test.lost)); err != nil {
			t.Fatal(err)
		}
		before := content(t, dir)
		if _, err := Make(t.Context(), dir, example(t)); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("got %v, want %s", err, test.want)
		}
		if !maps.Equal(content(t, dir), before) {
			t.Error("something changed")
		}
	}
}

func TestTheFolderOfAnotherSite(t *testing.T) {
	t.Parallel()
	dir := made(t)
	if _, err := Make(t.Context(), dir, example(t, func(s *site.Site) { s.Name = "second" })); err == nil || !strings.Contains(err.Error(), "belongs to the site example, not to second") {
		t.Errorf("got %v", err)
	}
	if _, err := Read(dir, "second"); err == nil || !strings.Contains(err.Error(), "belongs to the site example, not to second") {
		t.Errorf("got %v", err)
	}
}

func TestAFolderWithSomethingElse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Make(t.Context(), dir, example(t)); err == nil || !strings.Contains(err.Error(), "is not a folder that nautikon made for secrets") {
		t.Errorf("got %v", err)
	}
	if got := content(t, dir); len(got) != 1 {
		t.Errorf("got %v", got)
	}
}

// Variables for sops could add somebody who can read the secrets.
func TestTheEnvironmentAddsNoReader(t *testing.T) {
	t.Setenv("SOPS_AGE_RECIPIENTS", "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p")
	t.Setenv("SOPS_PGP_FP", "85D77543B3D624B63CEA9E6DBC17301B491B3F21")
	dir := made(t, func(*site.Site) {}) // a new one
	for name, text := range content(t, dir) {
		if !strings.HasSuffix(name, ".sops.yaml") {
			continue
		}
		var file struct {
			SOPS map[string]any `yaml:"sops"`
		}
		if err := yaml.Load([]byte(text), &file); err != nil {
			t.Fatal(err)
		}
		for kind, readers := range file.SOPS {
			if list, ok := readers.([]any); ok && (kind != "age" || len(list) != 1) {
				t.Errorf("%s has %d readers of the kind %s", name, len(list), kind)
			}
		}
		if file.SOPS["age"] == nil {
			t.Errorf("nobody can read %s", name)
		}
	}
}

func TestReadGivesOnlyWhatGoesIntoTheRepository(t *testing.T) {
	t.Parallel()
	dir := made(t)
	got, err := Read(dir, "example")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"site/management/bmc-ca.crt", "site/platform/site-cosign.pub", "site/platform/unsealer-ca.crt", "site/platform/unsealer-token.sops.yaml", "site/storage/consumers.sops.yaml", "site/storage/rustfs-root.sops.yaml", "site/storage/san-ca.crt", "site/storage/san-ca.sops.yaml"}
	if names := slices.Sorted(maps.Keys(got)); !slices.Equal(names, want) {
		t.Errorf("got %v", names)
	}
	for name, data := range got {
		if !bytes.Equal(data, []byte(content(t, dir)[name])) {
			t.Errorf("%s is different", name)
		}
	}
}

func TestReadRefusesWhatEverybodyWouldSee(t *testing.T) {
	t.Parallel()
	const plain = "apiVersion: v1\nkind: Secret\nstringData: {token: hunter2}\n"
	for _, test := range []struct{ name, text, want string }{
		{"site/platform/unsealer-token.sops.yaml", plain, "is not encrypted"},
		{"site/platform/unsealer-token.sops.yaml", plain + "sops: {mac: x}\n", "is not encrypted"},
		{"site/platform/unsealer-token.sops.yaml", "kind: Secret\ndata: {token: 'ENC[AES256_GCM,data:x]'}\nstringData: {token: hunter2}\nsops: {mac: x}\n", "is not encrypted"},
		{"site/platform/site-cosign.pub", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n", "has to be a public key"},
		{"site/platform/unsealer-ca.crt", "hunter2", "has to be a certificate"},
		{"site/platform/more.yaml", "a: hunter2", "nautikon doesn't know this file"},
	} {
		dir := made(t)
		path := filepath.Join(dir, filepath.FromSlash(test.name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(test.text), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Read(dir, "example")
		if err == nil || !strings.Contains(err.Error(), test.name) || !strings.Contains(err.Error(), test.want) {
			t.Errorf("got %v, want %s", err, test.want)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("it shows the secret: %v", err)
		}
	}
}

func TestWithoutSops(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	dir := filepath.Join(t.TempDir(), "secrets")
	if _, err := Make(t.Context(), dir, example(t)); err == nil || !strings.Contains(err.Error(), "https://github.com/getsops/sops") {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("it made the folder")
	}
}
