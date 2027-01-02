package secrets

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
	"golang.org/x/crypto/bcrypt"

	"github.com/jwillson/nautikon/internal/site"
)

// What the keeper knows, beside its ssh key.
const (
	unsealerFile = "keys/unsealer.yaml"
	alertsFile   = "keys/alerts.yaml"
	keeperCA     = "keys/keeper-ca.pem" // the CA's certificate and its key
	keeperFile   = "keys/keeper.pem"    // the keeper's own, which ForKeeper makes
)

// What the platform gets of it.
const (
	platformToken = "site/platform/unsealer-token.sops.yaml"
	platformCA    = "site/platform/unsealer-ca.crt"
)

// Unsealer is what opens the store of the platform.
type Unsealer struct {
	Key   string `yaml:"key"`   // for AES-256-GCM, in base64. Only the keeper has it
	Token string `yaml:"token"` // with which the platform may use it
}

// Accounts are those of the alerts.
type Accounts struct {
	Admin    Account `yaml:"admin"`    // reads them
	Platform Account `yaml:"platform"` // sends them, and so does the watchdog
	Watchdog Account `yaml:"watchdog"`
}

// Account is a person with a password, or a program with a token.
type Account struct {
	Password string `yaml:"password,omitempty"`
	Token    string `yaml:"token,omitempty"`
	// Hash is what the server knows of the password, made with bcrypt. That of a program
	// belongs to a password that nobody knows.
	Hash string `yaml:"hash,omitempty"`
}

// TLS is how the keeper proves who it is.
type TLS struct {
	Certificate []byte // and its key
	CA          []byte // the certificate of who signed it
}

// keeper makes what the keeper needs, and then what the platform gets of it.
func (m *maker) keeper(ctx context.Context) error {
	if !m.site.Services.Keeper.IsValid() {
		return nil
	}
	ca, err := m.get(keeperCA, func() ([]byte, error) {
		certificate, key, err := newCA(m.site.Name+" keeper CA", m.site)
		return append(certificate, key...), err
	})
	if err != nil {
		return err
	}
	if certificate(ca) == nil {
		return damaged(m.dir, keeperCA)
	}
	if m.site.Runs("alerts") {
		if _, err := m.get(alertsFile, newAccounts); err != nil {
			return err
		}
	}
	if !m.site.Runs("unseal") {
		return nil
	}
	if _, err := m.get(platformCA, func() ([]byte, error) { return certificate(ca), nil }); err != nil {
		return err
	}
	text, err := m.get(unsealerFile, func() ([]byte, error) {
		return yaml.Dump(Unsealer{base64.StdEncoding.EncodeToString(random(32)), secretKey()})
	})
	if err != nil {
		return err
	}
	_, err = m.get(platformToken, func() ([]byte, error) {
		u, err := unsealer(m.dir, text)
		if err != nil {
			return nil, err
		}
		return encrypt(ctx, platformToken, newSecret("openbao", "openbao-unsealer-token", "Opaque", map[string]string{"token": u.Token}), m.recipients["platform"])
	})
	return err
}

// readable has no letter or digit that somebody could take for another one.
var readable = base32.NewEncoding("abcdefghijkmnpqrstuvwxyz23456789")

func newAccounts() ([]byte, error) {
	word := readable.EncodeToString(random(10))
	all := Accounts{Admin: Account{Password: strings.Join([]string{word[:4], word[4:8], word[8:12], word[12:]}, "-")}}
	for _, a := range []*Account{&all.Admin, &all.Platform, &all.Watchdog} {
		password := []byte(a.Password)
		if a.Password == "" {
			password = random(30)
			a.Token = "tk_" + strings.ToLower(base32.StdEncoding.EncodeToString(random(20)))[:29] // the form that ntfy wants
		}
		hash, err := bcrypt.GenerateFromPassword(password, bcrypt.DefaultCost)
		if err != nil {
			return nil, err
		}
		a.Hash = string(hash)
	}
	text, err := yaml.Dump(all)
	return append([]byte("# The accounts of the alerts. People read them as admin, with this password.\n"), text...), err
}

