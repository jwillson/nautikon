package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/power"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/steps"
)

// unit is the power control as a service of the user's own, for which nobody has to be root.
// The address that it listens on is there only when libvirt has made the machines' network.
// systemd tells only the power control itself to end, and not the virsh that it waits for.
const unit = `[Unit]
Description=nautikon's power control for the machines of %s
StartLimitIntervalSec=0

[Service]
ExecStart=%s serve power %s
Restart=always
RestartSec=2
KillMode=mixed
NoNewPrivileges=true

[Install]
WantedBy=default.target
`

// kept is a file that nautikon keeps on the host.
type kept struct {
	path string
	mode fs.FileMode
	data []byte
}

// there says whether the file is there, and as it has to be.
func (k kept) there() (bool, error) {
	info, err := os.Stat(k.path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	data, err := os.ReadFile(k.path)
	return info.Mode() == k.mode && bytes.Equal(data, k.data), err
}

// controller is the power control of a site, as it has to run.
type controller struct {
	*Host
	secret  secrets.Power
	config  power.Config
	service string // its name in systemd
	files   []kept // the last one is the service
}

// controller needs the path of nautikon itself. It keeps a copy, because nobody knows what
// will be at that path when the host starts the next time.
func (h *Host) controller(p secrets.Power, program string) (*controller, error) {
	s := h.site
	c := &controller{Host: h, secret: p, service: "nautikon-" + s.Name + "-power.service", config: power.Config{
		Listen: netip.AddrPortFrom(s.Host.Address.Addr, power.Port).String(), Certificate: string(p.Certificate), Password: power.Hash(p.Password),
		From: []string{s.Host.Address.String()}, Machines: map[string]string{},
	}}
	for _, m := range append(s.Temporary().Machines, s.Clusters.Management.Machines...) {
		c.config.From = append(c.config.From, m.Address.String())
	}
	for _, cluster := range s.InOrder() {
		for _, m := range cluster.Machines {
			c.config.Machines[m.Name] = h.uuid(m.Name)
		}
	}
	itself, err := os.ReadFile(program)
	if err != nil {
		return nil, err
	}
	folder := filepath.Join(s.Host.Images, "power")
	copied, config := filepath.Join(folder, "nautikon"), filepath.Join(folder, "config.yaml")
	text := fmt.Appendf(nil, unit, s.Name, copied, config)
	sum := sha256.Sum256(slices.Concat(itself, settings.Text(c.config)))
	c.config.UUID = uuid(sum[:])
	c.files = []kept{{copied, 0o755, itself}, {config, 0o600, settings.Text(c.config)}, {filepath.Join(folder, c.service), 0o644, text}}
	return c, nil
}

// Power is the step that runs the power control, now and whenever the host starts.
func (h *Host) Power(p secrets.Power, program string) steps.Step {
	return steps.Step{
		Name: "the power control",
		Missing: func(ctx context.Context) (string, error) {
			c, err := h.controller(p, program)
			if err != nil {
				return "", err
			}
			return c.missing(ctx)
		},
		Make: func(ctx context.Context) error {
			c, err := h.controller(p, program)
			if err != nil {
				return err
			}
			return c.make(ctx)
		},
	}
}

func (c *controller) missing(ctx context.Context) (string, error) {
	for _, f := range c.files {
		if there, err := f.there(); err != nil {
			return "", err
		} else if !there {
			return f.path + " is not there, or not as it has to be", nil
		}
	}
	// logind knows nobody who isn't logged in and whose services don't go on.
	var lingers strings.Builder
	err := c.system.Run(ctx, run.Cmd{Args: []string{"loginctl", "show-user", strconv.Itoa(c.system.User), "--property=Linger", "--value"}, Stdout: &lingers})
	if _, failed := errors.AsType[*run.ExitError](err); err != nil && !failed {
		return "", err
	}
	if strings.TrimSpace(lingers.String()) != "yes" {
		return "this user's services end when the user logs out", nil
	}
	err = c.systemctl(ctx, "is-enabled", c.service)
	if _, failed := errors.AsType[*run.ExitError](err); failed {
		return "it doesn't start with the host", nil
	} else if err != nil {
		return "", err
	}
	return c.look(ctx), nil
}

func (c *controller) make(ctx context.Context) error {
	if err := folder(filepath.Dir(c.files[0].path)); err != nil {
		return err
	}
	for _, f := range c.files {
		if err := write(f.path, f.mode, func(file io.Writer) error { _, err := file.Write(f.data); return err }); err != nil {
			return err
		}
	}
	if err := c.system.Run(ctx, run.Cmd{Args: []string{"loginctl", "enable-linger", strconv.Itoa(c.system.User)}}); err != nil {
		return fmt.Errorf("%w\nThe power control has to run while nobody is logged in. To allow this user's services to do that:\n  sudo loginctl enable-linger $USER", err)
	}
	// This also makes systemd read the service again. If nobody was logged in, this user's
	// systemd only starts now.
	enable := func() error { return c.systemctl(ctx, "enable", c.files[len(c.files)-1].path) }
	err := enable()
	for begin := time.Now(); err != nil && time.Since(begin) < 30*time.Second; err = enable() {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Second):
		}
	}
	if err != nil {
		return err
	}
	return c.systemctl(ctx, "restart", c.service)
}

