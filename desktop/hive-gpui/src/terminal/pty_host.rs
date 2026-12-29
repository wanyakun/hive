use anyhow::{Context as _, Result, anyhow};
use parking_lot::Mutex;
use portable_pty::{CommandBuilder, MasterPty, PtySize, native_pty_system};
use serde::{Deserialize, Serialize};
use std::collections::{HashMap, VecDeque};
use std::io::{BufRead, BufReader, Read, Write};
use std::os::unix::net::{UnixListener, UnixStream};
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicU16, AtomicU32, AtomicU64, Ordering};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use crate::agent_catalog::collect_all_cli_search_dirs;

const REPLAY_RING_CAPACITY: usize = 512 * 1024;
const FRAME_STDIN: u8 = 0x01;
const FRAME_RESIZE: u8 = 0x02;
const FRAME_KILL: u8 = 0x03;
const FRAME_STDOUT: u8 = 0x11;
const FRAME_EXITED: u8 = 0x12;

const DEC_MODE_BRACKETED_PASTE: u32 = 1 << 0; // ?2004h/l
const DEC_MODE_ALT_SCREEN: u32 = 1 << 1; // ?1049h/l, ?1047h/l, ?47h/l
const DEC_MODE_MOUSE_1000: u32 = 1 << 2; // ?1000h/l
const DEC_MODE_MOUSE_1002: u32 = 1 << 3; // ?1002h/l
const DEC_MODE_MOUSE_1003: u32 = 1 << 4; // ?1003h/l
const DEC_MODE_SGR_MOUSE: u32 = 1 << 5; // ?1006h/l

fn scan_dec_private_modes(chunk: &[u8], modes: &AtomicU32) {
    let mut i = 0;
    let len = chunk.len();
    while i + 4 < len {
        if chunk[i] == 0x1b && chunk[i + 1] == b'[' && chunk[i + 2] == b'?' {
            let mut j = i + 3;
            while j < len && (chunk[j].is_ascii_digit() || chunk[j] == b';') {
                j += 1;
            }
            if j < len && j > i + 3 && (chunk[j] == b'h' || chunk[j] == b'l') {
                let enable = chunk[j] == b'h';
                let mut set_mask = 0u32;
                let mut clear_mask = 0u32;
                for part in chunk[i + 3..j].split(|&b| b == b';') {
                    let bit = match part {
                        b"2004" => DEC_MODE_BRACKETED_PASTE,
                        b"1049" | b"1047" | b"47" => DEC_MODE_ALT_SCREEN,
                        b"1000" => DEC_MODE_MOUSE_1000,
                        b"1002" => DEC_MODE_MOUSE_1002,
                        b"1003" => DEC_MODE_MOUSE_1003,
                        b"1006" => DEC_MODE_SGR_MOUSE,
                        _ => 0,
                    };
                    if bit != 0 {
                        if enable {
                            set_mask |= bit;
                        } else {
                            clear_mask |= bit;
                        }
                    }
                }
                if set_mask != 0 {
                    modes.fetch_or(set_mask, Ordering::AcqRel);
                }
                if clear_mask != 0 {
                    modes.fetch_and(!clear_mask, Ordering::AcqRel);
                }
                i = j + 1;
                continue;
            }
        }
        i += 1;
    }
}

fn build_dec_mode_preamble(bits: u32) -> Vec<u8> {
    let mut out = Vec::new();
    if bits & DEC_MODE_ALT_SCREEN != 0 {
        out.extend_from_slice(b"\x1b[?1049h");
    }
    if bits & DEC_MODE_MOUSE_1000 != 0 {
        out.extend_from_slice(b"\x1b[?1000h");
    }
    if bits & DEC_MODE_MOUSE_1002 != 0 {
        out.extend_from_slice(b"\x1b[?1002h");
    }
    if bits & DEC_MODE_MOUSE_1003 != 0 {
        out.extend_from_slice(b"\x1b[?1003h");
    }
    if bits & DEC_MODE_SGR_MOUSE != 0 {
        out.extend_from_slice(b"\x1b[?1006h");
    }
    if bits & DEC_MODE_BRACKETED_PASTE != 0 {
        out.extend_from_slice(b"\x1b[?2004h");
    }
    out
}

