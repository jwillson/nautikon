package watchdog

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// The machines of each cluster. The addresses are those of the example site.
var clusters = []Cluster{
	{Name: "management", Machines: []string{"192.0.2.41", "192.0.2.42"}},
	{Name: "storage", Machines: []string{"192.0.2.81"}},
	{Name: "blue", Machines: []string{"192.0.2.61", "192.0.2.65"}, Tells: true},
}

// world is what the watchdog sees: ntfy, the keeper, and somebody outside who waits for
// its heartbeat. Nothing goes over the network, and the time is not the real one.
type world struct {
	*testing.T
	config Config
	folder string
	dog    *Watchdog

	lock    sync.Mutex
	log     strings.Builder
	told    []notice
	deaf    bool      // ntfy doesn't answer
	refuses bool      // ntfy is well, and takes no notice
	header  string    // with which ntfy knows the watchdog
	keeper  int       // what the unsealer answers. 0 means that it doesn't
	ends    time.Time // the keeper's certificate
	alone   bool      // nobody outside answers
	calls   int       // at the address outside
}

// notice is one that arrived at ntfy.
type notice struct {
	Topic, Title, Message string
	Priority              int
}

func (w *world) RoundTrip(r *http.Request) (*http.Response, error) {
	w.lock.Lock()
	defer w.lock.Unlock()
	code := 200
	if !strings.HasPrefix(r.URL.String(), "http://192.0.2.12:2586/") && r.Header.Get("Authorization") != "" {
		w.Errorf("%s gets the token", r.URL.Host)
	}
	switch what := r.Method + " " + r.URL.String(); what {
	case "POST http://192.0.2.12:2586/", "GET http://192.0.2.12:2586/v1/health":
		if w.deaf {
			return nil, errors.New("connection refused")
		}
		if r.Method == "GET" {
			break
		}
		if got := r.Header.Get("Authorization"); got != w.header {
			w.Errorf("it shows %q", got)
		}
		if w.refuses {
			code = 403
			break
		}
		var n notice
		if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
			w.Error(err)
		}
		w.told = append(w.told, n)
	case "GET https://192.0.2.12:8200/v1/sys/health":
		if code = w.keeper; code == 0 {
			return nil, errors.New("connection refused")
		}
	case "GET https://outside.example.org/secret":
		if w.alone {
			return nil, errors.New("connection refused")
		}
		w.calls++
		code = 202 // as some of them answer
	default:
		w.Errorf("it asks for %s", what)
	}
	return &http.Response{
		StatusCode: code, Status: fmt.Sprintf("%d %s", code, http.StatusText(code)), Body: io.NopCloser(strings.NewReader("")), Request: r,
		TLS: &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{NotAfter: w.ends}}},
	}, nil
}

func (w *world) Write(p []byte) (int, error) {
	w.lock.Lock()
	defer w.lock.Unlock()
	return w.log.Write(p)
}

// test runs a test in a world of its own, in which all is well.
func test(t *testing.T, run func(*world)) {
	t.Helper()
	folder := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		w := &world{T: t, folder: folder, keeper: 200, ends: time.Now().AddDate(2, 0, 0), header: "Bearer tk_watchdog"}
		w.config = Config{Clusters: clusters, Alerts: "http://192.0.2.12:2586", Prefix: "house", Token: "tk_watchdog", Unsealer: "https://192.0.2.12:8200"}
		run(w)
	})
}

// during runs the watchdog while something happens.
func (w *world) during(happens func()) {
	w.Helper()
	var err error
	if w.dog, err = New(w.config, w.folder, w, w); err != nil {
		w.Fatal(err)
	}
	ctx, cancel := context.WithCancel(w.Context())
	ended := make(chan struct{})
	go func() { w.dog.watch(ctx); close(ended) }()
	happens()
	cancel()
	<-ended
}

// send sends something to the watchdog, and returns the number of its answer.
func (w *world) send(from, path, text string) int {
	w.Helper()
	r := httptest.NewRequestWithContext(w.Context(), "POST", path, strings.NewReader(text))
	r.RemoteAddr = from + ":40000"
	answer := httptest.NewRecorder()
	w.dog.handler().ServeHTTP(answer, r)
	return answer.Code
}

