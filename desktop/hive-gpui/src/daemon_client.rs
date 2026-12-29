use anyhow::{Context as _, Result, anyhow};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::io::{BufRead, BufReader, Write};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::time::Duration;

#[cfg(unix)]
use std::os::unix::net::UnixStream;

use crate::models::{
    BoardPost, CreateSessionResult, CreateWorktreeProjectInput, CreateWorktreeProjectResult,
    GitCommitSummary, GitContext, GitFileStatus, Member, PlanThread, RepoBranchInfo, Session,
    SessionStatus, StreamEvent, SubRepoSpec, TerminalWakeEvent, TurnEvent, WorktreeProgressEvent,
    WriteLease,
};

#[derive(Debug, Serialize)]
struct RpcRequest<P: Serialize> {
    id: String,
    method: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    params: Option<P>,
}

#[derive(Debug, Deserialize)]
struct RpcError {
    #[serde(default)]
    code: String,
    #[serde(default)]
    message: String,
}

#[derive(Debug, Deserialize)]
struct RpcResponse {
    #[serde(default)]
    ok: bool,
    #[serde(default)]
    result: Option<Value>,
    #[serde(default)]
    error: Option<RpcError>,
}

#[derive(Debug, Clone)]
pub struct DaemonClient {
    hive_home: PathBuf,
    req_seq: Arc<AtomicU64>,
}

impl DaemonClient {
    pub fn new(hive_home: PathBuf) -> Self {
        Self {
            hive_home,
            req_seq: Arc::new(AtomicU64::new(1)),
        }
    }

    pub fn hive_home(&self) -> &Path {
        &self.hive_home
    }

    pub fn socket_path(&self) -> PathBuf {
        self.hive_home.join("hive.sock")
    }

    fn next_id(&self, prefix: &str) -> String {
        let n = self.req_seq.fetch_add(1, Ordering::Relaxed);
        format!("{prefix}-{n}")
    }

    #[cfg(unix)]
    fn dial(&self) -> Result<UnixStream> {
        let sock = self.socket_path();
        let stream = UnixStream::connect(&sock)
            .with_context(|| format!("连接 hived 失败 ({})", sock.display()))?;
        let _ = stream.set_read_timeout(Some(Duration::from_secs(8)));
        let _ = stream.set_write_timeout(Some(Duration::from_secs(5)));
        Ok(stream)
    }

    #[cfg(not(unix))]
    fn dial(&self) -> Result<std::net::TcpStream> {
        let ep_path = self.hive_home.join("hive.endpoint");
        let addr = std::fs::read_to_string(&ep_path)
            .with_context(|| format!("读取 {} 失败", ep_path.display()))?;
        let stream = std::net::TcpStream::connect(addr.trim())
            .with_context(|| format!("连接 hived {} 失败", addr.trim()))?;
        let _ = stream.set_read_timeout(Some(Duration::from_secs(8)));
        let _ = stream.set_write_timeout(Some(Duration::from_secs(5)));
        Ok(stream)
    }

    pub fn call<P: Serialize, R: for<'de> Deserialize<'de>>(
        &self,
        method: &str,
        params: Option<P>,
    ) -> Result<R> {
        let mut stream = self.dial()?;
        let req = RpcRequest {
            id: self.next_id("gpui"),
            method: method.to_string(),
            params,
        };
        let mut line = serde_json::to_string(&req)?;
        line.push('\n');
        stream.write_all(line.as_bytes())?;
        stream.flush()?;

        let mut reader = BufReader::new(stream);
        let mut resp_line = String::new();
        let n = reader.read_line(&mut resp_line)?;
        if n == 0 {
            return Err(anyhow!("hived 关闭了连接 (method={method})"));
        }
        let resp: RpcResponse = serde_json::from_str(&resp_line)
            .with_context(|| format!("解析 hived 响应失败 (method={method})"))?;
        if !resp.ok {
            if let Some(err) = resp.error {
                return Err(anyhow!("[{}] {}", err.code, err.message));
            }
            return Err(anyhow!("RPC {method} 返回失败"));
        }
        let val = resp.result.unwrap_or(Value::Null);
        serde_json::from_value(val).with_context(|| format!("反序列化 {method} 结果失败"))
    }

    pub fn ping(&self) -> bool {
        self.call::<Value, Value>("daemon.ping", None).is_ok()
    }

    /// Ensures the global `hived` daemon is reachable, silently launching `hive daemon run`
    /// in an independent process group when not yet running (works even when Hive.app is
    /// opened from Finder/Spotlight where `~/.local/bin` is absent from PATH).
    pub fn ensure_running(&self) -> bool {
        if self.ping() {
            return true;
        }
        let Some(hive_bin) = locate_hive_binary() else {
            return false;
        };
        let _ = std::fs::create_dir_all(&self.hive_home);
        let log_path = self.hive_home.join("hived.log");
        let stdout_cfg = std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .open(&log_path)
            .map(std::process::Stdio::from)
            .unwrap_or_else(|_| std::process::Stdio::null());
        let stderr_cfg = std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .open(&log_path)
            .map(std::process::Stdio::from)
            .unwrap_or_else(|_| std::process::Stdio::null());

        let mut cmd = Command::new(&hive_bin);
        cmd.args(["daemon", "run"])
            .env("HIVE_HOME", &self.hive_home)
            .stdin(std::process::Stdio::null())
            .stdout(stdout_cfg)
            .stderr(stderr_cfg);
        #[cfg(unix)]
        {
            use std::os::unix::process::CommandExt;
            cmd.process_group(0);
        }
        if cmd.spawn().is_err() {
            return false;
        }
        for _ in 0..40 {
            if self.ping() {
                return true;
            }
            std::thread::sleep(Duration::from_millis(50));
        }
        self.ping()
    }

    #[allow(dead_code)]
    pub fn stop_daemon(&self) -> Result<()> {
        let _: Value = self.call("daemon.stop", None::<Value>)?;
        Ok(())
    }

    pub fn list_sessions(&self) -> Result<Vec<Session>> {
        let res: Option<Vec<Session>> = self.call(
            "session.list",
            Some(json!({ "repo_root": "", "include_all": true })),
        )?;
        Ok(res.unwrap_or_default())
    }

    pub fn session_status(&self, session_id: &str) -> Result<SessionStatus> {
        self.call("session.status", Some(json!({ "session_id": session_id })))
    }

    #[allow(dead_code)]
    pub fn create_session(
        &self,
        name: &str,
        repo_root: &str,
        coord_driver: &str,
        coord_model: &str,
    ) -> Result<CreateSessionResult> {
        self.create_session_ext(name, repo_root, coord_driver, coord_model, "team", &[])
    }

    pub fn create_session_ext(
        &self,
        name: &str,
        repo_root: &str,
        coord_driver: &str,
        coord_model: &str,
        mode: &str,
        sub_repos: &[SubRepoSpec],
    ) -> Result<CreateSessionResult> {
        self.call(
            "session.create",
            Some(json!({
                "name": name,
                "repo_root": repo_root,
                "mode": mode,
                "sub_repos": sub_repos,
                "coord_driver": coord_driver,
                "coord_model": coord_model,
                "phase": "PLANNING",
                "empty": false
            })),
        )
    }

