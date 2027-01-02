// Package kube talks to a cluster with kubectl.
package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/jwillson/nautikon/internal/run"
)

// API is the API of a cluster, with a way in.
type API struct {
	Kubeconfig string   // the file that lets nautikon in
	Kubectl    string   // the program
	Folder     string   // in which it may leave something
	Run        run.Func // runs it
}

// Look returns how a step finds out what is missing. While the cluster doesn't answer, that
// is the answer: it can be starting, or about to change its leader.
func (a API) Look(namespace, kinds string, missing func([]any) string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		var out bytes.Buffer
		err := a.Do(ctx, nil, &out, "get", kinds, "--namespace="+namespace, "--output=json")
		if exit, ok := errors.AsType[*run.ExitError](err); ok {
			return exit.Message, nil
		}
		if err != nil {
			return "", err
		}
		var found any
		if err := json.Unmarshal(out.Bytes(), &found); err != nil {
			return "", err
		}
		return missing(List(found, "items")), nil
	}
}

// Apply brings objects into the cluster, in the name of who looks after them.
func (a API) Apply(ctx context.Context, owner string, objects io.Reader) error {
	return a.Do(ctx, objects, nil, "apply", "--server-side", "--force-conflicts", "--field-manager="+owner, "--filename=-")
}

// Do runs kubectl without the settings of whoever runs nautikon.
func (a API) Do(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
	return a.Run(ctx, run.Cmd{
		Args: append([]string{a.Kubectl, "--kubeconfig=" + a.Kubeconfig}, args...),
		Env:  []string{"KUBECACHEDIR=" + a.Folder, "KUBERC=off"}, Stdin: in, Stdout: out,
	})
}
