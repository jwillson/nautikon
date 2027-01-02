package machines_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/machines"
	"github.com/jwillson/nautikon/internal/remote/remotetest"
	"github.com/jwillson/nautikon/internal/repository"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
)

// startKeeper starts a machine, and returns what it has to do as the keeper of the
// example, and the folder with the site's secrets. The platform is called blue, and the
// alerts start with house. Behind has the address of a machine of the platform, and another
// one of the storage cluster.
func startKeeper(t *testing.T, changes ...string) (world, machines.Keeper, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("it starts a container")
	}
	t.Parallel()
	s := example(t, append(changes, "name: platform  #", "name: blue  #", "  # What the site has already", "  alerts_prefix: house\n  # What the site has already")...)
	w := world{t, remotetest.Keeper(t)}
	s.Admin.SSHKeys = w.keys("admin")
	dir := filepath.Join(t.TempDir(), "secrets")
	if _, err := secrets.Make(t.Context(), dir, s); err != nil {
		t.Fatal(err)
	}
	k := machines.Keeper{Site: s, OpenBao: hosttest.Program(t, host.OpenBao), Ntfy: hosttest.Program(t, host.Ntfy), Program: remotetest.Program(t)}
	var errs [3]error
	k.TLS, errs[0] = secrets.ForKeeper(dir, s)
	if s.Runs("unseal") {
		k.Unsealer, errs[1] = secrets.ForUnsealing(dir, s.Name)
	}
	k.Accounts, errs[2] = secrets.ForAlerts(dir, s)
	if err := errors.Join(errs[:]...); err != nil {
		t.Fatal(err)
	}
	w.in(remotetest.Itself, "echo 127.0.1.1 example-keeper.k8s.example.org example-keeper >>/etc/hosts") // as cloud-init does
	w.in(remotetest.Behind, "for a in 65 81; do ip address add 192.0.2.$a/24 dev card; done; ip route add default via 192.0.2.1")
	return w, k, dir
}

// open returns the ports of the keeper that somebody reaches.
func (w world) open(network, from string) []string {
	w.Helper()
	ports, script := []string{"22", "80", "443", "2586", "8200", "8201", "9095"}, ""
	for _, p := range ports {
		script += fmt.Sprintf("{ nc -z -w 2 -s %s 192.0.2.12 %s 2>/dev/null && echo %[2]s; } &\n", from, p)
	}
	got := strings.Fields(w.in(network, script+"wait"))
	slices.SortFunc(got, func(a, b string) int { return slices.Index(ports, a) - slices.Index(ports, b) })
	return got
}

// store is the platform's OpenBao, with a secret in it. It opens with what the release
// knows: the address, the CA, the name of the key and the token.
func (w world) store(k machines.Keeper) (opens func() error) {
	w.Helper()
	values := repository.Variables(k.Site)
	w.in(remotetest.Itself, `mkdir /platform
cat >/platform/config.hcl <<'END'
storage "pebbledb" {
  path = "/platform/data"
}
listener "tcp" {
  address = "127.0.0.1:8200"
  tls_disable = true
}
seal "transit" {
  address = "`+values["SITE_UNSEAL_URL"]+`"
  mount_path = "transit/"
  key_name = "`+values["SITE_PLATFORM_NAME"]+`"
  tls_ca_cert = "/etc/nautikon/keeper-ca.crt"
}
END
systemd-run --quiet --unit=platform --setenv=BAO_TOKEN=`+run.Quote(k.Unsealer.Token)+` nsenter --net=/run/netns/behind bao server -config=/platform/config.hcl`)
	const here = "export BAO_ADDR=http://127.0.0.1:8200\n"
	root := w.in(remotetest.Behind, here+`until bao status >/dev/null 2>&1 || [ $? = 2 ]; do sleep 0.2; done
bao operator init -recovery-shares=1 -recovery-threshold=1 | awk '/Root Token/ {print $4}'`)
	w.in(remotetest.Behind, here+"export BAO_TOKEN="+root+"\nuntil bao secrets enable -path=secret kv >/dev/null 2>&1; do sleep 0.2; done\nbao kv put secret/a b=c >/dev/null")
	return func() error {
		w.Helper()
		// A store that doesn't open ends, as its pod does.
		out, err := w.In(w.Context(), remotetest.Behind, here+`systemctl restart platform 2>/dev/null || systemd-run --quiet --unit=platform --setenv=BAO_TOKEN=`+run.Quote(k.Unsealer.Token)+` nsenter --net=/run/netns/behind bao server -config=/platform/config.hcl
until bao status >/dev/null 2>&1; do systemctl --quiet is-active platform || exit 1; sleep 0.2; done
BAO_TOKEN=`+root+` bao kv get -field=b secret/a`)
		if err == nil && strings.TrimSpace(out) != "c" {
			err = fmt.Errorf("the secret is %q", out)
		}
		return err
	}
}

