// Package watchdog notices when a cluster is silent, and tells people.
//
// A cluster can't tell that it is dead. So each of them sends a heartbeat, and somebody
// outside waits for it. The watchdog also looks at the keeper, and brings the alerts of the
// clusters that can't tell people by themselves.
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
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jwillson/nautikon/internal/web"
)

const (
	every   = time.Minute      // it looks at everything
	silence = 10 * time.Minute // without a heartbeat. Alertmanager sends one every minute or two
	first   = 24 * time.Hour   // for the first heartbeat, while somebody still builds the cluster
	restart = 5 * time.Minute  // for the keeper, until people hear about it
	again   = 24 * time.Hour   // after which people hear about the same thing once more
	renewal = 60 * 24 * time.Hour
)

// Watchdog waits for the heartbeats of the clusters.
type Watchdog struct {
	Config
	machines map[netip.Addr]Cluster
	network  http.Client
	file     string // where the state is
	log      *log.Logger
	started  time.Time

	lock  sync.Mutex
	state state
}

// state is what a restart must not forget.
type state struct {
	Clusters map[string]*signs   `json:"clusters"`
	Problems map[string]*problem `json:"problems"`
}

// signs are the heartbeats of a cluster.
type signs struct {
	Since time.Time `json:"since"` // when the watchdog began to wait for them
	Last  time.Time `json:"last"`  // zero if there was none
}

// problem is something that is wrong.
type problem struct {
	Severity string    `json:"severity"`
	Since    time.Time `json:"since"`
	Told     time.Time `json:"told"` // when people heard about it last. Zero if they don't know it
}

// New returns a watchdog that goes on where the last one stopped. Its state is in a
// folder. A nil network is the real one.
func New(c Config, folder string, output io.Writer, network http.RoundTripper) (*Watchdog, error) {
	if network == nil {
		roots, err := x509.SystemCertPool()
		if err != nil {
			return nil, err
		}
		if c.CA != "" && !roots.AppendCertsFromPEM([]byte(c.CA)) {
			return nil, errors.New("the keeper's CA is not a certificate")
		}
		network = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	}
	w := &Watchdog{
		Config: c, machines: map[netip.Addr]Cluster{}, network: http.Client{Transport: network, Timeout: 10 * time.Second},
		file: filepath.Join(folder, "state.json"), log: log.New(output, "", 0), started: time.Now(),
	}
	for _, c := range c.Clusters {
		for _, m := range c.Machines {
			address, err := netip.ParseAddr(m)
			if err != nil {
				return nil, err
			}
			w.machines[address] = c
		}
	}
	w.remember()
	return w, nil
}

// remember reads the state. Without one, or if it is broken, the watchdog starts anew.
//
// If the clock was ahead for a while, there are times in it that are still to come. They
// count as now. Otherwise a silence would not be over for years.
func (w *Watchdog) remember() {
	text, err := os.ReadFile(w.file)
	if err == nil {
		err = json.Unmarshal(text, &w.state)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		w.logf("%s can't be read, so everything starts anew: %v", w.file, err)
		w.state = state{}
	}
	past := func(t *time.Time) {
		if t.After(w.started) {
			*t = w.started
		}
	}
	old := w.state
	w.state = state{map[string]*signs{}, map[string]*problem{}}
	for _, c := range w.Clusters {
		s := old.Clusters[c.Name]
		if s == nil {
			s = &signs{Since: w.started}
		}
		past(&s.Since)
		past(&s.Last)
		w.state.Clusters[c.Name] = s
	}
	for name, p := range old.Problems {
		if p != nil {
			past(&p.Since)
			past(&p.Told)
			w.state.Problems[name] = p
		}
	}
}

// Serve waits for the clusters until the context ends.
func (w *Watchdog) Serve(ctx context.Context, listener net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	var watch sync.WaitGroup
	watch.Go(func() { w.watch(ctx) })
	err := web.Serve(ctx, listener, w.handler())
	cancel()
	watch.Wait()
	return err
}

// handler answers the clusters, and shows people what the watchdog knows.
func (w *Watchdog) handler() http.Handler {
	// A cluster is known by its address, and not by what it says.
	from := func(do func(http.ResponseWriter, *http.Request, Cluster)) http.HandlerFunc {
		return func(answer http.ResponseWriter, r *http.Request) {
			sender, err := netip.ParseAddrPort(r.RemoteAddr)
			cluster, ok := w.machines[sender.Addr()]
			if err != nil || !ok {
				w.logf("%s is no machine of the site's clusters, and calls %s", r.RemoteAddr, r.URL.Path)
				http.Error(answer, "not one of the site's clusters", http.StatusForbidden)
				return
			}
			do(answer, r, cluster)
		}
	}
	all := http.NewServeMux()
	all.HandleFunc("POST /heartbeat", from(w.heard))
	all.HandleFunc("POST /alert", from(w.alert))
	all.HandleFunc("GET /{$}", w.show)
	return all
}