// page is what people read, from any computer.
func (w *world) page() string {
	w.Helper()
	r := httptest.NewRequestWithContext(w.Context(), "GET", "/", nil)
	r.RemoteAddr = "192.0.2.99:40000"
	answer := httptest.NewRecorder()
	w.dog.handler().ServeHTTP(answer, r)
	if answer.Code != 200 {
		w.Errorf("the page has %d", answer.Code)
	}
	return answer.Body.String()
}

// pass lets time pass, in which these clusters send a heartbeat every minute.
func (w *world) pass(d time.Duration, names ...string) {
	w.Helper()
	for range d / time.Minute {
		for _, c := range clusters {
			if slices.Contains(names, c.Name) {
				// Any of its machines can be the one.
				if got := w.send(c.Machines[len(c.Machines)-1], "/heartbeat", "{}"); got != 200 {
					w.Errorf("%s gets %d", c.Name, got)
				}
			}
		}
		time.Sleep(time.Minute)
	}
	synctest.Wait()
}

// want compares what people got since the last time.
func (w *world) want(titles ...string) []notice {
	w.Helper()
	w.lock.Lock()
	defer w.lock.Unlock()
	var got []string
	for _, n := range w.told {
		got = append(got, fmt.Sprintf("%s %d %s", n.Topic, n.Priority, n.Title))
	}
	if !slices.Equal(got, titles) {
		w.Errorf("people got %q, want %q", got, titles)
	}
	told := w.told
	w.told = nil
	return told
}

const (
	silent = "house-critical 4 [blue] CRITICAL: silent"
	back   = "house-critical 2 [blue] RESOLVED: silent"
)

func TestSilence(t *testing.T) {
	test(t, func(w *world) {
		w.during(func() {
			w.pass(3*time.Hour, "management", "storage", "blue")
			w.want()
			w.pass(9*time.Minute, "management", "storage")
			w.want() // it can be late
			w.pass(3*time.Minute, "management", "storage")
			told := w.want(silent)
			for _, part := range []string{"2000-01-01 02:59 UTC", "Alertmanager"} {
				if !strings.Contains(told[0].Message, part) {
					w.Errorf("there is no %q in %s", part, told[0].Message)
				}
			}
			w.pass(23*time.Hour, "management", "storage")
			w.want() // people know it
			w.pass(2*time.Hour, "management", "storage")
			w.want(silent) // and could have forgotten it
			w.pass(2*time.Minute, "management", "storage", "blue")
			w.want(back)
			w.pass(2*time.Hour, "management", "storage", "blue")
			w.want()
		})
	})
}

func TestAClusterThatWasNeverHeard(t *testing.T) {
	test(t, func(w *world) {
		w.during(func() {
			w.pass(23*time.Hour, "management", "storage")
			w.want() // somebody is still building it
			w.pass(2*time.Hour, "management", "storage")
			w.want("house-warning 3 [blue] WARNING: never heard")
			w.pass(2*time.Minute, "management", "storage", "blue")
			w.want("house-warning 2 [blue] RESOLVED: never heard")
		})
	})
}

func TestStrangers(t *testing.T) {
	test(t, func(w *world) {
		w.during(func() {
			w.pass(time.Hour, "management", "storage", "blue")
			for range 15 {
				for _, path := range []string{"/heartbeat", "/alert"} {
					if got := w.send("192.0.2.66", path, "{}"); got != 403 {
						w.Errorf("%s: a stranger gets %d", path, got)
					}
				}
				w.pass(time.Minute, "management", "storage")
			}
			w.want(silent)
		})
	})
}