func TestKeeper(t *testing.T) {
	w, k, _ := startKeeper(t)
	all := []string{"access", "firewall", "time", "unseal", "alerts"}
	w.want("made at first", w.setUp(k), all...)
	w.want("made again", w.setUp(k))
	values := repository.Variables(k.Site)

	t.Run("who reaches it", func(t *testing.T) {
		w := world{t, w.Machine}
		w.want("the host", w.open(remotetest.Host, "192.0.2.2"), "22", "443", "2586")
		w.want("the gateway", w.open(remotetest.Outside, "192.0.2.1"), "22", "443", "2586", "8200")
		w.want("the platform", w.open(remotetest.Behind, "192.0.2.65"), "443", "2586", "8200")
		w.want("another machine", w.open(remotetest.Behind, "192.0.2.81"), "443", "2586")
		w.want("people outside", w.open(remotetest.Outside, "203.0.113.1"), "443")
	})

	t.Run("the platform's store opens by itself", func(t *testing.T) {
		t.Parallel()
		w := world{t, w.Machine}
		opens := w.store(k)
		if err := opens(); err != nil {
			t.Fatal(err)
		}
		// The keeper's program crashes, and comes back by itself.
		w.in(remotetest.Itself, `systemctl kill --signal=KILL nautikon-unseal; sleep 1
for i in {1..100}; do systemctl --quiet is-active nautikon-unseal && exit; sleep 0.2; done; exit 1`)
		if err := opens(); err != nil {
			t.Errorf("after a crash: %v", err)
		}
		// The keeper restarts. Then it has lost its key, and only nautikon brings it back.
		w.in(remotetest.Itself, "systemctl stop nautikon-unseal; rm -r /run/nautikon; systemctl start nautikon-unseal")
		if err := opens(); err == nil {
			t.Error("it opens without the key")
		}
		w.want("made after a restart", w.setUp(k), "unseal")
		if err := opens(); err != nil {
			t.Errorf("after a restart: %v", err)
		}

		// What is on the disk doesn't open anything.
		got := w.in(remotetest.Itself, "find / /run -xdev -type f ! -path '/run/netns/*' ! -name platform.service -print0 | { xargs -0 grep -lF -e "+run.Quote(k.Unsealer.Key)+" -e "+run.Quote(k.Unsealer.Token)+" || true; } | sort")
		if got != "/run/nautikon/unseal/key\n/run/nautikon/unseal/token" {
			t.Errorf("the key and the token are in\n%s", got)
		}
		if got := w.in(remotetest.Itself, "journalctl --no-pager | grep -cF -e "+run.Quote(k.Unsealer.Key)+" -e "+run.Quote(k.Unsealer.Token)+" || true"); got != "0" {
			t.Errorf("they are in %s lines of the log", got)
		}
		// But the log tells who used the key.
		w.in(remotetest.Itself, `journalctl --unit=nautikon-unseal --no-pager | grep '"path":"transit/decrypt/blue"' | grep '"remote_address":"192.0.2.65"' >/dev/null`)
		// And nobody has all rights in it, since the last start either.
		w.in(remotetest.Itself, `journalctl --unit=nautikon-unseal --no-pager _SYSTEMD_INVOCATION_ID="$(systemctl show -P InvocationID nautikon-unseal)" | grep '"path":"auth/token/revoke-self"' | grep '"policies":\["root"\]' >/dev/null`)
	})

	t.Run("the key is for nothing else", func(t *testing.T) {
		t.Parallel()
		w := world{t, w.Machine}
		// ask returns the number of the answer.
		ask := func(token, method, path, data string) string {
			return w.in(remotetest.Behind, "curl --silent --output /dev/null --write-out '%{http_code}' --cacert /etc/nautikon/keeper-ca.crt --header 'X-Vault-Token: "+token+"' --request "+method+" --data "+run.Quote(data)+" "+values["SITE_UNSEAL_URL"]+"/v1/"+path)
		}
		const text = `{"plaintext": "bmF1dGlrb24="}`
		if got := ask(k.Unsealer.Token, "POST", "transit/encrypt/blue", text); got != "200" {
			t.Errorf("the platform gets %s", got)
		}
		if got := ask("stranger", "POST", "transit/encrypt/blue", text); got != "403" {
			t.Errorf("a stranger gets %s", got)
		}
		for path, method := range map[string]string{
			"transit/export/encryption-key/blue": "GET",
			"transit/keys/blue":                  "GET",
			"transit/keys/blue/config":           "POST",
			"transit/encrypt/another":            "POST",
			"sys/mounts":                         "GET",
			"auth/token/create":                  "POST",
		} {
			if got := ask(k.Unsealer.Token, method, path, text); got != "403" {
				t.Errorf("%s %s: got %s", method, path, got)
			}
		}
		// Nobody can make himself its master.
		if got := ask("", "POST", "sys/init", `{"secret_shares": 1, "secret_threshold": 1}`); got != "400" {
			t.Errorf("a second init gets %s", got)
		}
	})

	t.Run("alerts", func(t *testing.T) {
		t.Parallel()
		w := world{t, w.Machine}
		topic := func(name string) string {
			return values["SITE_NTFY_URL"] + "/" + values["SITE_NTFY_PREFIX"] + "-" + name
		}
		const answer = "curl --silent --max-time 10 --output /dev/null --write-out '%{http_code}' "
		bearer := func(a secrets.Account) string { return "--header 'Authorization: Bearer " + a.Token + "' " }
		admin := "--user admin:" + k.Accounts.Admin.Password + " "

		// An alert as the platform's Alertmanager sends it.
		send := func(topic, status string, alerts int) {
			t.Helper()
			type alert map[string]any
			labels := map[string]string{"alertname": "DiskFull", "severity": "critical", "namespace": "storage"}
			message := map[string]any{"version": "4", "status": status, "receiver": "critical", "commonLabels": labels, "truncatedAlerts": 2}
			var all []alert
			for i := range alerts {
				all = append(all, alert{
					"status": status, "startsAt": "2027-01-02T00:00:00Z",
					"labels":      map[string]string{"alertname": "DiskFull", "severity": "critical", "namespace": "storage", "instance": fmt.Sprintf("disk-%d", i)},
					"annotations": map[string]string{"summary": "The disk is full", "description": "Nothing fits\nany more."},
				})
			}
			message["alerts"] = all
			text, err := json.Marshal(message)
			if err != nil {
				t.Fatal(err)
			}
			if got := w.in(remotetest.Behind, answer+bearer(k.Accounts.Platform)+"--data-binary "+run.Quote(string(text))+" '"+topic+"?template="+values["SITE_NTFY_PREFIX"]+"-am-"+values["SITE_PLATFORM_NAME"]+"'"); got != "200" {
				t.Errorf("sending gets %s", got)
			}
		}
		send(topic("critical"), "firing", 7)
		send(topic("critical"), "resolved", 1)
		// People read it, also outside.
		const site = "https://example-keeper.k8s.example.org"
		const people = "--cacert /etc/nautikon/keeper-ca.crt --resolve example-keeper.k8s.example.org:443:192.0.2.12 --interface 203.0.113.1 "
		read := func() (all []struct {
			Title, Message string
			Priority       int
		}) {
			t.Helper()
			for line := range strings.Lines(w.in(remotetest.Outside, "curl --silent --show-error --fail "+people+admin+site+"/house-critical/json?poll=1")) {
				all = append(all, struct {
					Title, Message string
					Priority       int
				}{})
				if err := json.Unmarshal([]byte(line), &all[len(all)-1]); err != nil {
					t.Fatal(err)
				}
			}
			return all
		}
		got := read()
		if len(got) != 2 {
			t.Fatalf("there are %d messages: %v", len(got), got)
		}
		if got[0].Title != "[blue] CRITICAL: DiskFull (9)" || got[0].Priority != 4 {
			t.Errorf("got %+v", got[0])
		}
		for _, want := range []string{"7 firing", "disk-0", "disk-4", "The disk is full", "Nothing fits any more.", "4 more"} {
			if !strings.Contains(got[0].Message, want) {
				t.Errorf("there is no %q in\n%s", want, got[0].Message)
			}
		}
		if strings.Contains(got[0].Message, "disk-5") {
			t.Errorf("it is too long:\n%s", got[0].Message)
		}
		if got[1].Title != "[blue] RESOLVED: DiskFull (3)" || got[1].Priority != 2 {
			t.Errorf("got %+v", got[1])
		}
		if page := w.in(remotetest.Outside, "curl --silent --fail "+people+site+"/"); !strings.Contains(page, "<html") {
			t.Errorf("the web page is %q", page)
		}

		for _, test := range []struct{ who, network, options, want string }{
			{"the watchdog writes", remotetest.Behind, bearer(k.Accounts.Watchdog) + "--data x " + topic("critical"), "200"},
			{"the platform reads", remotetest.Behind, bearer(k.Accounts.Platform) + topic("critical") + "/json?poll=1", "403"},
			{"the watchdog reads", remotetest.Behind, bearer(k.Accounts.Watchdog) + topic("critical") + "/json?poll=1", "403"},
			{"the platform writes somewhere else", remotetest.Behind, bearer(k.Accounts.Platform) + "--data x " + values["SITE_NTFY_URL"] + "/other", "403"},
			{"the admin writes", remotetest.Behind, admin + "--data x " + topic("critical"), "403"},
			{"a stranger writes", remotetest.Behind, "--data x " + topic("critical"), "403"},
			{"a stranger reads", remotetest.Outside, people + site + "/house-critical/json?poll=1", "403"},
			{"somebody guesses", remotetest.Outside, people + "--user admin:wrong " + site + "/house-critical/json?poll=1", "401"},
		} {
			if got := w.in(test.network, answer+test.options); got != test.want {
				t.Errorf("%s: got %s, want %s", test.who, got, test.want)
			}
		}

		// The alerts of the last days are still there after a restart.
		w.in(remotetest.Itself, "systemctl restart nautikon-alerts; for i in {1..50}; do curl --silent --output /dev/null http://192.0.2.12:2586/v1/health && exit; sleep 0.2; done; exit 1")
		if got := read(); len(got) != 3 {
			t.Errorf("there are %d messages: %v", len(got), got)
		}
	})

	t.Run("the rest", func(t *testing.T) {
		t.Parallel()
		w := world{t, w.Machine}
		if got := w.in(remotetest.Host, w.logIn("admin", "192.0.2.12")); got != "0" {
			t.Errorf("the admin gets %q", got)
		}
		if got := w.in(remotetest.Itself, "chronyc -n sources"); !strings.Contains(got, "192.0.2.1 ") {
			t.Errorf("its time comes from\n%s", got)
		}
		// Only root reads the secrets.
		if got := w.in(remotetest.Itself, "runuser --user nobody -- grep -rlF --devices=skip -e 'PRIVATE KEY' -e "+run.Quote(k.Accounts.Watchdog.Token)+" -e "+run.Quote(k.Unsealer.Token)+" /etc/nautikon /run/nautikon /var/lib 2>/dev/null || true"); got != "" {
			t.Errorf("everybody can read %s", got)
		}
	})
}

