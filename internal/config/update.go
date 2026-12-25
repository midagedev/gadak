package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/midagedev/gadak/internal/filelock"
)

// Update changes the stored document: under a lock that also covers other
// processes it reads the file again, applies change to what it read, saves,
// and leaves the result in c. change sees every edit made since c was loaded,
// so it must set only the fields it is about, and must not do slow work: other
// writers wait for it. When change fails, neither the file nor c moves.
//
// A Config that never came from a file (tests, a server handed one) has
// nothing to be stale against and is its own base. So is one whose file does
// not exist yet.
func (c *Config) Update(change func(*Config) error) error {
	p, err := c.path()
	if err != nil {
		return err
	}
	unlock, err := filelock.Lock(p)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	defer unlock()
	next := *c
	if c.dir != "" {
		stored, _, err := readDocument(c.dir, c.profile)
		if err != nil {
			return err
		}
		if stored.stamp != nil {
			next = *stored
		}
	}
	if err := change(&next); err != nil {
		return err
	}
	if err := next.writeTo(p); err != nil {
		return err
	}
	*c = next
	return nil
}

// Live is the configuration of a long-running process. Load answers what is
// on disk now, so a change another process makes (`gadak config set`, `gadak
// init` with a new token) reaches the next request without a restart. A
// Config that never came from a file stays as it was given.
//
// Store one before use. A Config handed out by Load is shared: read it, never
// write to it.
type Live struct {
	cur atomic.Pointer[Config]
	// mu serialises replacing cur: a reload, an Update, a Store.
	mu sync.Mutex
	// refused is the file last found unreadable, so it is reported once.
	refused os.FileInfo

	// OnChange runs after every replacement, with no lock held. Set it after
	// the first Store and before the first Load.
	OnChange func(prev, next *Config)
}

// Store replaces the held Config.
func (l *Live) Store(c *Config) {
	l.mu.Lock()
	prev := l.cur.Swap(c)
	l.mu.Unlock()
	if prev != nil {
		l.changed(prev, c)
	}
}

// Load returns the configuration in force. An unreadable file (somebody is
// half way through an edit) keeps the last good one.
func (l *Live) Load() *Config {
	c := l.cur.Load()
	if c == nil || c.dir == "" {
		return c
	}
	p := filepath.Join(c.dir, documentName)
	fi, err := os.Stat(p)
	if err != nil || sameFile(c.stamp, fi) {
		return c
	}
	return l.reload(p, fi)
}

func (l *Live) reload(p string, fi os.FileInfo) *Config {
	if !l.mu.TryLock() {
		// Somebody is replacing it right now. Do would have every reader wait
		// for its work; the next Load sees the result.
		return l.cur.Load()
	}
	prev := l.cur.Load()
	if sameFile(prev.stamp, fi) || sameFile(l.refused, fi) {
		l.mu.Unlock()
		return prev
	}
	next, _, err := readDocument(prev.dir, prev.profile)
	if err != nil {
		l.refused = fi
		l.mu.Unlock()
		log.Printf("config: %s changed and could not be read, keeping the settings in use: %v", p, err)
		return prev
	}
	l.cur.Store(next)
	l.mu.Unlock()
	l.changed(prev, next)
	return next
}

// Update is Config.Update on the held configuration, and the result is what
// Load answers from then on.
func (l *Live) Update(change func(*Config) error) (*Config, error) {
	return l.Do(func(c *Config) error { return c.Update(change) })
}

// Do is for work that saves in several steps through c.Update, with something
// slow between them. Readers keep the configuration from before f until f has
// succeeded. When f fails, whatever it already saved is what the disk says and
// the next Load reads that.
func (l *Live) Do(f func(c *Config) error) (*Config, error) {
	l.mu.Lock()
	prev := l.cur.Load()
	next := *prev
	if err := f(&next); err != nil {
		l.mu.Unlock()
		return nil, err
	}
	l.cur.Store(&next)
	l.mu.Unlock()
	l.changed(prev, &next)
	return &next, nil
}

func (l *Live) changed(prev, next *Config) {
	if l.OnChange != nil {
		l.OnChange(prev, next)
	}
}

// sameFile reports whether two stats are of one unchanged file. Every save is
// a rename of a new file, so the identity settles two saves of one size inside
// one clock tick.
func sameFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size() && os.SameFile(a, b)
}
