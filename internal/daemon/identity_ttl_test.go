package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/store"
)

func TestDaemonPersistentWorkerIgnoresTTLAndWatchdogOnlyReapsEphemeral(t *testing.T) {
	ctx := context.Background()
	_, srv, client := startTestDaemon(t)
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	var created store.CreateSessionResult
	if err := client.Call(ctx, "session.create", CreateSessionParams{
		Name:        "ttl-guard",
		RepoRoot:    repo,
		CoordDriver: "agy",
		Empty:       true,
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	// 1. worker.add with lifecycle=persistent & TTLSeconds>0 must NOT persist a TTL.
	var persistAdded store.Member
	if err := client.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     sid,
		Name:          "persist-add",
		Role:          "worker",
		Driver:        "agy",
		WorkspaceMode: "readonly",
		Lifecycle:     "persistent",
		TTLSeconds:    1,
	}, &persistAdded); err != nil {
		t.Fatalf("worker.add persistent: %v", err)
	}
	if persistAdded.TTLExpiresAt != nil {
		t.Fatalf("persistent worker.add must not set ttl_expires_at, got %v", *persistAdded.TTLExpiresAt)
	}

	// 2. worker.spawn with lifecycle=persistent & explicit ttl="1s" must ALSO ignore TTL.
	var persistSpawned SpawnWorkerResult
	if err := client.Call(ctx, "worker.spawn", SpawnWorkerParams{
		SessionID:     sid,
		Actor:         "coord",
		Name:          "persist-spawn",
		Role:          "worker",
		Driver:        "agy",
		WorkspaceMode: "readonly",
		Lifecycle:     "persistent",
		TTL:           "1s",
		Brief:         "stay persistent forever",
	}, &persistSpawned); err != nil {
		t.Fatalf("worker.spawn persistent: %v", err)
	}
	if persistSpawned.Member.TTLExpiresAt != nil {
		t.Fatalf("persistent worker.spawn must not set ttl_expires_at, got %v", *persistSpawned.Member.TTLExpiresAt)
	}

	// 3. worker.add with lifecycle=ephemeral & TTLSeconds=1 DOES keep TTL and gets reaped by watchdog.
	var ephAdded store.Member
	if err := client.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     sid,
		Name:          "eph-short",
		Role:          "worker",
		Driver:        "agy",
		WorkspaceMode: "readonly",
		Lifecycle:     "ephemeral",
		TTLSeconds:    1,
	}, &ephAdded); err != nil {
		t.Fatalf("worker.add ephemeral: %v", err)
	}
	if ephAdded.TTLExpiresAt == nil {
		t.Fatalf("ephemeral worker must retain ttl_expires_at")
	}

	// Force-check watchdog at now+10s: ephemeral gets reaped, persistent stays waiting even if
	// reapExpiredMember were directly called on a persistent member.
	sess, err := srv.store.GetSession(ctx, sid)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	futureNow := time.Now().Unix() + 10
	srv.reapExpiredMember(ctx, *sess, persistAdded, futureNow)
	srv.reapExpiredMember(ctx, *sess, ephAdded, futureNow)

	pAfter, err := srv.store.GetMember(ctx, sid, "persist-add")
	if err != nil {
		t.Fatalf("GetMember persist-add: %v", err)
	}
	if pAfter.State == "killed" || pAfter.StateReason == "ttl_expired" {
		t.Fatalf("persistent worker must NEVER be reaped by reapExpiredMember, got state=%s reason=%s", pAfter.State, pAfter.StateReason)
	}

	eAfter, err := srv.store.GetMember(ctx, sid, "eph-short")
	if err != nil {
		t.Fatalf("GetMember eph-short: %v", err)
	}
	if eAfter.State != "killed" || eAfter.StateReason != "ttl_expired" {
		t.Fatalf("expired ephemeral worker should be reaped with ttl_expired, got state=%s reason=%s", eAfter.State, eAfter.StateReason)
	}
}

