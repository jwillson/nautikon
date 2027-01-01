package secrets

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"time"
)

// secret is a Secret of Kubernetes before it is encrypted.
type secret struct {
	APIVersion string            `yaml:"apiVersion"`
	Kind       string            `yaml:"kind"`
	Metadata   metadata          `yaml:"metadata"`
	Type       string            `yaml:"type"`
	Data       map[string]string `yaml:"stringData"`
}

type metadata struct {
	Name      string `yaml:"name"`
	Namespace string `yaml:"namespace"`
}

func newSecret(namespace, name, kind string, data map[string]string) secret {
	return secret{"v1", "Secret", metadata{name, namespace}, kind, data}
}

// generators make the secrets that depend on nothing else. All of them belong
// to the storage cluster.
var generators = map[string]func(site string) (secret, error){
	caSecret: newCA,
	"site/storage/rustfs-root.sops.yaml": func(string) (secret, error) {
		return newSecret("san-object", "rustfs-root", "Opaque", map[string]string{
			"RUSTFS_ACCESS_KEY": accessKey(), "RUSTFS_SECRET_KEY": secretKey(),
		}), nil
	},
	"site/storage/consumers.sops.yaml": func(string) (secret, error) {
		return newSecret("san-object", "san-object-consumers", "Opaque", map[string]string{
			"PLATFORM_AK": accessKey(), "PLATFORM_SK": secretKey(),
			"SITE_IMAGES_AK": accessKey(), "SITE_IMAGES_SK": secretKey(),
		}), nil
	},
}

func accessKey() string { return hex.EncodeToString(random(10)) }

func secretKey() string { return base64.RawURLEncoding.EncodeToString(random(30)) }

func random(n int) []byte {
	data := make([]byte, n)
	_, _ = rand.Read(data) // it never returns an error: without random numbers the program stops
	return data
}

// newCA makes a CA that can sign certificates of servers, and no other CA.
func newCA(site string) (secret, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return secret{}, err
	}
	now := time.Now()
	template := &x509.Certificate{
		Subject:               pkix.Name{CommonName: site + " storage CA"},
		NotBefore:             now.Add(-time.Hour), // for a clock that is a little behind
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return secret{}, err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return secret{}, err
	}
	return newSecret("cert-manager", "san-ca", "kubernetes.io/tls", map[string]string{
		"tls.crt": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate})),
		"tls.key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})),
	}), nil
}
