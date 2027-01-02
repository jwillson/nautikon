package secrets

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
)

// The key that signs the images which the site admits, and how its clusters know it.
const (
	signingKey  = "keys/images.pem"
	verifyingBy = "site/platform/site-cosign.pub"
)

// images makes the key that signs the site's images. If the clusters know one already, the
// private key can be anywhere, and nautikon doesn't need it.
func (m *maker) images(context.Context) error {
	if m.there(verifyingBy) {
		return nil
	}
	text, err := m.get(signingKey, func() ([]byte, error) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		data, err := x509.MarshalPKCS8PrivateKey(key)
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: data}), err
	})
	if err != nil {
		return err
	}
	block, _ := pem.Decode(text)
	if block == nil {
		return damaged(m.dir, signingKey)
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	signer, ok := key.(*ecdsa.PrivateKey)
	if err != nil || !ok {
		return damaged(m.dir, signingKey)
	}
	data, err := x509.MarshalPKIXPublicKey(signer.Public())
	m.files[verifyingBy] = pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: data})
	return err
}
