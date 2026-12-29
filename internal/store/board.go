package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const MaxTruncatedBodyRunes = 4000

var validPostTypes = map[string]bool{
	"BRIEF":        true,
	"PATCH":        true,
	"REVIEW":       true,
	"TELEMETRY":    true,
	"DECISION":     true,
	"QUESTION":     true,
	"HUMAN_STEER":  true,
	"SYSTEM_ALERT": true,
	"PROGRESS":     true,
	"REPORT":       true,
}

type CreatePostInput struct {
	SessionID          string
	Author             string
	Mentions           []string
	Type               string
	Title              string
	Body               string
	LockTo             string // "", "keep", or target member name
	LockRepo           string // optional sub-repo name or path; defaults to author's PrimaryRepo -> session RepoRoot
	Phase              string
	Verdict            string
	CommitSHA          string
	Commits            map[string]string
	Silent             bool
	Ask                string
	Options            []DecisionOption
	UntrustedSource    string
	EnforceLockHandoff bool
}

type ReadPostsInput struct {
	SessionID string
	Agent     string
	SinceSeq  int // < 0 means use agent's last_read_seq
	Limit     int
	MarkRead  bool
	FullBody  bool
}

// CreatePost appends an atomic board post strictly scoped to SessionID (seq starts at 1 per session)
// and enforces per-repo lock ownership & handoff governance rules.
func (s *Store) CreatePost(ctx context.Context, in CreatePostInput) (*BoardPost, *WriteLease, error) {
	in.Type = strings.ToUpper(strings.TrimSpace(in.Type))
	if !validPostTypes[in.Type] {
		return nil, nil, fmt.Errorf("invalid post type %q", in.Type)
	}
	in.Author = strings.TrimSpace(strings.TrimPrefix(in.Author, "@"))
	if in.Author == "" {
		return nil, nil, fmt.Errorf("post author is required")
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		return nil, nil, fmt.Errorf("post title is required")
	}

	// PROGRESS posts are silent by default.
	silent := in.Silent
	if in.Type == "PROGRESS" {
		silent = true
	}

	// Normalize mentions list.
	var mentions []string
	seenM := map[string]bool{}
	for _, raw := range in.Mentions {
		m := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
		if m == "" || m == "none" {
			continue
		}
		if !seenM[m] {
			seenM[m] = true
			mentions = append(mentions, m)
		}
	}

	// Normalize decision options (fill missing IDs with 1-based index strings).
	var normOptions []DecisionOption
	for i, opt := range in.Options {
		label := strings.TrimSpace(opt.Label)
		id := strings.TrimSpace(opt.ID)
		if id == "" && label == "" {
			continue
		}
		if id == "" {
			id = strconv.Itoa(i + 1)
		}
		if label == "" {
			label = id
		}
		normOptions = append(normOptions, DecisionOption{
			ID:          id,
			Label:       label,
			Description: strings.TrimSpace(opt.Description),
			Recommended: opt.Recommended,
		})
	}

	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Verify session exists and load metadata.
	var sessRepoRoot, sessMode, sessGov, subReposRaw, curPhase, curVerdict string
	if err := tx.QueryRowContext(
		ctx,
		`SELECT repo_root, COALESCE(mode, 'team'), COALESCE(governance, ''), COALESCE(sub_repos_json, '[]'), phase, verdict FROM hive_sessions WHERE id = ?`,
		in.SessionID,
	).Scan(&sessRepoRoot, &sessMode, &sessGov, &subReposRaw, &curPhase, &curVerdict); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil, ErrSessionNotFound
		}
		return nil, nil, err
	}
	var subRepos []SubRepoSpec
	if strings.TrimSpace(subReposRaw) != "" && subReposRaw != "[]" {
		_ = json.Unmarshal([]byte(subReposRaw), &subRepos)
	}

	memberRoles := map[string]string{}
	memberPrimaryRepos := map[string]string{}
	memberScopePaths := map[string]string{}
	memberCreatedBy := map[string]string{}
	memberLifecycle := map[string]string{}
	rows, err := tx.QueryContext(ctx, `SELECT name, role, COALESCE(primary_repo, ''), COALESCE(scope_path, ''), COALESCE(created_by, ''), COALESCE(lifecycle, 'persistent') FROM members WHERE session_id = ?`, in.SessionID)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var n, r, pr, sp, cb, lc string
		if err := rows.Scan(&n, &r, &pr, &sp, &cb, &lc); err != nil {
			rows.Close()
			return nil, nil, err
		}
		memberRoles[n] = r
		memberPrimaryRepos[n] = strings.TrimSpace(pr)
		memberScopePaths[n] = strings.TrimSpace(sp)
		memberCreatedBy[n] = strings.TrimSpace(cb)
		memberLifecycle[n] = strings.TrimSpace(lc)
	}
	rows.Close()

	// Validate author (either registered member or "human" / "system").
	authorRole := memberRoles[in.Author]
	if authorRole == "" && in.Author != "human" && in.Author != "system" {
		return nil, nil, fmt.Errorf("%w: author %q", ErrMemberNotFound, in.Author)
	}
	// Validate mentions belong to this session (or special "human").
	for _, m := range mentions {
		if m == "human" {
			continue
		}
		if _, ok := memberRoles[m]; !ok {
			return nil, nil, fmt.Errorf("%w: mention target %q not in session %s", ErrMemberNotFound, m, in.SessionID)
		}
	}

	// Resolve target repository/directory write lease:
	// explicit LockRepo -> author's ScopePath -> author's PrimaryRepo -> session RepoRoot.
	repoSelector := strings.TrimSpace(in.LockRepo)
	if repoSelector == "" {
		if sp := memberScopePaths[in.Author]; sp != "" {
			base := sessRepoRoot
			if pr := memberPrimaryRepos[in.Author]; pr != "" {
				if r, ok := resolveRepoTarget(sessRepoRoot, subRepos, pr); ok && r != "" {
					base = r
				}
			}
			if resolvedScope, serr := ResolveScopePath(base, sp); serr == nil && resolvedScope != "" {
				repoSelector = resolvedScope
			}
		}
	}
	if repoSelector == "" {
		repoSelector = memberPrimaryRepos[in.Author]
	}
	_, targetRepoRoot, matchedRepo, err := resolveLeaseRepoRoot(ctx, tx, in.SessionID, repoSelector)
	if err != nil {
		return nil, nil, err
	}
	if repoSelector != "" && !matchedRepo {
		// If explicit lock_repo was requested for an unknown repo, reject cleanly.
		if strings.TrimSpace(in.LockRepo) != "" {
			return nil, nil, fmt.Errorf("%w: 写锁目标仓库 %q 不属于当前会话 %s", ErrLockViolation, in.LockRepo, in.SessionID)
		}
		targetRepoRoot = normalizeRepoPath(repoSelector)
	}
	if targetRepoRoot == "" {
		targetRepoRoot = sessRepoRoot
	}

	// Load target repository write lease (lazily initializing sub-repo row if matched).
	var lease WriteLease
	var usesMain int
	err = tx.QueryRowContext(
		ctx,
		`SELECT session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
		 FROM write_leases WHERE session_id = ? AND repo_root = ?`,
		in.SessionID, targetRepoRoot,
	).Scan(&lease.SessionID, &lease.RepoRoot, &usesMain, &lease.OwnerMember, &lease.HolderPID, &lease.Status, &lease.UpdatedAt)
	if err == sql.ErrNoRows {
		if _, ierr := tx.ExecContext(
			ctx,
			`INSERT INTO write_leases (session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at)
			 VALUES (?, ?, 0, '', 0, 'active', ?)`,
			in.SessionID, targetRepoRoot, nowUnix,
		); ierr != nil {
			return nil, nil, fmt.Errorf("init sub_repo write_lease: %w", ierr)
		}
		lease = WriteLease{
			SessionID: in.SessionID,
			RepoRoot:  targetRepoRoot,
			Status:    "active",
			UpdatedAt: nowUnix,
		}
		usesMain = 0
		err = nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read write_lease: %w", err)
	}
	lease.UsesMainTree = usesMain == 1

	// Compute effective governance policy for lock handoff & lock ownership rules.
	effGov := (Session{Mode: sessMode, Governance: sessGov}).EffectiveGovernance(in.EnforceLockHandoff)
	allowCoordLock := effGov == "cooperative" || effGov == "autonomous" || effGov == "open"
	effectiveEnforceHandoff := in.EnforceLockHandoff
	switch effGov {
	case "adversarial":
		effectiveEnforceHandoff = true
		allowCoordLock = false
	case "cooperative", "autonomous", "open":
		effectiveEnforceHandoff = false
	}

	// Resolve requested lock transfer with governance-aware checks on targetRepoRoot.
	reqLock := strings.TrimSpace(strings.TrimPrefix(in.LockTo, "@"))
	if reqLock == "" {
		reqLock = "keep"
	}
	newOwner := lease.OwnerMember
	if reqLock != "keep" {
		if authorRole == "monitor" {
			return nil, nil, fmt.Errorf("%w: @%s 为只读哨兵角色，严禁变更写锁（请保持 --lock-to keep）", ErrLockViolation, in.Author)
		}
		targetRole, ok := memberRoles[reqLock]
		if !ok {
			return nil, nil, fmt.Errorf("%w: 写锁目标 %q 不存在于当前 Hive Session", ErrLockViolation, reqLock)
		}
		if targetRole != "worker" && targetRole != "verifier" && !(allowCoordLock && targetRole == "coordinator") {
			return nil, nil, fmt.Errorf("%w: 严禁将代码写锁移交给 %s 角色 (@%s)", ErrLockViolation, targetRole, reqLock)
		}
		if reqLock != lease.OwnerMember {
			isLeadAuthor := authorRole == "coordinator" || (strings.EqualFold(strings.TrimSpace(sessMode), "solo") && memberCreatedBy[in.Author] == "human" && !strings.EqualFold(memberLifecycle[in.Author], "ephemeral"))
			canChange := in.Author == "human" || isLeadAuthor || in.Author == lease.OwnerMember || lease.OwnerMember == ""
			if !canChange {
				return nil, nil, fmt.Errorf("%w: 仓库 %s 当前写锁归 @%s 持有，@%s 无权将其改为 @%s", ErrLockViolation, lease.RepoRoot, lease.OwnerMember, in.Author, reqLock)
			}
			if effGov != "open" {
				if err := checkHierarchicalScopeConflictTx(ctx, tx, in.SessionID, sessRepoRoot, subRepos, lease.RepoRoot, reqLock); err != nil {
					return nil, nil, err
				}
			}
		}
		newOwner = reqLock
	}

	// Enforce mandatory lock handoff when dev peer (worker/verifier) mentions another peer on the SAME repository
	// during PATCH or REVIEW(CHANGES_REQUESTED). Peers bound to a different sub-repo are never forced into cross-repo lock conflict.
	if effectiveEnforceHandoff && (authorRole == "worker" || authorRole == "verifier") {
		targetNorm := normalizeRepoPath(lease.RepoRoot)
		var mentionedSameRepoPeers []string
		for _, m := range mentions {
			r := memberRoles[m]
			if m == in.Author || (r != "worker" && r != "verifier") {
				continue
			}
			peerPrimary := memberPrimaryRepos[m]
			if peerPrimary != "" {
				peerRepo, _ := resolveRepoTarget(sessRepoRoot, subRepos, peerPrimary)
				if peerRepo != "" && normalizeRepoPath(peerRepo) != targetNorm {
					continue
				}
			}
			mentionedSameRepoPeers = append(mentionedSameRepoPeers, m)
		}
		if len(mentionedSameRepoPeers) > 0 {
			verdictUpper := strings.ToUpper(strings.TrimSpace(in.Verdict))
			if in.Type == "PATCH" && !containsString(mentionedSameRepoPeers, newOwner) {
				return nil, nil, fmt.Errorf(
					"%w: @%s 发布 PATCH 并点名交审对象 %v 时，必须同步移交写锁（请指定 --lock-to %s）",
					ErrLockViolation, in.Author, mentionedSameRepoPeers, mentionedSameRepoPeers[0],
				)
			}
			if in.Type == "REVIEW" && verdictUpper == "CHANGES_REQUESTED" && !containsString(mentionedSameRepoPeers, newOwner) {
				return nil, nil, fmt.Errorf(
					"%w: @%s 发布 REVIEW (CHANGES_REQUESTED) 并点名 %v 时，必须归还写锁（请指定 --lock-to %s）",
					ErrLockViolation, in.Author, mentionedSameRepoPeers, mentionedSameRepoPeers[0],
				)
			}
		}
	}

	// Compute per-session monotonic seq & review_round.
	var maxSeq int
	var lastRound int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COALESCE(MAX(seq), 0), COALESCE(MAX(review_round), 1) FROM board_posts WHERE session_id = ?`,
		in.SessionID,
	).Scan(&maxSeq, &lastRound); err != nil {
		return nil, nil, err
	}
	nextSeq := maxSeq + 1
	nextRound := lastRound
	if in.Type == "REVIEW" && strings.ToUpper(strings.TrimSpace(in.Verdict)) == "CHANGES_REQUESTED" {
		nextRound++
	}

	mentionsBytes, err := json.Marshal(mentions)
	if err != nil {
		return nil, nil, err
	}
	commitsJSON := "{}"
	var commitsCopy map[string]string
	if len(in.Commits) > 0 {
		commitsCopy = make(map[string]string, len(in.Commits))
		for k, v := range in.Commits {
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if k != "" && v != "" {
				commitsCopy[k] = v
			}
		}
		if len(commitsCopy) > 0 {
			if b, merr := json.Marshal(commitsCopy); merr == nil {
				commitsJSON = string(b)
			}
		} else {
			commitsCopy = nil
		}
	}
	optionsJSON := "[]"
	if len(normOptions) > 0 {
		if b, merr := json.Marshal(normOptions); merr == nil {
			optionsJSON = string(b)
		}
	}

	persistedLockRepo := ""
	if strings.TrimSpace(in.LockRepo) != "" || normalizeRepoPath(lease.RepoRoot) != normalizeRepoPath(sessRepoRoot) {
		persistedLockRepo = lease.RepoRoot
	}

	silentInt := 0
	if silent {
		silentInt = 1
	}

	verdict := strings.TrimSpace(in.Verdict)
	if verdict == "" {
		verdict = curVerdict
	}
	phase := strings.TrimSpace(in.Phase)
	if phase == "" {
		phase = curPhase
	}
	askQuestion := strings.TrimSpace(in.Ask)
	untrustedSource := strings.TrimSpace(in.UntrustedSource)

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO board_posts (
			session_id, seq, author, mentions_json, type, title, body,
			verdict, commit_sha, lock_after, review_round, created_at,
			lock_repo, commits_json, silent, ask_question, options_json,
			answered_option, answered_by_seq, untrusted_source
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, ?)`,
		in.SessionID, nextSeq, in.Author, string(mentionsBytes), in.Type,
		in.Title, strings.TrimSpace(in.Body), verdict, strings.TrimSpace(in.CommitSHA),
		newOwner, nextRound, nowUnix,
		persistedLockRepo, commitsJSON, silentInt, askQuestion, optionsJSON, untrustedSource,
	); err != nil {
		return nil, nil, fmt.Errorf("insert board_post: %w", err)
	}

	// Advance author's last_read_seq & heartbeat if registered member.
	if authorRole != "" {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE members SET last_read_seq = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
			nextSeq, nowUnix, in.SessionID, in.Author,
		); err != nil {
			return nil, nil, err
		}
	}

	// Persist per-repo write_lease update strictly scoped to (session_id, repo_root).
	if newOwner != lease.OwnerMember {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE write_leases SET owner_member = ?, holder_pid = 0, status = 'active', updated_at = ?
			 WHERE session_id = ? AND repo_root = ?`,
			newOwner, nowUnix, in.SessionID, lease.RepoRoot,
		); err != nil {
			return nil, nil, err
		}
		lease.OwnerMember = newOwner
		lease.HolderPID = 0
		lease.Status = "active"
		lease.UpdatedAt = nowUnix
	}

	// Update hive_sessions metadata.
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE hive_sessions SET phase = ?, verdict = ?, updated_at = ? WHERE id = ?`,
		phase, verdict, nowUnix, in.SessionID,
	); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}

	post := &BoardPost{
		SessionID:       in.SessionID,
		Seq:             nextSeq,
		Author:          in.Author,
		Mentions:        mentions,
		Type:            in.Type,
		Title:           in.Title,
		Body:            strings.TrimSpace(in.Body),
		Verdict:         verdict,
		CommitSHA:       strings.TrimSpace(in.CommitSHA),
		LockAfter:       newOwner,
		ReviewRound:     nextRound,
		CreatedAt:       nowUnix,
		LockRepo:        persistedLockRepo,
		Commits:         commitsCopy,
		Silent:          silent,
		Ask:             askQuestion,
		Options:         normOptions,
		UntrustedSource: untrustedSource,
	}
	return post, &lease, nil
}

