package kube_test

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/run"
)

// A controller that has to agree to a change can be starting again at just that moment.
func TestAControllerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	const (
		silent = "kubectl: exit status 1\nError from server (InternalError): Internal error occurred: failed calling webhook \"default.example.org\": failed to call webhook: " +
			"Post \"https://webhook.example.svc:443/mutate?timeout=10s\": dial tcp 192.0.2.1:443: connect: no route to host"
		refused = "kubectl: exit status 1\nError from server (Forbidden): admission webhook \"validation.example.org\" denied the request: the name is too long"
	)
	for name, test := range map[string]struct {
		says     string // kubectl
		times    int    // how often, before it works
		stopped  time.Duration
		want     string
		min, max time.Duration
	}{
		"it works":         {},
		"for a moment":     {says: silent, times: 30, min: 20 * time.Second, max: time.Minute},
		"for good":         {says: silent, times: 1e6, want: silent, min: time.Minute, max: 3 * time.Minute},
		"it says no":       {says: refused, times: 1e6, want: refused},
		"somebody stops":   {says: silent, times: 1e6, stopped: 10 * time.Second, want: "context deadline exceeded", min: 10 * time.Second, max: 10 * time.Second},
		"there is nothing": {says: "kubectl: exit status 1\nError from server (NotFound): secrets \"x\" not found", times: 1, want: "kubectl: exit status 1\nError from server (NotFound): secrets \"x\" not found"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, begin := t.Context(), time.Now()
				if test.stopped > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, test.stopped)
					defer cancel()
				}
				tries := 0
				api := kube.API{Kubectl: "kubectl", Run: func(_ context.Context, c run.Cmd) error {
					if got, err := io.ReadAll(c.Stdin); err != nil || string(got) != "the objects" {
						t.Errorf("try %d gets %q, %v", tries, got, err)
					}
					if tries++; tries > test.times {
						return nil
					}
					return &run.ExitError{Code: 1, Message: test.says}
				}}
				err := api.Apply(ctx, "somebody", strings.NewReader("the objects"))
				if got := fmt.Sprint(err); got != cmp.Or(test.want, "<nil>") {
					t.Errorf("got %s\nwant %s", got, test.want)
				}
				if took := time.Since(begin); took < test.min || took > test.max {
					t.Errorf("it took %s", took)
				}
			})
		})
	}
}
