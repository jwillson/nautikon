package secrets

import (
	"context"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/site"
)

// What the power control of the host knows.
const (
	powerPassword = "keys/power-password"
	powerCA       = "keys/power-ca.pem" // the CA's certificate and its key
	powerFile     = "keys/power.pem"    // the power control's own, which ForPower makes
	managementCA  = "site/management/bmc-ca.crt"
)

// Power is what the power control and the management cluster know of each other.
type Power struct {
	Password string
	TLS
}

// power makes what the power control needs, and then what the management cluster gets of it
// through the site's repository.
func (m *maker) power(context.Context) error {
	if _, err := m.get(powerPassword, func() ([]byte, error) { return []byte(secretKey() + "\n"), nil }); err != nil {
		return err
	}
	ca, err := m.ca(powerCA, "power control CA")
	if err != nil {
		return err
	}
	_, err = m.get(managementCA, func() ([]byte, error) { return certificate(ca), nil })
	return err
}

// ForPower returns what the power control needs.
func ForPower(dir string, s *site.Site) (p Power, err error) {
	text, err := load(dir, s.Name, powerPassword)
	if err != nil {
		return p, err
	}
	p.Password = strings.TrimSuffix(string(text), "\n")
	if p.Password == "" || strings.ContainsAny(p.Password, " \n") {
		return p, damaged(dir, powerPassword)
	}
	// Nobody but the management cluster has to believe it, so it can last as long as its CA.
	p.TLS, err = server(dir, s, powerCA, powerFile, "power."+s.Zone, s.Host.Address, time.Now().AddDate(100, 0, 0))
	return p, err
}