static NEXT_PTY_SEQ: AtomicU64 = AtomicU64::new(1);

pub fn socket_path(hive_home: &Path) -> PathBuf {
    hive_home.join("pty-host.sock")
}

pub fn pid_path(hive_home: &Path) -> PathBuf {
    hive_home.join("pty-host.pid")
}

fn host_binary_path(hive_home: &Path) -> PathBuf {
    hive_home.join("bin").join("hive-pty-host")
}

#[derive(Debug, Serialize, Deserialize)]
#[serde(tag = "op", rename_all = "snake_case")]
enum HostRequest {
    Ping,
    Spawn {
        title: String,
        work_dir: String,
        argv: Vec<String>,
        env: Vec<(String, String)>,
        cols: u16,
        rows: u16,
    },
    Attach {
        pty_id: String,
        cols: u16,
        rows: u16,
    },
    Kill {
        pty_id: String,
    },
    KillAll,
}

#[derive(Debug, Serialize, Deserialize)]
struct HostResponse {
    ok: bool,
    #[serde(default)]
    error: String,
    #[serde(default)]
    pty_id: String,
    #[serde(default)]
    child_pid: u32,
    #[serde(default)]
    alive: bool,
    #[serde(default)]
    replay_len: usize,
    #[serde(default)]
    count: usize,
}

pub struct HostedPtyConnection {
    pub pty_id: String,
    pub child_pid: u32,
    pub alive: bool,
    pub replay_bytes: Vec<u8>,
    pub reader_stream: UnixStream,
    pub writer_stream: UnixStream,
}

struct HostedPty {
    pty_id: String,
    child_pid: u32,
    master: Mutex<Option<Box<dyn MasterPty + Send>>>,
    writer: Mutex<Option<Box<dyn Write + Send>>>,
    child: Mutex<Option<Box<dyn portable_pty::Child + Send + Sync>>>,
    ring_buf: Mutex<VecDeque<u8>>,
    subscribers: Mutex<Vec<(u64, UnixStream)>>,
    alive: AtomicBool,
    dec_modes: AtomicU32,
    cols: AtomicU16,
    rows: AtomicU16,
}

impl HostedPty {
    fn kill_and_close(&self) {
        self.alive.store(false, Ordering::Release);
        let _ = self.writer.lock().take();
        let _ = self.master.lock().take();
        if let Some(mut child) = self.child.lock().take() {
            let _ = child.kill();
        }
        let subs = std::mem::take(&mut *self.subscribers.lock());
        for (_, mut s) in subs {
            let _ = write_frame(&mut s, FRAME_EXITED, &[]);
            let _ = s.shutdown(std::net::Shutdown::Both);
        }
    }

    fn resize(&self, cols: u16, rows: u16) {
        let cols = cols.clamp(20, 400);
        let rows = rows.clamp(6, 200);
        if self.cols.swap(cols, Ordering::AcqRel) == cols
            && self.rows.swap(rows, Ordering::AcqRel) == rows
        {
            return;
        }
        if let Some(master) = self.master.lock().as_ref() {
            let _ = master.resize(PtySize {
                rows,
                cols,
                pixel_width: 0,
                pixel_height: 0,
            });
        }
    }

    fn write_stdin(&self, bytes: &[u8]) {
        if bytes.is_empty() || !self.alive.load(Ordering::Acquire) {
            return;
        }
        if let Some(writer) = self.writer.lock().as_mut() {
            let _ = writer.write_all(bytes);
            let _ = writer.flush();
        }
    }

    fn remove_subscriber(&self, sub_id: u64) {
        self.subscribers.lock().retain(|(id, _)| *id != sub_id);
    }
}

struct HostState {
    entries: Mutex<HashMap<String, Arc<HostedPty>>>,
    next_sub_id: AtomicU64,
    shutdown: AtomicBool,
}