func TestDaemonAgentSessionBindingRPCsAndConflictCode(t *testing.T) {
	ctx := context.Background()
	_, _, client := startTestDaemon(t)

	repoA := filepath.Join(t.TempDir(), "proj-a")
	repoB := filepath.Join(t.TempDir(), "proj-b")
	_ = os.MkdirAll(repoA, 0o755)
	_ = os.MkdirAll(repoB, 0o755)

	var resA, resB store.CreateSessionResult
	if err := client.Call(ctx, "session.create", CreateSessionParams{Name: "a", RepoRoot: repoA, CoordDriver: "agy", Empty: true}, &resA); err != nil {
		t.Fatalf("create A: %v", err)
	}
	if err := client.Call(ctx, "session.create", CreateSessionParams{Name: "b", RepoRoot: repoB, CoordDriver: "agy", Empty: true}, &resB); err != nil {
		t.Fatalf("create B: %v", err)
	}

	// Claim standalone tab binding on Session A.
	var claimed store.AgentSessionBinding
	if err := client.Call(ctx, "agent_session.claim", ClaimAgentSessionParams{
		Driver:          "agy",
		NativeSessionID: "conv-unique-abc",
		HiveSessionID:   resA.Session.ID,
		OwnerKind:       "standalone_tab",
		OwnerID:         "ht_00112233",
		WorkDir:         repoA,
	}, &claimed); err != nil {
		t.Fatalf("agent_session.claim: %v", err)
	}
	if claimed.AgentSessionKey != "as_agy_conv-unique-abc" || claimed.ProjectID != resA.Session.ProjectID {
		t.Fatalf("unexpected claimed binding: %+v", claimed)
	}

	// Conflicting claim from Session B must fail with SESSION_BINDING_CONFLICT.
	var conflictRes store.AgentSessionBinding
	err := client.Call(ctx, "agent_session.claim", ClaimAgentSessionParams{
		Driver:          "agy",
		NativeSessionID: "conv-unique-abc",
		HiveSessionID:   resB.Session.ID,
		OwnerKind:       "standalone_tab",
		OwnerID:         "ht_99887766",
		WorkDir:         repoB,
	}, &conflictRes)
	if err == nil || !strings.Contains(err.Error(), "SESSION_BINDING_CONFLICT") {
		t.Fatalf("expected SESSION_BINDING_CONFLICT error, got %v", err)
	}

	// List returns the claimed binding.
	var list []store.AgentSessionBinding
	if err := client.Call(ctx, "agent_session.list", ListAgentSessionBindingsParams{}, &list); err != nil {
		t.Fatalf("agent_session.list: %v", err)
	}
	if len(list) != 1 || list[0].AgentSessionKey != "as_agy_conv-unique-abc" {
		t.Fatalf("unexpected list result: %+v", list)
	}

	// Lookup resolves by raw native ID or canonical key.
	var looked store.AgentSessionBinding
	if err := client.Call(ctx, "agent_session.lookup", LookupAgentSessionParams{NativeSessionID: "conv-unique-abc"}, &looked); err != nil {
		t.Fatalf("agent_session.lookup: %v", err)
	}
	if looked.OwnerID != "ht_00112233" {
		t.Fatalf("unexpected lookup result: %+v", looked)
	}

	// Release clears the binding.
	var rel map[string]any
	if err := client.Call(ctx, "agent_session.release", ReleaseAgentSessionParams{
		AgentSessionKey: "as_agy_conv-unique-abc",
		HiveSessionID:   resA.Session.ID,
		OwnerKind:       "standalone_tab",
		OwnerID:         "ht_00112233",
	}, &rel); err != nil {
		t.Fatalf("agent_session.release: %v", err)
	}
	if err := client.Call(ctx, "agent_session.list", ListAgentSessionBindingsParams{}, &list); err != nil {
		t.Fatalf("agent_session.list after release: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected empty list after release, got %+v", list)
	}
}