    #[allow(dead_code)]
    pub fn scan_child_repos(&self, dir: &str) -> Vec<SubRepoSpec> {
        let root_path = Path::new(dir);
        if root_path.join(".git").exists() {
            return Vec::new();
        }
        let raw = self
            .call::<Value, Option<Vec<SubRepoSpec>>>(
                "worktree.scan_children",
                Some(json!({ "dir": dir })),
            )
            .ok()
            .flatten()
            .unwrap_or_else(|| crate::fs_browser::scan_child_repos_local(root_path));
        raw.into_iter()
            .filter_map(|mut spec| {
                let p = spec.path.trim();
                if p.is_empty() || !Path::new(p).join(".git").exists() {
                    return None;
                }
                spec.is_git = true;
                Some(spec)
            })
            .collect()
    }

    /// Scans direct child Git repositories and plain subfolders under an outer non-Git directory
    /// locally, avoiding any legacy daemon `IsGitRepo` parent-git bubbling.
    pub fn scan_child_entries(&self, dir: &str) -> Vec<SubRepoSpec> {
        let root_path = Path::new(dir);
        if root_path.join(".git").exists() {
            return Vec::new();
        }
        crate::fs_browser::scan_child_entries_local(root_path)
    }

    /// Inspects local/remote branches and worktree status for one or more source repositories.
    /// Uses `hived` RPC first and seamlessly falls back to local `hive project inspect-branches --json`
    /// if a long-running daemon predates the RPC method.
    pub fn inspect_repo_branches(
        &self,
        dirs: &[String],
        fetch_remote: bool,
    ) -> Result<Vec<RepoBranchInfo>> {
        if dirs.is_empty() {
            return Ok(Vec::new());
        }
        if let Ok(Some(infos)) = self.call::<Value, Option<Vec<RepoBranchInfo>>>(
            "worktree.inspect_branches",
            Some(json!({
                "dirs": dirs,
                "fetch_remote": fetch_remote
            })),
        ) {
            return Ok(infos);
        }

        let hive_bin = locate_hive_binary().unwrap_or_else(|| PathBuf::from("hive"));
        let mut cmd = Command::new(&hive_bin);
        cmd.args(["project", "inspect-branches", "--json"]);
        if fetch_remote {
            cmd.arg("--fetch");
        }
        for d in dirs {
            cmd.arg(d);
        }
        let out = cmd
            .output()
            .with_context(|| format!("执行 {} project inspect-branches 失败", hive_bin.display()))?;
        if !out.status.success() {
            let err_txt = String::from_utf8_lossy(&out.stderr).trim().to_string();
            return Err(anyhow!(
                "检视仓库分支失败: {}",
                if err_txt.is_empty() {
                    format!("exit {}", out.status)
                } else {
                    err_txt
                }
            ));
        }
        let parsed: Vec<RepoBranchInfo> =
            serde_json::from_slice(&out.stdout).context("解析 inspect-branches JSON 失败")?;
        Ok(parsed)
    }

    /// Creates a single-repo or multi-repo Git Worktree project transactionally.
    /// Uses `hived` RPC first and falls back to `hive project create-wt --json --no-session --plan-json -`
    /// when connected to an older running daemon.
    pub fn create_worktree_project(
        &self,
        input: &CreateWorktreeProjectInput,
    ) -> Result<CreateWorktreeProjectResult> {
        match self.call::<&CreateWorktreeProjectInput, CreateWorktreeProjectResult>(
            "worktree.create_project",
            Some(input),
        ) {
            Ok(res) => return Ok(res),
            Err(err) => {
                let msg = err.to_string().to_lowercase();
                if !msg.contains("unknown method")
                    && !msg.contains("not found")
                    && !msg.contains("连接 hived 失败")
                {
                    return Err(err);
                }
            }
        }

        let hive_bin = locate_hive_binary().unwrap_or_else(|| PathBuf::from("hive"));
        let payload = serde_json::to_vec(input).context("序列化 Worktree 计划失败")?;
        let mut child = Command::new(&hive_bin)
            .args([
                "project",
                "create-wt",
                "--json",
                "--no-session",
                "--plan-json",
                "-",
            ])
            .stdin(std::process::Stdio::piped())
            .stdout(std::process::Stdio::piped())
            .stderr(std::process::Stdio::piped())
            .spawn()
            .with_context(|| format!("启动 {} project create-wt 失败", hive_bin.display()))?;
        if let Some(mut stdin) = child.stdin.take() {
            stdin.write_all(&payload)?;
        }
        let out = child.wait_with_output()?;
        if !out.status.success() {
            let err_txt = String::from_utf8_lossy(&out.stderr).trim().to_string();
            return Err(anyhow!(
                "{}",
                if err_txt.is_empty() {
                    format!("创建 Worktree 项目失败 (exit {})", out.status)
                } else {
                    err_txt
                }
            ));
        }
        let parsed: CreateWorktreeProjectResult =
            serde_json::from_slice(&out.stdout).context("解析 create-wt JSON 失败")?;
        Ok(parsed)
    }

    /// Streams per-repository progress events via `hive project create-wt --progress-jsonl`
    /// while executing the transactional Worktree project creation engine.
    pub fn create_worktree_project_streaming<F>(
        &self,
        input: &CreateWorktreeProjectInput,
        mut on_progress: F,
    ) -> Result<CreateWorktreeProjectResult>
    where
        F: FnMut(WorktreeProgressEvent),
    {
        let hive_bin = locate_hive_binary().unwrap_or_else(|| PathBuf::from("hive"));
        let payload = serde_json::to_vec(input).context("序列化 Worktree 计划失败")?;
        let mut child = match Command::new(&hive_bin)
            .args([
                "project",
                "create-wt",
                "--json",
                "--no-session",
                "--progress-jsonl",
                "--plan-json",
                "-",
            ])
            .stdin(std::process::Stdio::piped())
            .stdout(std::process::Stdio::piped())
            .stderr(std::process::Stdio::piped())
            .spawn()
        {
            Ok(c) => c,
            Err(_) => return self.create_worktree_project(input),
        };

        if let Some(mut stdin) = child.stdin.take() {
            stdin.write_all(&payload)?;
        }

        // Drain stdout concurrently on a helper thread so large JSON outputs never deadlock pipes.
        let stdout_handle = child.stdout.take().map(|mut out| {
            std::thread::spawn(move || {
                let mut buf = Vec::new();
                let _ = std::io::Read::read_to_end(&mut out, &mut buf);
                buf
            })
        });

        let mut raw_err_lines: Vec<String> = Vec::new();
        if let Some(stderr) = child.stderr.take() {
            let reader = BufReader::new(stderr);
            for line_res in reader.lines() {
                let Ok(line) = line_res else {
                    break;
                };
                let trimmed = line.trim();
                if trimmed.is_empty() {
                    continue;
                }
                if let Ok(ev) = serde_json::from_str::<WorktreeProgressEvent>(trimmed) {
                    if !ev.phase.is_empty() {
                        on_progress(ev);
                        continue;
                    }
                }
                raw_err_lines.push(trimmed.to_string());
            }
        }

        let status = child.wait()?;
        let stdout_bytes = stdout_handle
            .and_then(|h| h.join().ok())
            .unwrap_or_default();

        if !status.success() {
            let err_txt = raw_err_lines.join("\n");
            // Older hive CLI without `--progress-jsonl`: fall back seamlessly.
            if err_txt.contains("unknown flag") && err_txt.contains("progress-jsonl") {
                return self.create_worktree_project(input);
            }
            return Err(anyhow!(
                "{}",
                if err_txt.is_empty() {
                    format!("创建 Worktree 项目失败 (exit {status})")
                } else {
                    err_txt
                }
            ));
        }

        let parsed: CreateWorktreeProjectResult =
            serde_json::from_slice(&stdout_bytes).context("解析 create-wt JSON 失败")?;
        Ok(parsed)
    }

