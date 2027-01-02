use anyhow::{Context as _, Result, anyhow};
use serde::Deserialize;
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

const DEFAULT_UPDATE_REPO: &str = "wanyakun/hive";

/// Returns the effective desktop application version compiled into this binary.
/// Release builds receive exact `HIVE_APP_VERSION` (e.g. `0.3.2`), while local dev builds
/// automatically stay strictly newer than the latest git release tag (e.g. `0.3.2-dev`).
pub fn current_app_version() -> &'static str {
    option_env!("HIVE_EFFECTIVE_VERSION").unwrap_or(env!("CARGO_PKG_VERSION"))
}

#[derive(Debug, Clone)]
pub struct AvailableUpdate {
    pub version: String,
    pub tag: String,
    pub release_url: String,
    pub asset_url: Option<String>,
    pub asset_name: Option<String>,
    pub checksums_url: Option<String>,
}

#[derive(Debug, Deserialize)]
struct GithubRelease {
    #[serde(default)]
    tag_name: String,
    #[serde(default)]
    html_url: String,
    #[serde(default)]
    assets: Vec<GithubAsset>,
}

#[derive(Debug, Deserialize)]
struct GithubAsset {
    #[serde(default)]
    name: String,
    #[serde(default)]
    browser_download_url: String,
}

pub fn update_repo() -> String {
    std::env::var("HIVE_UPDATE_REPO")
        .ok()
        .map(|s| s.trim().to_string())
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| DEFAULT_UPDATE_REPO.to_string())
}

pub fn parse_semver_tuple(raw: &str) -> Option<(u64, u64, u64)> {
    let trimmed = raw.trim().trim_start_matches('v').trim_start_matches('V');
    let core = trimmed.split(['-', '+']).next()?;
    let mut parts = core.split('.');
    let major = parts.next()?.parse::<u64>().ok()?;
    let minor = parts.next().unwrap_or("0").parse::<u64>().ok()?;
    let patch = parts.next().unwrap_or("0").parse::<u64>().ok()?;
    Some((major, minor, patch))
}

pub fn is_newer_version(current: &str, latest: &str) -> bool {
    match (parse_semver_tuple(current), parse_semver_tuple(latest)) {
        (Some(cur), Some(lat)) => lat > cur,
        _ => false,
    }
}

fn select_macos_desktop_asset(assets: &[GithubAsset]) -> Option<&GithubAsset> {
    let arch = std::env::consts::ARCH; // "aarch64" or "x86_64"
    let arch_hints: &[&str] = if arch == "aarch64" {
        &["arm64", "aarch64", "universal"]
    } else {
        &["amd64", "x86_64", "universal"]
    };

    // Require explicit desktop/app marker so CLI-only archives (`hive_0.3.0_darwin_arm64.tar.gz`)
    // are never mistaken for the macOS `Hive.app` desktop bundle archive.
    for a in assets {
        let lower = a.name.to_ascii_lowercase();
        let is_desktop_archive = (lower.contains("desktop") || lower.contains("hive-app"))
            && (lower.contains("macos") || lower.contains("darwin"))
            && (lower.ends_with(".tar.gz") || lower.ends_with(".tgz") || lower.ends_with(".zip"))
            && !lower.contains("cli-only");
        if is_desktop_archive && arch_hints.iter().any(|h| lower.contains(h)) {
            return Some(a);
        }
    }
    None
}

/// Checks GitHub Releases (`wanyakun/hive`) for a newer desktop version without blocking UI.
pub fn check_for_updates(current_version: &str) -> Result<Option<AvailableUpdate>> {
    let repo = update_repo();
    let api_url = format!("https://api.github.com/repos/{repo}/releases/latest");
    let out = Command::new("/usr/bin/curl")
        .args([
            "-fsSL",
            "--max-time",
            "8",
            "-H",
            "Accept: application/vnd.github+json",
            "-H",
            "User-Agent: Hive-Desktop-Updater",
            &api_url,
        ])
        .stdin(Stdio::null())
        .output()
        .context("failed to run curl for release check")?;
    if !out.status.success() {
        return Ok(None);
    }

    let rel: GithubRelease = serde_json::from_slice(&out.stdout).context("parse release JSON")?;
    if rel.tag_name.trim().is_empty() || !is_newer_version(current_version, &rel.tag_name) {
        return Ok(None);
    }

    let asset = select_macos_desktop_asset(&rel.assets);
    let checksums = rel
        .assets
        .iter()
        .find(|a| a.name.to_ascii_lowercase().contains("checksums"))
        .map(|a| a.browser_download_url.clone());
    let release_url = if rel.html_url.trim().is_empty() {
        format!("https://github.com/{repo}/releases/tag/{}", rel.tag_name)
    } else {
        rel.html_url
    };

    Ok(Some(AvailableUpdate {
        version: rel.tag_name.trim_start_matches('v').to_string(),
        tag: rel.tag_name,
        release_url,
        asset_url: asset.map(|a| a.browser_download_url.clone()),
        asset_name: asset.map(|a| a.name.clone()),
        checksums_url: checksums,
    }))
}

