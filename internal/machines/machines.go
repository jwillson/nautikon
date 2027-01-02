// Package machines describes what the gateway and the keeper of a site do.
package machines

import (
	"bytes"
	"cmp"
	"embed"
	"path"
	"strings"
	"text/template"

	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/service"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/watchdog"
)

//go:embed files
var files embed.FS

// maker makes a file of a machine from its template, which has the same name or another
// one.
type maker func(to string, name ...string) service.File

// with returns the maker for the files in some folders.
func with(data any, folders ...string) maker {
	templates := template.New("").Funcs(template.FuncMap{"join": strings.Join})
	for _, f := range folders {
		template.Must(templates.ParseFS(files, "files/"+f+"/*"))
	}
	return func(to string, name ...string) service.File {
		var text bytes.Buffer
		if err := templates.ExecuteTemplate(&text, cmp.Or(strings.Join(name, ""), path.Base(to)), data); err != nil {
			panic(err) // a mistake in a template, which the tests would have found
		}
		return service.File{Path: to, Data: text.Bytes()}
	}
}

// access lets the admin in.
func access(s *site.Site, file maker) service.Service {
	user := s.Admin.User
	return service.Service{
		Name: "access",
		Files: []service.File{
			file("/etc/ssh/sshd_config.d/10-nautikon.conf", "sshd.conf"),
			{Path: "/etc/nautikon/keys/" + user, Data: lines(s.Admin.SSHKeys)},
			{Path: "/etc/sudoers.d/90-nautikon", Mode: 0o440, Data: []byte(user + " ALL=(ALL) NOPASSWD:ALL\n")},
		},
		// Ubuntu's image has a group admin already, but no such user.
		Start: "id " + user + " >/dev/null 2>&1 || useradd --create-home --shell /bin/bash $(getent group " + user + " >/dev/null && echo --gid " + user + ") " + user +
			"\nsshd -t\nsystemctl reload ssh",
		Check: "id " + user + " >/dev/null",
	}
}

// firewall protects the machine, and passes things on if it is a router.
func firewall(file maker, router bool) service.Service {
	forward := "0"
	if router {
		forward = "1"
	}
	return service.Service{
		Name:     "firewall",
		Packages: []string{"nftables"},
		Files: []service.File{
			file("/etc/nautikon/firewall.nft"),
			file("/etc/systemd/system/nftables.service.d/nautikon.conf", "nftables.conf"),
			{Path: "/etc/sysctl.d/90-nautikon.conf", Data: []byte("net.ipv4.ip_forward = " + forward + "\n")},
		},
		// Loading the rules again changes them at one go. Nothing is open in between.
		Start: "nft --check --file /etc/nautikon/firewall.nft\nsysctl --quiet --load /etc/sysctl.d/90-nautikon.conf\n" +
			"systemctl daemon-reload\nsystemctl enable --quiet nftables\nsystemctl reload-or-restart nftables",
		Check: "nft list table inet nautikon >/dev/null\n" +
			`[ "$(sysctl -n net.ipv4.ip_forward)" = ` + forward + ` ] || { echo "net.ipv4.ip_forward is not ` + forward + `" >&2; exit 1; }`,
	}
}

// clock keeps the time of the machine.
func clock(file maker) service.Service {
	return service.Service{
		Name:     "time",
		Packages: []string{"chrony"},
		Files:    []service.File{file("/etc/chrony/conf.d/nautikon.conf", "chrony.conf")},
		Start:    restart("chrony"),
		Check:    active("chrony"),
	}
}

// guard notices when a cluster is silent, and looks at the keeper. Either machine can do it.
func guard(s *site.Site, file maker, program, token string, ca []byte) service.Service {
	address := s.URL("watchdog")
	config := watchdog.Config{
		Listen: strings.TrimPrefix(address, "http://"),
		Alerts: s.URL("alerts"), Prefix: s.AlertsPrefix(), Token: token,
		Heartbeat: s.Services.Heartbeat,
	}
	if s.Runs("unseal") {
		config.Unsealer, config.CA = s.URL("unseal"), string(ca)
	}
	for _, c := range s.InOrder() {
		cluster := watchdog.Cluster{Name: c.DisplayName(), Tells: c.Cluster == &s.Clusters.Platform}
		for _, m := range c.Machines {
			cluster.Machines = append(cluster.Machines, m.Address.String())
		}
		config.Clusters = append(config.Clusters, cluster)
	}
	return service.Service{
		Name: "watchdog",
		Files: []service.File{
			nautikon(program),
			{Path: "/etc/nautikon/watchdog.yaml", Mode: 0o600, Data: settings.Text(config)},
			file("/etc/systemd/system/nautikon-watchdog.service"),
		},
		Start: restart("nautikon-watchdog"),
		Check: active("nautikon-watchdog") + "\ncurl --silent --show-error --fail --max-time 5 --output /dev/null " + run.Quote(address+"/"),
	}
}

// nautikon is the program itself.
func nautikon(path string) service.File {
	return service.File{Path: "/usr/local/bin/nautikon", Mode: 0o755, From: path}
}

func lines(all []string) []byte { return []byte(strings.Join(all, "\n") + "\n") }

// restart is a script that starts a service again, now and whenever the machine starts.
func restart(unit string) string {
	return "systemctl daemon-reload\nsystemctl enable --quiet " + unit + "\n" + unless("systemctl restart", unit, "doesn't start")
}

// active is a script that fails if a service isn't running.
func active(unit string) string { return unless("systemctl is-active --quiet", unit, "is not running") }

// unless is a script that fails if a command does, with the last words of the service. What
// OpenBao writes about each request is not among them.
func unless(command, unit, what string) string {
	return command + " " + unit + ` 2>/dev/null || {
	journalctl --unit ` + unit + ` --lines 50 --no-pager --output cat | grep -v '^{' | tail -n 5 >&2
	echo "` + unit + " " + what + `" >&2
	exit 1
}`
}