    pub fn delete_session(&self, session_id: &str) -> Result<()> {
        let _: Value = self.call(
            "session.delete",
            Some(json!({ "session_id": session_id, "force": true })),
        )?;
        Ok(())
    }

    pub fn read_board(&self, session_id: &str, limit: i32) -> Result<Vec<BoardPost>> {
        let res: Option<Vec<BoardPost>> = self.call(
            "board.read",
            Some(json!({
                "session_id": session_id,
                "agent": "human",
                "since_seq": 0,
                "limit": limit,
                "mark_read": false,
                "full_body": true
            })),
        )?;
        Ok(res.unwrap_or_default())
    }

    #[allow(dead_code)]
    pub fn post_board(
        &self,
        session_id: &str,
        post_type: &str,
        mentions: Vec<String>,
        title: &str,
        body: &str,
        lock_to: &str,
    ) -> Result<Value> {
        let default_silent = post_type.trim().eq_ignore_ascii_case("PROGRESS");
        self.post_board_ext(
            session_id,
            post_type,
            mentions,
            title,
            body,
            lock_to,
            default_silent,
        )
    }

    pub fn post_board_ext(
        &self,
        session_id: &str,
        post_type: &str,
        mentions: Vec<String>,
        title: &str,
        body: &str,
        lock_to: &str,
        silent: bool,
    ) -> Result<Value> {
        self.call(
            "board.post",
            Some(json!({
                "session_id": session_id,
                "author": "human",
                "mentions": mentions,
                "type": post_type,
                "title": title,
                "body": body,
                "lock_to": lock_to,
                "silent": silent,
            })),
        )
    }

    pub fn answer_decision(
        &self,
        session_id: &str,
        post_seq: i32,
        choice: &str,
        comment: &str,
    ) -> Result<Value> {
        self.call(
            "board.answer",
            Some(json!({
                "session_id": session_id,
                "post_seq": post_seq,
                "choice": choice,
                "comment": comment,
                "actor": "human",
            })),
        )
    }

    pub fn post_board_review(
        &self,
        session_id: &str,
        target_member: &str,
        title: &str,
        body: &str,
        lock_to: &str,
        lock_repo: &str,
    ) -> Result<Value> {
        let target = target_member.trim().trim_start_matches('@');
        let mentions: Vec<String> = if target.is_empty() {
            Vec::new()
        } else {
            vec![target.to_string()]
        };
        let lock = lock_to.trim().trim_start_matches('@');
        let repo = lock_repo.trim();
        let mut params = json!({
            "session_id": session_id,
            "author": "human",
            "mentions": mentions,
            "type": "REVIEW",
            "verdict": "CHANGES_REQUESTED",
            "title": title,
            "body": body,
            "lock_to": lock,
        });
        if !repo.is_empty() {
            if let Some(obj) = params.as_object_mut() {
                obj.insert("lock_repo".to_string(), json!(repo));
            }
        }
        self.call("board.post", Some(params))
    }

    pub fn turn_events(
        &self,
        session_id: &str,
        member_name: &str,
        limit: i32,
    ) -> Result<Vec<TurnEvent>> {
        let res: Option<Vec<TurnEvent>> = self.call(
            "turn.events",
            Some(json!({
                "session_id": session_id,
                "member_name": member_name,
                "limit": limit
            })),
        )?;
        Ok(res.unwrap_or_default())
    }

    /// Queries hived `git.context`, with automatic faithful local linked-worktree & multi-repo
    /// fallback for zero-restart compatibility with older running hived processes.
    #[allow(dead_code)]
    pub fn git_context(
        &self,
        session_id: &str,
        member_name: &str,
        fallback_dir: &str,
        include_diff: bool,
    ) -> GitContext {
        self.git_context_with_extras(session_id, member_name, fallback_dir, &[], include_diff)
    }

    pub fn git_context_with_extras(
        &self,
        session_id: &str,
        member_name: &str,
        fallback_dir: &str,
        extra_dirs: &[String],
        include_diff: bool,
    ) -> GitContext {
        if !session_id.is_empty() {
            let rpc = self.call::<Value, GitContext>(
                "git.context",
                Some(json!({
                    "session_id": session_id,
                    "member_name": member_name,
                    "dir": fallback_dir,
                    "include_diff": include_diff
                })),
            );
            if let Ok(mut ctx) = rpc {
                if !ctx.work_dir.is_empty() {
                    if ctx.is_git && ctx.recent_commits.is_empty() {
                        let wd_buf = PathBuf::from(&ctx.work_dir);
                        populate_git_remote_and_history(&wd_buf, &mut ctx);
                    }
                    // Backward-compatible enrichment when running against an older hived binary
                    // or when workspace-level associated extra_dirs exist.
                    if ctx.sub_repos.is_empty() && (!ctx.is_git || !extra_dirs.is_empty()) {
                        let enriched = inspect_multi_git_context_local(
                            &ctx.work_dir,
                            extra_dirs,
                            include_diff,
                        );
                        if !enriched.sub_repos.is_empty() {
                            ctx.sub_repos = enriched.sub_repos;
                            if !ctx.is_git {
                                ctx.staged_count = enriched.staged_count;
                                ctx.modified_count = enriched.modified_count;
                                ctx.untracked_count = enriched.untracked_count;
                                ctx.ahead_count = enriched.ahead_count;
                                ctx.behind_count = enriched.behind_count;
                            }
                        }
                    } else if !ctx.sub_repos.is_empty() {
                        // Ensure ahead/behind + recent commits are populated in parallel for RPC sub_repos.
                        std::thread::scope(|s| {
                            for sub in &mut ctx.sub_repos {
                                if sub.is_git && sub.recent_commits.is_empty() && !sub.work_dir.is_empty() {
                                    s.spawn(move || {
                                        let wd = PathBuf::from(&sub.work_dir);
                                        populate_git_remote_and_history(&wd, sub);
                                    });
                                }
                            }
                        });
                        if !ctx.is_git {
                            let (st, mo, un, ah, be) = ctx.aggregated_counts();
                            ctx.staged_count = st;
                            ctx.modified_count = mo;
                            ctx.untracked_count = un;
                            ctx.ahead_count = ah;
                            ctx.behind_count = be;
                        }
                    }
                    return ctx;
                }
            }
        }
        inspect_multi_git_context_local(fallback_dir, extra_dirs, include_diff)
    }

    pub fn update_plan(
        &self,
        session_id: &str,
        goal_title: &str,
        goal_line: &str,
        tasks: BTreeMap<String, String>,
        threads: Vec<PlanThread>,
    ) -> Result<()> {
        let _: Value = self.call(
            "session.plan_update",
            Some(json!({
                "session_id": session_id,
                "actor": "human",
                "goal_title": goal_title,
                "goal_line": goal_line,
                "tasks": tasks,
                "threads": threads
            })),
        )?;
        Ok(())
    }

    pub fn transfer_lock(&self, session_id: &str, to_member: &str, reason: &str) -> Result<WriteLease> {
        self.call(
            "lock.transfer",
            Some(json!({
                "session_id": session_id,
                "actor": "human",
                "to_member": to_member,
                "reason": reason
            })),
        )
    }

