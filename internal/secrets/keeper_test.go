package secrets

import (
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/jwillson/nautikon/internal/site"
)

func TestTheKeyThatOpensThePlatformsStore(t *testing.T) {
	t.Parallel()
	dir := made(t)
	keeper, err := ForUnsealing(dir, "example")
	if err != nil {
		t.Fatal(err)
	}
	if key, err := base64.StdEncoding.DecodeString(keeper.Key); err != nil || len(key) != 32 {
		t.Errorf("the key has %d bytes, %v", len(key), err)
	}
	if !regexp.MustCompile("^[A-Za-z0-9_-]{40}$").MatchString(keeper.Token) {
		t.Error("the token has the wrong form")
	}

	// The platform gets the token, and never the key.
	const name = "site/platform/unsealer-token.sops.yaml"
	platform, err := decrypt(t, dir, name, "platform")
	if err != nil {
		t.Fatal(err)
	}
	if platform.Metadata != (metadata{"openbao-unsealer-token", "openbao"}) || !maps.Equal(platform.Data, map[string]string{"token": keeper.Token}) {
		t.Errorf("the platform gets %v with %d values", platform.Metadata, len(platform.Data))
	}
	if _, err := decrypt(t, dir, name, "storage"); err == nil {
		t.Error("the storage cluster can read it")
	}

	// It can be made again from what the keeper has.
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	if _, err := Make(t.Context(), dir, example(t)); err != nil {
		t.Fatal(err)
	}
	if again, err := decrypt(t, dir, name, "platform"); err != nil || !maps.Equal(again.Data, platform.Data) {
		t.Errorf("it is another token, or none: %v", err)
	}
}

// believes says what a client that knows only the CA thinks of the keeper's certificate.
func believes(t *testing.T, ca []byte, certificate []byte, name string) (*x509.Certificate, error) {
	t.Helper()
	pair, err := tls.X509KeyPair(certificate, certificate)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("the CA is no certificate")
	}
	_, err = pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name})
	return pair.Leaf, err
}

func TestTheKeepersCertificate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // which lets time pass
		dir, s := made(t, func(*site.Site) {}), example(t) // a new one, because it is another year here
		get := func() TLS {
			t.Helper()
			k, err := ForKeeper(dir, s)
			if err != nil {
				t.Fatal(err)
			}
			return k
		}
		first := get()
		if string(first.CA) != content(t, dir)["site/platform/unsealer-ca.crt"] {
			t.Error("the platform knows another CA")
		}
		if got := content(t, dir)["keys/keeper.pem"]; got != string(first.Certificate) {
			t.Error("it is not in the folder")
		}
		for _, name := range []string{"example-keeper.k8s.example.org", "192.0.2.12"} {
			leaf, err := believes(t, first.CA, first.Certificate, name)
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			// An iPhone believes no certificate that is valid for more than 825 days.
			if days := leaf.NotAfter.Sub(leaf.NotBefore).Hours() / 24; days > 825 || days < 800 || leaf.NotBefore.After(time.Now()) {
				t.Errorf("it is valid for %v days", days)
			}
		}
		if _, err := believes(t, first.CA, first.Certificate, "192.0.2.13"); err == nil {
			t.Error("it is good for another machine too")
		}

		time.Sleep(400 * 24 * time.Hour)
		if string(get().Certificate) != string(first.Certificate) {
			t.Error("it is another one after 400 days")
		}
		time.Sleep(20 * 24 * time.Hour)
		second := get()
		if string(second.Certificate) == string(first.Certificate) || string(second.CA) != string(first.CA) {
			t.Error("after 420 days it is the same, or the CA is another one")
		}
		if _, err := believes(t, first.CA, second.Certificate, "192.0.2.12"); err != nil {
			t.Error(err)
		}
		if string(get().Certificate) != string(second.Certificate) {
			t.Error("it is another one each time")
		}

		s.Services.Keeper = site.Address{Addr: netip.MustParseAddr("192.0.2.14")}
		if _, err := believes(t, first.CA, get().Certificate, "192.0.2.14"); err != nil {
			t.Error(err)
		}
	})
}

