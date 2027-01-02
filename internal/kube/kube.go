// Package kube talks to a cluster with kubectl.
package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/run"
)

// API is the API of a cluster, with a way in.
type API struct {
	Kubeconfig string   // the file that lets nautikon in
	Kubectl    string   // the program
	Folder     string   // in which it may leave something
	Run        run.Func // runs it
}

// Objects returns all objects of some kinds in a namespace. While the cluster doesn't answer, it
// says why instead: the cluster can be starting, or about to change its leader.
func (a API) Objects(ctx context.Context, namespace, kinds string) (found []any, silent string, err error) {
	var out bytes.Buffer
	err = a.Do(ctx, nil, &out, "get", kinds, "--namespace="+namespace, "--output=json", "--show-managed-fields")
	if exit, ok := errors.AsType[*run.ExitError](err); ok {
		return nil, exit.Message, nil
	}
	if err != nil {
		return nil, "", err
	}
	var list any
	err = json.Unmarshal(out.Bytes(), &list)
	return List(list, "items"), "", err
}

// Look returns how a step finds out what is missing in a cluster.
func (a API) Look(namespace, kinds string, missing func([]any) string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		found, silent, err := a.Objects(ctx, namespace, kinds)
		if err != nil || silent != "" {
			return silent, err
		}
		return missing(found), nil
	}
}

// Apply brings objects into the cluster, in the name of who looks after them.
func (a API) Apply(ctx context.Context, owner string, objects io.Reader) error {
	return a.Do(ctx, objects, nil, "apply", "--server-side", "--force-conflicts", "--field-manager="+owner, "--filename=-")
}

// Do runs kubectl without the settings of whoever runs nautikon. If a controller that has to
// agree doesn't answer, it can just be starting again. So that gets two minutes.
func (a API) Do(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
	c := run.Cmd{
		Args: append([]string{a.Kubectl, "--kubeconfig=" + a.Kubeconfig}, args...),
		Env:  []string{"KUBECACHEDIR=" + a.Folder, "KUBERC=off"}, Stdout: out,
	}
	var text []byte
	if in != nil {
		var err error
		if text, err = io.ReadAll(in); err != nil {
			return err
		}
	}
	for begin := time.Now(); ; {
		if in != nil {
			c.Stdin = bytes.NewReader(text)
		}
		err := a.Run(ctx, c)
		if !Unanswered(err) || time.Since(begin) > 2*time.Minute {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Second):
		}
	}
}

// Unanswered says whether a change has failed because a controller that has to agree to it
// didn't answer.
func Unanswered(err error) bool {
	exit, ok := errors.AsType[*run.ExitError](err)
	return ok && strings.Contains(exit.Message, "failed calling webhook")
}
