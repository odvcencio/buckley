package graft

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/odvcencio/graft/pkg/coord"
	"github.com/odvcencio/graft/pkg/object"
	"github.com/odvcencio/graft/pkg/repo"
)

func setupTestCacheEnv(t *testing.T) string {
	t.Helper()
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("HOME", t.TempDir())
	return cacheHome
}

func TestPruneAllCoordinationRepos_MissingBaseDir(t *testing.T) {
	setupTestCacheEnv(t)
	report, err := PruneAllCoordinationRepos(filepath.Join(t.TempDir(), "nonexistent"), false)
	if err != nil {
		t.Fatalf("PruneAllCoordinationRepos(missing): %v", err)
	}
	if report.ReposScanned != 0 || report.BytesReclaimed != 0 {
		t.Fatalf("expected empty report, got %+v", report)
	}
}

func TestPruneAllCoordinationRepos_IdleResetAndDryRun(t *testing.T) {
	setupTestCacheEnv(t)
	coordBase := filepath.Join(os.Getenv("XDG_CACHE_HOME"), "buckley", "coord")

	// Create an idle backing repo with an expired agent, dead feed ref, log, and loose object.
	repoDir := filepath.Join(coordBase, "repo-idle")
	r, err := repo.Init(repoDir)
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	c := coord.New(r, coord.DefaultConfig)
	agentID, err := c.RegisterAgent(coord.AgentInfo{Name: "buckley-test-idle", Workspace: "ws", Host: "host"})
	if err != nil {
		t.Fatalf("RegisterAgent: %v", err)
	}
	c.AgentID = agentID
	if err := c.PublishToFeed("buckley_message", map[string]any{"msg": "hello world"}); err != nil {
		t.Fatalf("PublishToFeed: %v", err)
	}
	if err := c.DeregisterAgent(agentID); err != nil {
		t.Fatalf("DeregisterAgent: %v", err)
	}
	// Add an incompressible loose blob and log file so idle threshold triggers clearly.
	payload := make([]byte, 128*1024)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	orphanHash, err := r.Store.Write(object.TypeBlob, payload)
	if err != nil {
		t.Fatalf("Store.Write: %v", err)
	}
	logDir := filepath.Join(repoDir, ".graft", "logs", "refs", "coord")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "feed"), []byte("log line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Create stale and fresh .tmp-* directories.
	staleTmp := filepath.Join(coordBase, ".tmp-stale")
	freshTmp := filepath.Join(coordBase, ".tmp-fresh")
	for _, dir := range []string{staleTmp, freshTmp} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data"), []byte("1234567890"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(staleTmp, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		repoDir,
		filepath.Join(repoDir, ".graft"),
		filepath.Join(repoDir, ".graft", "refs"),
		filepath.Join(repoDir, ".graft", "refs", "coord"),
	} {
		_ = os.Chtimes(p, oldTime, oldTime)
	}

	// Fresh idle repo (<30s old) must be reset in place rather than removed.
	freshRepoDir := filepath.Join(coordBase, "repo-fresh-idle")
	fr, err := repo.Init(freshRepoDir)
	if err != nil {
		t.Fatalf("repo.Init fresh: %v", err)
	}
	if _, err := fr.Store.Write(object.TypeBlob, payload); err != nil {
		t.Fatal(err)
	}

	dryReport, err := PruneAllCoordinationRepos("", true)
	if err != nil {
		t.Fatalf("PruneAllCoordinationRepos(dryRun): %v", err)
	}
	if dryReport.ReposScanned != 2 || dryReport.ReposRemoved != 1 || dryReport.ReposReset != 1 || dryReport.DeadFeedRefsRemoved == 0 || dryReport.TempDirsRemoved != 1 || dryReport.BytesReclaimed <= 0 {
		t.Fatalf("unexpected dryRun report: %+v", dryReport)
	}
	if _, err := os.Stat(staleTmp); err != nil {
		t.Fatalf("dryRun deleted stale temp dir: %v", err)
	}
	if _, err := os.Stat(repoDir); err != nil {
		t.Fatalf("dryRun removed idle repo dir: %v", err)
	}
	if !r.Store.Has(orphanHash) {
		t.Fatalf("dryRun removed orphan object")
	}

	realReport, err := PruneAllCoordinationRepos("", false)
	if err != nil {
		t.Fatalf("PruneAllCoordinationRepos(real): %v", err)
	}
	if realReport.ReposScanned != 2 || realReport.ReposRemoved != 1 || realReport.ReposReset != 1 || realReport.TempDirsRemoved != 1 || realReport.BytesReclaimed <= 0 {
		t.Fatalf("unexpected real report: %+v", realReport)
	}
	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Fatalf("expected stale temp dir removed, got err=%v", err)
	}
	if _, err := os.Stat(freshTmp); err != nil {
		t.Fatalf("expected fresh temp dir kept, got err=%v", err)
	}
	if _, err := os.Stat(repoDir); !os.IsNotExist(err) {
		t.Fatalf("expected aged idle coord repo removed, got err=%v", err)
	}
	if _, err := os.Stat(freshRepoDir); err != nil {
		t.Fatalf("expected fresh idle coord repo kept and reset, got err=%v", err)
	}
	if fr.Store.Has(orphanHash) {
		t.Fatalf("expected unreachable loose object pruned after idle reset")
	}
}