impl HostState {
    fn new() -> Self {
        Self {
            entries: Mutex::new(HashMap::new()),
            next_sub_id: AtomicU64::new(1),
            shutdown: AtomicBool::new(false),
        }
    }
}

fn write_frame<W: Write>(w: &mut W, tag: u8, payload: &[u8]) -> std::io::Result<()> {
    let mut header = [0u8; 5];
    header[0] = tag;
    header[1..5].copy_from_slice(&(payload.len() as u32).to_le_bytes());
    w.write_all(&header)?;
    if !payload.is_empty() {
        w.write_all(payload)?;
    }
    w.flush()
}

pub fn read_frame<R: Read>(r: &mut R) -> std::io::Result<Option<(u8, Vec<u8>)>> {
    let mut header = [0u8; 5];
    match r.read_exact(&mut header) {
        Ok(()) => {}
        Err(e) if e.kind() == std::io::ErrorKind::UnexpectedEof => return Ok(None),
        Err(e) => return Err(e),
    }
    let tag = header[0];
    let len = u32::from_le_bytes([header[1], header[2], header[3], header[4]]) as usize;
    if len > 16 * 1024 * 1024 {
        return Err(std::io::Error::new(
            std::io::ErrorKind::InvalidData,
            "frame too large",
        ));
    }
    let mut payload = vec![0u8; len];
    if len > 0 {
        r.read_exact(&mut payload)?;
    }
    Ok(Some((tag, payload)))
}

pub fn send_stdin_frame(w: &mut UnixStream, data: &[u8]) -> std::io::Result<()> {
    write_frame(w, FRAME_STDIN, data)
}

pub fn send_resize_frame(w: &mut UnixStream, cols: u16, rows: u16) -> std::io::Result<()> {
    let mut payload = [0u8; 4];
    payload[0..2].copy_from_slice(&cols.to_le_bytes());
    payload[2..4].copy_from_slice(&rows.to_le_bytes());
    write_frame(w, FRAME_RESIZE, &payload)
}

pub fn send_kill_frame(w: &mut UnixStream) -> std::io::Result<()> {
    write_frame(w, FRAME_KILL, &[])
}

pub fn is_stdout_frame(tag: u8) -> bool {
    tag == FRAME_STDOUT
}

pub fn is_exited_frame(tag: u8) -> bool {
    tag == FRAME_EXITED
}

fn send_json_line(stream: &mut UnixStream, resp: &HostResponse) -> std::io::Result<()> {
    let mut s = serde_json::to_string(resp).unwrap_or_else(|_| "{\"ok\":false}".to_string());
    s.push('\n');
    stream.write_all(s.as_bytes())?;
    stream.flush()
}

