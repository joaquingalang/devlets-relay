// Package tick is the 15-minute background check the OS timer runs (RB4, RB9,
// RB10): it re-resolves moved binaries, probes stale tools, pushes, refreshes a
// once-a-day cache of the latest version and records the last tick.
package tick

import (
	"context"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/mailbox"
	"github.com/joaquingalang/devlets-relay/internal/push"
	"github.com/joaquingalang/devlets-relay/internal/store"
	"github.com/joaquingalang/devlets-relay/internal/update"
	"github.com/joaquingalang/devlets-relay/internal/usage"
)

const (
	// Timeout is the whole tick.
	Timeout = 2 * time.Minute
	// versionEvery is how often the latest version is looked up.
	versionEvery = 24 * time.Hour
	// versionTimeout bounds one lookup.
	versionTimeout = 5 * time.Second
)

// Test seams.
var (
	find      = usage.Find
	runPush   = push.Run
	latestVer = update.LatestPinned
)

// Run is one tick. The caller supplies the overall deadline (Timeout); push.Run
// bounds the probes and the push inside it, and nothing here runs past it.
func Run(ctx context.Context, cfg *store.Config, client *mailbox.Client, why push.Trigger, now time.Time) error {
	reresolve(cfg)

	st, err := store.LoadState()
	if err != nil {
		st = &store.State{} // unreadable: read as empty; push.Run heals it
	}
	p := push.Probes{
		Claude: push.ShouldProbe("claude", why, cfg, st, now),
		Codex:  push.ShouldProbe("codex", why, cfg, st, now),
	}
	perr := runPush(ctx, cfg, st, client, p, why, now)

	// A 404 inside the push removed the link; there is nothing left to record.
	if _, lerr := store.LoadConfig(); lerr != nil {
		return perr
	}
	if ctx.Err() == nil {
		checkVersion(ctx, now)
	}
	saveState(func(s *store.State) { s.LastTickAt = now.UTC() })
	return perr
}

// reresolve finds again a hooked tool whose saved binary has moved.
func reresolve(cfg *store.Config) {
	changed := false
	fix := func(hooked bool, path *string, name string) {
		if !hooked || *path == "" || usage.Usable(*path) {
			return
		}
		if np, ok := find(name); ok && np != *path {
			*path, changed = np, true
		}
	}
	fix(cfg.Claude.Hooked, &cfg.ClaudePath, "claude")
	fix(cfg.Codex.Hooked, &cfg.CodexPath, "codex")
	if !changed {
		return
	}
	// Reload so a concurrent write to another field is not lost.
	cur, err := store.LoadConfig()
	if err != nil {
		return
	}
	cur.ClaudePath, cur.CodexPath = cfg.ClaudePath, cfg.CodexPath
	_ = store.SaveConfig(cur)
}

// checkVersion refreshes the pinned latest version at most once a day. The
// time is saved on failure too, so an offline machine does not retry each tick.
func checkVersion(ctx context.Context, now time.Time) {
	st, err := store.LoadState()
	if err != nil || now.Sub(st.LatestCheckedAt) < versionEvery && now.After(st.LatestCheckedAt) {
		return
	}
	vctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	v, verr := latestVer(vctx)
	saveState(func(s *store.State) {
		s.LatestCheckedAt = now.UTC()
		if verr == nil && v != "" {
			s.LatestVersion = v
		}
	})
}

// saveState reloads state.json, applies mut and saves it. An unreadable file
// is left alone rather than replaced.
func saveState(mut func(*store.State)) {
	s, err := store.LoadState()
	if err != nil {
		return
	}
	mut(s)
	_ = store.SaveState(s)
}