func TestChangesOfTheKeeper(t *testing.T) {
	w, k, dir := startKeeper(t)
	w.setUp(k)

	t.Run("a new certificate", func(t *testing.T) {
		w := world{t, w.Machine}
		if err := os.Remove(filepath.Join(dir, "keys/keeper.pem")); err != nil {
			t.Fatal(err)
		}
		var err error
		if k.TLS, err = secrets.ForKeeper(dir, k.Site); err != nil {
			t.Fatal(err)
		}
		w.want("made", w.setUp(k), "unseal", "alerts")
		// Each serves the new one.
		for _, port := range []string{"443", "8200"} {
			if got := w.in(remotetest.Outside, "echo | openssl s_client -connect 192.0.2.12:"+port+" 2>/dev/null | openssl x509"); !strings.Contains(string(k.TLS.Certificate), got) {
				t.Errorf("port %s has another certificate", port)
			}
		}
	})

	t.Run("what somebody broke", func(t *testing.T) {
		w := world{t, w.Machine}
		for _, test := range []struct{ broken, service string }{
			{"nft flush ruleset", "firewall"},
			{"systemctl stop nautikon-unseal", "unseal"},
			{"rm /usr/local/bin/bao", "unseal"},
			{"systemctl stop nautikon-alerts", "alerts"},
			{"userdel --remove admin", "access"},
		} {
			w.in(remotetest.Itself, test.broken)
			w.want("made after "+test.broken, w.setUp(k), test.service)
		}
	})

}