func TestPruneAllCoordinationRepos_ActivePreservedAndDeadShardsEvicted(t *testing.T) {
	setupTestCacheEnv(t)
	coordBase := filepath.Join(os.Getenv("XDG_CACHE_HOME"), "buckley", "coord")

	repoDir := filepath.Join(coordBase, "repo-active")
	r, err := repo.Init(repoDir)
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	c := coord.New(r, coord.DefaultConfig)

	liveID, err := c.RegisterAgent(coord.AgentInfo{Name: "buckley-live", Workspace: "ws", Host: "host"})
	if err != nil {
		t.Fatalf("RegisterAgent live: %v", err)
	}
	c.AgentID = liveID
	if err := c.AcquireClaim(liveID, coord.ClaimRequest{EntityKey: "a.go::decl:Live", File: "a.go", Mode: coord.ClaimEditing}); err != nil {
		t.Fatalf("AcquireClaim: %v", err)
	}
	if err := c.PublishToFeed("buckley_message", map[string]any{"from": "live"}); err != nil {
		t.Fatalf("PublishToFeed live: %v", err)
	}

	deadID, err := c.RegisterAgent(coord.AgentInfo{Name: "buckley-dead", Workspace: "ws", Host: "host"})
	if err != nil {
		t.Fatalf("RegisterAgent dead: %v", err)
	}
	c.AgentID = deadID
	if err := c.PublishToFeed("buckley_message", map[string]any{"from": "dead"}); err != nil {
		t.Fatalf("PublishToFeed dead: %v", err)
	}
	if err := c.DeregisterAgent(deadID); err != nil {
		t.Fatalf("DeregisterAgent dead: %v", err)
	}

	// Add an old unreachable loose object that should be swept while keeping live claims/agents.
	oldBlob, err := r.Store.Write(object.TypeBlob, make([]byte, 32*1024))
	if err != nil {
		t.Fatalf("Store.Write oldBlob: %v", err)
	}
	oldPath := filepath.Join(repoDir, ".graft", "objects", string(oldBlob)[:2], string(oldBlob)[2:])
	oldTime := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	report, err := PruneAllCoordinationRepos("", false)
	if err != nil {
		t.Fatalf("PruneAllCoordinationRepos: %v", err)
	}
	if report.ReposScanned != 1 || report.ReposCompacted != 1 || report.ReposReset != 0 || report.DeadFeedRefsRemoved == 0 {
		t.Fatalf("unexpected active report: %+v", report)
	}
	agents, err := c.ListAgents()
	if err != nil || len(agents) != 1 || agents[0].ID != liveID {
		t.Fatalf("live agent lost during compaction: %+v err=%v", agents, err)
	}
	claims, err := c.ListClaims()
	if err != nil || len(claims) != 1 || claims[0].Agent != liveID {
		t.Fatalf("live claim lost during compaction: %+v err=%v", claims, err)
	}
	if r.Store.Has(oldBlob) {
		t.Fatalf("expected old unreachable loose object removed")
	}
}