fn verify_sha256_if_available(archive_path: &Path, archive_name: &str, checksums_url: &str) -> Result<()> {
    let out = Command::new("/usr/bin/curl")
        .args(["-fsSL", "--max-time", "10", checksums_url])
        .stdin(Stdio::null())
        .output()?;
    if !out.status.success() {
        return Ok(());
    }
    let text = String::from_utf8_lossy(&out.stdout);
    let expected = text.lines().find_map(|line| {
        let mut parts = line.split_whitespace();
        let hash = parts.next()?;
        let fname = parts.next()?.trim_start_matches('*');
        if fname == archive_name {
            Some(hash.to_ascii_lowercase())
        } else {
            None
        }
    });
    let Some(expected_sha) = expected else {
        return Ok(());
    };

    let sha_out = Command::new("/usr/bin/shasum")
        .args(["-a", "256"])
        .arg(archive_path)
        .output()
        .context("run shasum")?;
    if !sha_out.status.success() {
        return Err(anyhow!("shasum 计算失败"));
    }
    let actual_sha = String::from_utf8_lossy(&sha_out.stdout)
        .split_whitespace()
        .next()
        .unwrap_or("")
        .to_ascii_lowercase();
    if actual_sha != expected_sha {
        return Err(anyhow!(
            "安装包 SHA-256 校验失败: expected={expected_sha}, actual={actual_sha}"
        ));
    }
    Ok(())
}

fn find_extracted_app_bundle(dir: &Path) -> Option<PathBuf> {
    let direct = dir.join("Hive.app");
    if direct.is_dir() {
        return Some(direct);
    }
    for entry in std::fs::read_dir(dir).ok()?.flatten() {
        let p = entry.path();
        if p.is_dir() && p.extension().is_some_and(|e| e == "app") {
            return Some(p);
        }
        if p.is_dir() {
            let nested = p.join("Hive.app");
            if nested.is_dir() {
                return Some(nested);
            }
        }
    }
    None
}

/// Downloads, checksum-verifies, unpacks, and code-signature verifies the macOS update bundle
/// into `~/.hive/updates/<tag>/Hive.app` without touching the currently running app.
pub fn stage_macos_update(hive_home: &Path, update: &AvailableUpdate) -> Result<PathBuf> {
    let asset_url = update
        .asset_url
        .as_deref()
        .ok_or_else(|| anyhow!("该版本暂未提供 macOS 桌面端安装包，请前往发行说明页手动下载"))?;
    let asset_name = update
        .asset_name
        .as_deref()
        .unwrap_or("Hive-macos-arm64.tar.gz");

    let stage_dir = hive_home.join("updates").join(&update.tag);
    let _ = std::fs::remove_dir_all(&stage_dir);
    std::fs::create_dir_all(&stage_dir)?;
    let archive_path = stage_dir.join(asset_name);

    let dl = Command::new("/usr/bin/curl")
        .args(["-fsSL", "--max-time", "120", "-o"])
        .arg(&archive_path)
        .arg(asset_url)
        .stdin(Stdio::null())
        .status()
        .context("download update archive")?;
    if !dl.success() {
        return Err(anyhow!("下载更新包失败"));
    }

    if let Some(ref csum) = update.checksums_url {
        verify_sha256_if_available(&archive_path, asset_name, csum)?;
    }

    let extract_dir = stage_dir.join("extracted");
    std::fs::create_dir_all(&extract_dir)?;
    let lower = asset_name.to_ascii_lowercase();
    let extract_status = if lower.ends_with(".zip") {
        Command::new("/usr/bin/ditto")
            .args(["-xk"])
            .arg(&archive_path)
            .arg(&extract_dir)
            .status()
            .context("extract zip archive")?
    } else {
        Command::new("/usr/bin/tar")
            .args(["-xzf"])
            .arg(&archive_path)
            .arg("-C")
            .arg(&extract_dir)
            .status()
            .context("extract tar.gz archive")?
    };
    if !extract_status.success() {
        return Err(anyhow!("解压更新包失败"));
    }

    let app_bundle = find_extracted_app_bundle(&extract_dir)
        .ok_or_else(|| anyhow!("更新包内未找到 Hive.app"))?;

    let verify = Command::new("/usr/bin/codesign")
        .args(["--verify", "--deep", "--strict"])
        .arg(&app_bundle)
        .status()
        .context("codesign verify staged app")?;
    if !verify.success() {
        return Err(anyhow!("更新包代码签名校验未通过，已拒绝安装"));
    }

    Ok(app_bundle)
}