func TestARestart(t *testing.T) {
	test(t, func(w *world) {
		all := []string{"management", "storage", "blue"}
		w.during(func() {
			time.Sleep(time.Second)
			w.send("192.0.2.65", "/heartbeat", "{}")
			time.Sleep(time.Second)
		})
		w.during(func() {
			if !strings.Contains(w.page(), "blue: heard 1s ago") {
				w.Errorf("it forgot a heartbeat:\n%s", w.page())
			}
			w.pass(time.Hour, all...)
		})

		// The gateway was off, and everybody is still there.
		time.Sleep(time.Hour)
		w.during(func() {
			time.Sleep(9 * time.Minute)
			w.pass(time.Hour, all...)
			w.want()
			w.pass(15*time.Minute, "management", "storage")
			w.want(silent)
		})

		// It remembers whom it told what.
		w.during(func() {
			w.pass(time.Hour, "management", "storage")
			w.want()
		})
		time.Sleep(23 * time.Hour)
		w.during(func() {
			w.pass(2*time.Minute, "management", "storage")
			w.want(silent)
		})
		w.during(func() {
			w.pass(2*time.Minute, all...)
			w.want(back)
		})
		w.during(func() {
			w.pass(2*time.Minute, all...)
			w.want()
		})
	})
}

func TestTheWaitForAClusterOutlivesARestart(t *testing.T) {
	test(t, func(w *world) {
		for range 23 {
			w.during(func() { w.pass(time.Hour, "management", "storage") })
		}
		w.want()
		w.during(func() { w.pass(2*time.Hour, "management", "storage") })
		w.want("house-warning 3 [blue] WARNING: never heard")
	})
}

func TestWhenNobodyCanBeTold(t *testing.T) {
	test(t, func(w *world) {
		w.config.Heartbeat = "https://outside.example.org/secret"
		w.during(func() {
			w.pass(time.Hour, "management", "storage", "blue")
			if w.calls < 59 || w.calls > 61 {
				w.Errorf("in an hour, it calls outside %d times", w.calls)
			}
			if w.log.Len() > 0 {
				w.Errorf("all is well, and the log says\n%s", w.log.String())
			}
			// Somebody outside notices it then.
			w.deaf, w.calls = true, 0
			w.pass(time.Hour, "management", "storage")
			if w.calls > 1 {
				w.Errorf("it called outside %d times", w.calls)
			}
			w.want()
			w.deaf = false
			w.pass(2*time.Minute, "management", "storage")
			w.want(silent)
			w.calls = 0
			w.pass(time.Hour, "management", "storage")
			if w.calls < 59 {
				w.Errorf("people know it, and it calls outside %d times in an hour", w.calls)
			}
			// People also hear that it is over.
			w.deaf = true
			w.pass(2*time.Minute, "management", "storage", "blue")
			w.deaf = false
			w.pass(2*time.Minute, "management", "storage", "blue")
			w.want(back)
			// What was over before anybody knew it is no news.
			w.deaf = true
			w.pass(15*time.Minute, "management", "storage")
			w.pass(2*time.Minute, "management", "storage", "blue")
			w.deaf = false
			w.pass(15*time.Minute, "management", "storage", "blue")
			w.want()
			// ntfy can also be well and not take anything, for example if the token is wrong.
			w.refuses = true
			w.pass(15*time.Minute, "management", "storage")
			w.calls = 0
			w.pass(time.Hour, "management", "storage")
			if w.calls > 0 {
				w.Errorf("nobody knows it, and it called outside %d times", w.calls)
			}
			w.refuses, w.alone = false, true
			w.pass(2*time.Minute, "management", "storage")
			w.want(silent)
		})
		if strings.Contains(w.log.String(), "secret") || strings.Contains(w.log.String(), "tk_") {
			w.Errorf("a secret is in the log:\n%s", w.log.String())
		}
		for _, line := range []string{"nobody can be told anything", "nobody has heard yet of [blue] CRITICAL: silent: it says 403", "the heartbeat didn't get outside: connection refused"} {
			if !strings.Contains(w.log.String(), line) {
				w.Errorf("there is no %q in\n%s", line, w.log.String())
			}
		}
	})
}

