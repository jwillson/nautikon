package secrets

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/jwillson/nautikon/internal/site"
)

// TLS is how one of nautikon's servers proves who it is.
type TLS struct {
	Certificate []byte // and its key
	CA          []byte // the certificate of who signed it
}

// ca returns the certificate of a CA and its key, from a file, or makes one that can sign
// only for the site.
func (m *maker) ca(file, name string) ([]byte, error) {
	ca, err := m.get(file, func() ([]byte, error) {
		certificate, key, err := newCA(m.site.Name+" "+name, m.site)
		return append(certificate, key...), err
	})
	if err == nil && certificate(ca) == nil {
		err = damaged(m.dir, file)
	}
	return ca, err
}

// server returns the certificate of a server, and keeps it in a file. It makes another one
// if there is none, if half of its time is over, or if the server has another name or
// address by now. None outlives the CA.
func server(dir string, s *site.Site, caFile, file, name string, address site.Address, until time.Time) (TLS, error) {
	text, err := load(dir, s.Name, caFile)
	if err != nil {
		return TLS{}, err
	}
	ca, err := tls.X509KeyPair(text, text)
	if err != nil {
		return TLS{}, damaged(dir, caFile)
	}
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
	own, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return TLS{}, err
	}
	if !fits(own) {
		if until.After(ca.Leaf.NotAfter) {
			until = ca.Leaf.NotAfter
		}
		certificate, key, err := sign(&x509.Certificate{
			Subject:     pkix.Name{CommonName: name},
			DNSNames:    []string{name},
			IPAddresses: []net.IP{address.AsSlice()},
			NotBefore:   time.Now().Add(-time.Hour), // for a clock that is a little behind
			NotAfter:    until,
			KeyUsage:    x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}, ca.Leaf, ca.PrivateKey)
		if err != nil {
			return TLS{}, err
		}
		own = append(certificate, key...)
		if err := write(dir, file, own); err != nil {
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