fn spawn_hosted_entry(
    state: &Arc<HostState>,
    work_dir: &str,
    argv: &[String],
    extra_env: &[(String, String)],
    cols: u16,
    rows: u16,
) -> Result<Arc<HostedPty>> {
    if argv.is_empty() {
        return Err(anyhow!("empty argv"));
    }
    let cols = cols.clamp(20, 400);
    let rows = rows.clamp(6, 200);

    let pty_system = native_pty_system();
    let pair = pty_system
        .openpty(PtySize {
            rows,
            cols,
            pixel_width: 0,
            pixel_height: 0,
        })
        .context("openpty failed")?;

    let mut cmd = CommandBuilder::new(&argv[0]);
    for arg in &argv[1..] {
        cmd.arg(arg);
    }
    if !work_dir.trim().is_empty() && Path::new(work_dir).is_dir() {
        cmd.cwd(work_dir);
    }
    cmd.env("TERM", "xterm-256color");
    cmd.env("COLORTERM", "truecolor");
    cmd.env("LANG", "en_US.UTF-8");
    cmd.env("LC_CTYPE", "UTF-8");

    let mut path_parts: Vec<String> = collect_all_cli_search_dirs()
        .into_iter()
        .map(|p| p.to_string_lossy().to_string())
        .collect();
    if let Ok(existing_path) = std::env::var("PATH") {
        for part in existing_path.split(':') {
            if !part.is_empty() && !path_parts.iter().any(|p| p == part) {
                path_parts.push(part.to_string());
            }
        }
    }
    cmd.env("PATH", path_parts.join(":"));

    for (k, v) in extra_env {
        if !k.trim().is_empty() {
            cmd.env(k, v);
        }
    }

    let child = pair
        .slave
        .spawn_command(cmd)
        .with_context(|| format!("spawn hosted PTY failed: {}", argv[0]))?;
    let child_pid = child.process_id().unwrap_or(0);
    drop(pair.slave);

    let reader = pair.master.try_clone_reader().context("clone PTY reader")?;
    let writer = pair.master.take_writer().context("take PTY writer")?;

    let ms = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis())
        .unwrap_or(0);
    let seq = NEXT_PTY_SEQ.fetch_add(1, Ordering::Relaxed);
    let pty_id = format!("pty_{ms}_{seq}");

    let entry = Arc::new(HostedPty {
        pty_id: pty_id.clone(),
        child_pid,
        master: Mutex::new(Some(pair.master)),
        writer: Mutex::new(Some(writer)),
        child: Mutex::new(Some(child)),
        ring_buf: Mutex::new(VecDeque::with_capacity(64 * 1024)),
        subscribers: Mutex::new(Vec::new()),
        alive: AtomicBool::new(true),
        dec_modes: AtomicU32::new(0),
        cols: AtomicU16::new(cols),
        rows: AtomicU16::new(rows),
    });

    state.entries.lock().insert(pty_id.clone(), entry.clone());

    let entry_bg = entry.clone();
    std::thread::spawn(move || {
        let mut reader = reader;
        let mut buf = [0u8; 8192];
        loop {
            match reader.read(&mut buf) {
                Ok(0) => break,
                Ok(n) => {
                    let chunk = &buf[..n];
                    scan_dec_private_modes(chunk, &entry_bg.dec_modes);
                    {
                        let mut ring = entry_bg.ring_buf.lock();
                        if chunk.len() >= REPLAY_RING_CAPACITY {
                            ring.clear();
                            ring.extend(&chunk[chunk.len() - REPLAY_RING_CAPACITY..]);
                        } else {
                            let overflow =
                                (ring.len() + chunk.len()).saturating_sub(REPLAY_RING_CAPACITY);
                            if overflow > 0 {
                                ring.drain(..overflow);
                            }
                            ring.extend(chunk.iter().copied());
                        }
                    }
                    let mut subs = entry_bg.subscribers.lock();
                    subs.retain_mut(|(_, stream)| write_frame(stream, FRAME_STDOUT, chunk).is_ok());
                }
                Err(_) => break,
            }
        }
        entry_bg.alive.store(false, Ordering::Release);
        let mut subs = entry_bg.subscribers.lock();
        subs.retain_mut(|(_, stream)| write_frame(stream, FRAME_EXITED, &[]).is_ok());
    });

    Ok(entry)
}

fn pump_client_control_frames(
    state: &Arc<HostState>,
    entry: &Arc<HostedPty>,
    sub_id: u64,
    reader: &mut BufReader<UnixStream>,
) {
    loop {
        match read_frame(reader) {
            Ok(Some((FRAME_STDIN, payload))) => {
                entry.write_stdin(&payload);
            }
            Ok(Some((FRAME_RESIZE, payload))) => {
                if payload.len() >= 4 {
                    let cols = u16::from_le_bytes([payload[0], payload[1]]);
                    let rows = u16::from_le_bytes([payload[2], payload[3]]);
                    entry.resize(cols, rows);
                }
            }
            Ok(Some((FRAME_KILL, _))) => {
                state.entries.lock().remove(&entry.pty_id);
                entry.kill_and_close();
                return;
            }
            Ok(Some(_)) => {}
            Ok(None) | Err(_) => {
                // Client disconnected (GUI exited or hot-restarting): detach only, keep PTY alive!
                entry.remove_subscriber(sub_id);
                return;
            }
        }
    }
}