func TestFailuresOfTheKeeper(t *testing.T) {
	w, k, _ := startKeeper(t)
	w.setUp(k)

	// systemd gives up a program that ends again and again, unless it is told not to.
	t.Run("it never gives up", func(t *testing.T) {
		w := world{t, w.Machine}
		w.in(remotetest.Itself, `for i in {1..8}; do
	systemctl kill --signal=KILL nautikon-alerts
	until systemctl --quiet is-active nautikon-alerts; do
		sleep 0.1
		if systemctl --quiet is-failed nautikon-alerts; then echo "it gave up after $i times"; exit 1; fi
	done
done`)
	})

	t.Run("why it doesn't start", func(t *testing.T) {
		w := world{t, w.Machine}
		// From another path, AppArmor doesn't know it and lets systemd stop it.
		w.in(remotetest.Itself, `systemctl stop nautikon-unseal
cp "$(command -v nc)" /opt/squatter
systemd-run --quiet --unit=squatter /opt/squatter -l -k 192.0.2.12 8200
rm /run/nautikon/unseal/key`)
		for _, s := range k.Services() {
			if s.Name == "unseal" {
				if err := s.Make(t.Context(), w.Machine.Machine); err == nil || !strings.Contains(err.Error(), "address already in use") {
					t.Errorf("got %v", err)
				}
			}
		}
		w.in(remotetest.Itself, "systemctl stop squatter")
		w.want("made then", w.setUp(k), "unseal")
	})
}
