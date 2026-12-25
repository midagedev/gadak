package apprun

import (
	"context"
	"log"
	"strings"
	"sync"

	"github.com/midagedev/gadak/internal/config"
	syncer "github.com/midagedev/gadak/internal/sync"
)

// StartWatch starts the incremental sync loops (primary profile +
// workspace mounts). Order and log strings match the previous inlined
// cmdServe / desktop ApplicationStarted body.
//
// Watch re-entry is syncer.WatchLoop, not Watch (GDK-663): Watch returns
// on fatal auth and would leave the process alive with sync permanently
// stopped.
//
// noSync skips the watch loops (serve --no-sync). Desktop always passes
// false.
func (rt *Runtime) StartWatch(ctx context.Context, noSync bool) {
	if rt == nil || rt.API == nil {
		return
	}
	if noSync {
		return
	}

	ctx, cancel := context.WithCancel(ctx)
	var loop sync.WaitGroup
	rt.stopWatch = func() {
		cancel()
		rt.API.SetSyncStarter(nil)
		loop.Wait()
	}
	api, db := rt.API, rt.DB
	startWatch := func() {
		loop.Go(func() {
			// Reload so a late setup does not capture a stale empty config.
			cur, err := config.Load()
			if err != nil {
				log.Printf("sync loop: load config: %v", err)
				return
			}
			phase, progress := api.SyncActivityHooks()
			syncer.WatchLoop(ctx, cur, db, syncer.Options{
				Log:      rt.log,
				Reload:   config.Load,
				Phase:    phase,
				Progress: progress,
			})
		})
	}
	if cfg := api.Config(); cfg != nil && cfg.HasCredential() {
		startWatch()
	} else {
		api.SetSyncStarter(startWatch)
	}
	if rt.Reg != nil {
		watched := rt.Reg.WatchAll(ctx, config.Profile(), rt.log)
		if len(watched) > 0 {
			log.Printf("syncing %d workspace mirrors: %s", len(watched), strings.Join(watched, ", "))
		}
	}
	note("watch")
	rt.stage("apprun: watch started")
}
