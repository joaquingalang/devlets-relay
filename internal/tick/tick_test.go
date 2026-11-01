package tick

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/contract"
	"github.com/joaquingalang/devlets-relay/internal/crypto"
	"github.com/joaquingalang/devlets-relay/internal/mailbox"
	"github.com/joaquingalang/devlets-relay/internal/mailbox/mailboxtest"
	"github.com/joaquingalang/devlets-relay/internal/push"
	"github.com/joaquingalang/devlets-relay/internal/store"
	"github.com/joaquingalang/devlets-relay/internal/update"
)

type env struct {
	srv    *mailboxtest.Server
	client *mailbox.Client
	cfg    *store.Config
}

func setup(t *testing.T) *env {
	t.Helper()
	t.Setenv("DEVLETS_CONFIG_DIR", filepath.Join(t.TempDir(), "d"))
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	srv := mailboxtest.New()
	t.Cleanup(srv.Close)
	key, _ := crypto.NewKey()
	client := &mailbox.Client{Base: srv.URL, Version: "test"}
	id, wt, err := client.Create(context.Background(), crypto.TokenHash(crypto.ReadToken(key)))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &store.Config{APIBase: srv.URL, BoxID: id, WriteToken: wt, Key: crypto.B64(key), Computer: "PC"}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	oldFind, oldRun, oldLatest := find, runPush, latestVer
	t.Cleanup(func() { find, runPush, latestVer = oldFind, oldRun, oldLatest })
	latestVer = func(context.Context) (string, error) { return "", os.ErrNotExist }
	return &env{srv, client, cfg}
}

func puts(s *mailboxtest.Server) int {
	n := 0
	for _, r := range s.Requests() {
		if r.Method == http.MethodPut {
			n++
		}
	}
	return n
}

func TestTickProbesStaleToolsAndPushes(t *testing.T) {
	e := setup(t)
	now := time.Now().UTC()
	exe, _ := os.Executable()
	e.cfg.Claude = store.Hook{Hooked: true}
	e.cfg.ClaudePath = exe
	e.cfg.Codex = store.Hook{Hooked: true}
	e.cfg.CodexPath = exe
	if err := store.SaveConfig(e.cfg); err != nil {
		t.Fatal(err)
	}
	st := &store.State{
		Reading:     contract.Reading{V: 1, Tools: map[string]contract.Tool{"claude": {Windows: []contract.Window{{ID: "5h"}}}}},
		ClaudeCheck: store.Check{SeenAt: now.Add(-time.Hour)},
		CodexCheck:  store.Check{SeenAt: now},
	}
	if err := store.SaveState(st); err != nil {
		t.Fatal(err)
	}
	var got push.Probes
	var gotWhy push.Trigger = -1
	real := push.Run
	runPush = func(ctx context.Context, c *store.Config, s *store.State, cl *mailbox.Client, p push.Probes, why push.Trigger, n time.Time) error {
		got, gotWhy = p, why
		return real(ctx, c, s, cl, push.Probes{}, why, n) // never run a real tool
	}
	if err := Run(context.Background(), e.cfg, e.client, push.Timer, now); err != nil {
		t.Fatal(err)
	}
	if !got.Claude || got.Codex || gotWhy != push.Timer {
		t.Fatalf("probes %+v why %v", got, gotWhy)
	}
	if n := puts(e.srv); n != 1 {
		t.Fatalf("%d PUTs", n)
	}
	cur, _ := store.LoadState()
	if !cur.LastTickAt.Equal(now) {
		t.Fatalf("lastTickAt %v", cur.LastTickAt)
	}
}

func TestTickReResolvesMovedBinary(t *testing.T) {
	e := setup(t)
	moved := filepath.Join(t.TempDir(), "claude")
	e.cfg.Claude = store.Hook{Hooked: true}
	e.cfg.ClaudePath = filepath.Join(t.TempDir(), "gone")
	if err := store.SaveConfig(e.cfg); err != nil {
		t.Fatal(err)
	}
	find = func(name string) (string, bool) { return moved, name == "claude" }
	runPush = func(context.Context, *store.Config, *store.State, *mailbox.Client, push.Probes, push.Trigger, time.Time) error {
		return nil
	}
	if err := Run(context.Background(), e.cfg, e.client, push.Timer, time.Now()); err != nil {
		t.Fatal(err)
	}
	cur, _ := store.LoadConfig()
	if cur.ClaudePath != moved {
		t.Fatalf("claudePath %q", cur.ClaudePath)
	}
}

func TestTickChecksVersionDaily(t *testing.T) {
	e := setup(t)
	var hits atomic.Int32
	man := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{"version":"9.9.9"}`))
	}))
	defer man.Close()
	oldBase, oldMan := update.BaseURL, update.ManifestURL
	update.BaseURL, update.ManifestURL = man.URL, man.URL+"/relay/release.json"
	defer func() { update.BaseURL, update.ManifestURL = oldBase, oldMan }()
	latestVer = update.LatestPinned
	runPush = func(context.Context, *store.Config, *store.State, *mailbox.Client, push.Probes, push.Trigger, time.Time) error {
		return nil
	}
	now := time.Now().UTC()
	for _, at := range []time.Time{now, now.Add(time.Hour)} {
		if err := Run(context.Background(), e.cfg, e.client, push.Timer, at); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("%d hits after two ticks", hits.Load())
	}
	if err := Run(context.Background(), e.cfg, e.client, push.Timer, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Fatalf("%d hits after 25 h", hits.Load())
	}
	cur, _ := store.LoadState()
	if cur.LatestVersion != "9.9.9" || cur.LatestCheckedAt.IsZero() {
		t.Fatalf("state %+v", cur)
	}
}

func TestTickVersionFailureStillStampsCheck(t *testing.T) {
	e := setup(t) // latestVer fails
	runPush = func(context.Context, *store.Config, *store.State, *mailbox.Client, push.Probes, push.Trigger, time.Time) error {
		return nil
	}
	now := time.Now().UTC()
	if err := Run(context.Background(), e.cfg, e.client, push.Timer, now); err != nil {
		t.Fatal(err)
	}
	cur, _ := store.LoadState()
	if !cur.LatestCheckedAt.Equal(now) || cur.LatestVersion != "" {
		t.Fatalf("state %+v", cur)
	}
}
