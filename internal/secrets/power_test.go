package secrets

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/site"
)

func TestThePowerControlsSecrets(t *testing.T) {
	t.Parallel()
	dir, s := made(t), example(t)
	get := func() Power {
		t.Helper()
		p, err := ForPower(dir, s)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := get()
	if !regexp.MustCompile("^[A-Za-z0-9_-]{40}$").MatchString(p.Password) {
		t.Error("the password has the wrong form")
	}
	files := content(t, dir)
	if string(p.CA) != files["site/management/bmc-ca.crt"] {
		t.Error("the management cluster knows another CA")
	}
	for name, text := range files {
		if strings.HasPrefix(name, "site/") && strings.Contains(text, p.Password) {
			t.Errorf("everybody can read the password in %s", name)
		}
	}
	leaf, err := believes(t, p.CA, p.Certificate, "192.0.2.2") // the host
	if err != nil {
		t.Error(err)
	}
	// Nobody has to think of it before the CA itself ends.
	block, _ := pem.Decode(p.CA)
	if ca, err := x509.ParseCertificate(block.Bytes); err != nil || !leaf.NotAfter.Equal(ca.NotAfter) || ca.Subject.CommonName != "example power control CA" || len(ca.PermittedIPRanges) != 1 {
		t.Errorf("it ends at %s, and its CA is %+v, %v", leaf.NotAfter, ca, err)
	}
	if _, err := believes(t, p.CA, p.Certificate, "192.0.2.1"); err == nil {
		t.Error("it is good for another machine too")
	}
	if again := get(); string(again.Certificate) != string(p.Certificate) || again.Password != p.Password {
		t.Error("it is another one each time")
	}

	s.Host.Address = site.Address{Addr: netip.MustParseAddr("192.0.2.3")}
	if _, err := believes(t, p.CA, get().Certificate, "192.0.2.3"); err != nil {
		t.Error(err)
	}
}

// The folder can be older than the power control.
func TestAnOldFolderGetsThePowerControlsSecrets(t *testing.T) {
	t.Parallel()
	dir := made(t)
	for _, name := range []string{"keys/power-password", "keys/power-ca.pem", "site/management"} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ForPower(dir, example(t)); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "nautikon secrets makes what is missing") {
		t.Errorf("got %v", err)
	}
	if _, err := Make(t.Context(), dir, example(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := ForPower(dir, example(t)); err != nil {
		t.Error(err)
	}
}

func TestThePowerControlsSecretsNeverGetIntoAnError(t *testing.T) {
	t.Parallel()
	dir := made(t)
	for name, texts := range map[string][]string{
		"keys/power-password": {"", "\n", "hunter2 hunter2"},
		"keys/power-ca.pem":   {"", "hunter2"},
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
			if _, err := ForPower(dir, example(t)); err == nil || !strings.Contains(err.Error(), name+" is not as nautikon made it") || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s with %q: got %v", name, text, err)
			}
		}
		if err := os.WriteFile(path, right, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