// People add this CA to their browsers, and then it must not vouch for the whole internet.
func TestTheKeepersCAIsOnlyForTheSite(t *testing.T) {
	t.Parallel()
	block, rest := pem.Decode([]byte(content(t, made(t))["keys/keeper-ca.pem"]))
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	key, err := tls.X509KeyPair(pem.EncodeToMemory(block), rest)
	if err != nil {
		t.Fatal(err)
	}
	if years := time.Until(ca.NotAfter).Hours() / 24 / 365; ca.Subject.CommonName != "example keeper CA" || years < 9.9 || years > 10.1 {
		t.Errorf("it is %s, for %v years", ca.Subject.CommonName, years)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	for name, want := range map[string]bool{
		"a.k8s.example.org": true, "192.0.2.99": true, "example.org": false, "www.example.com": false, "203.0.113.1": false,
	} {
		template := &x509.Certificate{NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
		if ip := net.ParseIP(name); ip != nil {
			template.IPAddresses = []net.IP{ip}
		} else {
			template.DNSNames = []string{name}
		}
		der, err := x509.CreateCertificate(rand.Reader, template, ca, ca.PublicKey, key.PrivateKey)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name}); (err == nil) != want {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheAccountsOfTheAlerts(t *testing.T) {
	t.Parallel()
	dir := made(t)
	a, err := ForAlerts(dir, example(t))
	if err != nil {
		t.Fatal(err)
	}
	// Somebody types it into a phone.
	if !regexp.MustCompile("^([a-km-np-z2-9]{4}-){3}[a-km-np-z2-9]{4}$").MatchString(a.Admin.Password) || a.Admin.Token != "" {
		t.Error("the password has the wrong form")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(a.Admin.Hash), []byte(a.Admin.Password)); err != nil {
		t.Error(err)
	}
	for name, account := range map[string]Account{"platform": a.Platform, "watchdog": a.Watchdog} {
		if !regexp.MustCompile("^tk_[a-z0-9]{29}$").MatchString(account.Token) || account.Password != "" {
			t.Errorf("%s: the token has the wrong form", name)
		}
		if cost, err := bcrypt.Cost([]byte(account.Hash)); err != nil || cost < 10 {
			t.Errorf("%s: the hash has the cost %d, %v", name, cost, err)
		}
	}
	if a.Platform.Token == a.Watchdog.Token || a.Platform.Hash == a.Watchdog.Hash {
		t.Error("both have the same")
	}
}

// A site can have both services already. Then it gives nautikon what the clusters need.
func TestASiteWithItsOwnKeeper(t *testing.T) {
	t.Parallel()
	own := func(services ...site.Service) func(*site.Site) {
		return func(s *site.Site) {
			s.Services.Existing = map[site.Service]string{}
			for _, service := range services {
				s.Services.Existing[service] = "https://" + string(service) + ".example.org"
			}
			if len(services) == 2 {
				s.Services.Keeper = site.Address{}
			}
		}
	}
	all := []string{"keys/unsealer.yaml", "site/platform/unsealer-token.sops.yaml", "site/platform/unsealer-ca.crt", "keys/keeper-ca.pem", "keys/alerts.yaml"}
	for name, test := range map[string]struct {
		change func(*site.Site)
		want   string
	}{
		"both": {own("unseal", "alerts"), ""}, "unseal": {own("unseal"), "keys/keeper-ca.pem keys/alerts.yaml"},
		"alerts": {own("alerts"), strings.Join(all[:4], " ")}, "none": {nil, strings.Join(all, " ")},
	} {
		dir := made(t)
		if test.change != nil {
			dir = made(t, test.change)
		}
		files := content(t, dir)
		var got []string
		for _, file := range all {
			if files[file] != "" {
				got = append(got, file)
			}
		}
		if strings.Join(got, " ") != test.want {
			t.Errorf("%s: there is %q", name, got)
		}
	}
}

// Its tokens are in the same file, if it wants any.
func TestASiteWithItsOwnServerForAlerts(t *testing.T) {
	t.Parallel()
	own := func(s *site.Site) {
		s.Services.Existing = map[site.Service]string{"alerts": "https://alerts.example.org"}
	}
	dir, s := made(t, own), example(t, own)
	if a, err := ForAlerts(dir, s); err != nil || a != (Accounts{}) {
		t.Errorf("without a file: got %v, %v", a, err)
	}
	path := filepath.Join(dir, "keys/alerts.yaml")
	if err := os.WriteFile(path, []byte("watchdog: {token: tk_1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if a, err := ForAlerts(dir, s); err != nil || a.Watchdog.Token != "tk_1" {
		t.Errorf("got %v, %v", a, err)
	}
	// nautikon's own server needs more.
	if _, err := ForAlerts(dir, example(t)); err == nil || !strings.Contains(err.Error(), path+" is not as nautikon made it") {
		t.Errorf("got %v", err)
	}
}

// The folder can be older than the keeper, and a run can break off.
func TestAnOldFolderGetsTheKeepersSecrets(t *testing.T) {
	t.Parallel()
	dir := made(t)
	for _, name := range []string{"keys/unsealer.yaml", "keys/keeper-ca.pem", "keys/alerts.yaml", "site/platform"} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, missing := range []func() error{
		func() error { _, err := ForUnsealing(dir, "example"); return err },
		func() error { _, err := ForAlerts(dir, example(t)); return err },
		func() error { _, err := ForKeeper(dir, example(t)); return err },
	} {
		if err := missing(); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "nautikon secrets makes what is missing") {
			t.Errorf("got %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "keys/alerts.yaml"), nil, 0o600); err != nil { // because hashes take a while
		t.Fatal(err)
	}
	for range 12 { // what it writes first must not be a matter of luck
		if err := os.Chmod(filepath.Join(dir, "keys"), 0o500); err != nil {
			t.Fatal(err)
		}
		if _, err := Make(t.Context(), dir, example(t)); err == nil {
			t.Fatal("it wrote into a folder that nobody can change")
		}
		if err := os.Chmod(filepath.Join(dir, "keys"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "site/platform")); err == nil {
			t.Fatal("the platform has files that belong to keys which are not there")
		}
	}
	if _, err := Make(t.Context(), dir, example(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := ForUnsealing(dir, "example"); err != nil {
		t.Error(err)
	}
}

func TestTheKeepersSecretsNeverGetIntoAnError(t *testing.T) {
	t.Parallel()
	dir := made(t)
	files := content(t, dir)
	for name, read := range map[string]func() error{
		"keys/unsealer.yaml": func() error { _, err := ForUnsealing(dir, "example"); return err },
		"keys/alerts.yaml":   func() error { _, err := ForAlerts(dir, example(t)); return err },
		"keys/keeper-ca.pem": func() error { _, err := ForKeeper(dir, example(t)); return err },
	} {
		for _, text := range []string{"hunter2: [", "hunter2", "", "key: hunter2", "{key: aHVudGVyMg==, token: x}", "key: " + strings.Repeat("A", 43) + "="} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := read(); err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s with %q: got %v", name, text, err)
			}
			// The platform would get something made from it.
			if err := os.RemoveAll(filepath.Join(dir, "site/platform")); err != nil {
				t.Fatal(err)
			}
			if _, err := Make(t.Context(), dir, example(t)); name != "keys/alerts.yaml" && (err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "hunter2")) {
				t.Errorf("%s with %q: got %v from Make", name, text, err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(files[name]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