// GetPost fetches a single board post by session ID and sequence number.
func (s *Store) GetPost(ctx context.Context, sessionID string, seq int) (*BoardPost, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT session_id, seq, author, mentions_json, type, title, body, verdict, commit_sha,
       lock_after, review_round, created_at,
       COALESCE(lock_repo, ''), COALESCE(commits_json, '{}'), COALESCE(silent, 0),
       COALESCE(ask_question, ''), COALESCE(options_json, '[]'),
       COALESCE(answered_option, ''), COALESCE(answered_by_seq, 0), COALESCE(untrusted_source, '')
FROM board_posts
WHERE session_id = ? AND seq = ?`, sessionID, seq)
	p, err := scanBoardPost(row)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("board post #%d not found in session %s", seq, sessionID)
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// AnswerDecisionPost atomically records a human/coordinator decision against a structured Ask+Options post,
// updates answered_option & answered_by_seq on the original post, and publishes a HUMAN_STEER post
// mentioning the original author (and @coord) to wake downstream agents.
func (s *Store) AnswerDecisionPost(ctx context.Context, sessionID string, postSeq int, actor, choice, comment string) (*BoardPost, *BoardPost, *WriteLease, error) {
	actor = strings.TrimSpace(strings.TrimPrefix(actor, "@"))
	if actor == "" {
		actor = "human"
	}
	choice = strings.TrimSpace(choice)
	if choice == "" {
		return nil, nil, nil, fmt.Errorf("decision choice is required")
	}
	comment = strings.TrimSpace(comment)

	nowUnix := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var sessRepoRoot, curPhase, curVerdict string
	if err := tx.QueryRowContext(
		ctx,
		`SELECT repo_root, phase, verdict FROM hive_sessions WHERE id = ?`,
		sessionID,
	).Scan(&sessRepoRoot, &curPhase, &curVerdict); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil, nil, ErrSessionNotFound
		}
		return nil, nil, nil, err
	}

	origRow := tx.QueryRowContext(ctx, `
SELECT session_id, seq, author, mentions_json, type, title, body, verdict, commit_sha,
       lock_after, review_round, created_at,
       COALESCE(lock_repo, ''), COALESCE(commits_json, '{}'), COALESCE(silent, 0),
       COALESCE(ask_question, ''), COALESCE(options_json, '[]'),
       COALESCE(answered_option, ''), COALESCE(answered_by_seq, 0), COALESCE(untrusted_source, '')
FROM board_posts
WHERE session_id = ? AND seq = ?`, sessionID, postSeq)
	origPost, err := scanBoardPost(origRow)
	if err == sql.ErrNoRows {
		return nil, nil, nil, fmt.Errorf("决策卡帖子 #%d 不存在于会话 %s", postSeq, sessionID)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if origPost.Ask == "" && len(origPost.Options) == 0 {
		return nil, nil, nil, fmt.Errorf("帖子 #%d 不是结构化决策卡（缺少 ask/options）", postSeq)
	}
	if origPost.AnsweredOption != "" && origPost.AnsweredBySeq > 0 {
		return nil, nil, nil, fmt.Errorf("决策卡 #%d 已由 #%d 拍板为 %q，不可重复提交", postSeq, origPost.AnsweredBySeq, origPost.AnsweredOption)
	}

	// Match choice against options (1-based index, Option.ID, or Option.Label).
	answeredKey := choice
	displayChoice := choice
	if len(origPost.Options) > 0 {
		var matched *DecisionOption
		// 1) Try 1-based numeric index first when it points to a valid option.
		if idx, convErr := strconv.Atoi(choice); convErr == nil && idx >= 1 && idx <= len(origPost.Options) {
			opt := origPost.Options[idx-1]
			matched = &opt
		}
		// 2) Try Option.ID match (exact, then case-insensitive).
		if matched == nil {
			for i := range origPost.Options {
				if origPost.Options[i].ID == choice {
					opt := origPost.Options[i]
					matched = &opt
					break
				}
			}
		}
		if matched == nil {
			for i := range origPost.Options {
				if strings.EqualFold(origPost.Options[i].ID, choice) {
					opt := origPost.Options[i]
					matched = &opt
					break
				}
			}
		}
		// 3) Try Option.Label match (exact, then case-insensitive).
		if matched == nil {
			for i := range origPost.Options {
				if origPost.Options[i].Label == choice || strings.EqualFold(origPost.Options[i].Label, choice) {
					opt := origPost.Options[i]
					matched = &opt
					break
				}
			}
		}
		if matched == nil {
			var allowed []string
			for i, o := range origPost.Options {
				allowed = append(allowed, fmt.Sprintf("%d:%s(%s)", i+1, o.ID, o.Label))
			}
			return nil, nil, nil, fmt.Errorf("选项 %q 未匹配决策卡 #%d 的任何可选项（可选：%s）", choice, postSeq, strings.Join(allowed, ", "))
		}
		if matched.ID != "" {
			answeredKey = matched.ID
		} else {
			answeredKey = matched.Label
		}
		if matched.Label != "" && matched.Label != matched.ID {
			displayChoice = fmt.Sprintf("%s (%s)", matched.Label, matched.ID)
		} else {
			displayChoice = answeredKey
		}
	}

	// Load registered members to construct clean mention list: original author + coord.
	memberSet := map[string]bool{}
	mrows, err := tx.QueryContext(ctx, `SELECT name FROM members WHERE session_id = ?`, sessionID)
	if err != nil {
		return nil, nil, nil, err
	}
	for mrows.Next() {
		var name string
		if scanErr := mrows.Scan(&name); scanErr != nil {
			mrows.Close()
			return nil, nil, nil, scanErr
		}
		memberSet[name] = true
	}
	mrows.Close()

	var mentions []string
	addMention := func(m string) {
		if m == "" || m == "human" || m == "system" || !memberSet[m] || containsString(mentions, m) {
			return
		}
		mentions = append(mentions, m)
	}
	addMention(origPost.Author)
	addMention("coord")

	// Read primary lease for metadata consistency.
	var lease WriteLease
	var usesMain int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at
		 FROM write_leases WHERE session_id = ? AND repo_root = ?`,
		sessionID, sessRepoRoot,
	).Scan(&lease.SessionID, &lease.RepoRoot, &usesMain, &lease.OwnerMember, &lease.HolderPID, &lease.Status, &lease.UpdatedAt); err != nil {
		return nil, nil, nil, fmt.Errorf("read primary lease: %w", err)
	}
	lease.UsesMainTree = usesMain == 1

	var maxSeq, lastRound int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COALESCE(MAX(seq), 0), COALESCE(MAX(review_round), 1) FROM board_posts WHERE session_id = ?`,
		sessionID,
	).Scan(&maxSeq, &lastRound); err != nil {
		return nil, nil, nil, err
	}
	answerSeq := maxSeq + 1

	mentionsBytes, err := json.Marshal(mentions)
	if err != nil {
		return nil, nil, nil, err
	}
	title := fmt.Sprintf("人类决策拍板 (#%d): %s", postSeq, displayChoice)
	var bodyParts []string
	if origPost.Ask != "" {
		bodyParts = append(bodyParts, fmt.Sprintf("问题：%s", origPost.Ask))
	}
	bodyParts = append(bodyParts, fmt.Sprintf("已拍板选择：%s", displayChoice))
	if comment != "" {
		bodyParts = append(bodyParts, fmt.Sprintf("补充说明：%s", comment))
	}
	body := strings.Join(bodyParts, "\n")

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO board_posts (
			session_id, seq, author, mentions_json, type, title, body,
			verdict, commit_sha, lock_after, review_round, created_at,
			lock_repo, commits_json, silent, ask_question, options_json,
			answered_option, answered_by_seq, untrusted_source
		) VALUES (?, ?, ?, ?, 'HUMAN_STEER', ?, ?, ?, '', ?, ?, ?, '', '{}', 0, '', '[]', '', 0, '')`,
		sessionID, answerSeq, actor, string(mentionsBytes), title, body,
		curVerdict, lease.OwnerMember, lastRound, nowUnix,
	); err != nil {
		return nil, nil, nil, fmt.Errorf("insert HUMAN_STEER answer post: %w", err)
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE board_posts SET answered_option = ?, answered_by_seq = ? WHERE session_id = ? AND seq = ?`,
		answeredKey, answerSeq, sessionID, postSeq,
	); err != nil {
		return nil, nil, nil, fmt.Errorf("update original decision post: %w", err)
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE hive_sessions SET phase = ?, updated_at = ? WHERE id = ?`,
		curPhase, nowUnix, sessionID,
	); err != nil {
		return nil, nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, nil, err
	}

	origPost.AnsweredOption = answeredKey
	origPost.AnsweredBySeq = answerSeq
	answerPost := &BoardPost{
		SessionID:   sessionID,
		Seq:         answerSeq,
		Author:      actor,
		Mentions:    mentions,
		Type:        "HUMAN_STEER",
		Title:       title,
		Body:        body,
		Verdict:     curVerdict,
		LockAfter:   lease.OwnerMember,
		ReviewRound: lastRound,
		CreatedAt:   nowUnix,
	}
	return &origPost, answerPost, &lease, nil
}

