package repository

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jwillson/nautikon/internal/run"
)

// Remote is the site's repository on its git server.
type Remote struct {
	URL     string
	Key     string   // the path of the ssh key that may change it
	HostKey string   // the public ssh key by which the server proves who it is
	Run     run.Func // runs git
}

// Empty says whether the branch that the clusters read isn't there yet.
func (r Remote) Empty(ctx context.Context) (bool, error) {
	var found strings.Builder
	err := r.git(ctx, nil, &found, "ls-remote", r.URL, "refs/heads/main")
	return found.Len() == 0, err
}

// Fill makes the first commit, with everything in a folder. If somebody else was faster, it
// changes nothing and fails.
func (r Remote) Fill(ctx context.Context, dir, message, email string) error {
	who := []string{"GIT_AUTHOR_NAME=nautikon", "GIT_COMMITTER_NAME=nautikon", "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_EMAIL=" + email}
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"},
		{"add", "--all", "--force"}, // also what a file of the release would leave out
		{"commit", "--quiet", "--message=" + message},
		{"push", "--quiet", r.URL, "main"},
	} {
		if err := r.git(ctx, who, nil, slices.Concat([]string{"-C", dir}, args)...); err != nil {
			return err
		}
	}
	return nil
}

// Copy makes a folder with the last commit on the branch that the clusters read, and returns
// which one that is.
func (r Remote) Copy(ctx context.Context, to string) (commit string, err error) {
	if err := r.git(ctx, nil, nil, "clone", "--quiet", "--depth=1", "--branch=main", r.URL, to); err != nil {
		return "", err
	}
	var out strings.Builder
	err = r.git(ctx, nil, &out, "-C", to, "rev-parse", "HEAD")
	return strings.TrimSpace(out.String()), err
}

// git runs it without the settings of whoever runs nautikon, and with nothing but the key.
// It asks nobody for a password.
func (r Remote) git(ctx context.Context, env []string, out io.Writer, args ...string) (err error) {
	key, err := filepath.Abs(r.Key)
	if err != nil {
		return err
	}
	// ssh can also ask a program for the host key (KnownHostsCommand), but not for somebody
	// who has become a member of libvirt's group with newgrp.
	known, err := os.CreateTemp("", "nautikon-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(known.Name())) }()
	_, err = fmt.Fprintln(known, "site", r.HostKey)
	if err := errors.Join(err, known.Close()); err != nil {
		return err
	}
	env = slices.Concat(env, []string{
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=",
		"GIT_SSH_COMMAND=ssh -F /dev/null -i " + run.Quote(key) + " -o IdentitiesOnly=yes -o BatchMode=yes" +
			" -o ConnectTimeout=10 -o ServerAliveInterval=10 -o StrictHostKeyChecking=yes -o HostKeyAlias=site" +
			" -o GlobalKnownHostsFile=/dev/null -o " + run.Quote(`UserKnownHostsFile="`+known.Name()+`"`),
	})
	return r.Run(ctx, run.Cmd{Args: append([]string{"git"}, args...), Env: env, Stdout: out})
}