    pub fn add_worker(
        &self,
        session_id: &str,
        name: &str,
        role: &str,
        driver: &str,
        model: &str,
        workspace_mode: &str,
        worktree_path: &str,
    ) -> Result<Member> {
        self.call(
            "worker.add",
            Some(json!({
                "session_id": session_id,
                "name": name,
                "role": role,
                "driver": driver,
                "model": model,
                "workspace_mode": workspace_mode,
                "worktree_path": worktree_path,
                "created_by": "human"
            })),
        )
    }

    pub fn rename_worker(&self, session_id: &str, old_name: &str, new_name: &str) -> Result<()> {
        let _: Value = self.call(
            "worker.rename",
            Some(json!({
                "session_id": session_id,
                "old_name": old_name,
                "new_name": new_name
            })),
        )?;
        Ok(())
    }

    pub fn set_worker_state(&self, session_id: &str, name: &str, state: &str, reason: &str) -> Result<()> {
        let normalized = match state {
            "paused" => "hibernated",
            "idle" => "waiting",
            other => other,
        };
        let _: Value = self.call(
            "worker.state",
            Some(json!({
                "session_id": session_id,
                "name": name,
                "state": normalized,
                "reason": reason
            })),
        )?;
        Ok(())
    }

    pub fn set_worker_model(&self, session_id: &str, name: &str, model: &str) -> Result<()> {
        let _: Value = self.call(
            "worker.model",
            Some(json!({
                "session_id": session_id,
                "name": name,
                "model": model
            })),
        )?;
        Ok(())
    }

    pub fn remove_worker(&self, session_id: &str, name: &str) -> Result<()> {
        let _: Value = self.call(
            "worker.remove",
            Some(json!({
                "session_id": session_id,
                "name": name,
                "force": true
            })),
        )?;
        Ok(())
    }

    pub fn checkin_native_session(
        &self,
        session_id: &str,
        agent: &str,
        checkin_token: &str,
        native_session_id: &str,
    ) -> Result<()> {
        let _: Value = self.call(
            "worker.checkin",
            Some(json!({
                "session_id": session_id,
                "agent": agent,
                "checkin_token": checkin_token,
                "native_session_id": native_session_id
            })),
        )?;
        Ok(())
    }

    /// Subscribes to `hived` streaming events with automatic 400ms backoff reconnect and resync emission.
    pub fn spawn_subscribe_loop(
        &self,
        session_id: String,
        stop: Arc<AtomicBool>,
        on_event: impl Fn(StreamEvent) + Send + 'static,
    ) {
        let client = self.clone();
        std::thread::spawn(move || {
            let mut is_reconnect = false;
            while !stop.load(Ordering::Relaxed) {
                let res = client.subscribe_once(&session_id, is_reconnect, &stop, &on_event);
                is_reconnect = true;
                if stop.load(Ordering::Relaxed) {
                    break;
                }
                if res.is_err() {
                    std::thread::sleep(Duration::from_millis(400));
                }
            }
        });
    }

    fn subscribe_once(
        &self,
        session_id: &str,
        is_reconnect: bool,
        stop: &Arc<AtomicBool>,
        on_event: &impl Fn(StreamEvent),
    ) -> Result<()> {
        let mut stream = self.dial()?;
        let _ = stream.set_read_timeout(Some(Duration::from_millis(800)));

        let req = RpcRequest {
            id: self.next_id("sub"),
            method: "events.subscribe".to_string(),
            params: Some(json!({ "session_id": session_id })),
        };
        let mut line = serde_json::to_string(&req)?;
        line.push('\n');
        stream.write_all(line.as_bytes())?;
        stream.flush()?;

        let mut reader = BufReader::new(stream);
        let mut ack_line = String::new();
        loop {
            if stop.load(Ordering::Relaxed) {
                return Ok(());
            }
            match reader.read_line(&mut ack_line) {
                Ok(0) => return Err(anyhow!("subscribe eof")),
                Ok(_) => break,
                Err(e)
                    if e.kind() == std::io::ErrorKind::WouldBlock
                        || e.kind() == std::io::ErrorKind::TimedOut =>
                {
                    continue;
                }
                Err(e) => return Err(e.into()),
            }
        }
        let ack: RpcResponse = serde_json::from_str(&ack_line)?;
        if !ack.ok {
            return Err(anyhow!("subscribe rejected"));
        }

        if is_reconnect {
            on_event(StreamEvent {
                session_id: session_id.to_string(),
                kind: "resync".to_string(),
                summary: "reconnected".to_string(),
                ..Default::default()
            });
        }

        let mut buf = String::new();
        while !stop.load(Ordering::Relaxed) {
            buf.clear();
            match reader.read_line(&mut buf) {
                Ok(0) => return Err(anyhow!("subscribe stream closed")),
                Ok(_) => {
                    let trimmed = buf.trim();
                    if trimmed.is_empty() {
                        continue;
                    }
                    if let Ok(ev) = serde_json::from_str::<StreamEvent>(trimmed) {
                        on_event(ev);
                    }
                }
                Err(e)
                    if e.kind() == std::io::ErrorKind::WouldBlock
                        || e.kind() == std::io::ErrorKind::TimedOut =>
                {
                    continue;
                }
                Err(e) => return Err(e.into()),
            }
        }
        Ok(())
    }

    /// Registers a live co-pilot `worker.terminal_bridge` connection with `hived`
    /// (auto-reconnecting on disconnect; automatically unregisters when `stop` is set).
    pub fn spawn_terminal_bridge(
        &self,
        session_id: String,
        member_name: String,
        pid: u32,
        stop: Arc<AtomicBool>,
        on_wake: impl Fn(TerminalWakeEvent) + Send + 'static,
    ) {
        let client = self.clone();
        std::thread::spawn(move || {
            let mut last_seq: i32 = 0;
            while !stop.load(Ordering::Relaxed) {
                let _ = client.terminal_bridge_once(
                    &session_id,
                    &member_name,
                    pid,
                    &stop,
                    &mut last_seq,
                    &on_wake,
                );
                if stop.load(Ordering::Relaxed) {
                    break;
                }
                std::thread::sleep(Duration::from_millis(500));
            }
        });
    }

    fn terminal_bridge_once(
        &self,
        session_id: &str,
        member_name: &str,
        pid: u32,
        stop: &Arc<AtomicBool>,
        last_seq: &mut i32,
        on_wake: &impl Fn(TerminalWakeEvent),
    ) -> Result<()> {
        let mut stream = self.dial()?;
        let _ = stream.set_read_timeout(Some(Duration::from_millis(600)));

        let req = RpcRequest {
            id: self.next_id("tb"),
            method: "worker.terminal_bridge".to_string(),
            params: Some(json!({
                "session_id": session_id,
                "member_name": member_name,
                "source": "hive-desktop-gpui",
                "pid": pid
            })),
        };
        let mut line = serde_json::to_string(&req)?;
        line.push('\n');
        stream.write_all(line.as_bytes())?;
        stream.flush()?;

        let mut reader = BufReader::new(stream);
        let mut ack_line = String::new();
        loop {
            if stop.load(Ordering::Relaxed) {
                return Ok(());
            }
            match reader.read_line(&mut ack_line) {
                Ok(0) => return Err(anyhow!("terminal bridge eof")),
                Ok(_) => break,
                Err(e)
                    if e.kind() == std::io::ErrorKind::WouldBlock
                        || e.kind() == std::io::ErrorKind::TimedOut =>
                {
                    continue;
                }
                Err(e) => return Err(e.into()),
            }
        }
        let ack: RpcResponse = serde_json::from_str(&ack_line)?;
        if !ack.ok {
            return Err(anyhow!("terminal bridge rejected"));
        }

        let mut buf = String::new();
        while !stop.load(Ordering::Relaxed) {
            buf.clear();
            match reader.read_line(&mut buf) {
                Ok(0) => return Err(anyhow!("terminal bridge closed")),
                Ok(_) => {
                    let trimmed = buf.trim();
                    if trimmed.is_empty() {
                        continue;
                    }
                    if let Ok(ev) = serde_json::from_str::<TerminalWakeEvent>(trimmed) {
                        if ev.trigger_seq > 0 && ev.trigger_seq <= *last_seq {
                            continue;
                        }
                        if ev.trigger_seq > *last_seq {
                            *last_seq = ev.trigger_seq;
                        }
                        on_wake(ev);
                    }
                }
                Err(e)
                    if e.kind() == std::io::ErrorKind::WouldBlock
                        || e.kind() == std::io::ErrorKind::TimedOut =>
                {
                    continue;
                }
                Err(e) => return Err(e.into()),
            }
        }
        Ok(())
    }
}