// ReadPosts incrementally reads posts for SessionID after SinceSeq (or agent's last_read_seq).
func (s *Store) ReadPosts(ctx context.Context, in ReadPostsInput) ([]BoardPost, error) {
	if in.MarkRead && strings.TrimSpace(in.Agent) == "" {
		return nil, fmt.Errorf("--mark-read requires --agent")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	since := in.SinceSeq
	if since < 0 {
		if in.Agent != "" {
			var lastRead int
			err := tx.QueryRowContext(
				ctx,
				`SELECT last_read_seq FROM members WHERE session_id = ? AND name = ?`,
				in.SessionID, in.Agent,
			).Scan(&lastRead)
			if err == sql.ErrNoRows {
				return nil, fmt.Errorf("%w: %s", ErrMemberNotFound, in.Agent)
			}
			if err != nil {
				return nil, err
			}
			since = lastRead
		} else {
			since = 0
		}
	}

	rows, err := tx.QueryContext(ctx, `
SELECT session_id, seq, author, mentions_json, type, title, body, verdict, commit_sha,
       lock_after, review_round, created_at,
       COALESCE(lock_repo, ''), COALESCE(commits_json, '{}'), COALESCE(silent, 0),
       COALESCE(ask_question, ''), COALESCE(options_json, '[]'),
       COALESCE(answered_option, ''), COALESCE(answered_by_seq, 0), COALESCE(untrusted_source, '')
FROM board_posts
WHERE session_id = ? AND seq > ?
ORDER BY seq ASC`, in.SessionID, since)
	if err != nil {
		return nil, err
	}

	var posts []BoardPost
	for rows.Next() {
		p, err := scanBoardPost(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		if !in.FullBody {
			p.Body = truncateRunes(p.Body, MaxTruncatedBodyRunes)
		}
		posts = append(posts, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if in.Limit > 0 && len(posts) > in.Limit {
		posts = posts[len(posts)-in.Limit:]
	}

	if in.MarkRead && in.Agent != "" {
		var maxSeq int
		if err := tx.QueryRowContext(
			ctx,
			`SELECT COALESCE(MAX(seq), 0) FROM board_posts WHERE session_id = ?`,
			in.SessionID,
		).Scan(&maxSeq); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE members SET last_read_seq = ?, last_heartbeat_at = ? WHERE session_id = ? AND name = ?`,
			maxSeq, time.Now().Unix(), in.SessionID, in.Agent,
		); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return posts, nil
}

func scanBoardPost(r rowScanner) (BoardPost, error) {
	var p BoardPost
	var mentionsRaw, commitsRaw, optionsRaw string
	var silentInt int
	if err := r.Scan(
		&p.SessionID, &p.Seq, &p.Author, &mentionsRaw, &p.Type,
		&p.Title, &p.Body, &p.Verdict, &p.CommitSHA, &p.LockAfter, &p.ReviewRound, &p.CreatedAt,
		&p.LockRepo, &commitsRaw, &silentInt, &p.Ask, &optionsRaw,
		&p.AnsweredOption, &p.AnsweredBySeq, &p.UntrustedSource,
	); err != nil {
		return BoardPost{}, err
	}
	_ = json.Unmarshal([]byte(mentionsRaw), &p.Mentions)
	if strings.TrimSpace(commitsRaw) != "" && commitsRaw != "{}" {
		var cm map[string]string
		if err := json.Unmarshal([]byte(commitsRaw), &cm); err == nil && len(cm) > 0 {
			p.Commits = cm
		}
	}
	if strings.TrimSpace(optionsRaw) != "" && optionsRaw != "[]" {
		var opts []DecisionOption
		if err := json.Unmarshal([]byte(optionsRaw), &opts); err == nil && len(opts) > 0 {
			p.Options = opts
		}
	}
	p.Silent = silentInt != 0
	return p, nil
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "\n... (truncated; pass --full to inspect complete body)"
}

func containsString(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}