func TestTheKeeper(t *testing.T) {
	const closed = "house-critical 4 [keeper] CRITICAL: opens no stores"
	test(t, func(w *world) {
		all := []string{"management", "storage", "blue"}
		w.during(func() {
			w.pass(time.Hour, all...)
			w.keeper = 0
			w.pass(4*time.Minute, all...)
			w.keeper = 200
			w.pass(time.Hour, all...)
			w.want() // it only started again
			w.keeper = 0
			w.pass(7*time.Minute, all...)
			if told := w.want(closed); !strings.Contains(told[0].Message, "connection refused") || !strings.Contains(told[0].Message, "nautikon apply") {
				w.Errorf("people read %s", told[0].Message)
			}
			w.keeper = 503 // it answers, and has no key
			w.pass(time.Hour, all...)
			w.want()
			w.keeper = 200
			w.pass(2*time.Minute, all...)
			w.want("house-critical 2 [keeper] RESOLVED: opens no stores")
			w.keeper = 503
			w.pass(7*time.Minute, all...)
			w.want(closed)
		})
	})
}

func TestTheKeepersCertificate(t *testing.T) {
	test(t, func(w *world) {
		all := []string{"management", "storage", "blue"}
		w.ends = time.Now().AddDate(0, 0, 61)
		w.during(func() {
			w.pass(12*time.Hour, all...)
			w.want()
			w.pass(24*time.Hour, all...)
			if told := w.want("house-warning 3 [keeper] WARNING: certificate"); !strings.Contains(told[0].Message, "2000-03-02") || !strings.Contains(told[0].Message, "nautikon apply") {
				w.Errorf("people read %s", told[0].Message)
			}
			// Without an answer, nobody knows it.
			w.keeper = 0
			w.pass(2*time.Minute, all...)
			w.want()
			w.keeper, w.ends = 200, time.Now().AddDate(2, 0, 0)
			w.pass(2*time.Minute, all...)
			w.want("house-warning 2 [keeper] RESOLVED: certificate")
		})
	})
}

func TestASiteWithItsOwnUnsealer(t *testing.T) {
	test(t, func(w *world) {
		w.config.Unsealer = ""
		w.keeper = 0
		w.during(func() { w.pass(time.Hour, "management", "storage", "blue") })
		w.want()
	})
}

func TestAServerForEverybody(t *testing.T) {
	test(t, func(w *world) {
		w.config.Token, w.header = "", ""
		w.during(func() { w.pass(25*time.Hour, "management", "storage") })
		w.want("house-warning 3 [blue] WARNING: never heard")
	})
}

// ahead changes all that the watchdog remembers, as if the clock had been ahead for years.
func (w *world) ahead() {
	w.Helper()
	path := filepath.Join(w.folder, "state.json")
	text, err := os.ReadFile(path)
	if err != nil {
		w.Fatal(err)
	}
	later := regexp.MustCompile(`"(1999|2000)-`).ReplaceAll(text, []byte(`"2040-`))
	if bytes.Equal(text, later) {
		w.Fatalf("there is no time in\n%s", text)
	}
	if err := os.WriteFile(path, later, 0o600); err != nil {
		w.Fatal(err)
	}
}

func TestAClockThatWasAhead(t *testing.T) {
	test(t, func(w *world) {
		all := []string{"management", "storage", "blue"}
		w.during(func() { w.pass(time.Hour, all[:2]...) })
		w.ahead()
		w.during(func() { w.pass(25*time.Hour, all[:2]...) })
		w.want("house-warning 3 [blue] WARNING: never heard")
		w.during(func() { w.pass(time.Hour, all...) })
		w.want("house-warning 2 [blue] RESOLVED: never heard")
		w.ahead()
		w.during(func() { w.pass(15*time.Minute, all[:2]...) })
		w.want(silent)
		w.ahead()
		w.during(func() { w.pass(24*time.Hour+5*time.Minute, all[:2]...) })
		w.want(silent)
		w.ahead()
		w.during(func() { w.pass(time.Hour, all...) })
		w.want(back)
		w.keeper = 503
		w.during(func() { w.pass(2*time.Minute, all...) })
		w.ahead()
		w.during(func() { w.pass(10*time.Minute, all...) })
		w.want("house-critical 4 [keeper] CRITICAL: opens no stores")
	})
}