func (w *Watchdog) heard(_ http.ResponseWriter, _ *http.Request, c Cluster) {
	w.lock.Lock()
	defer w.lock.Unlock()
	w.state.Clusters[c.Name].Last = time.Now()
}

func (w *Watchdog) show(answer http.ResponseWriter, _ *http.Request) {
	w.lock.Lock()
	defer w.lock.Unlock()
	var text strings.Builder
	for _, c := range w.Clusters {
		heard := "never heard"
		if last := w.state.Clusters[c.Name].Last; !last.IsZero() {
			heard = "heard " + time.Since(last).Round(time.Second).String() + " ago"
		}
		fmt.Fprintf(&text, "%s: %s\n", c.Name, heard)
	}
	for i, name := range slices.Sorted(maps.Keys(w.state.Problems)) {
		if i == 0 {
			text.WriteString("\n")
		}
		fmt.Fprintf(&text, "%s, since %s\n", name, at(w.state.Problems[name].Since))
	}
	_, _ = io.WriteString(answer, text.String()) //nolint:errcheck // nobody is there any more
}

// watch looks at everything again and again.
func (w *Watchdog) watch(ctx context.Context) {
	defer w.save()
	for {
		w.check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// sight is one of the things that the watchdog looks at, as it is now.
type sight struct {
	who, what string // whose problem it would be, and which one
	severity  string
	patience  time.Duration // how long it may last until people hear about it
	wrong     string        // what is wrong, for people. It is empty if all is well
	hidden    bool          // nobody can see it at this moment
}

func (s sight) name() string { return "[" + s.who + "] " + s.what }

// look returns everything that could be wrong, in a fixed order.
func (w *Watchdog) look(ctx context.Context) []sight {
	all := w.clusters()
	if w.Unsealer == "" {
		return all
	}
	ends, err := w.askKeeper(ctx)
	store := sight{who: "keeper", what: "opens no stores", severity: "critical", patience: restart}
	if err != nil {
		store.wrong = "The keeper doesn't open the platform's store: " + err.Error() + ". As long as the platform runs, it works on. " +
			"If the keeper has restarted, it has lost its key: then run nautikon apply on the host."
	}
	certificate := sight{who: "keeper", what: "certificate", severity: "warning", hidden: ends.IsZero()}
	if time.Until(ends) < renewal {
		certificate.wrong = "The keeper's certificate ends at " + at(ends) + ". nautikon apply on the host makes another one."
	}
	return append(all, store, certificate)
}

// clusters looks at the heartbeats.
func (w *Watchdog) clusters() []sight {
	w.lock.Lock()
	defer w.lock.Unlock()
	var all []sight
	for _, c := range w.Clusters {
		signs := w.state.Clusters[c.Name]
		never := sight{who: c.Name, what: "never heard", severity: "warning"}
		silent := sight{who: c.Name, what: "silent", severity: "critical"}
		if signs.Last.IsZero() {
			if time.Since(signs.Since) > first {
				never.wrong = "The watchdog has waited for a heartbeat of " + c.Name + " since " + at(signs.Since) + ", and none has come. " +
					"Either the cluster isn't there yet, or its Alertmanager doesn't reach the watchdog."
			}
		} else {
			// While the watchdog itself was off, it heard nobody. So a cluster gets its time
			// after a restart too, unless it was silent before.
			old := w.state.Problems[silent.name()]
			if old != nil && !signs.Last.After(old.Since) || time.Since(signs.Last) > silence && time.Since(w.started) > silence {
				silent.wrong = "The last heartbeat of " + c.Name + " came at " + at(signs.Last) + ". Its Alertmanager, its Prometheus, its network or the whole cluster is down."
			}
		}
		all = append(all, never, silent)
	}
	return all
}

// askKeeper returns an error if the keeper can't open stores. It also returns when its
// certificate ends, if it shows one.
func (w *Watchdog) askKeeper(ctx context.Context) (ends time.Time, err error) {
	shown, err := w.ask(ctx, http.MethodGet, w.Unsealer+"/v1/sys/health", nil)
	if shown != nil && len(shown.PeerCertificates) > 0 {
		ends = shown.PeerCertificates[0].NotAfter
	}
	return ends, err
}

// check tells people what is wrong, and when that is over.
func (w *Watchdog) check(ctx context.Context) {
	all := w.look(ctx)
	if ctx.Err() != nil {
		return // what failed now failed because of that
	}
	told := true
	for _, s := range all {
		told = w.report(ctx, s) && told
	}
	w.forget(all)
	w.save()

	// Whoever waits outside hears nothing if people can't be told.
	if _, err := w.ask(ctx, http.MethodGet, w.Alerts+"/v1/health", nil); err != nil {
		w.logf("nobody can be told anything at this moment: %v", err)
		told = false
	}
	if told && w.Heartbeat != "" {
		if _, err := w.ask(ctx, http.MethodGet, w.Heartbeat, nil); err != nil {
			w.logf("the heartbeat didn't get outside: %v", err)
		}
	}
}

// report tells people about one thing, if it is news. It returns false if they should know
// and don't.
func (w *Watchdog) report(ctx context.Context, s sight) bool {
	if s.hidden {
		return true
	}
	w.lock.Lock()
	p := w.state.Problems[s.name()]
	if p == nil && s.wrong != "" {
		p = &problem{Severity: s.severity, Since: time.Now()}
		w.state.Problems[s.name()] = p
	}
	w.lock.Unlock()
	switch {
	case p == nil:
		return true
	case s.wrong == "" && p.Told.IsZero(): // nobody knew it
	case s.wrong == "":
		if w.tell(ctx, s.who, s.what, p.Severity, true, "It is over. It began at "+at(p.Since)+".") != nil {
			return false
		}
	case time.Since(p.Since) < s.patience || time.Since(p.Told) < again:
		return true
	default:
		if w.tell(ctx, s.who, s.what, p.Severity, false, s.wrong) != nil {
			return false
		}
		w.lock.Lock()
		defer w.lock.Unlock()
		p.Told = time.Now()
		return true
	}
	w.lock.Lock()
	defer w.lock.Unlock()
	delete(w.state.Problems, s.name())
	return true
}

// forget removes the problems of clusters that the site doesn't have any more.
func (w *Watchdog) forget(all []sight) {
	names := map[string]bool{}
	for _, s := range all {
		names[s.name()] = true
	}
	w.lock.Lock()
	defer w.lock.Unlock()
	maps.DeleteFunc(w.state.Problems, func(name string, _ *problem) bool { return !names[name] })
}

// save writes the state to the disk. At no time is there half of it.
func (w *Watchdog) save() {
	w.lock.Lock()
	text, err := json.Marshal(w.state)
	w.lock.Unlock()
	if err == nil {
		err = write(w.file, text)
	}
	if err != nil {
		w.logf("the state can't be kept: %v", err)
	}
}

func write(path string, text []byte) error {
	file, err := os.Create(path + ".new")
	if err != nil {
		return err
	}
	_, err = file.Write(text)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// tell tells people, on the topic for the severity.
func (w *Watchdog) tell(ctx context.Context, who, what, severity string, over bool, text string) error {
	kind, priority := strings.ToUpper(severity), map[string]int{"critical": 4, "warning": 3}[severity]
	if over {
		kind, priority = "RESOLVED", 2
	}
	title := "[" + who + "] " + kind + ": " + what
	text = strings.ToValidUTF8(text[:min(longestMessage, len(text))], "") // the cut can go through a letter
	body, err := json.Marshal(map[string]any{"topic": w.Prefix + "-" + severity, "title": title, "message": text, "priority": priority})
	if err != nil {
		return err
	}
	if _, err := w.ask(ctx, http.MethodPost, w.Alerts+"/", body); err != nil {
		w.logf("nobody has heard yet of %s: %v", title, err)
		return err
	}
	w.logf("people have heard of %s", title)
	return nil
}

// ask sends a request, and returns an error unless all is well. It also returns how the
// other side proved who it is, if it answers over https. Nothing secret is in the error,
// such as the address.
func (w *Watchdog) ask(ctx context.Context, method, address string, body []byte) (*tls.ConnectionState, error) {
	request, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("it has no address")
	}
	if w.Token != "" && strings.HasPrefix(address, w.Alerts+"/") {
		request.Header.Set("Authorization", "Bearer "+w.Token)
	}
	answer, err := w.network.Do(request)
	if hidden, ok := errors.AsType[*url.Error](err); ok {
		return nil, hidden.Err
	}
	if err != nil {
		return nil, err
	}
	if err := answer.Body.Close(); err != nil {
		return answer.TLS, err
	}
	if answer.StatusCode/100 != 2 {
		return answer.TLS, errors.New("it says " + answer.Status)
	}
	return answer.TLS, nil
}

func (w *Watchdog) logf(format string, args ...any) { w.log.Printf(format, args...) }

// at is how people read a time.
func at(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }
