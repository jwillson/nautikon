package steps_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jwillson/nautikon/internal/steps"
)

// part is a part of a site that only remembers whether it is there.
type part struct {
	there bool
	takes time.Duration // from Make until it is there
	from  time.Time     // when that is over
	makes int
	looks int
}

func (p *part) step(name string) steps.Step {
	return steps.Step{
		Name: name,
		Missing: func(context.Context) (string, error) {
			p.looks++
			if p.there || p.makes > 0 && !time.Now().Before(p.from) {
				return "", nil
			}
			return "it is not there", nil
		},
		Make: func(context.Context) error {
			p.makes++
			p.from = time.Now().Add(p.takes)
			return nil
		},
	}
}

func run(t *testing.T, list ...steps.Step) (string, error) {
	var out strings.Builder
	err := steps.Run(t.Context(), &out, list)
	return out.String(), err
}

func TestOnlyWhatIsMissingIsMade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old, slow := &part{there: true}, &part{takes: 42 * time.Second}
		list := []steps.Step{old.step("the network"), slow.step("the gateway")}
		got, err := run(t, list...)
		const want = `ok       the network
missing  the gateway: it is not there
made     the gateway, in 42s
`
		if err != nil || got != want || old.makes != 0 || slow.makes != 1 {
			t.Errorf("got %s, %v, made %d and %d times", got, err, old.makes, slow.makes)
		}
		if got, err := run(t, list...); err != nil || got != "ok       the network\nok       the gateway\n" || slow.makes != 1 {
			t.Errorf("the second time: got %s, %v, made %d times", got, err, slow.makes)
		}
	})
}

func TestAPartThatNeverComes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		never, after := &part{takes: 10 * time.Hour}, &part{}
		first := never.step("the gateway")
		first.Within = 5 * time.Minute
		first.Help = "Look behind it."
		begin := time.Now()
		got, err := run(t, first, after.step("the keeper"))
		if err == nil || err.Error() != "the gateway: after 5m0s, still: it is not there\nLook behind it." {
			t.Errorf("got %v", err)
		}
		if took := time.Since(begin); took < 5*time.Minute || took > 6*time.Minute {
			t.Errorf("it took %v", took)
		}
		if after.looks != 0 || strings.Contains(got, "made") {
			t.Errorf("it went on: %s", got)
		}
	})
}

// Somebody else builds such a part, and can fail on the way.
func TestAPartThatTakesMoreThanOneTry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slow := &part{takes: 4 * time.Second}
		step := slow.step("the gateway")
		says := []string{"", "it has no power", "", "it has no power again"}
		step.Again = func(context.Context) (string, error) {
			if slow.makes != 1 || slow.looks != 6-len(says) {
				t.Errorf("it is asked after %d looks and %d times Make", slow.looks, slow.makes)
			}
			why := says[0]
			says = says[1:]
			return why, nil
		}
		got, err := run(t, step)
		const want = `missing  the gateway: it is not there
again    the gateway: it has no power
again    the gateway: it has no power again
made     the gateway, in 4s
`
		if err != nil || got != want {
			t.Errorf("got %s, %v", got, err)
		}
		if got, err := run(t, step); err != nil || got != "ok       the gateway\n" {
			t.Errorf("the second time: got %s, %v", got, err)
		}

		gaveUp := errors.New("it never has power")
		slow = &part{takes: time.Minute}
		step = slow.step("the gateway")
		step.Again = func(context.Context) (string, error) { return "", gaveUp }
		if _, err := run(t, step); !errors.Is(err, gaveUp) || err.Error() != "the gateway: it never has power" {
			t.Errorf("got %v", err)
		}
	})
}

func TestAFailureStopsTheRun(t *testing.T) {
	broken := errors.New("the disk is full")
	yes := func(context.Context) (string, error) { return "it is not there", nil }
	for name, step := range map[string]steps.Step{
		"looking": {Missing: func(context.Context) (string, error) { return "", broken }},
		"making":  {Missing: yes, Make: func(context.Context) error { return broken }},
		"looking again": func() steps.Step {
			made := false
			return steps.Step{
				Missing: func(context.Context) (string, error) {
					if made {
						return "", broken
					}
					return "it is not there", nil
				},
				Make: func(context.Context) error { made = true; return nil },
			}
		}(),
	} {
		step.Name = "the gateway"
		after := &part{}
		got, err := run(t, step, after.step("the keeper"))
		if !errors.Is(err, broken) || !strings.HasPrefix(err.Error(), "the gateway: ") || after.looks != 0 || strings.Contains(got, "made") || strings.Contains(got, "ok") {
			t.Errorf("%s: got %s, %v", name, got, err)
		}
	}
}

func TestStopWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		time.AfterFunc(10*time.Second, func() { cancel(errors.New("stopped")) })
		begin := time.Now()
		err := steps.Run(ctx, &strings.Builder{}, []steps.Step{(&part{takes: time.Minute}).step("the gateway")})
		if err == nil || err.Error() != "the gateway: stopped" || time.Since(begin) != 10*time.Second {
			t.Errorf("got %v after %v", err, time.Since(begin))
		}
	})
}

// What a cluster gets is in the site's repository, which an earlier step can have filled.
func TestStepsThatAreKnownLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repository, network, keeper := &part{}, &part{}, &part{there: true}
		asked := 0
		first := repository.step("the repository")
		first.Then = func(context.Context) ([]steps.Step, error) {
			asked++
			if repository.makes == 0 {
				t.Error("it is asked before the repository is there")
			}
			return []steps.Step{network.step("the network")}, nil
		}
		got, err := run(t, first, keeper.step("the keeper"))
		const want = `missing  the repository: it is not there
made     the repository, in 0s
missing  the network: it is not there
made     the network, in 0s
ok       the keeper
`
		if err != nil || got != want || asked != 1 {
			t.Errorf("got %s, %v, asked %d times", got, err, asked)
		}

		broken := steps.Step{Name: "the network", Missing: func(context.Context) (string, error) { return "", errors.New("nobody answers") }}
		for want, then := range map[string]func(context.Context) ([]steps.Step, error){
			"the repository: it has no clusters": func(context.Context) ([]steps.Step, error) { return nil, errors.New("it has no clusters") },
			"the network: nobody answers":        func(context.Context) ([]steps.Step, error) { return []steps.Step{broken}, nil },
		} {
			first.Then = then
			after := &part{}
			if _, err := run(t, first, after.step("the keeper")); err == nil || err.Error() != want || after.looks != 0 {
				t.Errorf("got %v, want %s, and looked %d times at the next one", err, want, after.looks)
			}
		}
	})
}