fn run_git(dir: &Path, args: &[&str]) -> Option<String> {
    let out = Command::new("git")
        .arg("-C")
        .arg(dir)
        .args(args)
        .output()
        .ok()?;
    if !out.status.success() {
        return None;
    }
    Some(String::from_utf8_lossy(&out.stdout).to_string())
}

/// Faithfully inspects `dir` (plus any direct child Git repositories when `dir` itself is a
/// non-Git outer container folder) for true Git worktree folders, active branches, linked-worktree
/// badges, HEAD commits, changed files, and optional bounded diffs.
#[allow(dead_code)]
pub fn inspect_git_context_local(dir: &str, include_diff: bool) -> GitContext {
    inspect_multi_git_context_local(dir, &[], include_diff)
}

/// Inspects `dir` plus direct child Git repositories (when `dir` is non-Git) and any explicitly
/// attached `extra_dirs` concurrently using scoped OS threads so multi-repo workspaces load fast.
pub fn inspect_multi_git_context_local(
    dir: &str,
    extra_dirs: &[String],
    include_diff: bool,
) -> GitContext {
    let trimmed = dir.trim();
    if trimmed.is_empty() {
        return GitContext::default();
    }
    let path = PathBuf::from(trimmed);
    let norm = std::fs::canonicalize(&path).unwrap_or(path);
    let mut ctx = inspect_single_git_context_local(&norm, include_diff);

    let mut seen: std::collections::HashSet<PathBuf> = std::collections::HashSet::new();
    if ctx.is_git && !ctx.work_dir.is_empty() {
        let wd = PathBuf::from(&ctx.work_dir);
        seen.insert(std::fs::canonicalize(&wd).unwrap_or(wd));
    }

    let mut candidates: Vec<PathBuf> = Vec::new();
    let mut push_cand = |cand_raw: PathBuf| {
        let canon = std::fs::canonicalize(&cand_raw).unwrap_or(cand_raw);
        if !canon.is_dir() || !canon.join(".git").exists() {
            return;
        }
        if seen.insert(canon.clone()) {
            candidates.push(canon);
        }
    };

    if !ctx.is_git && norm.is_dir() {
        if let Ok(rd) = std::fs::read_dir(&norm) {
            for ent in rd.flatten() {
                let name = ent.file_name().to_string_lossy().to_string();
                if name.starts_with('.') {
                    continue;
                }
                push_cand(ent.path());
            }
        }
    }
    for extra in extra_dirs {
        let t = extra.trim();
        if !t.is_empty() {
            push_cand(PathBuf::from(t));
        }
    }

    if !candidates.is_empty() {
        let mut subs: Vec<GitContext> = std::thread::scope(|s| {
            let handles: Vec<_> = candidates
                .iter()
                .map(|cand| s.spawn(move || inspect_single_git_context_local(cand, include_diff)))
                .collect();
            handles
                .into_iter()
                .filter_map(|h| h.join().ok())
                .filter(|g| g.is_git)
                .collect()
        });
        subs.sort_by(|a, b| {
            a.folder_name
                .to_lowercase()
                .cmp(&b.folder_name.to_lowercase())
                .then_with(|| a.work_dir.cmp(&b.work_dir))
        });
        ctx.sub_repos = subs;
        if !ctx.is_git && !ctx.sub_repos.is_empty() {
            let (st, mo, un, ah, be) = ctx.aggregated_counts();
            ctx.staged_count = st;
            ctx.modified_count = mo;
            ctx.untracked_count = un;
            ctx.ahead_count = ah;
            ctx.behind_count = be;
        }
    }

    ctx
}

fn inspect_single_git_context_local(norm: &Path, include_diff: bool) -> GitContext {
    let mut ctx = GitContext {
        work_dir: norm.to_string_lossy().to_string(),
        folder_name: norm
            .file_name()
            .map(|s| s.to_string_lossy().to_string())
            .unwrap_or_else(|| norm.to_string_lossy().to_string()),
        ..Default::default()
    };
    if !norm.is_dir() {
        return ctx;
    }

    let Some(top_raw) = run_git(norm, &["rev-parse", "--show-toplevel"]) else {
        return ctx;
    };
    let top_trimmed = top_raw.trim();
    if top_trimmed.is_empty() {
        return ctx;
    }
    let top_path = std::fs::canonicalize(top_trimmed).unwrap_or_else(|_| PathBuf::from(top_trimmed));
    ctx.work_dir = top_path.to_string_lossy().to_string();
    ctx.folder_name = top_path
        .file_name()
        .map(|s| s.to_string_lossy().to_string())
        .unwrap_or_else(|| ctx.work_dir.clone());
    ctx.is_git = true;

    // A linked worktree has a regular `.git` file (not a directory) pointing to common `.git/worktrees/<name>`.
    if let Ok(meta) = std::fs::symlink_metadata(top_path.join(".git")) {
        if !meta.is_dir() {
            ctx.is_linked_worktree = true;
        }
    }

    if let Some(common_raw) = run_git(&top_path, &["rev-parse", "--git-common-dir"]) {
        let c = common_raw.trim();
        if !c.is_empty() {
            let common_path = if Path::new(c).is_absolute() {
                PathBuf::from(c)
            } else {
                top_path.join(c)
            };
            if let Some(parent) = std::fs::canonicalize(&common_path)
                .ok()
                .and_then(|p| p.parent().map(|d| d.to_path_buf()))
            {
                let parent_str = parent.to_string_lossy().to_string();
                if parent_str != ctx.work_dir {
                    ctx.common_repo_root = parent_str;
                }
            }
        }
    }

    if let Some(branch) = run_git(&top_path, &["rev-parse", "--abbrev-ref", "HEAD"]) {
        let b = branch.trim();
        if b == "HEAD" {
            ctx.branch = run_git(&top_path, &["rev-parse", "--short", "HEAD"])
                .map(|s| format!("detached@{}", s.trim()))
                .unwrap_or_else(|| "HEAD".into());
        } else {
            ctx.branch = b.to_string();
        }
    }

    if let Some(head_line) = run_git(&top_path, &["log", "-1", "--format=%h\t%s"]) {
        let mut parts = head_line.trim().splitn(2, '\t');
        if let Some(sha) = parts.next() {
            ctx.head_sha = sha.trim().to_string();
        }
        if let Some(subj) = parts.next() {
            ctx.head_subject = subj.trim().to_string();
        }
    }

    if let Some(status_out) = run_git(&top_path, &["status", "--porcelain"]) {
        for line in status_out.lines() {
            if line.len() < 4 || !line.is_char_boundary(2) || !line.is_char_boundary(3) {
                continue;
            }
            let xy = &line[..2];
            let path_part = line[3..].trim().to_string();
            if xy == "??" {
                ctx.untracked_count += 1;
            } else {
                let bytes = xy.as_bytes();
                if bytes[0] != b' ' && bytes[0] != b'?' {
                    ctx.staged_count += 1;
                }
                if bytes[1] != b' ' && bytes[1] != b'?' {
                    ctx.modified_count += 1;
                }
            }
            if ctx.changed_files.len() < 80 {
                ctx.changed_files.push(GitFileStatus {
                    code: xy.to_string(),
                    path: path_part,
                });
            }
        }
    }

    if include_diff {
        let mut combined = String::new();
        if let Some(d1) = run_git(&top_path, &["diff", "--no-color"]) {
            if !d1.trim().is_empty() {
                combined.push_str(&d1);
            }
        }
        if let Some(d2) = run_git(&top_path, &["diff", "--cached", "--no-color"]) {
            if !d2.trim().is_empty() {
                if !combined.is_empty() {
                    combined.push('\n');
                }
                combined.push_str(&d2);
            }
        }
        let trimmed_diff = combined.trim_end_matches('\n');
        if !trimmed_diff.is_empty() {
            let lines: Vec<&str> = trimmed_diff.lines().collect();
            if lines.len() > 240 {
                let mut out = lines[..240].join("\n");
                out.push_str("\n... (diff 已截断，点击文件可查看单文件完整 Diff)");
                ctx.diff_text = out;
            } else {
                ctx.diff_text = trimmed_diff.to_string();
            }
        }
    }

    populate_git_remote_and_history(&top_path, &mut ctx);

    ctx
}