// fromAlertmanager is what it sends about some alerts with the same name.
func fromAlertmanager(name, severity, status string, number int) string {
	type object map[string]any
	var all []object
	for i := range number {
		all = append(all, object{
			"status": status,
			"labels": object{"alertname": name, "severity": severity, "namespace": "rook", "instance": fmt.Sprintf("disk-%d", i)},
			"annotations": object{
				"summary":     "A disk is gone",
				"description": "Another one\nhas its data. " + strings.Repeat("ß", 3000),
			},
		})
	}
	text, err := json.Marshal(object{"version": "4", "status": status, "alerts": all, "truncatedAlerts": 0})
	if err != nil {
		panic(err)
	}
	return string(text)
}

func TestAlerts(t *testing.T) {
	test(t, func(w *world) {
		w.during(func() {
			// Storage can't tell people by itself.
			if got := w.send("192.0.2.81", "/alert", fromAlertmanager("MirrorBroken", "critical", "firing", 7)); got != 200 {
				w.Errorf("storage gets %d", got)
			}
			told := w.want("house-critical 4 [storage] CRITICAL: MirrorBroken (7)")
			if text := told[0].Message; len(text) > 4096 || !strings.HasPrefix(text, "MirrorBroken in rook, disk-0\n  A disk is gone\n  Another one has its data. ßßß") ||
				!strings.Contains(text, "disk-4") || strings.Contains(text, "disk-5") || !strings.HasSuffix(text, "\nand 2 more") {
				w.Errorf("people read %d bytes:\n%s", len(text), text)
			}
			w.send("192.0.2.81", "/alert", fromAlertmanager("MirrorBroken", "critical", "resolved", 1))
			w.send("192.0.2.42", "/alert", fromAlertmanager("DiskFull", "warning", "firing", 1))
			w.want("house-critical 2 [storage] RESOLVED: MirrorBroken", "house-warning 3 [management] WARNING: DiskFull")

			// The platform can, and some alerts are only for the record.
			w.send("192.0.2.65", "/alert", fromAlertmanager("NodeDown", "critical", "firing", 1))
			w.send("192.0.2.81", "/alert", fromAlertmanager("Chatty", "info", "firing", 1))
			w.want()
			for _, line := range []string{
				`storage: MirrorBroken is firing (critical) in rook, disk-6: A disk is gone`,
				`storage: MirrorBroken is resolved (critical) in rook, disk-0: A disk is gone`,
				`blue: NodeDown is firing (critical) in rook, disk-0: A disk is gone`,
				`storage: Chatty is firing (info) in rook, disk-0: A disk is gone`,
			} {
				if !strings.Contains(w.log.String(), line+"\n") {
					w.Errorf("there is no %q in\n%s", line, w.log.String())
				}
			}

			// Then Alertmanager sends it again.
			w.deaf = true
			if got := w.send("192.0.2.81", "/alert", fromAlertmanager("MirrorBroken", "critical", "firing", 1)); got != 502 {
				w.Errorf("when nobody can be told, storage gets %d", got)
			}
			if got := w.send("192.0.2.65", "/alert", fromAlertmanager("NodeDown", "critical", "firing", 1)); got != 200 {
				w.Errorf("the platform gets %d", got)
			}
			w.deaf = false

			for text, want := range map[string]int{"nonsense": 400, `{"alerts": []}`: 200, strings.Repeat(" ", 9<<20) + "{}": 413} {
				if got := w.send("192.0.2.81", "/alert", text); got != want {
					w.Errorf("%.20q gets %d, want %d", text, got, want)
				}
			}
			w.want()
		})
	})
}

