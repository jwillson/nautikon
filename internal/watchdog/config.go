package watchdog

// Config is all that the watchdog knows about the site.
type Config struct {
	Listen   string    `yaml:"listen"` // its own address
	Clusters []Cluster `yaml:"clusters"`
	// The address of ntfy, with the start of the topics and the token for them. It is empty
	// if everybody may write there.
	Alerts string `yaml:"alerts"`
	Prefix string `yaml:"prefix"`
	Token  string `yaml:"token"`
	// What opens the platform's store, and who signed its certificate. It is empty if the
	// site has one of its own.
	Unsealer string `yaml:"unsealer,omitempty"`
	CA       string `yaml:"ca,omitempty"`
	// An address outside, which notices when the watchdog itself is silent. It is empty if
	// the site has none, and secret otherwise.
	Heartbeat string `yaml:"heartbeat,omitempty"`
}

// Cluster is one that sends a heartbeat.
type Cluster struct {
	Name     string   `yaml:"name"`
	Machines []string `yaml:"machines"`        // their addresses, by which the watchdog knows it
	Tells    bool     `yaml:"tells,omitempty"` // whether it tells people about its alerts by itself
}
