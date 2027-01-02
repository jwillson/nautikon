package secrets

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/site"
)

func TestEachClusterHasItsOwnKeys(t *testing.T) {
	t.Parallel()
	dir, s := made(t), example(t)
	different := map[string]bool{}
	for _, name := range []string{"management", "storage", "platform"} {
		c, err := ForCluster(dir, s, name)
		if err != nil {
			t.Fatal(err)
		}
		pair, err := tls.X509KeyPair(c.Certificate, c.Key)
		if err != nil {
			t.Fatal(err)
		}
		ca := pair.Leaf
		if years := time.Until(ca.NotAfter).Hours() / 24 / 365; !ca.IsCA || !ca.BasicConstraintsValid || ca.Subject.CommonName != "example "+name+" cluster CA" || years < 9.9 || years > 10.1 {
			t.Errorf("%s: it is a CA: %t, called %s, for %v years", name, ca.IsCA, ca.Subject.CommonName, years)
		}
		// Its nodes have names without a zone, and its services have addresses of its own.
		if len(ca.PermittedDNSDomains)+len(ca.PermittedIPRanges) != 0 {
			t.Errorf("%s: its CA has limits", name)
		}
		if key, err := base64.StdEncoding.DecodeString(c.Encryption); err != nil || len(key) != 32 {
			t.Errorf("%s: its key for encryption has %d bytes, %v", name, len(key), err)
		}
		different[string(c.Certificate)], different[string(c.Key)], different[c.Encryption] = true, true, true
		again, err := ForCluster(dir, s, name)
		if err != nil || string(again.Key) != string(c.Key) || again.Encryption != c.Encryption {
			t.Errorf("%s: it is another one each time, %v", name, err)
		}
	}
	if len(different) != 9 {
		t.Errorf("only %d of 9 are different", len(different))
	}
}

func TestTheAdminOfACluster(t *testing.T) {
	t.Parallel()
	dir, s := made(t), example(t)
	c, err := ForCluster(dir, s, "management")
	if err != nil {
		t.Fatal(err)
	}
	certificate, key, err := c.Admin()
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(certificate, key)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(c.Certificate)
	if _, err := pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Error(err)
	}
	if _, err := pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err == nil {
		t.Error("a server could use it too")
	}
	// The group that may do everything, also before kubeadm has made the first rule.
	if who := pair.Leaf.Subject; who.CommonName != "nautikon" || len(who.Organization) != 1 || who.Organization[0] != "system:masters" {
		t.Errorf("it is for %s", who)
	}
	// Nobody can take it back, so it ends soon.
	if left := time.Until(pair.Leaf.NotAfter); left < 23*time.Hour || left > 25*time.Hour || time.Until(pair.Leaf.NotBefore) > -50*time.Minute {
		t.Errorf("it is valid from %s to %s", pair.Leaf.NotBefore, pair.Leaf.NotAfter)
	}
	if got := content(t, dir); strings.Contains(strings.Join(values(got), ""), string(key)) {
		t.Error("it is in the folder")
	}
}

// A person can add the file to others of the same kind, so its names tell the site.
func TestTheWayIntoACluster(t *testing.T) {
	t.Parallel()
	dir, s := made(t), example(t)
	for _, cluster := range s.InOrder() {
		c, err := ForCluster(dir, s, cluster.Name)
		if err != nil {
			t.Fatal(err)
		}
		text, err := c.Kubeconfig(s.Name+"-"+cluster.Name, cluster.API.String())
		if err != nil {
			t.Fatal(err)
		}
		type named struct {
			Name    string `yaml:"name"`
			Cluster struct {
				Server string `yaml:"server"`
				CA     string `yaml:"certificate-authority-data"`
			} `yaml:"cluster"`
			User struct {
				Certificate string `yaml:"client-certificate-data"`
				Key         string `yaml:"client-key-data"`
			} `yaml:"user"`
			Context struct {
				Cluster string `yaml:"cluster"`
				User    string `yaml:"user"`
			} `yaml:"context"`
		}
		var file struct {
			APIVersion string  `yaml:"apiVersion"`
			Kind       string  `yaml:"kind"`
			Clusters   []named `yaml:"clusters"`
			Users      []named `yaml:"users"`
			Contexts   []named `yaml:"contexts"`
			Current    string  `yaml:"current-context"`
		}
		if err := yaml.Load(text, &file, yaml.WithKnownFields()); err != nil {
			t.Fatalf("%v in\n%s", err, text)
		}
		name := "example-" + cluster.Name
		if len(file.Clusters) != 1 || len(file.Users) != 1 || len(file.Contexts) != 1 || file.APIVersion != "v1" || file.Kind != "Config" {
			t.Fatalf("got\n%s", text)
		}
		for _, got := range []string{file.Clusters[0].Name, file.Users[0].Name, file.Contexts[0].Name, file.Contexts[0].Context.Cluster, file.Contexts[0].Context.User, file.Current} {
			if got != name {
				t.Errorf("it has the name %s, want %s", got, name)
			}
		}
		if got := file.Clusters[0].Cluster; got.Server != "https://"+cluster.API.String()+":6443" || got.CA != base64.StdEncoding.EncodeToString(c.Certificate) {
			t.Errorf("got %+v", got)
		}
		certificate, err1 := base64.StdEncoding.DecodeString(file.Users[0].User.Certificate)
		key, err2 := base64.StdEncoding.DecodeString(file.Users[0].User.Key)
		if _, err := tls.X509KeyPair(certificate, key); errors.Join(err, err1, err2) != nil {
			t.Error(err, err1, err2)
		}
	}
}

func values(files map[string]string) (all []string) {
	for _, text := range files {
		all = append(all, text)
	}
	return all
}

// The folder can be older than this kind of file.
func TestAnOldFolderGetsTheKeysOfTheClusters(t *testing.T) {
	t.Parallel()
	dir, s := made(t), example(t)
	for _, name := range []string{"keys/management-ca.pem", "keys/management-encryption"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ForCluster(dir, s, "management"); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "nautikon secrets makes what is missing") {
		t.Errorf("got %v", err)
	}
	if names, err := Make(t.Context(), dir, s); err != nil || strings.Join(names, " ") != "keys/management-ca.pem keys/management-encryption" {
		t.Fatalf("made %v, %v", names, err)
	}
	if _, err := ForCluster(dir, s, "management"); err != nil {
		t.Error(err)
	}
}

func TestTheKeysOfAClusterNeverGetIntoAnError(t *testing.T) {
	t.Parallel()
	dir, s := made(t), example(t)
	for name, texts := range map[string][]string{
		"keys/storage-ca.pem":     {"", "hunter2"},
		"keys/storage-encryption": {"", "\n", "hunter2", "aHVudGVyMg==\n", strings.Repeat("A", 43) + "=\nhunter2\n"},
	} {
		path := filepath.Join(dir, name)
		right, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range texts {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ForCluster(dir, s, "storage"); err == nil || !strings.Contains(err.Error(), name+" is not as nautikon made it") || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s with %q: got %v", name, text, err)
			}
		}
		if err := os.WriteFile(path, right, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ForCluster(dir, example(t, func(s *site.Site) { s.Name = "second" }), "storage"); err == nil || !strings.Contains(err.Error(), "belongs to the site example, not to second") {
		t.Errorf("got %v", err)
	}
}
