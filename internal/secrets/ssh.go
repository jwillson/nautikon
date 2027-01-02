package secrets

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
)

// sshKeys says what each ssh key of the folder is for.
var sshKeys = map[string]string{
	"login":      "nautikon logs in to the machines of %s with it",
	"gateway":    "the gateway of %s proves with it who it is",
	"keeper":     "the keeper of %s proves with it who it is",
	"management": "the management cluster of %s reads the git repository with it",
	"storage":    "the storage cluster of %s reads the git repository with it",
	"platform":   "the platform cluster of %s reads the git repository with it",
}

func sshFile(name string) string { return "keys/" + name + ".ssh" }

// SSHKey is a key for ssh.
type SSHKey struct {
	ssh.Signer
	Private string // as ssh reads it from a file
	Public  string // the same, without a comment at its end
}

// SSH returns one of the keys that Make made: login, gateway, keeper, or the name of
// a cluster.
func SSH(dir, site, name string) (SSHKey, error) {
	if err := has(dir, site); err != nil {
		return SSHKey{}, err
	}
	path := filepath.Join(dir, filepath.FromSlash(sshFile(name)))
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return SSHKey{}, fmt.Errorf("%w. nautikon secrets makes what is missing", err)
	}
	if err != nil {
		return SSHKey{}, err
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		// Without the error: it could show the key.
		return SSHKey{}, fmt.Errorf("%s doesn't hold an ssh key without a password", path)
	}
	return SSHKey{signer, string(data), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))}, nil
}

func newSSHKey(comment string) ([]byte, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(key, comment)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(block), nil
}