// systemctl gives a command to the systemd for this user's own services. Somebody who came
// with su doesn't know where it is.
func (c *controller) systemctl(ctx context.Context, args ...string) error {
	folder := "/run/user/" + strconv.Itoa(c.system.User)
	return c.system.Run(ctx, run.Cmd{
		Args: append([]string{"systemctl", "--user"}, args...),
		Env:  []string{"XDG_RUNTIME_DIR=" + folder, "DBUS_SESSION_BUS_ADDRESS=unix:path=" + folder + "/bus"},
	})
}

// look asks the power control itself, as the management cluster does, and returns what is
// wrong with it.
func (c *controller) look(ctx context.Context) string {
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(c.secret.CA)
	client := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: c.system.Dial, TLSClientConfig: &tls.Config{RootCAs: roots}, DisableKeepAlives: true,
	}}
	ask := func(path string) (text []byte, err error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+c.config.Listen+path, nil)
		if err != nil {
			return nil, err
		}
		r.SetBasicAuth(power.User, c.secret.Password)
		answer, err := client.Do(r)
		if hidden, ok := errors.AsType[*url.Error](err); ok {
			return nil, hidden.Err // without the address, which the text has already
		}
		if err != nil {
			return nil, err
		}
		text, err = io.ReadAll(answer.Body)
		if err = errors.Join(err, answer.Body.Close()); err == nil && answer.StatusCode != http.StatusOK {
			var said struct{ Error struct{ Message string } }
			if json.Unmarshal(text, &said) != nil || said.Error.Message == "" {
				said.Error.Message = answer.Status
			}
			err = errors.New(said.Error.Message)
		}
		return text, err
	}
	log := "\nIts log:\n  journalctl --user --unit " + c.service
	text, err := ask("/redfish/v1/")
	if err != nil {
		return "it doesn't answer at " + c.config.Listen + ": " + err.Error() + log
	}
	var root struct{ UUID string }
	if err := json.Unmarshal(text, &root); err != nil || root.UUID != c.config.UUID {
		return "the one that runs still has other settings"
	}
	if _, err := ask("/redfish/v1/Systems"); err != nil {
		if strings.Contains(err.Error(), "Permission denied") {
			return fmt.Sprintf("it may not use libvirt, because this user's services began before the user was in the group for it. Restart the host, or only these services:\n  sudo systemctl restart user@%d.service", c.system.User)
		}
		return err.Error() + log
	}
	return ""
}
