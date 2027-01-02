// Package steps builds a site, one part after the other.
package steps

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"time"
)

// Step is one part of a site.
type Step struct {
	Name string

	// Missing says what the part lacks, or nothing if it is there and right. An error
	// means that nautikon can't tell, or that it has to leave the part alone.
	Missing func(context.Context) (string, error)

	// Make builds the part, or what is missing of it.
	Make func(context.Context) error

	// Within is the time in which nothing may be missing any more after Make. 0 means
	// a minute.
	Within time.Duration

	// Then returns steps that only this part tells, once it is there. They come before
	// the next one. nil for none.
	Then func(context.Context) ([]Step, error)
}

// Run goes through the steps and makes what is missing. Nothing remembers how far it
// got, so a second run goes on where the first one stopped.
func Run(ctx context.Context, out io.Writer, steps []Step) error {
	for _, s := range steps {
		if err := s.run(ctx, out); err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
		if s.Then == nil {
			continue
		}
		more, err := s.Then(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
		if err := Run(ctx, out, more); err != nil {
			return err
		}
	}
	return nil
}

func (s Step) run(ctx context.Context, out io.Writer) error {
	missing, err := s.Missing(ctx)
	if err != nil {
		return err
	}
	if missing == "" {
		_, err := fmt.Fprintf(out, "ok       %s\n", s.Name)
		return err
	}
	if _, err := fmt.Fprintf(out, "missing  %s: %s\n", s.Name, missing); err != nil {
		return err
	}
	begin := time.Now()
	if err := s.Make(ctx); err != nil {
		return err
	}
	limit := cmp.Or(s.Within, time.Minute)
	for {
		if missing, err = s.Missing(ctx); err != nil {
			return err
		}
		if missing == "" {
			_, err := fmt.Fprintf(out, "made     %s, in %s\n", s.Name, time.Since(begin).Round(time.Second))
			return err
		}
		if time.Since(begin) > limit {
			return fmt.Errorf("after %s, still: %s", limit, missing)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Second):
		}
	}
}
