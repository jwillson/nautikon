package secrets

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"net"
	"time"

	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/site"
)

// Cluster is what a cluster has to know before it exists.
type Cluster struct {
	Certificate, Key []byte // of its CA. So nautikon has a way in, whatever else is lost
	Encryption       string // the key with which it encrypts what it keeps, in base64
}

func clusterCA(cluster string) string  { return "keys/" + cluster + "-ca.pem" }
func clusterKey(cluster string) string { return "keys/" + cluster + "-encryption" }

// own makes each cluster's own keys.
func (m *maker) own(context.Context) error {
	for _, c := range m.site.InOrder() {
		if _, err := m.get(clusterCA(c.Name), func() ([]byte, error) {
			certificate, key, err := newCA(m.site.Name+" "+c.Name+" cluster CA", nil)
			return append(certificate, key...), err
		}); err != nil {
			return err
		}
		if _, err := m.get(clusterKey(c.Name), func() ([]byte, error) {
			return []byte(base64.StdEncoding.EncodeToString(random(32)) + "\n"), nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// ForCluster returns the keys of a cluster.
func ForCluster(dir string, s *site.Site, name string) (Cluster, error) {
	ca, err := load(dir, s.Name, clusterCA(name))
	if err != nil {
		return Cluster{}, err
	}
	if _, err := tls.X509KeyPair(ca, ca); err != nil {
		return Cluster{}, damaged(dir, clusterCA(name))
	}
	_, key := pem.Decode(ca)
	text, err := load(dir, s.Name, clusterKey(name))
	if err != nil {
		return Cluster{}, err
	}
	encryption, err := base64.StdEncoding.DecodeString(string(text))
	if err != nil || len(encryption) != 32 {
		return Cluster{}, damaged(dir, clusterKey(name))
	}
	return Cluster{certificate(ca), key, base64.StdEncoding.EncodeToString(encryption)}, nil
}

// Admin returns the certificate of somebody who may do everything in the cluster, and its
// key. It ends after a day, because nobody can take it back.
func (c Cluster) Admin() (certificate, key []byte, err error) {
	ca, err := tls.X509KeyPair(c.Certificate, c.Key)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	return sign(&x509.Certificate{
		Subject:     pkix.Name{CommonName: "nautikon", Organization: []string{"system:masters"}},
		NotBefore:   now.Add(-time.Hour), // for a clock that is a little behind
		NotAfter:    now.AddDate(0, 0, 1),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, ca.Leaf, ca.PrivateKey)
}

// Kubeconfig returns the file with which kubectl gets into the cluster for a day. The name is
// for a person who adds it to others.
func (c Cluster) Kubeconfig(name, address string) ([]byte, error) {
	certificate, key, err := c.Admin()
	if err != nil {
		return nil, err
	}
	return settings.Text(map[string]any{
		"apiVersion": "v1",
		"kind":       "Config",
		"clusters": []any{map[string]any{"name": name, "cluster": map[string]any{
			"server":                     "https://" + net.JoinHostPort(address, "6443"),
			"certificate-authority-data": base64.StdEncoding.EncodeToString(c.Certificate),
		}}},
		"users": []any{map[string]any{"name": name, "user": map[string]any{
			"client-certificate-data": base64.StdEncoding.EncodeToString(certificate),
			"client-key-data":         base64.StdEncoding.EncodeToString(key),
		}}},
		"contexts":        []any{map[string]any{"name": name, "context": map[string]any{"cluster": name, "user": name}}},
		"current-context": name,
	}), nil
}
