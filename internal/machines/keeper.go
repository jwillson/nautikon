package machines

import (
	"strings"

	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/service"
	"github.com/jwillson/nautikon/internal/site"
)

// Keeper is a keeper with everything that it needs to know.
type Keeper struct {
	*site.Site
	TLS      secrets.TLS
	Unsealer secrets.Unsealer
	Accounts secrets.Accounts
	OpenBao  string // the paths of the programs that it runs
	Ntfy     string
	Program  string // and of nautikon itself
}

// Services returns what the keeper does, in the order in which it learns it.
func (k Keeper) Services() []service.Service {
	file := with(k, "both", "keeper")
	all := []service.Service{access(k.Site, file), firewall(file, false), clock(file)}
	if k.Runs("unseal") {
		all = append(all, k.unseal(file))
	}
	if k.Runs("alerts") {
		all = append(all, k.alerts(file))
	}
	if k.Guards() {
		all = append(all, guard(k.Site, file, k.Program, k.Accounts.Watchdog.Token, k.TLS.CA))
	}
	return all
}

// Guards says whether the keeper has the watchdog, because there is no gateway.
func (k Keeper) Guards() bool { return k.Runs("watchdog") && !k.Site.Services.Gateway.IsValid() }

// Key is the name of the key for the platform's store.
func (k Keeper) Key() string { return k.InOrder()[2].DisplayName() }

// Close returns the addresses from which the admin logs in.
func (k Keeper) Close() []string {
	all := []string{k.Host.Address.String()}
	if gateway := k.Site.Services.Gateway; gateway.IsValid() {
		all = append(all, gateway.String())
	}
	return all
}

// Platform returns the addresses that may ask for the platform's store to be opened. The
// gateway only looks whether the keeper could.
func (k Keeper) Platform() []string {
	var all []string
	if gateway := k.Site.Services.Gateway; gateway.IsValid() {
		all = append(all, gateway.String())
	}
	for _, m := range k.Clusters.Platform.Machines {
		all = append(all, m.Address.String())
	}
	return all
}

// unseal opens the platform's store, with OpenBao.
func (k Keeper) unseal(file maker) service.Service {
	script := file("/usr/local/lib/nautikon/unseal", "unseal.sh")
	script.Mode = 0o755
	return service.Service{
		Name: "unseal",
		Files: append(k.identity(),
			service.File{Path: "/usr/local/bin/bao", Mode: 0o755, From: k.OpenBao},
			service.File{Path: "/run/nautikon/unseal/key", Mode: 0o600, Data: []byte(k.Unsealer.Key)},
			service.File{Path: "/run/nautikon/unseal/token", Mode: 0o600, Data: []byte(k.Unsealer.Token)},
			file("/etc/nautikon/unseal.hcl"), script, file("/etc/systemd/system/nautikon-unseal.service"),
		),
		Start: restart("nautikon-unseal"),
		Check: active("nautikon-unseal") + `
export BAO_ADDR=` + k.URL("unseal") + ` BAO_CACERT=/etc/nautikon/keeper-ca.crt BAO_TOKEN=$(cat /run/nautikon/unseal/token)
text=$(bao write -field=ciphertext transit/encrypt/` + k.Key() + ` plaintext=bmF1dGlrb24=)
bao write -field=plaintext transit/decrypt/` + k.Key() + ` ciphertext="$text" >/dev/null`,
	}
}

// alerts brings them to people, with ntfy.
func (k Keeper) alerts(file maker) service.Service {
	config := file("/etc/nautikon/alerts.yml")
	config.Mode = 0o600
	all := append(k.identity(), service.File{Path: "/usr/local/bin/ntfy", Mode: 0o755, From: k.Ntfy}, config, file("/etc/systemd/system/nautikon-alerts.service"))
	text, err := files.ReadFile("files/alert.yml")
	if err != nil {
		panic(err) // it is a part of this program
	}
	// The watchdog writes the alerts of the other clusters.
	platform := k.InOrder()[2].DisplayName()
	all = append(all, service.File{
		Path: "/etc/nautikon/alerts/" + k.AlertsPrefix() + "-am-" + platform + ".yml",
		Data: []byte(strings.ReplaceAll(string(text), "CLUSTER", platform)),
	})
	name := k.Keeper().Name + "." + k.Zone
	return service.Service{
		Name:  "alerts",
		Files: all,
		Start: restart("nautikon-alerts"),
		Check: active("nautikon-alerts") + `
ask() { curl --silent --show-error --fail --max-time 5 --output /dev/null "$@"; }
ask ` + run.Quote(k.URL("alerts")) + `/v1/health
ask --cacert /etc/nautikon/keeper-ca.crt --resolve ` + name + `:443:` + k.Keeper().Address.String() + ` https://` + name + `/v1/health`,
	}
}

// identity is how the keeper proves who it is, and who says so.
func (k Keeper) identity() []service.File {
	return []service.File{
		{Path: "/etc/nautikon/keeper.pem", Mode: 0o600, Data: k.TLS.Certificate},
		{Path: "/etc/nautikon/keeper-ca.crt", Data: k.TLS.CA},
	}
}
