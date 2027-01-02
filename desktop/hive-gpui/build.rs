use std::process::Command;

fn parse_semver(raw: &str) -> Option<(u64, u64, u64)> {
    let core = raw
        .trim()
        .trim_start_matches(['v', 'V'])
        .split(['-', '+'])
        .next()?;
    let mut it = core.split('.');
    let major = it.next()?.parse::<u64>().ok()?;
    let minor = it.next().unwrap_or("0").parse::<u64>().ok()?;
    let patch = it.next().unwrap_or("0").parse::<u64>().ok()?;
    Some((major, minor, patch))
}

fn git_output(args: &[&str]) -> Option<String> {
    let out = Command::new("git").args(args).output().ok()?;
    if !out.status.success() {
        return None;
    }
    let s = String::from_utf8_lossy(&out.stdout).trim().to_string();
    if s.is_empty() { None } else { Some(s) }
}

fn main() {
    println!("cargo:rerun-if-env-changed=HIVE_APP_VERSION");
    println!("cargo:rerun-if-changed=../../.git/HEAD");
    println!("cargo:rerun-if-changed=../../.git/refs/tags");

    if let Ok(explicit) = std::env::var("HIVE_APP_VERSION") {
        let trimmed = explicit.trim().trim_start_matches(['v', 'V']);
        if !trimmed.is_empty() {
            println!("cargo:rustc-env=HIVE_EFFECTIVE_VERSION={trimmed}");
            return;
        }
    }

    let cargo_ver = std::env::var("CARGO_PKG_VERSION").unwrap_or_else(|_| "0.3.2".to_string());
    let cargo_tuple = parse_semver(&cargo_ver).unwrap_or((0, 3, 2));

    // If HEAD sits directly on a release tag `vX.Y.Z`, use that exact version.
    if let Some(exact_tag) = git_output(&["describe", "--tags", "--exact-match", "--match", "v[0-9]*"])
        && let Some((maj, min, pat)) = parse_semver(&exact_tag)
    {
        println!("cargo:rustc-env=HIVE_EFFECTIVE_VERSION={maj}.{min}.{pat}");
        return;
    }

    // Otherwise for local development builds ahead of the latest release tag, ensure the
    // effective version is strictly newer than the latest `v*` tag so the statusbar updater
    // never falsely prompts to "update" backwards to an older GitHub Release.
    let mut best = cargo_tuple;
    if let Some(tags) = git_output(&["tag", "-l", "v[0-9]*.[0-9]*.[0-9]*", "--sort=-v:refname"])
        && let Some(latest_tag) = tags.lines().next()
        && let Some((maj, min, pat)) = parse_semver(latest_tag)
    {
        let next_dev = (maj, min, pat + 1);
        if next_dev > best {
            best = next_dev;
        }
    }

    println!(
        "cargo:rustc-env=HIVE_EFFECTIVE_VERSION={}.{}.{}-dev",
        best.0, best.1, best.2
    );
}