fn handle_client_connection(state: Arc<HostState>, stream: UnixStream) {
    let Ok(mut write_stream) = stream.try_clone() else {
        return;
    };
    let mut reader = BufReader::new(stream);
    let mut line = String::new();
    if reader.read_line(&mut line).is_err() || line.trim().is_empty() {
        return;
    }

    let req: HostRequest = match serde_json::from_str(line.trim()) {
        Ok(r) => r,
        Err(e) => {
            let _ = send_json_line(
                &mut write_stream,
                &HostResponse {
                    ok: false,
                    error: format!("invalid request: {e}"),
                    pty_id: String::new(),
                    child_pid: 0,
                    alive: false,
                    replay_len: 0,
                    count: 0,
                },
            );
            return;
        }
    };

    match req {
        HostRequest::Ping => {
            let count = state.entries.lock().len();
            let _ = send_json_line(
                &mut write_stream,
                &HostResponse {
                    ok: true,
                    error: String::new(),
                    pty_id: String::new(),
                    child_pid: 0,
                    alive: true,
                    replay_len: 0,
                    count,
                },
            );
        }
        HostRequest::Kill { pty_id } => {
            if let Some(entry) = state.entries.lock().remove(&pty_id) {
                entry.kill_and_close();
            }
            let _ = send_json_line(
                &mut write_stream,
                &HostResponse {
                    ok: true,
                    error: String::new(),
                    pty_id,
                    child_pid: 0,
                    alive: false,
                    replay_len: 0,
                    count: 0,
                },
            );
        }
        HostRequest::KillAll => {
            let all: Vec<Arc<HostedPty>> = state.entries.lock().drain().map(|(_, v)| v).collect();
            for entry in all {
                entry.kill_and_close();
            }
            state.shutdown.store(true, Ordering::Release);
            let _ = send_json_line(
                &mut write_stream,
                &HostResponse {
                    ok: true,
                    error: String::new(),
                    pty_id: String::new(),
                    child_pid: 0,
                    alive: false,
                    replay_len: 0,
                    count: 0,
                },
            );
        }
        HostRequest::Spawn {
            title: _,
            work_dir,
            argv,
            env,
            cols,
            rows,
        } => match spawn_hosted_entry(&state, &work_dir, &argv, &env, cols, rows) {
            Ok(entry) => {
                let sub_id = state.next_sub_id.fetch_add(1, Ordering::Relaxed);
                let Ok(sub_stream) = write_stream.try_clone() else {
                    return;
                };
                // Snapshot any initial bytes produced before subscriber registration under locks.
                let replay: Vec<u8> = {
                    let ring = entry.ring_buf.lock();
                    let mut subs = entry.subscribers.lock();
                    let snap: Vec<u8> = ring.iter().copied().collect();
                    subs.push((sub_id, sub_stream));
                    snap
                };
                let resp = HostResponse {
                    ok: true,
                    error: String::new(),
                    pty_id: entry.pty_id.clone(),
                    child_pid: entry.child_pid,
                    alive: entry.alive.load(Ordering::Acquire),
                    replay_len: replay.len(),
                    count: 0,
                };
                if send_json_line(&mut write_stream, &resp).is_err() {
                    entry.remove_subscriber(sub_id);
                    return;
                }
                if !replay.is_empty() && write_stream.write_all(&replay).is_err() {
                    entry.remove_subscriber(sub_id);
                    return;
                }
                let _ = write_stream.flush();
                pump_client_control_frames(&state, &entry, sub_id, &mut reader);
            }
            Err(e) => {
                let _ = send_json_line(
                    &mut write_stream,
                    &HostResponse {
                        ok: false,
                        error: format!("{e:#}"),
                        pty_id: String::new(),
                        child_pid: 0,
                        alive: false,
                        replay_len: 0,
                        count: 0,
                    },
                );
            }
        },
        HostRequest::Attach { pty_id, cols, rows } => {
            let entry_opt = state.entries.lock().get(&pty_id).cloned();
            let Some(entry) = entry_opt else {
                let _ = send_json_line(
                    &mut write_stream,
                    &HostResponse {
                        ok: false,
                        error: "not_found".to_string(),
                        pty_id,
                        child_pid: 0,
                        alive: false,
                        replay_len: 0,
                        count: 0,
                    },
                );
                return;
            };
            let sub_id = state.next_sub_id.fetch_add(1, Ordering::Relaxed);
            let Ok(sub_stream) = write_stream.try_clone() else {
                return;
            };
            let alive = entry.alive.load(Ordering::Acquire);
            let replay: Vec<u8> = {
                let ring = entry.ring_buf.lock();
                let mut subs = entry.subscribers.lock();
                let preamble = build_dec_mode_preamble(entry.dec_modes.load(Ordering::Acquire));
                let mut snap = Vec::with_capacity(preamble.len() + ring.len());
                snap.extend_from_slice(&preamble);
                snap.extend(ring.iter().copied());
                if alive {
                    subs.push((sub_id, sub_stream));
                }
                snap
            };
            let resp = HostResponse {
                ok: true,
                error: String::new(),
                pty_id: entry.pty_id.clone(),
                child_pid: entry.child_pid,
                alive,
                replay_len: replay.len(),
                count: 0,
            };
            if send_json_line(&mut write_stream, &resp).is_err() {
                entry.remove_subscriber(sub_id);
                return;
            }
            if !replay.is_empty() && write_stream.write_all(&replay).is_err() {
                entry.remove_subscriber(sub_id);
                return;
            }
            let _ = write_stream.flush();
            if alive {
                entry.resize(cols, rows);
                pump_client_control_frames(&state, &entry, sub_id, &mut reader);
            } else {
                // Reaped dead entry once replayed.
                state.entries.lock().remove(&entry.pty_id);
            }
        }
    }
}

