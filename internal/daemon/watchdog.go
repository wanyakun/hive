package daemon

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
	"github.com/wanyakun/hive/internal/worktree"
)

type activeTurnSample struct {
	sess        store.Session
	cfg         *config.Config
	member      store.Member
	lease       *store.WriteLease
	footprintMB int64
}

type breakerDetail struct {
	reason            string // oom_circuit_breaker | swap_pressure_guard | low_disk_swap_guard
	triggerKind       string // per_turn | total_turns | swap | disk
	footprintMB       int64
	maxTurnMB         int
	totalFootprintMB  int64
	maxTotalTurnsMB   int
	systemSwapMB      int64
	maxSystemSwapMB   int
	freeDiskGB        float64
	minFreeDiskGB     int
}

func isResourceBreakerReason(r string) bool {
	return r == "oom_circuit_breaker" || r == "swap_pressure_guard" || r == "low_disk_swap_guard"
}

// RunWatchdogTick executes a single deterministic L0 watchdog pass (0 tokens, pure kernel checks):
// 1. Detects dead/SIGKILLed working member processes -> marks member failed & write lease stale_alert + SYSTEM_ALERT.
// 2. Airbag #1 (Per-Turn Footprint): kills full descendant tree if footprint > max_turn_footprint_mb (default 6 GiB).
// 3. Airbag #2 (Total Turns Footprint): kills largest-footprint turn if sum across all active headless turns > max_total_turns_footprint_mb (default 10 GiB).
// 4. Airbag #3 (System Swap Pressure): kills largest-footprint turn if host swap usage > max_system_swap_mb (default 12 GiB).
// 5. Airbag #4 (Low Disk Swap Guard): kills largest-footprint turn if free disk < min_free_disk_gb (default 8 GiB) while scheduler pauses dispatch.
// 6. Reclaims TTL-expired dynamic members safely & alerts @coord on stalled unconsumed @mentions.
func (s *Server) RunWatchdogTick(ctx context.Context, now time.Time) {
	nowUnix := now.Unix()
	sessions, err := s.store.ListSessions(ctx, "", true)
	if err != nil {
		return
	}

	var activeSamples []activeTurnSample
	for _, sess := range sessions {
		if sess.Status != "active" {
			continue
		}
		samples := s.watchdogSession(ctx, sess, nowUnix)
		activeSamples = append(activeSamples, samples...)
	}

	if len(activeSamples) == 0 {
		return
	}

	// Airbag #2: Total active headless turns footprint exceeding max_total_turns_footprint_mb (default 10 GiB).
	var totalFootprintMB int64
	for i := range activeSamples {
		if activeSamples[i].footprintMB > 0 {
			totalFootprintMB += activeSamples[i].footprintMB
		}
	}
	if idx := pickLargestMatchingSample(activeSamples, func(c *activeTurnSample) bool {
		return c.cfg != nil && c.cfg.Limits.MaxTotalTurnsFootprintMB > 0 &&
			totalFootprintMB > int64(c.cfg.Limits.MaxTotalTurnsFootprintMB)
	}); idx >= 0 {
		victim := activeSamples[idx]
		s.tripMemberResourceBreaker(ctx, victim.sess, victim.member, victim.lease, breakerDetail{
			reason:           "oom_circuit_breaker",
			triggerKind:      "total_turns",
			footprintMB:      victim.footprintMB,
			totalFootprintMB: totalFootprintMB,
			maxTotalTurnsMB:  victim.cfg.Limits.MaxTotalTurnsFootprintMB,
		}, nowUnix)
		activeSamples = removeSampleAt(activeSamples, idx)
	}

	if len(activeSamples) == 0 {
		return
	}

	// Airbag #3: Host-wide Swap usage exceeding max_system_swap_mb (default 12 GiB).
	swapMB := s.inspectSystemSwapMB()
	if swapMB > 0 {
		if idx := pickLargestMatchingSample(activeSamples, func(c *activeTurnSample) bool {
			return c.cfg != nil && c.cfg.Limits.MaxSystemSwapMB > 0 &&
				swapMB > int64(c.cfg.Limits.MaxSystemSwapMB)
		}); idx >= 0 {
			victim := activeSamples[idx]
			s.tripMemberResourceBreaker(ctx, victim.sess, victim.member, victim.lease, breakerDetail{
				reason:          "swap_pressure_guard",
				triggerKind:     "swap",
				footprintMB:     victim.footprintMB,
				systemSwapMB:    swapMB,
				maxSystemSwapMB: victim.cfg.Limits.MaxSystemSwapMB,
			}, nowUnix)
			activeSamples = removeSampleAt(activeSamples, idx)
		}
	}

	if len(activeSamples) == 0 {
		return
	}

	// Airbag #4: System volume low-disk swap guard (< min_free_disk_gb, default 8 GiB).
	freeGB := s.inspectFreeDiskGB(os.TempDir())
	if freeGB >= 0 {
		if idx := pickLargestMatchingSample(activeSamples, func(c *activeTurnSample) bool {
			return c.cfg != nil && c.cfg.Limits.MinFreeDiskGB > 0 &&
				freeGB < float64(c.cfg.Limits.MinFreeDiskGB)
		}); idx >= 0 {
			victim := activeSamples[idx]
			s.tripMemberResourceBreaker(ctx, victim.sess, victim.member, victim.lease, breakerDetail{
				reason:        "low_disk_swap_guard",
				triggerKind:   "disk",
				footprintMB:   victim.footprintMB,
				freeDiskGB:    freeGB,
				minFreeDiskGB: victim.cfg.Limits.MinFreeDiskGB,
			}, nowUnix)
		}
	}
}