// ForUnsealing returns what the keeper needs to open the store of the platform.
func ForUnsealing(dir, site string) (Unsealer, error) {
	text, err := load(dir, site, unsealerFile)
	if err != nil {
		return Unsealer{}, err
	}
	return unsealer(dir, text)
}

func unsealer(dir string, text []byte) (Unsealer, error) {
	var u Unsealer
	err := yaml.Load(text, &u, yaml.WithKnownFields())
	if key, bad := base64.StdEncoding.DecodeString(u.Key); err != nil || bad != nil || len(key) != 32 || u.Token == "" {
		return Unsealer{}, damaged(dir, unsealerFile)
	}
	return u, nil
}

// damaged doesn't say what is in the file, because that is secret.
func damaged(dir, name string) error {
	return fmt.Errorf("%s is not as nautikon made it: take it from the backup", filepath.Join(dir, filepath.FromSlash(name)))
}

// ForAlerts returns the accounts of the alerts. If the site has a server of its own for
// them, somebody can write the tokens for it into the same file.
func ForAlerts(dir string, s *site.Site) (Accounts, error) {
	text, err := load(dir, s.Name, alertsFile)
	if errors.Is(err, fs.ErrNotExist) && !s.Runs("alerts") {
		return Accounts{}, nil
	}
	if err != nil {
		return Accounts{}, err
	}
	var a Accounts
	if err := yaml.Load(text, &a, yaml.WithKnownFields()); err != nil || s.Runs("alerts") && (a.Admin.Hash == "" || a.Platform.Hash == "" || a.Watchdog.Hash == "") {
		return Accounts{}, damaged(dir, alertsFile)
	}
	return a, nil
}

// ForKeeper returns the keeper's certificate. It makes another one if there is none, if
// half of its time is over, or if the keeper has another name or address by now.
func ForKeeper(dir string, s *site.Site) (TLS, error) {
	text, err := load(dir, s.Name, keeperCA)
	if err != nil {
		return TLS{}, err
	}
	ca, err := tls.X509KeyPair(text, text)
	if err != nil {
		return TLS{}, damaged(dir, keeperCA)
	}
	name, address := s.Keeper().Name+"."+s.Zone, s.Keeper().Address
	roots := x509.NewCertPool()
	roots.AddCert(ca.Leaf)
	fits := func(text []byte) bool {
		own, err := tls.X509KeyPair(text, text)
		if err != nil || time.Until(own.Leaf.NotAfter) < own.Leaf.NotAfter.Sub(own.Leaf.NotBefore)/2 {
			return false
		}
		_, err = own.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name})
		return err == nil && own.Leaf.VerifyHostname(address.String()) == nil
	}
	own, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(keeperFile)))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return TLS{}, err
	}
	if !fits(own) {
		now := time.Now()
		certificate, key, err := sign(&x509.Certificate{
			Subject:     pkix.Name{CommonName: name},
			DNSNames:    []string{name},
			IPAddresses: []net.IP{address.AsSlice()},
			NotBefore:   now.Add(-time.Hour),
			NotAfter:    now.AddDate(0, 0, 820), // Apple's systems believe none that is valid for more than 825 days
			KeyUsage:    x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}, ca.Leaf, ca.PrivateKey)
		if err != nil {
			return TLS{}, err
		}
		own = append(certificate, key...)
		if err := write(dir, keeperFile, own); err != nil {
			return TLS{}, err
		}
	}
	return TLS{own, certificate(text)}, nil
}

// certificate returns the certificate in a file, without the key behind it. It is nil
// if the file doesn't begin with one.
func certificate(text []byte) []byte {
	block, _ := pem.Decode(text)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil
	}
	return pem.EncodeToMemory(block)
}