/// Runs the standalone out-of-process `hive-pty-host` Unix socket daemon.
/// Lives in its own process group (`~/.hive/bin/hive-pty-host --pty-host`), surviving GUI exits
/// and hot-updates so all interactive Agent CLI & Shell PTY sessions continue uninterrupted.
pub fn run_pty_host_server(hive_home: &Path) -> Result<()> {
    let _ = std::fs::create_dir_all(hive_home);
    let sock = socket_path(hive_home);
    if ping_pty_host(hive_home).is_ok() {
        return Ok(());
    }
    let _ = std::fs::remove_file(&sock);

    let listener = UnixListener::bind(&sock)
        .with_context(|| format!("bind pty-host socket failed: {}", sock.display()))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = std::fs::set_permissions(&sock, std::fs::Permissions::from_mode(0o600));
    }
    let _ = std::fs::write(pid_path(hive_home), format!("{}\n", std::process::id()));
    let _ = listener.set_nonblocking(true);

    let state = Arc::new(HostState::new());
    while !state.shutdown.load(Ordering::Acquire) {
        match listener.accept() {
            Ok((stream, _)) => {
                let _ = stream.set_nonblocking(false);
                let st = state.clone();
                std::thread::spawn(move || handle_client_connection(st, stream));
            }
            Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                std::thread::sleep(Duration::from_millis(25));
            }
            Err(_) => {
                std::thread::sleep(Duration::from_millis(50));
            }
        }
    }

    let _ = std::fs::remove_file(&sock);
    let _ = std::fs::remove_file(pid_path(hive_home));
    Ok(())
}

pub fn ping_pty_host(hive_home: &Path) -> Result<usize> {
    let sock = socket_path(hive_home);
    let mut stream = UnixStream::connect(&sock)?;
    let _ = stream.set_read_timeout(Some(Duration::from_millis(400)));
    let _ = stream.set_write_timeout(Some(Duration::from_millis(400)));
    let mut req = serde_json::to_string(&HostRequest::Ping)?;
    req.push('\n');
    stream.write_all(req.as_bytes())?;
    stream.flush()?;
    let mut reader = BufReader::new(stream);
    let mut line = String::new();
    reader.read_line(&mut line)?;
    let resp: HostResponse = serde_json::from_str(line.trim())?;
    if resp.ok {
        Ok(resp.count)
    } else {
        Err(anyhow!("pty-host ping failed: {}", resp.error))
    }
}