func pickLargestMatchingSample(samples []activeTurnSample, pred func(*activeTurnSample) bool) int {
	bestIdx := -1
	for i := range samples {
		cand := &samples[i]
		if !pred(cand) {
			continue
		}
		if bestIdx < 0 {
			bestIdx = i
			continue
		}
		best := &samples[bestIdx]
		if cand.footprintMB > best.footprintMB ||
			(cand.footprintMB == best.footprintMB && (cand.sess.ID < best.sess.ID ||
				(cand.sess.ID == best.sess.ID && cand.member.Name < best.member.Name))) {
			bestIdx = i
		}
	}
	return bestIdx
}

func removeSampleAt(samples []activeTurnSample, idx int) []activeTurnSample {
	if idx < 0 || idx >= len(samples) {
		return samples
	}
	return append(samples[:idx], samples[idx+1:]...)
}

func (s *Server) watchdogSession(ctx context.Context, sess store.Session, nowUnix int64) []activeTurnSample {
	members, err := s.store.ListMembers(ctx, sess.ID)
	if err != nil {
		return nil
	}
	lease, err := s.store.GetLease(ctx, sess.ID)
	if err != nil {
		return nil
	}
	cfg, err := config.LoadRepoConfig(sess.RepoRoot)
	if err != nil {
		cfg = config.DefaultConfig()
	}

	var samples []activeTurnSample
	workingCount := 0
	for _, m := range members {
		if m.State == "working" {
			// Check if process died unexpectedly (e.g. kill -9 or hived restart orphan).
			procDead := false
			if m.ActiveTurnPID > 0 {
				if !processAlive(m.ActiveTurnPID) {
					procDead = true
				}
			} else if !s.scheduler.HasActiveTurn(sess.ID, m.Name) && nowUnix-m.LastHeartbeatAt > 5 {
				procDead = true
			}
			if procDead {
				if m.ActiveTurnID != "" {
					_, _, _ = s.store.FinishTurn(ctx, store.FinishTurnInput{
						SessionID:       sess.ID,
						TurnID:          m.ActiveTurnID,
						MemberName:      m.Name,
						Status:          "error",
						ErrorMsg:        "process exited unexpectedly (detected by L0 watchdog)",
						NextMemberState: "failed",
						StateReason:     "process_exited_unexpectedly",
					})
				} else {
					_, _ = s.store.SetMemberState(ctx, sess.ID, m.Name, "failed", "process_exited_unexpectedly")
				}
				if updated, err := s.store.GetMember(ctx, sess.ID, m.Name); err == nil {
					s.hub.Publish(StreamEvent{
						SessionID:  sess.ID,
						Kind:       "member",
						TS:         nowUnix,
						Summary:    fmt.Sprintf("@%s 进程异常消失 -> failed", m.Name),
						MemberName: m.Name,
						Member:     updated,
					})
				}
				if lease.OwnerMember == m.Name && lease.Status != "stale_alert" {
					if stale, err := s.store.MarkLeaseStale(ctx, sess.ID); err == nil {
						lease = stale
						s.hub.Publish(StreamEvent{
							SessionID: sess.ID,
							Kind:      "lock",
							TS:        nowUnix,
							Summary:   fmt.Sprintf("持锁进程 @%s (PID=%d) 异常退出，写锁已标 stale_alert", m.Name, m.ActiveTurnPID),
							Lease:     stale,
						})
					}
				}
				s.postSystemAlert(
					ctx,
					sess.ID,
					fmt.Sprintf("L0 看门狗：成员 @%s 进程异常退出", m.Name),
					fmt.Sprintf("检测到成员 `@%s`（PID=%d）已退出，状态已置为 `failed`、写锁状态=`%s`。请 `@coord` 检查并调拨写锁或恢复成员。",
						m.Name, m.ActiveTurnPID, lease.Status),
					"",
				)
				continue
			}

			// Airbag #1: Per-Turn Descendant-Tree Physical Footprint Circuit Breaker (default 6 GiB).
			if m.ActiveTurnPID > 0 {
				footprintMB := s.inspectProcessTreeFootprintMB(m.ActiveTurnPID)
				maxTurnMB := cfg.Limits.EffectiveMaxTurnFootprintMB()
				if maxTurnMB > 0 && footprintMB > int64(maxTurnMB) {
					lease = s.tripMemberResourceBreaker(
						ctx,
						sess,
						m,
						lease,
						breakerDetail{
							reason:      "oom_circuit_breaker",
							triggerKind: "per_turn",
							footprintMB: footprintMB,
							maxTurnMB:   maxTurnMB,
						},
						nowUnix,
					)
					continue
				}
				samples = append(samples, activeTurnSample{
					sess:        sess,
					cfg:         cfg,
					member:      m,
					lease:       lease,
					footprintMB: footprintMB,
				})
			}

			workingCount++
		}

		// Check TTL expiration strictly for ephemeral burst workers (never auto-reap coord,
		// persistent members, working, killed, or members with live open terminals).
		if m.Role != "coordinator" && m.IsEphemeral() &&
			m.TTLExpiresAt != nil && *m.TTLExpiresAt <= nowUnix &&
			m.State != "working" && m.State != "killed" && s.termBridge.Count(sess.ID, m.Name) == 0 {
			s.reapExpiredMember(ctx, sess, m, nowUnix)
		}
	}

	// Check stalled unconsumed @mention when all members are idle.
	if workingCount == 0 && cfg.Limits.StallAlertMins > 0 {
		recent, err := s.store.ReadPosts(ctx, store.ReadPostsInput{
			SessionID: sess.ID,
			SinceSeq:  0,
			Limit:     1,
			FullBody:  false,
		})
		if err != nil || len(recent) == 0 {
			return samples
		}
		last := recent[0]
		if last.Type == "SYSTEM_ALERT" {
			return samples
		}
		if nowUnix-last.CreatedAt < int64(cfg.Limits.StallAlertMins)*60 {
			return samples
		}
		memberByName := make(map[string]store.Member, len(members))
		for _, m := range members {
			memberByName[m.Name] = m
		}
		var stalled []string
		for _, target := range last.Mentions {
			if m, ok := memberByName[target]; ok && m.Role != "coordinator" && m.State == "waiting" && m.LastReadSeq < last.Seq {
				stalled = append(stalled, fmt.Sprintf("@%s(%s)", m.Name, m.State))
			}
		}
		if len(stalled) > 0 {
			s.postSystemAlert(
				ctx,
				sess.ID,
				fmt.Sprintf("L0 看门狗：#%d 滞留超过 %d 分钟未响应", last.Seq, cfg.Limits.StallAlertMins),
				fmt.Sprintf("最新帖子 `#%d [%s]` 点名的成员 %v 仍未消费，且当前全员空闲。请 `@coord` 决策调拨写锁、恢复成员或人工介入。",
					last.Seq, last.Type, stalled),
				"",
			)
		}
	}
	return samples
}