func TestTheWorstAlertOfAGroup(t *testing.T) {
	test(t, func(w *world) {
		w.during(func() {
			w.send("192.0.2.81", "/alert", `{"status": "firing", "alerts": [
				{"status": "resolved", "labels": {"alertname": "A", "severity": "warning"}},
				{"status": "firing", "labels": {"alertname": "A", "severity": "critical", "node": "storage-0"}, "annotations": {"message": "x"}},
				{"status": "firing", "labels": {"alertname": "A", "severity": "warning", "pod": "a"}}], "truncatedAlerts": 4}`)
			if told := w.want("house-critical 4 [storage] CRITICAL: A (7)"); told[0].Message != "A (resolved)\nA, storage-0\nA, a\nand 4 more" {
				w.Errorf("people read %s", told[0].Message)
			}
		})
	})
}

// ntfy makes a file of a message that is too long.
func TestALongAlert(t *testing.T) {
	test(t, func(w *world) {
		w.during(func() {
			long := strings.Repeat("🐕", 300)
			w.send("192.0.2.81", "/alert", strings.ReplaceAll(fromAlertmanager("A", "critical", "firing", 5), "A disk is gone", long))
			told := w.want("house-critical 4 [storage] CRITICAL: A (5)")
			if text := told[0].Message; len(text) > 4096 || len(text) < 4000 || strings.ContainsRune(text, '\uFFFD') {
				w.Errorf("people read %d bytes:\n%s", len(text), text)
			}
		})
	})
}

// A cluster that is ill can still have a lot to say.
func TestAlertsAreNoHeartbeat(t *testing.T) {
	test(t, func(w *world) {
		w.during(func() {
			w.pass(time.Hour, "management", "storage", "blue")
			for range 15 {
				w.send("192.0.2.65", "/alert", fromAlertmanager("NodeDown", "critical", "firing", 1))
				w.pass(time.Minute, "management", "storage")
			}
			w.want(silent)
		})
	})
}

func TestAChangedSite(t *testing.T) {
	test(t, func(w *world) {
		w.during(func() {
			w.pass(time.Hour, "management", "storage", "blue")
			w.pass(15*time.Minute, "management", "storage")
			w.want(silent)
		})
		// The cluster has another name now, and nobody says that blue is back.
		w.config.Clusters = append(slices.Clone(clusters[:2]), Cluster{Name: "green", Machines: clusters[2].Machines})
		w.during(func() {
			w.pass(time.Hour, "management", "storage", "blue")
			if strings.Contains(w.page(), "blue") {
				w.Errorf("people read\n%s", w.page())
			}
		})
		w.want()
		w.during(func() { w.pass(15*time.Minute, "management", "storage") })
		w.want("house-critical 4 [green] CRITICAL: silent")
	})
}

func TestWhatItRemembers(t *testing.T) {
	test(t, func(w *world) {
		path := filepath.Join(w.folder, "state.json")
		// Somebody broke it, and it goes on without.
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			w.Fatal(err)
		}
		w.during(func() { w.pass(time.Hour, "management", "storage", "blue") })
		w.want()
		if !strings.Contains(w.log.String(), "state.json") {
			w.Errorf("the log doesn't say so:\n%s", w.log.String())
		}

		// A disk that is full is no reason to be silent.
		w.folder = filepath.Join(w.folder, "none")
		w.during(func() {
			w.pass(time.Hour, "management", "storage", "blue")
			w.pass(15*time.Minute, "management", "storage")
		})
		w.want(silent)
	})
}

func TestThePageForPeople(t *testing.T) {
	test(t, func(w *world) {
		w.during(func() {
			w.pass(time.Hour, "management", "blue")
			w.keeper = 503
			w.pass(20*time.Minute, "management")
			time.Sleep(12 * time.Second)
			const want = `management: heard 1m12s ago
storage: never heard
blue: heard 21m12s ago

[blue] silent, since 2000-01-01 01:10 UTC
[keeper] opens no stores, since 2000-01-01 01:01 UTC
`
			if got := w.page(); got != want {
				w.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	})
}

func TestACAThatIsNone(t *testing.T) {
	if _, err := New(Config{Clusters: clusters, CA: "nonsense"}, t.TempDir(), io.Discard, nil); err == nil {
		t.Error("no error")
	}
}