/// Ensures `hive-pty-host` is running from an isolated binary copy under `~/.hive/bin/hive-pty-host`
/// (outside `Hive.app` so replacing `Hive.app` during hot updates never touches the running host image).
pub fn ensure_pty_host_running(hive_home: &Path) -> Result<PathBuf> {
    if ping_pty_host(hive_home).is_ok() {
        return Ok(socket_path(hive_home));
    }
    let _ = std::fs::create_dir_all(hive_home);
    let exe = std::env::current_exe().context("resolve current_exe")?;
    let host_bin = host_binary_path(hive_home);
    if let Some(parent) = host_bin.parent() {
        let _ = std::fs::create_dir_all(parent);
    }

    // Install a fresh inode copy outside the .app bundle (prevents macOS arm64 vnode cs_blob conflicts
    // and keeps the host binary independent when Hive.app is replaced during updates).
    let need_copy = match (std::fs::metadata(&exe), std::fs::metadata(&host_bin)) {
        (Ok(src), Ok(dst)) => {
            src.len() != dst.len()
                || src.modified().ok() != dst.modified().ok()
        }
        _ => true,
    };
    let launch_bin = if need_copy {
        let _ = std::fs::remove_file(&host_bin);
        if std::fs::copy(&exe, &host_bin).is_ok() {
            #[cfg(unix)]
            {
                use std::os::unix::fs::PermissionsExt;
                let _ = std::fs::set_permissions(&host_bin, std::fs::Permissions::from_mode(0o755));
            }
            #[cfg(target_os = "macos")]
            {
                let _ = Command::new("/usr/bin/codesign")
                    .args(["--force", "--sign", "-"])
                    .arg(&host_bin)
                    .stdin(Stdio::null())
                    .stdout(Stdio::null())
                    .stderr(Stdio::null())
                    .status();
            }
            host_bin
        } else {
            exe
        }
    } else {
        host_bin
    };

    let mut cmd = Command::new(&launch_bin);
    cmd.arg("--pty-host")
        .arg("--hive-home")
        .arg(hive_home)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .process_group(0);

    let _child = cmd
        .spawn()
        .with_context(|| format!("failed to spawn hive-pty-host: {}", launch_bin.display()))?;

    for _ in 0..40 {
        if ping_pty_host(hive_home).is_ok() {
            return Ok(socket_path(hive_home));
        }
        std::thread::sleep(Duration::from_millis(35));
    }
    Err(anyhow!("timed out waiting for hive-pty-host socket"))
}

fn handshake_stream(sock: &Path, req: &HostRequest) -> Result<HostedPtyConnection> {
    let mut stream = UnixStream::connect(sock)
        .with_context(|| format!("connect pty-host failed: {}", sock.display()))?;
    let _ = stream.set_read_timeout(Some(Duration::from_secs(4)));
    let _ = stream.set_write_timeout(Some(Duration::from_secs(4)));

    let mut req_line = serde_json::to_string(req)?;
    req_line.push('\n');
    stream.write_all(req_line.as_bytes())?;
    stream.flush()?;

    let mut reader = BufReader::new(stream);
    let mut line = String::new();
    reader.read_line(&mut line)?;
    let resp: HostResponse = serde_json::from_str(line.trim())
        .with_context(|| format!("invalid pty-host response: {}", line.trim()))?;
    if !resp.ok {
        return Err(anyhow!("pty-host rejected request: {}", resp.error));
    }

    let mut replay_bytes = vec![0u8; resp.replay_len];
    if resp.replay_len > 0 {
        reader.read_exact(&mut replay_bytes)?;
    }

    let raw_stream = reader.into_inner();
    let _ = raw_stream.set_read_timeout(None);
    let _ = raw_stream.set_write_timeout(None);
    let writer_stream = raw_stream.try_clone()?;

    Ok(HostedPtyConnection {
        pty_id: resp.pty_id,
        child_pid: resp.child_pid,
        alive: resp.alive,
        replay_bytes,
        reader_stream: raw_stream,
        writer_stream,
    })
}