func (s *Server) tripMemberResourceBreaker(
	ctx context.Context,
	sess store.Session,
	m store.Member,
	lease *store.WriteLease,
	detail breakerDetail,
	nowUnix int64,
) *store.WriteLease {
	reason := detail.reason

	// 1. Mark breaker reason in scheduler & cancel turn context BEFORE killing process tree
	//    so runMemberTurn never overwrites state_reason with `cancelled` or `turn_error`.
	s.scheduler.TripCircuitBreaker(sess.ID, m.Name, reason)

	// 2. Kill the entire descendant tree (root + all children + setsid/setpgid grandchildren)
	//    with uniform SIGTERM -> wait up to 2s -> SIGKILL.
	if m.ActiveTurnPID > 0 {
		_ = sysproc.KillProcessTree(m.ActiveTurnPID)
	}

	// 3. Persist failed state with exact breaker reason.
	var errMsg string
	switch detail.triggerKind {
	case "total_turns":
		errMsg = fmt.Sprintf("L0 total turns footprint breaker tripped: total=%dMiB > %dMiB, victim=%dMiB", detail.totalFootprintMB, detail.maxTotalTurnsMB, detail.footprintMB)
	case "swap":
		errMsg = fmt.Sprintf("L0 swap pressure guard tripped: swap=%dMiB > %dMiB, victim=%dMiB", detail.systemSwapMB, detail.maxSystemSwapMB, detail.footprintMB)
	case "disk":
		errMsg = fmt.Sprintf("L0 low-disk swap guard tripped: free=%.2fGiB < %dGiB, victim=%dMiB", detail.freeDiskGB, detail.minFreeDiskGB, detail.footprintMB)
	default:
		errMsg = fmt.Sprintf("L0 resource guard tripped (%s): footprint=%dMiB > %dMiB", reason, detail.footprintMB, detail.maxTurnMB)
	}
	if m.ActiveTurnID != "" {
		if _, _, err := s.store.FinishTurn(ctx, store.FinishTurnInput{
			SessionID:       sess.ID,
			TurnID:          m.ActiveTurnID,
			MemberName:      m.Name,
			Status:          "error",
			ErrorMsg:        errMsg,
			NextMemberState: "failed",
			StateReason:     reason,
		}); err != nil {
			_, _ = s.store.SetMemberState(ctx, sess.ID, m.Name, "failed", reason)
		}
	} else {
		_, _ = s.store.SetMemberState(ctx, sess.ID, m.Name, "failed", reason)
	}

	if updated, err := s.store.GetMember(ctx, sess.ID, m.Name); err == nil {
		s.hub.Publish(StreamEvent{
			SessionID:  sess.ID,
			Kind:       "member",
			TS:         nowUnix,
			Summary:    fmt.Sprintf("@%s 触发 %s -> failed", m.Name, reason),
			MemberName: m.Name,
			Member:     updated,
		})
	}

	// 4. Mark write lease stale_alert if this member owns the lock.
	if lease != nil && lease.OwnerMember == m.Name && lease.Status != "stale_alert" {
		if stale, err := s.store.MarkLeaseStale(ctx, sess.ID); err == nil {
			lease = stale
			s.hub.Publish(StreamEvent{
				SessionID: sess.ID,
				Kind:      "lock",
				TS:        nowUnix,
				Summary:   fmt.Sprintf("持锁成员 @%s 触发 %s 熔断，写锁已标 stale_alert", m.Name, reason),
				Lease:     stale,
			})
		}
	}

	leaseStatus := "none"
	if lease != nil {
		leaseStatus = lease.Status
	}

	// 5. Post actionable #SYSTEM_ALERT to board.
	switch detail.triggerKind {
	case "total_turns":
		s.postSystemAlert(
			ctx,
			sess.ID,
			fmt.Sprintf("L0 汇总内存熔断：全机活跃 Turn 足迹 %d MiB 超限（上限 %d MiB），已终止最大占用 @%s", detail.totalFootprintMB, detail.maxTotalTurnsMB, m.Name),
			fmt.Sprintf(
				"检测到当前全机活跃无头 Turn 汇总物理足迹达到 `%d MiB`，超过 `max_total_turns_footprint_mb=%d MiB` 上限。内核已立即整树终止占用最大的成员 `@%s`（PID=%d，Turn=`%s`，实测物理足迹=`%d MiB`，`oom_circuit_breaker`），成员状态=`failed`，写锁状态=`%s`。\n\n**整改要求**：请 `@coord` 督促改用**流式分块读取**并控制并发大内存任务，必要时调拨写锁后恢复。",
				detail.totalFootprintMB, detail.maxTotalTurnsMB, m.Name, m.ActiveTurnPID, m.ActiveTurnID, detail.footprintMB, leaseStatus,
			),
			"",
		)
	case "swap":
		s.postSystemAlert(
			ctx,
			sess.ID,
			fmt.Sprintf("L0 Swap 压力熔断：全机 Swap 已用 %d MiB（> %d MiB），已终止最大占用 @%s", detail.systemSwapMB, detail.maxSystemSwapMB, m.Name),
			fmt.Sprintf(
				"检测到宿主机全机 Swap 用量达到 `%d MiB`，超过安全阈值 `max_system_swap_mb=%d MiB`。为防止 macOS/Linux Swap 风暴拖垮宿主机，内核已整树终止当前物理足迹最大的活跃成员 `@%s`（PID=%d，Turn=`%s`，实测物理足迹=`%d MiB`，`swap_pressure_guard`），成员状态=`failed`，写锁状态=`%s`。请 `@coord` 与 `@human` 降低内存峰值后恢复执行。",
				detail.systemSwapMB, detail.maxSystemSwapMB, m.Name, m.ActiveTurnPID, m.ActiveTurnID, detail.footprintMB, leaseStatus,
			),
			"",
		)
	case "disk":
		s.postSystemAlert(
			ctx,
			sess.ID,
			fmt.Sprintf("L0 磁盘防 Swap 熔断：系统盘剩余 %.2f GiB（< %d GiB），已终止最高内存成员 @%s", detail.freeDiskGB, detail.minFreeDiskGB, m.Name),
			fmt.Sprintf(
				"检测到系统盘（`%s`）剩余可用空间仅 `%.2f GiB`，低于安全阈值 `min_free_disk_gb=%d GiB`。为防止 Swap 耗尽拖垮宿主机，内核已暂停派发新无头任务，并整树终止当前物理足迹最大的活跃成员 `@%s`（PID=%d，实测物理足迹=`%d MiB`，`low_disk_swap_guard`），成员状态=`failed`，写锁状态=`%s`。请 `@coord` 与 `@human` 及时清理磁盘空间后再恢复执行。",
				os.TempDir(), detail.freeDiskGB, detail.minFreeDiskGB, m.Name, m.ActiveTurnPID, detail.footprintMB, leaseStatus,
			),
			"",
		)
	default:
		s.postSystemAlert(
			ctx,
			sess.ID,
			fmt.Sprintf("L0 内存熔断：成员 @%s 进程树物理足迹 %d MiB 超限（上限 %d MiB）", m.Name, detail.footprintMB, detail.maxTurnMB),
			fmt.Sprintf(
				"检测到成员 `@%s`（PID=%d，Turn=`%s`）整棵后代树实测物理内存足迹达到 `%d MiB`，超过 `max_turn_footprint_mb=%d MiB` 硬上限，内核已立即整树杀灭父进程与所有子孙进程（含独立进程组进程，`oom_circuit_breaker`），成员状态=`failed`，写锁状态=`%s`。\n\n**整改要求**：请 `@coord` 督促改用**流式分块读取**（禁止一次性全量载入超大日志/JSON/CSV/二进制文件到内存或并行起爆多进程），确认修复后再恢复该成员或调拨写锁。",
				m.Name, m.ActiveTurnPID, m.ActiveTurnID, detail.footprintMB, detail.maxTurnMB, leaseStatus,
			),
			"",
		)
	}
	return lease
}

