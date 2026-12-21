package config

// Backup configures the administrator backup export. It is disabled unless
// the operator enables it: an archive contains the process environment and the
// server key pair, so enabling it is an explicit deployment decision.
type Backup struct {
	Enabled bool `mapstructure:"enabled"`
}
