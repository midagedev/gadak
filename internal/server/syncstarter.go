package server

// Delayed background-sync start for first-run onboarding: when `gadak serve`
// starts without a credential, cmdServe registers a starter; the first
// credential, from onboarding or from `gadak init` in a shell, fires it exactly
// once (sync.Once).

// SetSyncStarter registers a function that starts the background sync loop
// when the first credential arrives. Fired at most once. cmdServe registers this when serve starts without a credential.
func (h *Handler) SetSyncStarter(f func()) {
	if h == nil || h.s == nil {
		return
	}
	h.s.syncStarter.Store(&f)
}

// fireSyncStarter runs the registered starter, exactly once. No-op if none is
// registered.
func (s *server) fireSyncStarter() {
	if f := s.syncStarter.Load(); f != nil && *f != nil {
		s.syncStarterOnce.Do(*f)
	}
}