func TestMaybeAutoGCBackingRepo_IgnoresNativeRepo(t *testing.T) {
	setupTestCacheEnv(t)
	nativeRepo := filepath.Join(t.TempDir(), "myproject")
	r, err := repo.Init(nativeRepo)
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	h, err := r.Store.Write(object.TypeBlob, []byte("native repo object"))
	if err != nil {
		t.Fatal(err)
	}
	maybeAutoGCBackingRepo(nativeRepo)
	if !r.Store.Has(h) {
		t.Fatalf("maybeAutoGCBackingRepo modified native workspace repo")
	}
	if _, err := os.Stat(filepath.Join(nativeRepo, ".graft", ".buckley-gc-stamp")); !os.IsNotExist(err) {
		t.Fatalf("maybeAutoGCBackingRepo wrote gc stamp in native repo")
	}
}

func TestClaimAutoGCStamp_ConcurrentClaimantsSingleWinner(t *testing.T) {
	setupTestCacheEnv(t)
	coordBase := filepath.Join(os.Getenv("XDG_CACHE_HOME"), "buckley", "coord")
	repoDir := filepath.Join(coordBase, "repo-stamp")
	if _, err := repo.Init(repoDir); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}

	const n = 16
	start := make(chan struct{})
	results := make(chan bool, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, claimed := claimAutoGCStamp(repoDir)
			results <- claimed
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	winners := 0
	for claimed := range results {
		if claimed {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent stamp claimants: got %d winners, want exactly 1", winners)
	}

	stamp := filepath.Join(repoDir, ".graft", ".buckley-gc-stamp")
	lease := stamp + ".lease"
	if _, err := os.Stat(stamp); err != nil {
		t.Fatalf("stamp not written by winner: %v", err)
	}
	if _, claimed := claimAutoGCStamp(repoDir); claimed {
		t.Fatal("second claim succeeded while winner lease/stamp is fresh")
	}
	// Removing the lease alone must not allow a reclaim while the stamp is fresh.
	if err := os.Remove(lease); err != nil {
		t.Fatalf("removing lease: %v", err)
	}
	if _, claimed := claimAutoGCStamp(repoDir); claimed {
		t.Fatal("claim succeeded while stamp is fresh")
	}
	// A stale stamp allows a new claim.
	old := time.Now().Add(-2 * coordAutoGCInterval)
	if err := os.Chtimes(stamp, old, old); err != nil {
		t.Fatal(err)
	}
	lease2, claimed := claimAutoGCStamp(repoDir)
	if !claimed || lease2 != lease {
		t.Fatalf("claim after stamp aged out: lease=%q claimed=%v", lease2, claimed)
	}
	// A stale (abandoned) lease may be reclaimed once the stamp is stale too.
	if err := os.Chtimes(stamp, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(lease, old, old); err != nil {
		t.Fatal(err)
	}
	if _, claimed := claimAutoGCStamp(repoDir); !claimed {
		t.Fatal("stale lease was not reclaimed")
	}
}

func TestMaybeAutoGCBackingRepo_ConcurrentCallsPreserveLiveAgent(t *testing.T) {
	setupTestCacheEnv(t)
	coordBase := filepath.Join(os.Getenv("XDG_CACHE_HOME"), "buckley", "coord")
	repoDir := filepath.Join(coordBase, "repo-auto-live")
	r, err := repo.Init(repoDir)
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	c := coord.New(r, coord.DefaultConfig)
	liveID, err := c.RegisterAgent(coord.AgentInfo{Name: "buckley-live", Workspace: "ws", Host: "host"})
	if err != nil {
		t.Fatalf("RegisterAgent: %v", err)
	}
	c.AgentID = liveID
	if err := c.AcquireClaim(liveID, coord.ClaimRequest{EntityKey: "file:a.go", File: "a.go", Mode: coord.ClaimEditing}); err != nil {
		t.Fatalf("AcquireClaim: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			maybeAutoGCBackingRepo(repoDir)
		}()
	}
	wg.Wait()

	agents, err := c.ListAgents()
	if err != nil || len(agents) != 1 || agents[0].ID != liveID {
		t.Fatalf("live agent lost after concurrent auto-GC: %+v err=%v", agents, err)
	}
	claims, err := c.ListClaims()
	if err != nil || len(claims) != 1 || claims[0].Agent != liveID {
		t.Fatalf("live claim lost after concurrent auto-GC: %+v err=%v", claims, err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".graft", ".buckley-gc-stamp")); err != nil {
		t.Fatalf("auto-GC stamp missing: %v", err)
	}
}

func TestResetOrRemoveIdleBackingRepo_KeepsRecentUnreachableLooseObjects(t *testing.T) {
	repoDir := t.TempDir()
	r, err := repo.Init(repoDir)
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	c := coord.New(r, coord.DefaultConfig)

	reachableHash, err := r.Store.Write(object.TypeBlob, []byte("reachable payload"))
	if err != nil {
		t.Fatalf("Store.Write reachable: %v", err)
	}
	recentHash, err := r.Store.Write(object.TypeBlob, []byte("recent unreachable payload"))
	if err != nil {
		t.Fatalf("Store.Write recent: %v", err)
	}
	oldHash, err := r.Store.Write(object.TypeBlob, []byte("old unreachable payload"))
	if err != nil {
		t.Fatalf("Store.Write old: %v", err)
	}
	// A non-feed ref puts resetOrRemoveIdleBackingRepo on the
	// prune-unreachable-loose-objects path instead of clearing objects.
	refDir := filepath.Join(repoDir, ".graft", "refs", "heads")
	if err := os.MkdirAll(refDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(refDir, "main"), []byte(string(reachableHash)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(repoDir, ".graft", "objects", string(oldHash)[:2], string(oldHash)[2:])
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	removed, reset, _, err := resetOrRemoveIdleBackingRepo(r, c, repoDir, false)
	if err != nil {
		t.Fatalf("resetOrRemoveIdleBackingRepo: %v", err)
	}
	if removed || reset {
		t.Fatalf("expected neither removal nor reset when non-feed refs remain, got removed=%v reset=%v", removed, reset)
	}
	if !r.Store.Has(reachableHash) {
		t.Fatal("reachable loose object was pruned")
	}
	if !r.Store.Has(recentHash) {
		t.Fatal("recent unreachable loose object was pruned inside the grace period")
	}
	if r.Store.Has(oldHash) {
		t.Fatal("old unreachable loose object survived pruning")
	}
}

func TestPruneSingleBackingRepo_CorruptClaimsFailsClosed(t *testing.T) {
	repoDir := t.TempDir()
	r, err := repo.Init(repoDir)
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	c := coord.New(r, coord.DefaultConfig)
	agentID, err := c.RegisterAgent(coord.AgentInfo{Name: "buckley-corrupt", Workspace: "ws", Host: "host"})
	if err != nil {
		t.Fatalf("RegisterAgent: %v", err)
	}
	c.AgentID = agentID
	if err := c.AcquireClaim(agentID, coord.ClaimRequest{EntityKey: "file:a.go", File: "a.go", Mode: coord.ClaimEditing}); err != nil {
		t.Fatalf("AcquireClaim: %v", err)
	}

	claimsDir := filepath.Join(repoDir, ".graft", "refs", "coord", "claims")
	corrupted := 0
	walkErr := filepath.WalkDir(claimsDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if werr := os.WriteFile(path, []byte("garbage-not-a-claim\n"), 0o644); werr != nil {
			return werr
		}
		corrupted++
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walking claims: %v", walkErr)
	}
	if corrupted == 0 {
		t.Fatalf("no claim ref files found under %q to corrupt", claimsDir)
	}

	if _, err := pruneSingleBackingRepo(repoDir, true, false, time.Now()); err == nil {
		t.Fatal("dry-run prune with corrupt claims: expected fail-closed error, got nil")
	}
	if _, err := pruneSingleBackingRepo(repoDir, false, false, time.Now()); err == nil {
		t.Fatal("prune with corrupt claims: expected fail-closed error, got nil")
	}
	if _, _, _, err := resetOrRemoveIdleBackingRepo(r, c, repoDir, false); err == nil {
		t.Fatal("idle reset with corrupt claims: expected fail-closed error, got nil")
	}
}