pub fn spawn_via_host(
    hive_home: &Path,
    title: &str,
    work_dir: &str,
    argv: &[String],
    env: &[(String, String)],
    cols: usize,
    rows: usize,
) -> Result<HostedPtyConnection> {
    let sock = ensure_pty_host_running(hive_home)?;
    let req = HostRequest::Spawn {
        title: title.to_string(),
        work_dir: work_dir.to_string(),
        argv: argv.to_vec(),
        env: env.to_vec(),
        cols: cols.clamp(20, 400) as u16,
        rows: rows.clamp(6, 200) as u16,
    };
    handshake_stream(&sock, &req)
}

pub fn attach_via_host(
    hive_home: &Path,
    pty_id: &str,
    cols: usize,
    rows: usize,
) -> Result<HostedPtyConnection> {
    let sock = socket_path(hive_home);
    if !sock.exists() {
        return Err(anyhow!("pty-host not running"));
    }
    let req = HostRequest::Attach {
        pty_id: pty_id.to_string(),
        cols: cols.clamp(20, 400) as u16,
        rows: rows.clamp(6, 200) as u16,
    };
    handshake_stream(&sock, &req)
}

pub fn kill_hosted_pty(hive_home: &Path, pty_id: &str) {
    let sock = socket_path(hive_home);
    let Ok(mut stream) = UnixStream::connect(&sock) else {
        return;
    };
    let _ = stream.set_read_timeout(Some(Duration::from_millis(500)));
    let _ = stream.set_write_timeout(Some(Duration::from_millis(500)));
    if let Ok(mut s) = serde_json::to_string(&HostRequest::Kill {
        pty_id: pty_id.to_string(),
    }) {
        s.push('\n');
        let _ = stream.write_all(s.as_bytes());
        let _ = stream.flush();
        let mut reader = BufReader::new(stream);
        let mut line = String::new();
        let _ = reader.read_line(&mut line);
    }
}

pub fn kill_all_hosted_ptys(hive_home: &Path) {
    let sock = socket_path(hive_home);
    let Ok(mut stream) = UnixStream::connect(&sock) else {
        return;
    };
    let _ = stream.set_read_timeout(Some(Duration::from_millis(800)));
    let _ = stream.set_write_timeout(Some(Duration::from_millis(800)));
    if let Ok(mut s) = serde_json::to_string(&HostRequest::KillAll) {
        s.push('\n');
        let _ = stream.write_all(s.as_bytes());
        let _ = stream.flush();
        let mut reader = BufReader::new(stream);
        let mut line = String::new();
        let _ = reader.read_line(&mut line);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_dec_private_mode_tracking_and_preamble() {
        let modes = AtomicU32::new(0);
        scan_dec_private_modes(b"hello\x1b[?1049;1000;1006;2004hworld", &modes);
        let bits = modes.load(Ordering::Acquire);
        assert_ne!(bits & DEC_MODE_ALT_SCREEN, 0);
        assert_ne!(bits & DEC_MODE_MOUSE_1000, 0);
        assert_ne!(bits & DEC_MODE_SGR_MOUSE, 0);
        assert_ne!(bits & DEC_MODE_BRACKETED_PASTE, 0);

        let pre = build_dec_mode_preamble(bits);
        assert!(pre.windows(8).any(|w| w == b"\x1b[?2004h"));
        assert!(pre.windows(8).any(|w| w == b"\x1b[?1049h"));
        assert!(pre.windows(8).any(|w| w == b"\x1b[?1006h"));

        scan_dec_private_modes(b"\x1b[?2004l\x1b[?1000l", &modes);
        let after = modes.load(Ordering::Acquire);
        assert_eq!(after & DEC_MODE_BRACKETED_PASTE, 0);
        assert_eq!(after & DEC_MODE_MOUSE_1000, 0);
        assert_ne!(after & DEC_MODE_ALT_SCREEN, 0);
    }
}