fn populate_git_remote_and_history(top_path: &Path, ctx: &mut GitContext) {
    if !top_path.is_dir() {
        return;
    }
    if let Some(ab_raw) = run_git(
        top_path,
        &["rev-list", "--left-right", "--count", "HEAD...@{upstream}"],
    ) {
        let mut parts = ab_raw.trim().split_whitespace();
        if let Some(a) = parts.next().and_then(|s| s.parse::<i32>().ok()) {
            ctx.ahead_count = a;
        }
        if let Some(b) = parts.next().and_then(|s| s.parse::<i32>().ok()) {
            ctx.behind_count = b;
        }
    }
    if let Some(log_raw) = run_git(
        top_path,
        &["log", "-n", "12", "--pretty=format:%h%x09%s%x09%an%x09%cr"],
    ) {
        let mut commits = Vec::new();
        for line in log_raw.lines() {
            let mut cols = line.splitn(4, '\t');
            let sha = cols.next().unwrap_or("").trim().to_string();
            if sha.is_empty() {
                continue;
            }
            let subject = cols.next().unwrap_or("").trim().to_string();
            let author = cols.next().unwrap_or("").trim().to_string();
            let rel_time = cols.next().unwrap_or("").trim().to_string();
            commits.push(GitCommitSummary {
                sha,
                subject,
                author,
                rel_time,
            });
        }
        ctx.recent_commits = commits;
    }
}

/// Inspects a single commit's unified patch safely (validates strict hexadecimal SHA).
pub fn inspect_commit_diff(work_dir: &str, sha: &str) -> String {
    let trimmed = sha.trim();
    if trimmed.is_empty()
        || trimmed.len() > 64
        || !trimmed.chars().all(|c| c.is_ascii_hexdigit())
    {
        return format!("非法提交哈希: {sha}");
    }
    let dir = Path::new(work_dir);
    let Some(raw) = run_git(dir, &["show", "--no-color", "--stat", "--patch", trimmed]) else {
        return format!("无法读取提交 {trimmed} 的 Diff 内容");
    };
    let lines: Vec<&str> = raw.lines().collect();
    if lines.len() > 800 {
        let mut out = lines[..800].join("\n");
        out.push_str("\n... (提交 Diff 已截断至前 800 行)");
        out
    } else {
        raw
    }
}

/// Executes non-interactive Git remote operations (`fetch` / `pull` / `push`).
pub fn run_git_remote_command(work_dir: &str, subcmd: &str) -> Result<String, String> {
    let args: &[&str] = match subcmd {
        "fetch" => &["fetch", "--prune"],
        "pull" => &["pull", "--autostash"],
        "push" => &["push"],
        other => return Err(format!("不支持的远端 Git 操作: {other}")),
    };
    let out = Command::new("git")
        .arg("-C")
        .arg(work_dir)
        .args(args)
        .env("GIT_TERMINAL_PROMPT", "0")
        .output()
        .map_err(|e| format!("执行 git {subcmd} 失败: {e}"))?;
    let stdout = String::from_utf8_lossy(&out.stdout).trim().to_string();
    let stderr = String::from_utf8_lossy(&out.stderr).trim().to_string();
    if out.status.success() {
        let summary = if !stdout.is_empty() {
            stdout
        } else if !stderr.is_empty() {
            stderr
        } else {
            format!("git {subcmd} 完成")
        };
        Ok(summary)
    } else {
        let detail = if !stderr.is_empty() { stderr } else { stdout };
        Err(if detail.is_empty() {
            format!("git {subcmd} 退出码 {}", out.status)
        } else {
            detail
        })
    }
}

/// Computes single-file unified diff (unstaged + staged, or synthetic `+` diff for untracked files).
pub fn inspect_file_diff(work_dir: &str, rel_path: &str) -> String {
    let dir = Path::new(work_dir);
    let mut parts = Vec::new();
    if let Some(d1) = run_git(dir, &["diff", "--no-color", "--", rel_path]) {
        if !d1.trim().is_empty() {
            parts.push(d1);
        }
    }
    if let Some(d2) = run_git(dir, &["diff", "--cached", "--no-color", "--", rel_path]) {
        if !d2.trim().is_empty() {
            parts.push(d2);
        }
    }
    if !parts.is_empty() {
        return parts.join("\n");
    }
    // Untracked file: render synthetic unified diff so users get crisp green preview.
    let full = dir.join(rel_path);
    if let Ok(content) = std::fs::read_to_string(&full) {
        let mut out = format!("--- /dev/null\n+++ b/{rel_path}\n@@ -0,0 +1,{} @@\n", content.lines().count());
        for line in content.lines().take(500) {
            out.push('+');
            out.push_str(line);
            out.push('\n');
        }
        return out;
    }
    format!("(暂无可展示的文本变更: {rel_path})")
}

pub fn locate_hive_binary() -> Option<PathBuf> {
    if let Ok(explicit) = std::env::var("HIVE_BIN") {
        let p = PathBuf::from(explicit.trim());
        if p.is_file() {
            return Some(p);
        }
    }
    if let Ok(exe) = std::env::current_exe() {
        if let Some(dir) = exe.parent() {
            let sibling = dir.join("hive");
            if sibling.is_file() {
                return Some(sibling);
            }
            // Support `<repo>/bin/Hive.app/Contents/MacOS/HiveDesktop` -> `<repo>/bin/hive`
            if let Some(bin_dir) = dir
                .parent()
                .and_then(|p| p.parent())
                .and_then(|p| p.parent())
            {
                let bundle_sibling = bin_dir.join("hive");
                if bundle_sibling.is_file() {
                    return Some(bundle_sibling);
                }
            }
        }
    }
    if let Ok(home) = std::env::var("HOME") {
        let local_bin = PathBuf::from(home).join(".local").join("bin").join("hive");
        if local_bin.is_file() {
            return Some(local_bin);
        }
    }
    for fixed in ["/opt/homebrew/bin/hive", "/usr/local/bin/hive"] {
        let p = PathBuf::from(fixed);
        if p.is_file() {
            return Some(p);
        }
    }
    if let Ok(path_var) = std::env::var("PATH") {
        for dir in std::env::split_paths(&path_var) {
            let cand = dir.join("hive");
            if cand.is_file() {
                return Some(cand);
            }
        }
    }
    None
}