/// Detects the `.app` bundle path hosting the currently running `HiveDesktop` executable.
pub fn current_app_bundle_path() -> Option<PathBuf> {
    let exe = std::env::current_exe().ok()?;
    let macos_dir = exe.parent()?;
    if macos_dir.file_name()?.to_str()? != "MacOS" {
        return None;
    }
    let contents_dir = macos_dir.parent()?;
    if contents_dir.file_name()?.to_str()? != "Contents" {
        return None;
    }
    let app_dir = contents_dir.parent()?;
    if app_dir.extension()?.to_str()? == "app" {
        Some(app_dir.to_path_buf())
    } else {
        None
    }
}

/// Spawns a detached helper process that waits for the current GUI PID to exit, atomically
/// replaces `Hive.app` with `staged_app`, and relaunches `Hive.app`.
/// Because `hive-pty-host` and `hived` run in independent sessions, interactive terminals and
/// agent chats survive the swap with zero interruption!
pub fn spawn_atomic_swap_and_relaunch(staged_app: &Path, target_app: &Path) -> Result<()> {
    let pid = std::process::id();
    let script = format!(
        r#"#!/usr/bin/env bash
set -euo pipefail
OLD_PID="{pid}"
STAGED="$1"
TARGET="$2"
for _ in $(seq 1 60); do
  if ! kill -0 "$OLD_PID" 2>/dev/null; then
    break
  fi
  sleep 0.1
done
BACKUP="${{TARGET}}.old.$$"
rm -rf "$BACKUP"
if [ -d "$TARGET" ]; then
  mv "$TARGET" "$BACKUP"
fi
if ditto "$STAGED" "$TARGET"; then
  rm -rf "$BACKUP"
else
  [ -d "$BACKUP" ] && mv "$BACKUP" "$TARGET"
  exit 1
fi
open "$TARGET"
"#
    );

    let script_path = std::env::temp_dir().join(format!("hive-apply-update-{pid}.sh"));
    std::fs::write(&script_path, script)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::set_permissions(&script_path, std::fs::Permissions::from_mode(0o700))?;
    }

    Command::new("/bin/bash")
        .arg(&script_path)
        .arg(staged_app)
        .arg(target_app)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .process_group(0)
        .spawn()
        .context("failed to launch detached update swapper")?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_semver_comparison_handles_tags_and_prereleases() {
        assert!(is_newer_version("0.3.0", "v0.3.1"));
        assert!(is_newer_version("0.3.0", "v0.4.0"));
        assert!(is_newer_version("0.3.0", "1.0.0"));
        assert!(!is_newer_version("0.3.0", "v0.3.0"));
        assert!(!is_newer_version("0.3.1", "v0.3.0"));
        assert!(!is_newer_version("0.3.2-dev", "v0.3.1"));
        assert!(!is_newer_version("0.3.2-dev", "v0.3.2"));
        assert!(is_newer_version("0.3.2-dev", "v0.3.3"));
        assert!(!is_newer_version("0.3.0", "invalid"));
    }

    #[test]
    fn test_select_macos_desktop_asset_matches_host_arch() {
        let assets = vec![
            GithubAsset {
                name: "hive_0.4.0_darwin_arm64.tar.gz".into(),
                browser_download_url: "https://example.com/cli-arm64.tar.gz".into(),
            },
            GithubAsset {
                name: "hive_0.4.0_darwin_amd64.tar.gz".into(),
                browser_download_url: "https://example.com/cli-amd64.tar.gz".into(),
            },
            GithubAsset {
                name: "Hive-Desktop-0.4.0-macos-arm64.zip".into(),
                browser_download_url: "https://example.com/desktop-arm64.zip".into(),
            },
            GithubAsset {
                name: "Hive-Desktop-0.4.0-macos-amd64.zip".into(),
                browser_download_url: "https://example.com/desktop-amd64.zip".into(),
            },
            GithubAsset {
                name: "Hive-Desktop-0.4.0-macos-arm64.dmg".into(),
                browser_download_url: "https://example.com/desktop-arm64.dmg".into(),
            },
            GithubAsset {
                name: "checksums.txt".into(),
                browser_download_url: "https://example.com/checksums.txt".into(),
            },
        ];
        let picked = select_macos_desktop_asset(&assets).expect("should match desktop zip asset");
        assert!(picked.name.contains("Desktop") && picked.name.ends_with(".zip"));
        if std::env::consts::ARCH == "aarch64" {
            assert!(picked.name.contains("arm64"));
        } else {
            assert!(picked.name.contains("amd64"));
        }
    }
}
