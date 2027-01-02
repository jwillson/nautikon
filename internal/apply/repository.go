package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jwillson/nautikon/internal/repository"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/steps"
)

// remote returns the site's git repository on its server.
func (s Site) remote() (repository.Remote, error) {
	login, err := secrets.SSH(s.Secrets, s.Name, "login")
	if err != nil {
		return repository.Remote{}, err
	}
	server := s.Services.GitHostKey
	if s.Runs("git") {
		gateway, err := secrets.SSH(s.Secrets, s.Name, "gateway")
		if err != nil {
			return repository.Remote{}, err
		}
		server = gateway.Public
	}
	return repository.Remote{URL: s.URL("git"), Key: login.File, HostKey: server, Run: s.Host.Run}, nil
}

// repository is the step that fills the site's git repository. From then on it belongs to
// the people of the site, and nautikon only reads it.
func (s Site) repository() (steps.Step, error) {
	remote, err := s.remote()
	if err != nil {
		return steps.Step{}, err
	}
	hint := ""
	if !s.Runs("git") && remote.HostKey != "" {
		hint = "\n\nThe site's git server has to know these keys. The first one writes, and the others only read:"
		for _, name := range []string{"login", "management", "storage", "platform"} {
			key, err := secrets.SSH(s.Secrets, s.Name, name)
			if err != nil {
				return steps.Step{}, err
			}
			hint += "\n  " + key.Public + " " + name
		}
	}
	return steps.Step{
		Name: "the site's git repository",
		Missing: func(ctx context.Context) (string, error) {
			empty, err := remote.Empty(ctx)
			switch {
			case err != nil:
				return "", fmt.Errorf("%w%s", err, hint)
			case !empty:
				return "", nil
			case strings.HasPrefix(remote.URL, "https:"):
				return "", fmt.Errorf("%s is empty, and nautikon has no key with which it could fill it. nautikon render makes the files", remote.URL)
			case s.Release == "":
				return "", errors.New("it is empty, and nautikon fills it from a release: --release <folder>")
			}
			return "it is empty", nil
		},
		Make: func(ctx context.Context) (err error) {
			files, err := secrets.Read(s.Secrets, s.Name)
			if err != nil {
				return err
			}
			temp, err := os.MkdirTemp("", "nautikon-")
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, os.RemoveAll(temp)) }()
			dir := filepath.Join(temp, "repository")
			missing, err := repository.Write(s.Site, s.Release, files, dir)
			if err != nil {
				return err
			}
			if len(missing) > 0 {
				return fmt.Errorf("the release needs files of the site that nobody has made. Put them into %s:\n  %s", s.Secrets, strings.Join(missing, "\n  "))
			}
			return remote.Fill(ctx, dir, "The first files of the site "+s.Name, "nautikon@"+s.Zone)
		},
	}, nil
}