pub fn resolve_hive_home(explicit: Option<&str>) -> PathBuf {
    if let Some(dir) = explicit {
        let t = dir.trim();
        if !t.is_empty() {
            return PathBuf::from(t);
        }
    }
    if let Ok(env_dir) = std::env::var("HIVE_HOME") {
        let t = env_dir.trim();
        if !t.is_empty() {
            return PathBuf::from(t);
        }
    }
    let home = std::env::var("HOME").unwrap_or_else(|_| "/tmp".to_string());
    PathBuf::from(home).join(".hive")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_local_linked_worktree_faithful_branch_and_folder() {
        let tmp = tempfile::tempdir().unwrap();
        let main_repo = tmp.path().join("main-repo");
        let linked_wt = tmp.path().join("linked-feature-wt");
        std::fs::create_dir_all(&main_repo).unwrap();

        let git = |dir: &Path, args: &[&str]| {
            let st = Command::new("git")
                .arg("-C")
                .arg(dir)
                .args(args)
                .status()
                .unwrap();
            assert!(st.success(), "git {args:?} failed");
        };

        git(&main_repo, &["init", "-b", "main"]);
        git(&main_repo, &["config", "user.email", "test@hive.local"]);
        git(&main_repo, &["config", "user.name", "HiveTest"]);
        std::fs::write(main_repo.join("README.md"), "hello\n").unwrap();
        git(&main_repo, &["add", "README.md"]);
        git(&main_repo, &["commit", "-m", "initial commit"]);
        git(
            &main_repo,
            &[
                "worktree",
                "add",
                "-b",
                "feat/linked-branch",
                linked_wt.to_str().unwrap(),
                "HEAD",
            ],
        );

        std::fs::write(linked_wt.join("README.md"), "hello linked\n").unwrap();

        let ctx = inspect_git_context_local(linked_wt.to_str().unwrap(), true);
        assert!(ctx.is_git);
        assert!(ctx.is_linked_worktree);
        assert_eq!(ctx.folder_name, "linked-feature-wt");
        assert_eq!(ctx.branch, "feat/linked-branch");
        assert_eq!(ctx.modified_count, 1);
        assert!(ctx.diff_text.contains("+hello linked"));
    }

    #[test]
    fn test_non_git_folder_zero_error_context() {
        let tmp = tempfile::tempdir().unwrap();
        let plain = tmp.path().join("plain-notes");
        std::fs::create_dir_all(&plain).unwrap();
        let ctx = inspect_git_context_local(plain.to_str().unwrap(), false);
        assert!(!ctx.is_git);
        assert!(!ctx.is_linked_worktree);
        assert!(ctx.sub_repos.is_empty());
        assert_eq!(ctx.folder_name, "plain-notes");
    }

    #[test]
    fn test_inspect_multi_git_context_local_outer_worktrees() {
        let tmp = tempfile::tempdir().unwrap();
        let main_a = tmp.path().join("src-alpha");
        let main_b = tmp.path().join("src-beta");
        let outer = tmp.path().join("multi-wt-outer");
        let wt_a = outer.join("alpha-svc");
        let wt_b = outer.join("beta-web");
        std::fs::create_dir_all(&main_a).unwrap();
        std::fs::create_dir_all(&main_b).unwrap();
        std::fs::create_dir_all(&outer).unwrap();

        let git = |dir: &Path, args: &[&str]| {
            let st = Command::new("git")
                .arg("-C")
                .arg(dir)
                .args(args)
                .status()
                .unwrap();
            assert!(st.success(), "git {args:?} failed");
        };
        for repo in [&main_a, &main_b] {
            git(repo, &["init", "-b", "main"]);
            git(repo, &["config", "user.email", "test@hive.local"]);
            git(repo, &["config", "user.name", "HiveTest"]);
            std::fs::write(repo.join("README.md"), "init\n").unwrap();
            git(repo, &["add", "README.md"]);
            git(repo, &["commit", "-m", "initial"]);
        }
        git(
            &main_a,
            &["worktree", "add", "-b", "feat/multi", wt_a.to_str().unwrap(), "HEAD"],
        );
        git(
            &main_b,
            &["worktree", "add", "-b", "feat/multi", wt_b.to_str().unwrap(), "HEAD"],
        );

        std::fs::write(wt_a.join("README.md"), "edited\n").unwrap();
        std::fs::write(wt_a.join("new.txt"), "hello\n").unwrap();

        let ctx = inspect_multi_git_context_local(outer.to_str().unwrap(), &[], false);
        assert!(!ctx.is_git);
        assert!(ctx.has_any_git());
        assert!(ctx.is_multi_repo_view());
        assert_eq!(ctx.sub_repos.len(), 2);
        assert_eq!(ctx.sub_repos[0].folder_name, "alpha-svc");
        assert_eq!(ctx.sub_repos[1].folder_name, "beta-web");
        assert!(ctx.sub_repos[0].is_linked_worktree);
        assert_eq!(ctx.sub_repos[0].branch, "feat/multi");
        assert_eq!(ctx.dirty_total(), 2);
        assert_eq!(ctx.effective_repos().len(), 2);
    }

    #[cfg(unix)]
    #[test]
    fn test_daemon_ping_and_events_subscribe_reconnect_resync() {
        use std::os::unix::net::UnixListener;
        use std::sync::mpsc;

        // Use a short socket path under /tmp to stay well within macOS SUN_LEN (104 bytes).
        let tmp = tempfile::Builder::new()
            .prefix("hgp-")
            .tempdir_in("/tmp")
            .unwrap();
        let sock_path = tmp.path().join("hive.sock");
        let listener = UnixListener::bind(&sock_path).unwrap();
        let stop_srv = Arc::new(AtomicBool::new(false));
        let stop_srv_bg = stop_srv.clone();
        let sub_conns = Arc::new(AtomicU64::new(0));
        let sub_conns_bg = sub_conns.clone();

        let srv_handle = std::thread::spawn(move || {
            let _ = listener.set_nonblocking(true);
            while !stop_srv_bg.load(Ordering::Relaxed) {
                match listener.accept() {
                    Ok((mut conn, _)) => {
                        let _ = conn.set_nonblocking(false);
                        let _ = conn.set_read_timeout(Some(Duration::from_secs(2)));
                        let mut reader = BufReader::new(conn.try_clone().unwrap());
                        let mut line = String::new();
                        if reader.read_line(&mut line).unwrap_or(0) == 0 {
                            continue;
                        }
                        let req: Value = serde_json::from_str(&line).unwrap();
                        let id = req["id"].as_str().unwrap_or("").to_string();
                        let method = req["method"].as_str().unwrap_or("");
                        match method {
                            "daemon.ping" => {
                                let resp = json!({
                                    "id": id,
                                    "ok": true,
                                    "result": { "pid": 12345 }
                                });
                                let _ = writeln!(conn, "{resp}");
                                let _ = conn.flush();
                            }
                            "events.subscribe" => {
                                let seq_conn = sub_conns_bg.fetch_add(1, Ordering::SeqCst) + 1;
                                let sid = req["params"]["session_id"].as_str().unwrap_or("");
                                let ack = json!({ "id": id, "ok": true });
                                let _ = writeln!(conn, "{ack}");
                                let ev = json!({
                                    "session_id": sid,
                                    "kind": "post",
                                    "summary": format!("msg-from-conn-{seq_conn}")
                                });
                                let _ = writeln!(conn, "{ev}");
                                let _ = conn.flush();
                                // Drop first connection cleanly to force automatic 400ms reconnect + resync!
                                if seq_conn == 1 {
                                    drop(conn);
                                } else {
                                    std::thread::sleep(Duration::from_millis(300));
                                }
                            }
                            other => {
                                let err = json!({
                                    "id": id,
                                    "ok": false,
                                    "error": { "code": "UNKNOWN_METHOD", "message": other }
                                });
                                let _ = writeln!(conn, "{err}");
                            }
                        }
                    }
                    Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        std::thread::sleep(Duration::from_millis(10));
                    }
                    Err(_) => break,
                }
            }
        });

        let client = DaemonClient::new(tmp.path().to_path_buf());
        // 1. Verify daemon.ping returns true.
        assert!(client.ping(), "daemon.ping should succeed");

        // 2. Verify events.subscribe receives initial event, reconnects after EOF, emits resync, and receives post-reconnect event.
        let (tx, rx) = mpsc::channel::<StreamEvent>();
        let stop_sub = Arc::new(AtomicBool::new(false));
        client.spawn_subscribe_loop("hs_test_sub".into(), stop_sub.clone(), move |ev| {
            let _ = tx.send(ev);
        });

        let mut received = Vec::new();
        let deadline = std::time::Instant::now() + Duration::from_secs(4);
        while std::time::Instant::now() < deadline {
            if let Ok(ev) = rx.recv_timeout(Duration::from_millis(200)) {
                received.push(ev);
                let has_first = received.iter().any(|e| e.summary == "msg-from-conn-1");
                let has_resync = received.iter().any(|e| e.kind == "resync");
                let has_second = received.iter().any(|e| e.summary == "msg-from-conn-2");
                if has_first && has_resync && has_second {
                    break;
                }
            }
        }

        stop_sub.store(true, Ordering::Release);
        stop_srv.store(true, Ordering::Release);
        let _ = srv_handle.join();

        assert!(
            received.iter().any(|e| e.summary == "msg-from-conn-1"),
            "missing first subscribed event: {received:?}"
        );
        assert!(
            received.iter().any(|e| e.kind == "resync"),
            "missing reconnect resync event: {received:?}"
        );
        assert!(
            received.iter().any(|e| e.summary == "msg-from-conn-2"),
            "missing post-reconnect event: {received:?}"
        );
    }

    #[cfg(unix)]
    #[test]
    fn test_answer_decision_post_board_review_and_silent_rpc_contracts() {
        use std::os::unix::net::UnixListener;
        use std::sync::Mutex;

        let tmp = tempfile::Builder::new()
            .prefix("hgp-rpc-")
            .tempdir_in("/tmp")
            .unwrap();
        let sock_path = tmp.path().join("hive.sock");
        let listener = UnixListener::bind(&sock_path).unwrap();
        let stop_srv = Arc::new(AtomicBool::new(false));
        let stop_srv_bg = stop_srv.clone();
        let captured = Arc::new(Mutex::new(Vec::<Value>::new()));
        let captured_bg = captured.clone();

        let srv_handle = std::thread::spawn(move || {
            let _ = listener.set_nonblocking(true);
            while !stop_srv_bg.load(Ordering::Relaxed) {
                match listener.accept() {
                    Ok((mut conn, _)) => {
                        let _ = conn.set_nonblocking(false);
                        let _ = conn.set_read_timeout(Some(Duration::from_secs(2)));
                        let mut reader = BufReader::new(conn.try_clone().unwrap());
                        let mut line = String::new();
                        if reader.read_line(&mut line).unwrap_or(0) == 0 {
                            continue;
                        }
                        let req: Value = serde_json::from_str(&line).unwrap();
                        let id = req["id"].as_str().unwrap_or("").to_string();
                        captured_bg.lock().unwrap().push(req);
                        let resp = json!({
                            "id": id,
                            "ok": true,
                            "result": { "ok": true }
                        });
                        let _ = writeln!(conn, "{resp}");
                        let _ = conn.flush();
                    }
                    Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        std::thread::sleep(Duration::from_millis(10));
                    }
                    Err(_) => break,
                }
            }
        });

        let client = DaemonClient::new(tmp.path().to_path_buf());
        client
            .answer_decision("hs_1", 12, "opt_a", "同意按方案 A 推进")
            .unwrap();
        client
            .post_board_review(
                "hs_1",
                "@py-worker",
                "Diff 审查批注",
                "- **`api.py:18`** (新行): 增加空值检查",
                "@py-worker",
                "api-py",
            )
            .unwrap();
        client
            .post_board(
                "hs_1",
                "PROGRESS",
                vec![],
                "编译中",
                "已完成 50%",
                "",
            )
            .unwrap();
        client
            .post_board_ext(
                "hs_1",
                "HUMAN_STEER",
                vec!["coord".into()],
                "静默状态",
                "同步日志",
                "",
                true,
            )
            .unwrap();

        stop_srv.store(true, Ordering::Release);
        let _ = srv_handle.join();

        let reqs = captured.lock().unwrap();
        assert_eq!(reqs.len(), 4);

        // 1. board.answer contract
        assert_eq!(reqs[0]["method"], "board.answer");
        assert_eq!(reqs[0]["params"]["session_id"], "hs_1");
        assert_eq!(reqs[0]["params"]["post_seq"], 12);
        assert_eq!(reqs[0]["params"]["choice"], "opt_a");
        assert_eq!(reqs[0]["params"]["comment"], "同意按方案 A 推进");
        assert_eq!(reqs[0]["params"]["actor"], "human");

        // 2. post_board_review contract (with multi-repo lock_repo)
        assert_eq!(reqs[1]["method"], "board.post");
        assert_eq!(reqs[1]["params"]["session_id"], "hs_1");
        assert_eq!(reqs[1]["params"]["author"], "human");
        assert_eq!(reqs[1]["params"]["type"], "REVIEW");
        assert_eq!(reqs[1]["params"]["verdict"], "CHANGES_REQUESTED");
        assert_eq!(reqs[1]["params"]["mentions"], json!(["py-worker"]));
        assert_eq!(reqs[1]["params"]["lock_to"], "py-worker");
        assert_eq!(reqs[1]["params"]["lock_repo"], "api-py");

        // 3. post_board PROGRESS defaults silent=true
        assert_eq!(reqs[2]["method"], "board.post");
        assert_eq!(reqs[2]["params"]["type"], "PROGRESS");
        assert_eq!(reqs[2]["params"]["silent"], true);

        // 4. post_board_ext explicit silent=true (valid backend type)
        assert_eq!(reqs[3]["method"], "board.post");
        assert_eq!(reqs[3]["params"]["type"], "HUMAN_STEER");
        assert_eq!(reqs[3]["params"]["mentions"], json!(["coord"]));
        assert_eq!(reqs[3]["params"]["silent"], true);
    }
}
