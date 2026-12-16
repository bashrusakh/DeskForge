package service

import (
	"errors"

	"gorm.io/gorm"
)

var (
	ErrProductRestartUnavailable = errors.New("API restart is managed externally")
	ErrProductRestartPending = errors.New("API restart already requested")
	ErrProductNoChanges = errors.New("no pending configuration changes")
)

func (s *ProductSettings) Generation() string { return s.generation }
func (s *ProductSettings) Domain() string { return s.domain }

// RestartSignal is nil for external process managers. The bundled API serves
// until this signal, drains HTTP requests, exits, and is restarted by s6.
func (s *ProductSettings) RestartSignal() <-chan struct{} { return s.restart }

// RequestRestart serializes with web writes. Validate the entire desired
// configuration and record the actor before allowing the running API to exit.
func (s *ProductSettings) RequestRestart(userID uint, token, ip string) error {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	if s.restart == nil { return ErrProductRestartUnavailable }
	if s.restartRequested { return ErrProductRestartPending }
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		account, err := s.authorizeChange(tx, userID, token)
		if err != nil { return err }
		desired, sources, _, err := s.resolveWithDB(tx)
		if err != nil { return err }
		if err := validateProductConnection(desired, sources); err != nil { return err }
		pending := false
		for _, f := range productCatalog {
			if f.get(&s.active) != f.get(&desired) || s.activeSources[f.name] != sources[f.name] {
				pending = true
				break
			}
		}
		if !pending { return ErrProductNoChanges }
		return recordProductAudit(tx, account, ip, "apply", "all")
	}); err != nil { return err }
	s.restartRequested = true
	close(s.restart)
	return nil
}