func (s *Server) reapExpiredMember(ctx context.Context, sess store.Session, m store.Member, nowUnix int64) {
	// Defense-in-depth invariant: persistent workers and coordinators are NEVER reaped by TTL.
	if m.Role == "coordinator" || !m.IsEphemeral() {
		return
	}
	if m.WorktreePath != "" && worktree.IsManagedWorktreePath(s.paths.Root, m.WorktreePath) {
		dirty, unmerged, err := worktree.InspectStatus(sess.RepoRoot, m.WorktreePath, m.BranchName)
		if err == nil && (dirty || unmerged > 0) {
			if m.State == "hibernated" && m.StateReason == "ttl_expired_dirty" {
				return // already alerted once
			}
			updated, _ := s.store.SetMemberState(ctx, sess.ID, m.Name, "hibernated", "ttl_expired_dirty")
			if updated != nil {
				s.hub.Publish(StreamEvent{
					SessionID:  sess.ID,
					Kind:       "member",
					TS:         nowUnix,
					Summary:    fmt.Sprintf("@%s TTL 到期但 Worktree 存在未合并提交 -> hibernated", m.Name),
					MemberName: m.Name,
					Member:     updated,
				})
			}
			s.postSystemAlert(
				ctx,
				sess.ID,
				fmt.Sprintf("动态成员 @%s TTL 到期（存在未合并改动，已安全挂起）", m.Name),
				fmt.Sprintf("成员 `@%s` 已超过 TTL，但隔离工作树 `%s`（分支 `%s`）仍有未提交改动或 %d 个未合并提交。内核拒绝强删代码，请 `@coord` 合并后执行 `hive_worker_retire`。",
					m.Name, m.WorktreePath, m.BranchName, unmerged),
				"",
			)
			return
		}
		_ = worktree.Remove(sess.RepoRoot, m.WorktreePath, m.BranchName, false)
	}
	retired, err := s.store.RetireMember(ctx, sess.ID, m.Name, "ttl_expired")
	if err == nil && retired != nil {
		s.hub.Publish(StreamEvent{
			SessionID:  sess.ID,
			Kind:       "member",
			TS:         nowUnix,
			Summary:    fmt.Sprintf("@%s TTL 到期已自动安全回收", m.Name),
			MemberName: m.Name,
			Member:     retired,
		})
	}
}

func processAlive(pid int) bool {
	return sysproc.IsPIDAlive(pid)
}
