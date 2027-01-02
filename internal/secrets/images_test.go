package secrets

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	imagesPrivate = "keys/images.pem"
	imagesPublic  = "site/platform/site-cosign.pub"
)

// The site signs the images that it admits, and its clusters know it by this key.
func TestTheKeyThatSignsImages(t *testing.T) {
	t.Parallel()
	dir := made(t)
	same := func() {
		t.Helper()
		files := content(t, dir)
		private, rest := pem.Decode([]byte(files[imagesPrivate]))
		if private == nil || private.Type != "PRIVATE KEY" || len(rest) > 0 {
			t.Fatalf("%s is not one private key", imagesPrivate)
		}
		key, err := x509.ParsePKCS8PrivateKey(private.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		public, rest := pem.Decode([]byte(files[imagesPublic]))
		if public == nil || public.Type != "PUBLIC KEY" || len(rest) > 0 {
			t.Fatalf("%s is not one public key", imagesPublic)
		}
		known, err := x509.ParsePKIXPublicKey(public.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		// The release checks signatures with a program that knows only this kind.
		if signer, ok := key.(*ecdsa.PrivateKey); !ok || signer.Curve != elliptic.P256() || !signer.PublicKey.Equal(known) {
			t.Error("the keys don't belong together")
		}
	}
	same()

	remove := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	again := func(want ...string) {
		t.Helper()
		if made, err := Make(t.Context(), dir, example(t)); err != nil || !slices.Equal(made, want) {
			t.Errorf("made %q, %v, want %q", made, err, want)
		}
	}
	// The folder can be older than the key.
	remove(imagesPrivate, imagesPublic)
	again(imagesPrivate, imagesPublic)
	same()
	remove(imagesPublic)
	again(imagesPublic)
	same()
	// A site can have a key already, and nautikon never sees the private one.
	remove(imagesPrivate)
	again()

	remove(imagesPublic)
	if err := os.WriteFile(filepath.Join(dir, imagesPrivate), []byte("hunter2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Make(t.Context(), dir, example(t)); err == nil || !strings.Contains(err.Error(), imagesPrivate+" is not as nautikon made it") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("got %v", err)
	}
}
