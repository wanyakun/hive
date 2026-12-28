use anyhow::{Result, anyhow};
use gpui::{Hsla, RenderImage, Rgba};
use smallvec::SmallVec;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::path::{Component, Path, PathBuf};
use std::process::Command;
use std::sync::{Arc, OnceLock};
use syntect::easy::HighlightLines;
use syntect::highlighting::ThemeSet;
use syntect::parsing::SyntaxSet;

use crate::models::{GitFileStatus, ListeningPort, SubRepoSpec};
use crate::theme::ThemePalette;

const MAX_TREE_ENTRIES: usize = 8000;
const MAX_EXPANDED_DEPTH: usize = 32;
const MAX_DIR_CHILDREN: usize = 600;
const MAX_EXPANDED_ENTRIES: usize = 20_000;
const MAX_SEARCH_DEPTH: usize = 16;
const MAX_SEARCH_ENTRIES: usize = 15_000;
const MAX_TEXT_BYTES: usize = 512 * 1024;
const MAX_IMAGE_BYTES: usize = 12 * 1024 * 1024;

static SYNTAX_SET: OnceLock<SyntaxSet> = OnceLock::new();
static THEME_SET: OnceLock<ThemeSet> = OnceLock::new();

fn syntax_set() -> &'static SyntaxSet {
    SYNTAX_SET.get_or_init(SyntaxSet::load_defaults_newlines)
}

fn theme_set() -> &'static ThemeSet {
    THEME_SET.get_or_init(ThemeSet::load_defaults)
}

#[derive(Debug, Clone)]
#[allow(dead_code)]
pub struct FsTreeEntry {
    pub name: String,
    pub rel_path: String,
    pub is_dir: bool,
    pub size: u64,
    pub depth: usize,
    pub ext: String,
}

#[derive(Debug, Clone)]
pub struct HighlightSpan {
    pub text: String,
    pub color: Hsla,
}

#[derive(Debug, Clone)]
pub struct HighlightedLine {
    pub line_no: usize,
    pub spans: Vec<HighlightSpan>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum InlineSpanKind {
    Bold,
    Italic,
    BoldItalic,
    Strikethrough,
    Code,
    Link { url: String },
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct InlineSpan {
    pub range: std::ops::Range<usize>,
    pub kind: InlineSpanKind,
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct MarkdownInline {
    pub text: String,
    pub spans: Vec<InlineSpan>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum TableAlign {
    Left,
    Center,
    Right,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CalloutKind {
    Note,
    Tip,
    Important,
    Warning,
    Caution,
}

impl CalloutKind {
    pub fn label(self) -> &'static str {
        match self {
            Self::Note => "NOTE",
            Self::Tip => "TIP",
            Self::Important => "IMPORTANT",
            Self::Warning => "WARNING",
            Self::Caution => "CAUTION",
        }
    }
}

#[derive(Debug, Clone)]
pub struct MarkdownTocEntry {
    pub block_index: usize,
    pub level: u8,
    pub text: String,
}

#[derive(Debug, Clone)]
pub struct MarkdownListItem {
    pub indent: usize,
    pub ordered: bool,
    pub number: usize,
    pub checked: Option<bool>,
    pub content: MarkdownInline,
}

#[derive(Debug, Clone)]
pub enum MarkdownBlock {
    Frontmatter(Vec<(String, String)>),
    Heading {
        level: u8,
        content: MarkdownInline,
        #[allow(dead_code)]
        plain: String,
    },
    Paragraph(MarkdownInline),
    List(Vec<MarkdownListItem>),
    Quote {
        callout: Option<CalloutKind>,
        lines: Vec<MarkdownInline>,
    },
    Table {
        headers: Vec<MarkdownInline>,
        alignments: Vec<TableAlign>,
        rows: Vec<Vec<MarkdownInline>>,
    },
    Rule,
    CodeBlock {
        lang: String,
        raw_code: String,
        lines: Vec<HighlightedLine>,
    },
    Image {
        alt: String,
        src: String,
        resolved: Option<(Arc<RenderImage>, u32, u32)>,
    },
}

#[derive(Debug, Clone, Default)]
pub struct MarkdownDocument {
    pub blocks: Vec<MarkdownBlock>,
    pub toc: Vec<MarkdownTocEntry>,
    pub word_count: usize,
    pub reading_mins: usize,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum MarkdownViewMode {
    #[default]
    Reading,
    Split,
    Source,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DiffLineKind {
    Meta,
    Hunk,
    Add,
    Del,
    Context,
}

#[derive(Debug, Clone)]
pub struct DiffLine {
    pub kind: DiffLineKind,
    pub text: String,
}

#[derive(Clone)]
pub enum FilePreviewContent {
    Code {
        language: String,
        raw_text: String,
        highlighted: Vec<HighlightedLine>,
        syntect_theme: &'static str,
        truncated: bool,
    },
    Markdown {
        raw_text: String,
        doc: MarkdownDocument,
        highlighted_source: Vec<HighlightedLine>,
        syntect_theme: &'static str,
        truncated: bool,
    },
    Image {
        render_image: Arc<RenderImage>,
        width: u32,
        height: u32,
        size_bytes: u64,
        format: String,
    },
    Pdf {
        abs_path: PathBuf,
        #[allow(dead_code)]
        size_bytes: u64,
    },
    Binary {
        size_bytes: u64,
    },
    Error(String),
}

/// Strictly validates that `rel_path` stays inside `root_dir` (rejects `..`, absolute paths,
/// NUL bytes, and root-escaping symlinks).
pub fn resolve_safe_path(root_dir: &Path, rel_path: &str) -> Result<(PathBuf, String)> {
    let real_root = std::fs::canonicalize(root_dir)?;
    if !real_root.is_dir() {
        return Err(anyhow!("root is not a directory"));
    }
    let trimmed = rel_path.trim();
    if trimmed.is_empty() || trimmed == "." {
        return Ok((real_root, ".".to_string()));
    }
    if trimmed.contains('\0')
        || Path::new(trimmed).is_absolute()
        || trimmed.starts_with('/')
        || trimmed.starts_with('\\')
    {
        return Err(anyhow!("forbidden: path escapes workspace root"));
    }
    let joined = real_root.join(trimmed);
    let real_target = std::fs::canonicalize(&joined)?;
    if !real_target.starts_with(&real_root) {
        return Err(anyhow!("forbidden: symlink or path escapes workspace root"));
    }
    let rel = real_target
        .strip_prefix(&real_root)
        .map_err(|_| anyhow!("forbidden: path outside root"))?;
    let rel_str = rel
        .components()
        .map(|c| c.as_os_str().to_string_lossy())
        .collect::<Vec<_>>()
        .join("/");
    Ok((real_target, rel_str))
}

fn is_ignored_dir(name: &str) -> bool {
    matches!(
        name,
        ".git"
            | "node_modules"
            | "target"
            | ".venv"
            | "venv"
            | "__pycache__"
            | ".next"
            | "dist"
            | ".cache"
            | ".build-cache"
    )
}

/// Scans `root_dir` into a flattened depth-annotated list of entries (directories first, alpha-sorted).
#[allow(dead_code)]
pub fn scan_file_tree(root_dir: &Path, max_depth: usize, show_hidden: bool) -> Vec<FsTreeEntry> {
    let Ok(real_root) = std::fs::canonicalize(root_dir) else {
        return Vec::new();
    };
    let mut out = Vec::new();
    scan_dir_recursive(&real_root, &real_root, 0, max_depth.min(16), show_hidden, &mut out);
    out
}

/// On-demand arbitrary-depth file tree scanner driven by `expanded_dirs`:
/// scans root (`depth = 0`) and recursively descends ONLY into directories present in `expanded_dirs`
/// (up to `MAX_EXPANDED_DEPTH = 32` levels), so unexpanded sibling directories consume 0 child quota
/// and nested folders like `desktop/hive-gpui/src/workspace` always reveal their contents reliably.
pub fn scan_file_tree_with_expanded(
    root_dir: &Path,
    expanded_dirs: &HashSet<String>,
    show_hidden: bool,
) -> Vec<FsTreeEntry> {
    let Ok(real_root) = std::fs::canonicalize(root_dir) else {
        return Vec::new();
    };
    let mut out = Vec::new();
    scan_dir_expanded(
        &real_root,
        &real_root,
        0,
        expanded_dirs,
        show_hidden,
        &mut out,
    );
    out
}

fn read_sorted_dir_children(
    real_root: &Path,
    dir: &Path,
    show_hidden: bool,
) -> Vec<(String, PathBuf, bool, u64)> {
    let Ok(rd) = std::fs::read_dir(dir) else {
        return Vec::new();
    };
    let mut items: Vec<(String, PathBuf, bool, u64)> = Vec::new();
    for entry in rd.flatten() {
        let name = entry.file_name().to_string_lossy().to_string();
        if !show_hidden && name.starts_with('.') {
            continue;
        }
        let path = entry.path();
        let Ok(real) = std::fs::canonicalize(&path) else {
            continue;
        };
        if !real.starts_with(real_root) {
            continue;
        }
        let Ok(meta) = std::fs::metadata(&real) else {
            continue;
        };
        if meta.is_dir() && is_ignored_dir(&name) {
            continue;
        }
        items.push((name, real, meta.is_dir(), meta.len()));
    }
    items.sort_by(|a, b| {
        b.2.cmp(&a.2)
            .then_with(|| a.0.to_lowercase().cmp(&b.0.to_lowercase()))
    });
    if items.len() > MAX_DIR_CHILDREN {
        items.truncate(MAX_DIR_CHILDREN);
    }
    items
}

fn make_tree_entry(
    real_root: &Path,
    name: String,
    real: &Path,
    is_dir: bool,
    size: u64,
    depth: usize,
) -> FsTreeEntry {
    let rel = real
        .strip_prefix(real_root)
        .ok()
        .map(|p| {
            p.components()
                .map(|c| c.as_os_str().to_string_lossy())
                .collect::<Vec<_>>()
                .join("/")
        })
        .unwrap_or_else(|| name.clone());
    let ext = if is_dir {
        String::new()
    } else {
        Path::new(&name)
            .extension()
            .map(|e| format!(".{}", e.to_string_lossy().to_lowercase()))
            .unwrap_or_default()
    };
    FsTreeEntry {
        name,
        rel_path: rel,
        is_dir,
        size,
        depth,
        ext,
    }
}

fn scan_dir_expanded(
    real_root: &Path,
    dir: &Path,
    depth: usize,
    expanded_dirs: &HashSet<String>,
    show_hidden: bool,
    out: &mut Vec<FsTreeEntry>,
) {
    if depth >= MAX_EXPANDED_DEPTH || out.len() >= MAX_EXPANDED_ENTRIES {
        return;
    }
    let items = read_sorted_dir_children(real_root, dir, show_hidden);
    for (name, real, is_dir, size) in items {
        if out.len() >= MAX_EXPANDED_ENTRIES {
            break;
        }
        let entry = make_tree_entry(real_root, name, &real, is_dir, size, depth);
        let should_descend = is_dir && depth + 1 < MAX_EXPANDED_DEPTH && expanded_dirs.contains(&entry.rel_path);
        out.push(entry);
        if should_descend {
            scan_dir_expanded(real_root, &real, depth + 1, expanded_dirs, show_hidden, out);
        }
    }
}

/// Deep bounded search across the workspace (up to 16 levels / 15,000 scanned entries),
/// returning matched entries along with their ancestor directory chain in tree display order.
pub fn scan_file_tree_for_search(
    root_dir: &Path,
    query: &str,
    show_hidden: bool,
) -> Vec<FsTreeEntry> {
    let q = query.trim().to_lowercase();
    if q.is_empty() {
        return Vec::new();
    }
    let Ok(real_root) = std::fs::canonicalize(root_dir) else {
        return Vec::new();
    };
    let mut all = Vec::new();
    scan_dir_bounded(
        &real_root,
        &real_root,
        0,
        MAX_SEARCH_DEPTH,
        MAX_SEARCH_ENTRIES,
        show_hidden,
        &mut all,
    );

    let mut keep_paths: HashSet<String> = HashSet::new();
    for entry in &all {
        if entry.name.to_lowercase().contains(&q) || entry.rel_path.to_lowercase().contains(&q) {
            keep_paths.insert(entry.rel_path.clone());
            let mut cur = entry.rel_path.as_str();
            while let Some((parent, _)) = cur.rsplit_once('/') {
                if !keep_paths.insert(parent.to_string()) {
                    break;
                }
                cur = parent;
            }
        }
    }
    all.into_iter()
        .filter(|e| keep_paths.contains(&e.rel_path))
        .collect()
}

fn scan_dir_bounded(
    real_root: &Path,
    dir: &Path,
    depth: usize,
    max_depth: usize,
    max_entries: usize,
    show_hidden: bool,
    out: &mut Vec<FsTreeEntry>,
) {
    if depth >= max_depth || out.len() >= max_entries {
        return;
    }
    let items = read_sorted_dir_children(real_root, dir, show_hidden);
    for (name, real, is_dir, size) in items {
        if out.len() >= max_entries {
            break;
        }
        let entry = make_tree_entry(real_root, name, &real, is_dir, size, depth);
        out.push(entry);
        if is_dir && depth + 1 < max_depth {
            scan_dir_bounded(
                real_root,
                &real,
                depth + 1,
                max_depth,
                max_entries,
                show_hidden,
                out,
            );
        }
    }
}

fn scan_dir_recursive(
    real_root: &Path,
    dir: &Path,
    depth: usize,
    max_depth: usize,
    show_hidden: bool,
    out: &mut Vec<FsTreeEntry>,
) {
    scan_dir_bounded(
        real_root,
        dir,
        depth,
        max_depth,
        MAX_TREE_ENTRIES,
        show_hidden,
        out,
    );
}

pub fn load_file_preview(root_dir: &Path, rel_path: &str, palette: &ThemePalette) -> FilePreviewContent {
    let (target, _) = match resolve_safe_path(root_dir, rel_path) {
        Ok(v) => v,
        Err(err) => return FilePreviewContent::Error(err.to_string()),
    };
    let meta = match std::fs::metadata(&target) {
        Ok(m) => m,
        Err(err) => return FilePreviewContent::Error(err.to_string()),
    };
    if meta.is_dir() {
        return FilePreviewContent::Error("目标路径是一个目录".into());
    }
    let ext = target
        .extension()
        .map(|e| e.to_string_lossy().to_lowercase())
        .unwrap_or_default();

    if ext == "pdf" {
        return FilePreviewContent::Pdf {
            abs_path: target,
            size_bytes: meta.len(),
        };
    }

    if matches!(ext.as_str(), "png" | "jpg" | "jpeg" | "webp" | "gif" | "bmp") {
        if meta.len() > MAX_IMAGE_BYTES as u64 {
            return FilePreviewContent::Error(format!(
                "图片体积过大 ({:.1} MB > 12 MB)",
                meta.len() as f64 / (1024.0 * 1024.0)
            ));
        }
        return match decode_render_image(&target) {
            Ok((render_image, width, height)) => FilePreviewContent::Image {
                render_image,
                width,
                height,
                size_bytes: meta.len(),
                format: ext.to_uppercase(),
            },
            Err(err) => FilePreviewContent::Error(format!("解码图片失败: {err}")),
        };
    }

    let bytes = match std::fs::read(&target) {
        Ok(b) => b,
        Err(err) => return FilePreviewContent::Error(err.to_string()),
    };
    let truncated = bytes.len() > MAX_TEXT_BYTES;
    let slice = if truncated {
        &bytes[..MAX_TEXT_BYTES]
    } else {
        &bytes[..]
    };

    let sample = &slice[..slice.len().min(8192)];
    if sample.contains(&0) {
        return FilePreviewContent::Binary {
            size_bytes: meta.len(),
        };
    }

    let text = String::from_utf8_lossy(slice).to_string();
    if matches!(ext.as_str(), "md" | "markdown" | "mdx") {
        let doc = parse_markdown_document(&text, Some(root_dir), target.parent(), palette);
        let (_, highlighted_source) = highlight_code(&text, "md", palette);
        return FilePreviewContent::Markdown {
            raw_text: text,
            doc,
            highlighted_source,
            syntect_theme: palette.syntect_theme,
            truncated,
        };
    }

    let (language, highlighted) = highlight_code(&text, &ext, palette);
    FilePreviewContent::Code {
        language,
        raw_text: text,
        highlighted,
        syntect_theme: palette.syntect_theme,
        truncated,
    }
}

pub fn rehighlight_preview(preview: &mut FilePreviewContent, ext: &str, palette: &ThemePalette) {
    match preview {
        FilePreviewContent::Code {
            raw_text,
            highlighted,
            syntect_theme,
            ..
        } if *syntect_theme != palette.syntect_theme => {
            let (_, lines) = highlight_code(raw_text, ext, palette);
            *highlighted = lines;
            *syntect_theme = palette.syntect_theme;
        }
        FilePreviewContent::Markdown {
            raw_text,
            doc,
            highlighted_source,
            syntect_theme,
            ..
        } if *syntect_theme != palette.syntect_theme => {
            // Re-highlight code blocks in-place so decoded local images are preserved.
            for blk in &mut doc.blocks {
                if let MarkdownBlock::CodeBlock {
                    lang,
                    raw_code,
                    lines,
                } = blk
                {
                    let (_, new_lines) = highlight_code(raw_code, lang, palette);
                    *lines = new_lines;
                }
            }
            let (_, new_src) = highlight_code(raw_text, "md", palette);
            *highlighted_source = new_src;
            *syntect_theme = palette.syntect_theme;
        }
        _ => {}
    }
}

pub fn highlight_code(text: &str, ext: &str, palette: &ThemePalette) -> (String, Vec<HighlightedLine>) {
    let ss = syntax_set();
    let ts = theme_set();
    let syntax = ss
        .find_syntax_by_extension(ext.trim_start_matches('.'))
        .or_else(|| ss.find_syntax_by_token(ext.trim_start_matches('.')))
        .unwrap_or_else(|| ss.find_syntax_plain_text());
    let theme = ts
        .themes
        .get(palette.syntect_theme)
        .or_else(|| ts.themes.values().next())
        .expect("syntect default themes");

    let mut h = HighlightLines::new(syntax, theme);
    let mut lines = Vec::new();
    for (idx, raw_line) in text.lines().take(4000).enumerate() {
        let mut with_nl = String::with_capacity(raw_line.len() + 1);
        with_nl.push_str(raw_line);
        with_nl.push('\n');
        let spans = match h.highlight_line(&with_nl, ss) {
            Ok(ranges) => ranges
                .into_iter()
                .filter_map(|(style, part)| {
                    let clean = part.trim_end_matches(&['\n', '\r'][..]);
                    if clean.is_empty() {
                        return None;
                    }
                    let fg = style.foreground;
                    let color: Hsla = Rgba {
                        r: fg.r as f32 / 255.0,
                        g: fg.g as f32 / 255.0,
                        b: fg.b as f32 / 255.0,
                        a: fg.a as f32 / 255.0,
                    }
                    .into();
                    Some(HighlightSpan {
                        text: clean.to_string(),
                        color,
                    })
                })
                .collect(),
            Err(_) => vec![HighlightSpan {
                text: raw_line.to_string(),
                color: palette.text_primary,
            }],
        };
        lines.push(HighlightedLine {
            line_no: idx + 1,
            spans,
        });
    }
    (syntax.name.clone(), lines)
}

/// Parses Markdown inline syntax (`code`, ***bold italic***, **bold**, *italic*, ~~strike~~,
/// `[label](url)`, bare `https://...`, and backslash escapes) into clean UTF-8 text plus sorted,
/// non-overlapping byte-range spans guaranteed to lie on UTF-8 character boundaries.
pub fn parse_markdown_inline(raw: &str) -> MarkdownInline {
    let mut text = String::with_capacity(raw.len());
    let mut spans: Vec<InlineSpan> = Vec::new();
    let bytes = raw.as_bytes();
    let len = bytes.len();
    let mut i = 0usize;

    while i < len {
        let rest = &raw[i..];

        // Backslash escape for ASCII punctuation
        if bytes[i] == b'\\' && i + 1 < len {
            let next_b = bytes[i + 1];
            if matches!(
                next_b,
                b'\\' | b'`' | b'*' | b'_' | b'~' | b'[' | b']' | b'(' | b')' | b'#' | b'|' | b'>'
            ) {
                text.push(next_b as char);
                i += 2;
                continue;
            }
        }

        // Inline code: `...`
        if bytes[i] == b'`' {
            if let Some(rel_end) = rest[1..].find('`') {
                let inner = &rest[1..1 + rel_end];
                if !inner.is_empty() {
                    let start = text.len();
                    text.push_str(inner);
                    let end = text.len();
                    if start < end {
                        spans.push(InlineSpan {
                            range: start..end,
                            kind: InlineSpanKind::Code,
                        });
                    }
                    i += 2 + rel_end;
                    continue;
                }
            }
        }

        // Markdown link: [label](url)
        if bytes[i] == b'[' {
            if let Some(close_br) = rest[1..].find(']') {
                let after_br = &rest[1 + close_br + 1..];
                if let Some(after_open_paren) = after_br.strip_prefix('(') {
                    if let Some(close_paren) = after_open_paren.find(')') {
                        let label = &rest[1..1 + close_br];
                        let url = after_open_paren[..close_paren].trim();
                        if !label.is_empty() && !url.is_empty() {
                            let start = text.len();
                            text.push_str(label);
                            let end = text.len();
                            if start < end {
                                spans.push(InlineSpan {
                                    range: start..end,
                                    kind: InlineSpanKind::Link {
                                        url: url.to_string(),
                                    },
                                });
                            }
                            i += 1 + close_br + 2 + close_paren + 1;
                            continue;
                        }
                    }
                }
            }
        }

        // Bold + Italic: ***...***
        if rest.starts_with("***") {
            if let Some(rel_end) = rest[3..].find("***") {
                let inner = &rest[3..3 + rel_end];
                if !inner.is_empty() {
                    let start = text.len();
                    text.push_str(inner);
                    let end = text.len();
                    if start < end {
                        spans.push(InlineSpan {
                            range: start..end,
                            kind: InlineSpanKind::BoldItalic,
                        });
                    }
                    i += 6 + rel_end;
                    continue;
                }
            }
        }

        // Bold: **...** or __...__
        if rest.starts_with("**") || rest.starts_with("__") {
            let delim = &rest[..2];
            if let Some(rel_end) = rest[2..].find(delim) {
                let inner = &rest[2..2 + rel_end];
                if !inner.is_empty() && !inner.starts_with(' ') && !inner.ends_with(' ') {
                    let start = text.len();
                    text.push_str(inner);
                    let end = text.len();
                    if start < end {
                        spans.push(InlineSpan {
                            range: start..end,
                            kind: InlineSpanKind::Bold,
                        });
                    }
                    i += 4 + rel_end;
                    continue;
                }
            }
        }

        // Strikethrough: ~~...~~
        if rest.starts_with("~~") {
            if let Some(rel_end) = rest[2..].find("~~") {
                let inner = &rest[2..2 + rel_end];
                if !inner.is_empty() {
                    let start = text.len();
                    text.push_str(inner);
                    let end = text.len();
                    if start < end {
                        spans.push(InlineSpan {
                            range: start..end,
                            kind: InlineSpanKind::Strikethrough,
                        });
                    }
                    i += 4 + rel_end;
                    continue;
                }
            }
        }

        // Italic: *...* (avoid matching mid-word snake_case underscores)
        if bytes[i] == b'*' && !rest.starts_with("**") {
            if let Some(rel_end) = rest[1..].find('*') {
                let inner = &rest[1..1 + rel_end];
                if !inner.is_empty() && !inner.starts_with(' ') && !inner.ends_with(' ') {
                    let start = text.len();
                    text.push_str(inner);
                    let end = text.len();
                    if start < end {
                        spans.push(InlineSpan {
                            range: start..end,
                            kind: InlineSpanKind::Italic,
                        });
                    }
                    i += 2 + rel_end;
                    continue;
                }
            }
        }

        // Autolink: https://... or http://...
        if rest.starts_with("https://") || rest.starts_with("http://") {
            let mut end_rel = 0usize;
            for ch in rest.chars() {
                if ch.is_whitespace() || matches!(ch, ')' | ']' | '>' | '"' | '\'') {
                    break;
                }
                end_rel += ch.len_utf8();
            }
            let url = rest[..end_rel].trim_end_matches(&['.', ',', ';', ':'][..]);
            if url.len() > 8 {
                let start = text.len();
                text.push_str(url);
                let end = text.len();
                spans.push(InlineSpan {
                    range: start..end,
                    kind: InlineSpanKind::Link {
                        url: url.to_string(),
                    },
                });
                i += url.len();
                continue;
            }
        }

        // Advance one UTF-8 char
        if let Some(ch) = rest.chars().next() {
            text.push(ch);
            i += ch.len_utf8();
        } else {
            break;
        }
    }

    MarkdownInline { text, spans }
}

fn is_horizontal_rule(trimmed: &str) -> bool {
    if trimmed.len() < 3 {
        return false;
    }
    let non_space: Vec<char> = trimmed.chars().filter(|c| !c.is_whitespace()).collect();
    if non_space.len() < 3 {
        return false;
    }
    let first = non_space[0];
    matches!(first, '-' | '*' | '_') && non_space.iter().all(|&c| c == first)
}

fn parse_heading_line(trimmed: &str) -> Option<(u8, &str)> {
    let hashes = trimmed.bytes().take_while(|&b| b == b'#').count();
    if (1..=6).contains(&hashes) {
        let rest = &trimmed[hashes..];
        if let Some(after_sp) = rest.strip_prefix(' ') {
            let clean = after_sp.trim().trim_end_matches('#').trim();
            return Some((hashes as u8, clean));
        }
    }
    None
}

fn parse_table_cells(line: &str) -> Vec<String> {
    let mut s = line.trim();
    if let Some(stripped) = s.strip_prefix('|') {
        s = stripped;
    }
    if let Some(stripped) = s.strip_suffix('|') {
        s = stripped;
    }
    let mut cells = Vec::new();
    let mut cur = String::new();
    let mut escaped = false;
    for ch in s.chars() {
        if escaped {
            cur.push(ch);
            escaped = false;
        } else if ch == '\\' {
            escaped = true;
        } else if ch == '|' {
            cells.push(cur.trim().to_string());
            cur.clear();
        } else {
            cur.push(ch);
        }
    }
    cells.push(cur.trim().to_string());
    cells
}

fn parse_table_separator(line: &str) -> Option<Vec<TableAlign>> {
    let trimmed = line.trim();
    if !trimmed.contains('|') || !trimmed.contains('-') {
        return None;
    }
    let cells = parse_table_cells(trimmed);
    if cells.is_empty() {
        return None;
    }
    let mut aligns = Vec::with_capacity(cells.len());
    for cell in cells {
        let c = cell.trim();
        if c.is_empty() {
            return None;
        }
        let left_colon = c.starts_with(':');
        let right_colon = c.ends_with(':');
        let mid = c.trim_matches(':');
        if mid.len() < 2 || !mid.chars().all(|ch| ch == '-') {
            return None;
        }
        aligns.push(match (left_colon, right_colon) {
            (true, true) => TableAlign::Center,
            (false, true) => TableAlign::Right,
            _ => TableAlign::Left,
        });
    }
    Some(aligns)
}

fn parse_list_item_line(line: &str) -> Option<(usize, bool, usize, Option<bool>, String)> {
    let leading_spaces = line
        .chars()
        .take_while(|c| *c == ' ' || *c == '\t')
        .map(|c| if c == '\t' { 4 } else { 1 })
        .sum::<usize>();
    let indent = (leading_spaces / 2).min(6);
    let rest = line.trim_start();

    // Unordered list: - / * / +
    for prefix in ["- ", "* ", "+ "] {
        if let Some(after) = rest.strip_prefix(prefix) {
            let (checked, body) = if let Some(b) = after
                .strip_prefix("[x] ")
                .or_else(|| after.strip_prefix("[X] "))
            {
                (Some(true), b.trim().to_string())
            } else if let Some(b) = after.strip_prefix("[ ] ") {
                (Some(false), b.trim().to_string())
            } else {
                (None, after.trim().to_string())
            };
            return Some((indent, false, 0, checked, body));
        }
    }

    // Ordered list: `1. ` or `1) `
    let digits_len = rest.bytes().take_while(|b| b.is_ascii_digit()).count();
    if digits_len > 0 && digits_len <= 5 {
        let after_digits = &rest[digits_len..];
        if let Some(body) = after_digits
            .strip_prefix(". ")
            .or_else(|| after_digits.strip_prefix(") "))
        {
            let num = rest[..digits_len].parse::<usize>().unwrap_or(1);
            return Some((indent, true, num, None, body.trim().to_string()));
        }
    }
    None
}

fn parse_standalone_image(trimmed: &str) -> Option<(String, String)> {
    let rest = trimmed.strip_prefix("![")?;
    let close_br = rest.find("](")?;
    let alt = rest[..close_br].trim().to_string();
    let after = &rest[close_br + 2..];
    let close_paren = after.rfind(')')?;
    if !after[close_paren + 1..].trim().is_empty() {
        return None;
    }
    let src_raw = after[..close_paren].trim();
    // Strip optional image title `path "title"`
    let src = src_raw.split_whitespace().next().unwrap_or("").trim_matches(&['<', '>'][..]);
    if src.is_empty() {
        return None;
    }
    Some((alt, src.to_string()))
}

fn parse_callout_tag(line: &str) -> Option<(CalloutKind, String)> {
    let t = line.trim();
    for (tag, kind) in [
        ("[!NOTE]", CalloutKind::Note),
        ("[!TIP]", CalloutKind::Tip),
        ("[!IMPORTANT]", CalloutKind::Important),
        ("[!WARNING]", CalloutKind::Warning),
        ("[!CAUTION]", CalloutKind::Caution),
    ] {
        if let Some(rest) = t.strip_prefix(tag) {
            return Some((kind, rest.trim().to_string()));
        }
    }
    None
}

fn resolve_markdown_local_image(
    src: &str,
    workspace_root: Option<&Path>,
    doc_dir: Option<&Path>,
) -> Option<(Arc<RenderImage>, u32, u32)> {
    if src.starts_with("http://") || src.starts_with("https://") || src.starts_with("data:") {
        return None;
    }
    let root = workspace_root?;
    let real_root = std::fs::canonicalize(root).ok()?;
    let candidate = if let Some(rel) = src.strip_prefix('/') {
        real_root.join(rel)
    } else if let Some(dir) = doc_dir {
        dir.join(src)
    } else {
        real_root.join(src)
    };
    let real_img = std::fs::canonicalize(&candidate).ok()?;
    if !real_img.starts_with(&real_root) {
        return None;
    }
    let meta = std::fs::metadata(&real_img).ok()?;
    if !meta.is_file() || meta.len() > MAX_IMAGE_BYTES as u64 {
        return None;
    }
    decode_render_image(&real_img).ok()
}

fn estimate_word_count(text: &str) -> usize {
    let mut words = 0usize;
    let mut in_ascii_word = false;
    for ch in text.chars() {
        if ('\u{4E00}'..='\u{9FFF}').contains(&ch)
            || ('\u{3400}'..='\u{4DBF}').contains(&ch)
            || ('\u{3040}'..='\u{30FF}').contains(&ch)
            || ('\u{AC00}'..='\u{D7AF}').contains(&ch)
        {
            if in_ascii_word {
                in_ascii_word = false;
            }
            words += 1;
        } else if ch.is_alphanumeric() {
            if !in_ascii_word {
                words += 1;
                in_ascii_word = true;
            }
        } else {
            in_ascii_word = false;
        }
    }
    words
}

/// Full GFM Markdown document parser supporting YAML Frontmatter, H1-H6 + TOC, multi-line paragraphs,
/// nested ordered/unordered/task lists, GitHub Callouts, GFM aligned tables, syntax-highlighted fenced
/// code blocks with raw code preservation, safe workspace-bounded local images, and inline rich spans.
pub fn parse_markdown_document(
    text: &str,
    workspace_root: Option<&Path>,
    doc_dir: Option<&Path>,
    palette: &ThemePalette,
) -> MarkdownDocument {
    let raw_lines: Vec<&str> = text.lines().take(5000).collect();
    let mut blocks: Vec<MarkdownBlock> = Vec::new();
    let mut toc: Vec<MarkdownTocEntry> = Vec::new();
    let mut i = 0usize;

    // 1. Optional YAML frontmatter at top of file (`---` ... `---`)
    if raw_lines.first().map(|l| l.trim()) == Some("---") {
        let mut fm_pairs = Vec::new();
        let mut end_idx = None;
        for (j, line) in raw_lines.iter().enumerate().skip(1).take(40) {
            let t = line.trim();
            if t == "---" || t == "..." {
                end_idx = Some(j);
                break;
            }
            if let Some((k, v)) = t.split_once(':') {
                let key = k.trim().to_string();
                let val = v.trim().trim_matches(&['"', '\''][..]).to_string();
                if !key.is_empty() && !val.is_empty() {
                    fm_pairs.push((key, val));
                }
            }
        }
        if let Some(end_j) = end_idx {
            if !fm_pairs.is_empty() {
                blocks.push(MarkdownBlock::Frontmatter(fm_pairs));
            }
            i = end_j + 1;
        }
    }

    while i < raw_lines.len() {
        let line = raw_lines[i];
        let trimmed = line.trim();

        if trimmed.is_empty() {
            i += 1;
            continue;
        }

        // 2. Fenced code block (``` or ~~~)
        if trimmed.starts_with("```") || trimmed.starts_with("~~~") {
            let fence_char = if trimmed.starts_with("```") { '`' } else { '~' };
            let fence_len = trimmed.chars().take_while(|&c| c == fence_char).count();
            let lang = trimmed[fence_len..].trim().split_whitespace().next().unwrap_or("").to_string();
            let mut raw_code = String::new();
            i += 1;
            while i < raw_lines.len() {
                let ct = raw_lines[i].trim();
                let close_len = ct.chars().take_while(|&c| c == fence_char).count();
                if close_len >= fence_len && ct[close_len..].trim().is_empty() {
                    i += 1;
                    break;
                }
                raw_code.push_str(raw_lines[i]);
                raw_code.push('\n');
                i += 1;
            }
            let (_, lines) = highlight_code(&raw_code, &lang, palette);
            blocks.push(MarkdownBlock::CodeBlock {
                lang,
                raw_code,
                lines,
            });
            continue;
        }

        // 3. Heading H1-H6
        if let Some((level, h_text)) = parse_heading_line(trimmed) {
            let content = parse_markdown_inline(h_text);
            let plain = content.text.clone();
            let block_index = blocks.len();
            toc.push(MarkdownTocEntry {
                block_index,
                level,
                text: plain.clone(),
            });
            blocks.push(MarkdownBlock::Heading {
                level,
                content,
                plain,
            });
            i += 1;
            continue;
        }

        // 4. Horizontal rule
        if is_horizontal_rule(trimmed) {
            blocks.push(MarkdownBlock::Rule);
            i += 1;
            continue;
        }

        // 5. Standalone image `![alt](src)`
        if let Some((alt, src)) = parse_standalone_image(trimmed) {
            let resolved = resolve_markdown_local_image(&src, workspace_root, doc_dir);
            blocks.push(MarkdownBlock::Image { alt, src, resolved });
            i += 1;
            continue;
        }

        // 6. GFM Table (header row + separator row)
        if trimmed.contains('|') && i + 1 < raw_lines.len() {
            if let Some(alignments) = parse_table_separator(raw_lines[i + 1]) {
                let header_cells = parse_table_cells(trimmed);
                let col_count = header_cells.len().max(alignments.len());
                let headers: Vec<MarkdownInline> = (0..col_count)
                    .map(|idx| {
                        parse_markdown_inline(
                            header_cells.get(idx).map(|s| s.as_str()).unwrap_or(""),
                        )
                    })
                    .collect();
                let mut norm_aligns = alignments;
                while norm_aligns.len() < col_count {
                    norm_aligns.push(TableAlign::Left);
                }
                i += 2;
                let mut rows = Vec::new();
                while i < raw_lines.len() {
                    let rt = raw_lines[i].trim();
                    if rt.is_empty() || !rt.contains('|') {
                        break;
                    }
                    let raw_cells = parse_table_cells(rt);
                    let parsed_row: Vec<MarkdownInline> = (0..col_count)
                        .map(|idx| {
                            parse_markdown_inline(
                                raw_cells.get(idx).map(|s| s.as_str()).unwrap_or(""),
                            )
                        })
                        .collect();
                    rows.push(parsed_row);
                    i += 1;
                }
                blocks.push(MarkdownBlock::Table {
                    headers,
                    alignments: norm_aligns,
                    rows,
                });
                continue;
            }
        }

        // 7. Blockquote / GitHub Callout (merge consecutive `>` lines)
        if trimmed.starts_with('>') {
            let mut callout: Option<CalloutKind> = None;
            let mut q_lines: Vec<MarkdownInline> = Vec::new();
            let mut first = true;
            while i < raw_lines.len() {
                let qt = raw_lines[i].trim();
                let Some(after) = qt.strip_prefix('>') else {
                    break;
                };
                let body = after.strip_prefix(' ').unwrap_or(after).trim();
                if first {
                    first = false;
                    if let Some((kind, rest_line)) = parse_callout_tag(body) {
                        callout = Some(kind);
                        if !rest_line.is_empty() {
                            q_lines.push(parse_markdown_inline(&rest_line));
                        }
                        i += 1;
                        continue;
                    }
                }
                if !body.is_empty() {
                    q_lines.push(parse_markdown_inline(body));
                }
                i += 1;
            }
            if callout.is_some() || !q_lines.is_empty() {
                blocks.push(MarkdownBlock::Quote {
                    callout,
                    lines: q_lines,
                });
            }
            continue;
        }

        // 8. List block (consecutive unordered / ordered / task items)
        if parse_list_item_line(line).is_some() {
            let mut items = Vec::new();
            while i < raw_lines.len() {
                if let Some((indent, ordered, number, checked, body)) =
                    parse_list_item_line(raw_lines[i])
                {
                    items.push(MarkdownListItem {
                        indent,
                        ordered,
                        number,
                        checked,
                        content: parse_markdown_inline(&body),
                    });
                    i += 1;
                } else {
                    break;
                }
            }
            blocks.push(MarkdownBlock::List(items));
            continue;
        }

        // 9. Multi-line Paragraph (merge consecutive plain text lines until blank line or block starter)
        let mut para = String::new();
        while i < raw_lines.len() {
            let pl = raw_lines[i];
            let pt = pl.trim();
            if pt.is_empty()
                || pt.starts_with("```")
                || pt.starts_with("~~~")
                || parse_heading_line(pt).is_some()
                || is_horizontal_rule(pt)
                || pt.starts_with('>')
                || parse_list_item_line(pl).is_some()
                || parse_standalone_image(pt).is_some()
                || (pt.contains('|')
                    && i + 1 < raw_lines.len()
                    && parse_table_separator(raw_lines[i + 1]).is_some())
            {
                break;
            }
            if !para.is_empty() {
                para.push(' ');
            }
            para.push_str(pt);
            i += 1;
        }
        if !para.is_empty() {
            blocks.push(MarkdownBlock::Paragraph(parse_markdown_inline(&para)));
        }
    }

    let word_count = estimate_word_count(text);
    let reading_mins = (word_count / 260).max(1);
    MarkdownDocument {
        blocks,
        toc,
        word_count,
        reading_mins,
    }
}

#[allow(dead_code)]
pub fn parse_markdown_blocks(text: &str, palette: &ThemePalette) -> Vec<MarkdownBlock> {
    parse_markdown_document(text, None, None, palette).blocks
}

pub fn parse_diff_lines(diff: &str) -> Vec<DiffLine> {
    diff.lines()
        .take(3000)
        .map(|line| {
            let kind = if line.starts_with("+++")
                || line.starts_with("---")
                || line.starts_with("diff --git")
                || line.starts_with("index ")
            {
                DiffLineKind::Meta
            } else if line.starts_with("@@") {
                DiffLineKind::Hunk
            } else if line.starts_with('+') {
                DiffLineKind::Add
            } else if line.starts_with('-') {
                DiffLineKind::Del
            } else {
                DiffLineKind::Context
            };
            DiffLine {
                kind,
                text: line.to_string(),
            }
        })
        .collect()
}

/// Decodes PNG / JPEG / WebP / GIF / BMP into a GPU-uploadable BGRA `gpui::RenderImage`.
pub fn decode_render_image(path: &Path) -> Result<(Arc<RenderImage>, u32, u32)> {
    let raw = std::fs::read(path)?;
    let decoded = image::load_from_memory(&raw)?;
    let mut rgba = decoded.to_rgba8();
    let (width, height) = rgba.dimensions();
    // GPUI RenderImage expects premultiplied-compatible BGRA channel ordering.
    for pixel in rgba.chunks_exact_mut(4) {
        pixel.swap(0, 2);
    }
    let frame = image::Frame::new(rgba);
    let mut frames = SmallVec::<[image::Frame; 1]>::new();
    frames.push(frame);
    Ok((Arc::new(RenderImage::new(frames)), width, height))
}

/// Scans direct child folders / sub-Git repositories inside an outer multi-repo directory.
pub fn scan_child_repos_local(root: &Path) -> Vec<SubRepoSpec> {
    if root.join(".git").exists() {
        return Vec::new();
    }
    let Ok(rd) = std::fs::read_dir(root) else {
        return Vec::new();
    };
    let mut out = Vec::new();
    for entry in rd.flatten() {
        let name = entry.file_name().to_string_lossy().to_string();
        if name.is_empty() || name.starts_with('.') {
            continue;
        }
        let lower = name.to_ascii_lowercase();
        if matches!(
            lower.as_str(),
            "node_modules"
                | "target"
                | "dist"
                | "build"
                | "vendor"
                | "__pycache__"
                | "unpackage"
                | "pods"
                | "deriveddata"
        ) {
            continue;
        }
        let full = entry.path();
        if !full.is_dir() {
            continue;
        }
        let norm = std::fs::canonicalize(&full).unwrap_or(full);
        let path_str = norm.to_string_lossy().to_string();
        let is_git = norm.join(".git").exists();
        if !is_git {
            continue;
        }
        let base_branch = Command::new("git")
            .args(["-C", &path_str, "rev-parse", "--abbrev-ref", "HEAD"])
            .output()
            .ok()
            .filter(|o| o.status.success())
            .map(|o| String::from_utf8_lossy(&o.stdout).trim().to_string())
            .filter(|b| !b.is_empty() && b != "HEAD")
            .unwrap_or_else(|| "main".to_string());
        out.push(SubRepoSpec {
            name,
            path: path_str.clone(),
            is_git,
            base_branch,
            isolation_mode: "none".to_string(),
            target_branch: String::new(),
            effective_path: path_str,
        });
    }
    out.sort_by(|a, b| {
        b.is_git
            .cmp(&a.is_git)
            .then_with(|| a.name.to_ascii_lowercase().cmp(&b.name.to_ascii_lowercase()))
    });
    out
}

/// Scans direct child Git repositories AND plain subfolders inside an outer non-Git workspace
/// directory for unified multi-select project import/creation. Returns empty when `root` itself
/// is already a standalone Git repository (so internal folders like `src/` or `assets/` are never
/// mistaken for sub-projects).
pub fn scan_child_entries_local(root: &Path) -> Vec<SubRepoSpec> {
    if root.join(".git").exists() {
        return Vec::new();
    }
    let Ok(rd) = std::fs::read_dir(root) else {
        return Vec::new();
    };
    let mut out = Vec::new();
    for entry in rd.flatten() {
        let name = entry.file_name().to_string_lossy().to_string();
        if name.is_empty() || name.starts_with('.') {
            continue;
        }
        let lower = name.to_ascii_lowercase();
        if matches!(
            lower.as_str(),
            "node_modules"
                | "target"
                | "dist"
                | "build"
                | "vendor"
                | "__pycache__"
                | "unpackage"
                | "pods"
                | "deriveddata"
        ) {
            continue;
        }
        let full = entry.path();
        if !full.is_dir() {
            continue;
        }
        let norm = std::fs::canonicalize(&full).unwrap_or(full);
        let path_str = norm.to_string_lossy().to_string();
        let is_git = norm.join(".git").exists();
        let base_branch = if is_git {
            Command::new("git")
                .args(["-C", &path_str, "rev-parse", "--abbrev-ref", "HEAD"])
                .output()
                .ok()
                .filter(|o| o.status.success())
                .map(|o| String::from_utf8_lossy(&o.stdout).trim().to_string())
                .filter(|b| !b.is_empty() && b != "HEAD")
                .unwrap_or_else(|| "main".to_string())
        } else {
            String::new()
        };
        out.push(SubRepoSpec {
            name,
            path: path_str.clone(),
            is_git,
            base_branch,
            isolation_mode: "none".to_string(),
            target_branch: String::new(),
            effective_path: path_str,
        });
    }
    out.sort_by(|a, b| {
        b.is_git
            .cmp(&a.is_git)
            .then_with(|| a.name.to_ascii_lowercase().cmp(&b.name.to_ascii_lowercase()))
    });
    out
}

// ============================================================================
// Explorer Tree Filtering, File Type Badges & Path Helpers
// ============================================================================

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum GitBadgeKind {
    Modified,
    Added,
    Untracked,
    Deleted,
    Renamed,
}

impl GitBadgeKind {
    pub fn short_label(self) -> &'static str {
        match self {
            Self::Modified => "M",
            Self::Added => "A",
            Self::Untracked => "U",
            Self::Deleted => "D",
            Self::Renamed => "R",
        }
    }

    pub fn color(self, p: &ThemePalette) -> Hsla {
        match self {
            Self::Modified => p.warning,
            Self::Added | Self::Untracked => p.success,
            Self::Deleted => p.danger,
            Self::Renamed => p.info,
        }
    }

    fn priority(self) -> u8 {
        match self {
            Self::Deleted => 5,
            Self::Modified => 4,
            Self::Renamed => 3,
            Self::Added => 2,
            Self::Untracked => 1,
        }
    }
}

#[allow(dead_code)]
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum FileBadgeTone {
    Accent,
    Success,
    Warning,
    Danger,
    Info,
    Purple,
    Muted,
}

impl FileBadgeTone {
    #[allow(dead_code)]
    pub fn color(self, p: &ThemePalette) -> Hsla {
        match self {
            Self::Accent => p.accent,
            Self::Success => p.success,
            Self::Warning => p.warning,
            Self::Danger => p.danger,
            Self::Info => p.info,
            Self::Purple => p.purple,
            Self::Muted => p.text_muted,
        }
    }
}

/// Returns a compact extension glyph and semantic tone for Explorer file rows.
#[allow(dead_code)]
pub fn file_type_badge(entry: &FsTreeEntry) -> (&'static str, FileBadgeTone) {
    if entry.is_dir {
        return ("", FileBadgeTone::Muted);
    }
    let lower_name = entry.name.to_ascii_lowercase();
    if lower_name == "dockerfile" || lower_name.starts_with("dockerfile.") {
        return ("DK", FileBadgeTone::Info);
    }
    if lower_name == "makefile" {
        return ("MK", FileBadgeTone::Warning);
    }
    if lower_name == "cargo.toml" || lower_name == "cargo.lock" {
        return ("RS", FileBadgeTone::Warning);
    }
    if lower_name == "go.mod" || lower_name == "go.sum" {
        return ("GO", FileBadgeTone::Info);
    }
    if lower_name == "package.json" || lower_name.ends_with(".lock") {
        return ("PK", FileBadgeTone::Success);
    }
    if lower_name.starts_with(".env") || lower_name.starts_with(".git") {
        return ("CF", FileBadgeTone::Muted);
    }

    match entry.ext.as_str() {
        ".rs" => ("RS", FileBadgeTone::Warning),
        ".go" => ("GO", FileBadgeTone::Info),
        ".ts" | ".tsx" | ".mts" => ("TS", FileBadgeTone::Accent),
        ".js" | ".jsx" | ".mjs" | ".cjs" => ("JS", FileBadgeTone::Warning),
        ".py" => ("PY", FileBadgeTone::Info),
        ".swift" => ("SW", FileBadgeTone::Warning),
        ".kt" | ".kts" => ("KT", FileBadgeTone::Purple),
        ".java" => ("JV", FileBadgeTone::Danger),
        ".c" | ".h" | ".cpp" | ".cc" | ".hpp" => ("C+", FileBadgeTone::Info),
        ".json" | ".jsonc" => ("{}", FileBadgeTone::Warning),
        ".toml" | ".yaml" | ".yml" | ".ini" | ".conf" => ("CF", FileBadgeTone::Purple),
        ".md" | ".markdown" | ".mdx" => ("MD", FileBadgeTone::Accent),
        ".html" | ".htm" | ".xml" => ("<>", FileBadgeTone::Warning),
        ".css" | ".scss" | ".less" => ("CS", FileBadgeTone::Info),
        ".sh" | ".zsh" | ".bash" => ("SH", FileBadgeTone::Success),
        ".sql" => ("DB", FileBadgeTone::Purple),
        ".csv" | ".tsv" => ("TB", FileBadgeTone::Success),
        ".png" | ".jpg" | ".jpeg" | ".webp" | ".gif" | ".bmp" | ".svg" | ".ico" => {
            ("IM", FileBadgeTone::Purple)
        }
        ".pdf" => ("PF", FileBadgeTone::Danger),
        ".txt" | ".log" => ("TX", FileBadgeTone::Muted),
        _ => ("·", FileBadgeTone::Muted),
    }
}

/// Filters flattened file tree entries by collapsed directories (when `filter_query` is empty)
/// or performs case-insensitive search while retaining ancestor directories for matched paths.
#[allow(dead_code)]
pub fn filter_visible_tree_entries<'a>(
    entries: &'a [FsTreeEntry],
    collapsed_dirs: &HashSet<String>,
    filter_query: &str,
) -> Vec<&'a FsTreeEntry> {
    let query = filter_query.trim().to_lowercase();
    if query.is_empty() {
        let mut visible = Vec::with_capacity(entries.len());
        let mut collapsed_stack: Vec<&str> = Vec::new();
        for entry in entries {
            while let Some(top) = collapsed_stack.last() {
                let prefix_match = entry
                    .rel_path
                    .strip_prefix(top)
                    .is_some_and(|rest| rest.starts_with('/'));
                if prefix_match {
                    break;
                }
                collapsed_stack.pop();
            }
            if !collapsed_stack.is_empty() {
                continue;
            }
            visible.push(entry);
            if entry.is_dir && collapsed_dirs.contains(&entry.rel_path) {
                collapsed_stack.push(entry.rel_path.as_str());
            }
        }
        return visible;
    }

    let mut keep_paths: HashSet<&str> = HashSet::new();
    for entry in entries {
        if entry.name.to_lowercase().contains(&query)
            || entry.rel_path.to_lowercase().contains(&query)
        {
            keep_paths.insert(entry.rel_path.as_str());
            let mut cur = entry.rel_path.as_str();
            while let Some((parent, _)) = cur.rsplit_once('/') {
                if !keep_paths.insert(parent) {
                    break;
                }
                cur = parent;
            }
        }
    }

    entries
        .iter()
        .filter(|e| keep_paths.contains(e.rel_path.as_str()))
        .collect()
}

/// Collects every directory `rel_path` in the scanned file tree (for one-click Collapse All).
#[allow(dead_code)]
pub fn collect_all_dir_paths(entries: &[FsTreeEntry]) -> HashSet<String> {
    entries
        .iter()
        .filter(|e| e.is_dir)
        .map(|e| e.rel_path.clone())
        .collect()
}

/// Resolves the absolute directory path to open a Shell terminal for an Explorer entry.
pub fn parent_dir_of(root_dir: &str, rel_path: &str, is_dir: bool) -> String {
    let root = Path::new(root_dir);
    let joined = root.join(rel_path);
    if is_dir {
        joined.to_string_lossy().to_string()
    } else {
        joined
            .parent()
            .unwrap_or(root)
            .to_string_lossy()
            .to_string()
    }
}

/// Joins workspace root and relative path cleanly for clipboard copy actions.
pub fn join_abs_path(root_dir: &str, rel_path: &str) -> String {
    if rel_path.trim().is_empty() || rel_path == "." {
        return root_dir.to_string();
    }
    Path::new(root_dir)
        .join(rel_path)
        .to_string_lossy()
        .to_string()
}

/// Splits a relative path into `(file_name, parent_dir_display)` for compact Source Control rows.
pub fn split_dir_and_filename(rel_path: &str) -> (&str, &str) {
    match rel_path.rsplit_once('/') {
        Some((dir, file)) if !file.is_empty() => (file, dir),
        _ => (rel_path, ""),
    }
}

// ============================================================================
// Source Control Grouping, Status Mapping & Faithful Worktree Git Operations
// ============================================================================

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct GitChangeItem {
    pub code: String,
    pub badge: String,
    pub path: String,
    pub is_untracked: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct GitChangedGroups {
    pub staged: Vec<GitChangeItem>,
    pub unstaged: Vec<GitChangeItem>,
    pub untracked: Vec<GitChangeItem>,
}

impl GitChangedGroups {
    pub fn total_items(&self) -> usize {
        self.staged.len() + self.unstaged.len() + self.untracked.len()
    }
}

/// Decodes C-style quoted Git porcelain paths (e.g. `"docs/\344\270\255\346\226\207.md"`).
fn unescape_git_quoted_path(s: &str) -> String {
    let bytes = s.as_bytes();
    let mut out: Vec<u8> = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'\\' && i + 1 < bytes.len() {
            match bytes[i + 1] {
                b'\\' => {
                    out.push(b'\\');
                    i += 2;
                }
                b'"' => {
                    out.push(b'"');
                    i += 2;
                }
                b't' => {
                    out.push(b'\t');
                    i += 2;
                }
                b'n' => {
                    out.push(b'\n');
                    i += 2;
                }
                b'r' => {
                    out.push(b'\r');
                    i += 2;
                }
                d1 @ b'0'..=b'3' if i + 3 < bytes.len() => {
                    let d2 = bytes[i + 2];
                    let d3 = bytes[i + 3];
                    if (b'0'..=b'7').contains(&d2) && (b'0'..=b'7').contains(&d3) {
                        let val = ((d1 - b'0') << 6) | ((d2 - b'0') << 3) | (d3 - b'0');
                        out.push(val);
                        i += 4;
                    } else {
                        out.push(bytes[i]);
                        i += 1;
                    }
                }
                other => {
                    out.push(other);
                    i += 2;
                }
            }
        } else {
            out.push(bytes[i]);
            i += 1;
        }
    }
    String::from_utf8_lossy(&out).to_string()
}

/// Normalizes a path string emitted by `git status --porcelain` (handling renames `old -> new`,
/// surrounding quotes, and Git C-style octal escapes for non-ASCII / UTF-8 filenames).
pub fn normalize_git_status_path(raw: &str) -> String {
    let trimmed = raw.trim();
    let target = trimmed
        .rsplit_once(" -> ")
        .map(|(_, dst)| dst.trim())
        .unwrap_or(trimmed);
    let unquoted = match target.strip_prefix('"').and_then(|s| s.strip_suffix('"')) {
        Some(inner) => unescape_git_quoted_path(inner),
        None => target.to_string(),
    };
    unquoted.trim_end_matches('/').to_string()
}

/// Validates a relative path before passing it to `git -C <work_dir> ... -- <rel_path>`.
pub fn validate_git_rel_path(rel_path: &str) -> Result<String> {
    let clean = normalize_git_status_path(rel_path);
    if clean.is_empty() || clean.contains('\0') {
        return Err(anyhow!("无效的文件路径"));
    }
    let path = Path::new(&clean);
    if path.is_absolute() || clean.starts_with('/') || clean.starts_with('\\') {
        return Err(anyhow!("拒绝绝对路径操作: {clean}"));
    }
    for comp in path.components() {
        if matches!(comp, Component::ParentDir | Component::RootDir | Component::Prefix(_)) {
            return Err(anyhow!("拒绝越界路径操作: {clean}"));
        }
    }
    Ok(clean)
}

/// Splits `GitContext.changed_files` into Staged, Changes, and Untracked buckets.
pub fn group_git_changed_files(files: &[GitFileStatus]) -> GitChangedGroups {
    let mut groups = GitChangedGroups::default();
    for f in files {
        let path = normalize_git_status_path(&f.path);
        if path.is_empty() {
            continue;
        }
        let code = f.code.as_str();
        if code == "??" {
            groups.untracked.push(GitChangeItem {
                code: "??".to_string(),
                badge: "U".to_string(),
                path,
                is_untracked: true,
            });
            continue;
        }
        let mut chars = code.chars();
        let x = chars.next().unwrap_or(' ');
        let y = chars.next().unwrap_or(' ');
        if x != ' ' && x != '?' {
            groups.staged.push(GitChangeItem {
                code: f.code.clone(),
                badge: x.to_string(),
                path: path.clone(),
                is_untracked: false,
            });
        }
        if y != ' ' && y != '?' {
            groups.unstaged.push(GitChangeItem {
                code: f.code.clone(),
                badge: y.to_string(),
                path,
                is_untracked: false,
            });
        }
    }
    groups
}

/// Builds a fast lookup map for Explorer file Git status badges plus all ancestor dirty directories.
pub fn build_git_status_map(
    files: &[GitFileStatus],
) -> (HashMap<String, GitBadgeKind>, HashSet<String>) {
    let mut file_map: HashMap<String, GitBadgeKind> = HashMap::new();
    let mut dirty_dirs: HashSet<String> = HashSet::new();

    for f in files {
        let path = normalize_git_status_path(&f.path);
        if path.is_empty() {
            continue;
        }
        let badge = if f.code == "??" {
            GitBadgeKind::Untracked
        } else if f.code.contains('D') {
            GitBadgeKind::Deleted
        } else if f.code.contains('M') {
            GitBadgeKind::Modified
        } else if f.code.contains('R') || f.code.contains('C') {
            GitBadgeKind::Renamed
        } else if f.code.contains('A') {
            GitBadgeKind::Added
        } else {
            GitBadgeKind::Modified
        };

        file_map
            .entry(path.clone())
            .and_modify(|existing| {
                if badge.priority() > existing.priority() {
                    *existing = badge;
                }
            })
            .or_insert(badge);

        let mut cur = path.as_str();
        while let Some((parent, _)) = cur.rsplit_once('/') {
            dirty_dirs.insert(parent.to_string());
            cur = parent;
        }
    }

    (file_map, dirty_dirs)
}

fn run_git_checked(work_dir: &Path, args: &[&str]) -> Result<String> {
    if !work_dir.is_dir() {
        return Err(anyhow!("工作目录不存在: {}", work_dir.display()));
    }
    let out = Command::new("git")
        .arg("-C")
        .arg(work_dir)
        .args(args)
        .output()
        .map_err(|e| anyhow!("无法启动 git: {e}"))?;
    if out.status.success() {
        Ok(String::from_utf8_lossy(&out.stdout).trim().to_string())
    } else {
        let stderr = String::from_utf8_lossy(&out.stderr).trim().to_string();
        let stdout = String::from_utf8_lossy(&out.stdout).trim().to_string();
        let detail = if !stderr.is_empty() { stderr } else { stdout };
        Err(anyhow!(
            "{}",
            if detail.is_empty() {
                "git 命令执行失败".to_string()
            } else {
                detail
            }
        ))
    }
}

pub fn git_stage_file(work_dir: &Path, rel_path: &str) -> Result<()> {
    let rel = validate_git_rel_path(rel_path)?;
    run_git_checked(work_dir, &["add", "--", &rel])?;
    Ok(())
}

pub fn git_stage_paths(work_dir: &Path, rel_paths: &[String]) -> Result<()> {
    let mut validated = Vec::with_capacity(rel_paths.len());
    for p in rel_paths {
        validated.push(validate_git_rel_path(p)?);
    }
    if validated.is_empty() {
        return Ok(());
    }
    let mut args: Vec<&str> = Vec::with_capacity(validated.len() + 2);
    args.push("add");
    args.push("--");
    for p in &validated {
        args.push(p.as_str());
    }
    run_git_checked(work_dir, &args)?;
    Ok(())
}

pub fn git_stage_all(work_dir: &Path) -> Result<()> {
    run_git_checked(work_dir, &["add", "-A"])?;
    Ok(())
}

pub fn git_unstage_file(work_dir: &Path, rel_path: &str) -> Result<()> {
    let rel = validate_git_rel_path(rel_path)?;
    if run_git_checked(work_dir, &["restore", "--staged", "--", &rel]).is_ok() {
        return Ok(());
    }
    if run_git_checked(work_dir, &["reset", "HEAD", "--", &rel]).is_ok() {
        return Ok(());
    }
    // Unborn branch fallback (no HEAD commit yet)
    run_git_checked(work_dir, &["rm", "--cached", "-f", "--", &rel])?;
    Ok(())
}

pub fn git_unstage_all(work_dir: &Path) -> Result<()> {
    if run_git_checked(work_dir, &["reset", "HEAD", "--"]).is_ok() {
        return Ok(());
    }
    run_git_checked(work_dir, &["rm", "-r", "--cached", "-f", "--", "."])?;
    Ok(())
}

pub fn git_discard_file(work_dir: &Path, rel_path: &str, is_untracked: bool) -> Result<()> {
    let rel = validate_git_rel_path(rel_path)?;
    if is_untracked {
        // Double-check workspace boundary before removing untracked files/dirs.
        let _ = resolve_safe_path(work_dir, &rel)?;
        run_git_checked(work_dir, &["clean", "-fd", "--", &rel])?;
        return Ok(());
    }
    if run_git_checked(work_dir, &["restore", "--worktree", "--", &rel]).is_ok() {
        return Ok(());
    }
    run_git_checked(work_dir, &["checkout", "--", &rel])?;
    Ok(())
}

pub fn git_commit(work_dir: &Path, message: &str) -> Result<String> {
    let msg = message.trim();
    if msg.is_empty() {
        return Err(anyhow!("请输入提交说明 (Commit Message)"));
    }
    let output = run_git_checked(work_dir, &["commit", "-m", msg])?;
    let first_line = output.lines().next().unwrap_or("提交成功").trim().to_string();
    Ok(first_line)
}

// ============================================================================
// Local Listening Port Scanner (`lsof -nP -iTCP -sTCP:LISTEN -F pcn`)
// ============================================================================

/// Parses `lsof -nP -iTCP -sTCP:LISTEN -F pcn` machine-readable output into deduplicated,
/// port-ascending `ListeningPort` entries (preferring IPv4/wildcard addresses when a port binds
/// both IPv4 and IPv6).
pub fn parse_lsof_listening_output(raw: &str) -> Vec<ListeningPort> {
    let mut cur_pid: u32 = 0;
    let mut cur_proc = String::new();
    let mut dedup: BTreeMap<u16, ListeningPort> = BTreeMap::new();

    for line in raw.lines() {
        let mut chars = line.chars();
        let Some(tag) = chars.next() else {
            continue;
        };
        let rest = chars.as_str().trim();
        match tag {
            'p' => {
                cur_pid = rest.parse::<u32>().unwrap_or(0);
                cur_proc.clear();
            }
            'c' => {
                cur_proc = rest.to_string();
            }
            'n' => {
                // Strip optional " (LISTEN)" suffix if ever present
                let endpoint = rest.split_whitespace().next().unwrap_or(rest);
                if let Some((host, port_str)) = endpoint.rsplit_once(':') {
                    if let Ok(port) = port_str.parse::<u16>() {
                        if port == 0 {
                            continue;
                        }
                        let addr = if host.is_empty() {
                            "*".to_string()
                        } else {
                            host.to_string()
                        };
                        let process = if cur_proc.is_empty() {
                            "unknown".to_string()
                        } else {
                            cur_proc.clone()
                        };
                        let candidate = ListeningPort {
                            port,
                            pid: cur_pid,
                            process,
                            addr,
                        };
                        match dedup.get_mut(&port) {
                            None => {
                                dedup.insert(port, candidate);
                            }
                            Some(existing) => {
                                // Prefer IPv4/wildcard over IPv6 bracketed address for display clarity.
                                if existing.addr.starts_with('[') && !candidate.addr.starts_with('[')
                                {
                                    *existing = candidate;
                                }
                            }
                        }
                    }
                }
            }
            _ => {}
        }
    }

    dedup.into_values().collect()
}

/// Scans currently listening local TCP ports on macOS / Linux using non-resolving `lsof`.
/// Intended to be invoked on a background executor thread so UI never blocks.
pub fn scan_listening_ports() -> Vec<ListeningPort> {
    #[cfg(unix)]
    {
        for bin in ["/usr/sbin/lsof", "lsof"] {
            if let Ok(out) = Command::new(bin)
                .args(["-nP", "-iTCP", "-sTCP:LISTEN", "-F", "pcn"])
                .output()
            {
                if out.status.success() || !out.stdout.is_empty() {
                    let text = String::from_utf8_lossy(&out.stdout);
                    return parse_lsof_listening_output(&text);
                }
            }
        }
        Vec::new()
    }
    #[cfg(not(unix))]
    {
        Vec::new()
    }
}

/// Collapses multi-line text into a single whitespace-normalized preview line capped at `max_chars`.
pub fn collapse_single_line(raw: &str, max_chars: usize) -> String {
    let normalized = raw.split_whitespace().collect::<Vec<_>>().join(" ");
    if max_chars == 0 {
        return String::new();
    }
    let mut chars = normalized.chars();
    let prefix: String = chars.by_ref().take(max_chars).collect();
    if chars.next().is_some() {
        format!("{prefix}…")
    } else {
        prefix
    }
}

// ============================================================================
// Bounded RFC-4180 CSV / TSV Table Parser Helper
// ============================================================================

#[derive(Debug, Clone, PartialEq, Eq)]
#[allow(dead_code)]
pub struct CsvTableData {
    pub headers: Vec<String>,
    pub rows: Vec<Vec<String>>,
    pub truncated_rows: bool,
    pub delimiter: char,
}

#[allow(dead_code)]
fn parse_delimited_line(line: &str, delimiter: char, max_cols: usize) -> Vec<String> {
    let mut fields = Vec::new();
    let mut buf = String::new();
    let mut in_quotes = false;
    let mut chars = line.chars().peekable();

    while let Some(ch) = chars.next() {
        if in_quotes {
            if ch == '"' {
                if chars.peek() == Some(&'"') {
                    chars.next();
                    buf.push('"');
                } else {
                    in_quotes = false;
                }
            } else {
                buf.push(ch);
            }
        } else if ch == '"' && buf.is_empty() {
            in_quotes = true;
        } else if ch == delimiter {
            fields.push(std::mem::take(&mut buf));
            if fields.len() >= max_cols {
                return fields;
            }
        } else {
            buf.push(ch);
        }
    }
    if fields.len() < max_cols {
        fields.push(buf);
    }
    fields
}

/// Parses CSV or TSV text into a bounded structured table (safe against huge files).
#[allow(dead_code)]
pub fn parse_csv_table(
    text: &str,
    is_tsv: bool,
    max_rows: usize,
    max_cols: usize,
) -> CsvTableData {
    let delimiter = if is_tsv { '\t' } else { ',' };
    let max_cols = max_cols.max(1);
    let mut lines = text.lines().filter(|l| !l.trim().is_empty());

    let Some(header_line) = lines.next() else {
        return CsvTableData {
            headers: Vec::new(),
            rows: Vec::new(),
            truncated_rows: false,
            delimiter,
        };
    };

    let mut headers = parse_delimited_line(header_line.trim_end_matches('\r'), delimiter, max_cols);
    let mut col_count = headers.len().max(1);
    let mut rows = Vec::new();
    let mut truncated_rows = false;

    for raw_line in lines {
        if rows.len() >= max_rows {
            truncated_rows = true;
            break;
        }
        let row = parse_delimited_line(raw_line.trim_end_matches('\r'), delimiter, max_cols);
        col_count = col_count.max(row.len()).min(max_cols);
        rows.push(row);
    }

    headers.resize_with(col_count, String::new);
    for row in &mut rows {
        row.resize_with(col_count, String::new);
    }

    CsvTableData {
        headers,
        rows,
        truncated_rows,
        delimiter,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::theme::ThemeId;
    use gpui::WindowAppearance;

    #[test]
    fn test_safe_path_rejects_traversal_and_symlink_escape() {
        let tmp = tempfile::tempdir().unwrap();
        let outside = tmp.path().join("outside.txt");
        let root = tmp.path().join("workspace");
        std::fs::create_dir_all(root.join("src")).unwrap();
        std::fs::write(&outside, "secret").unwrap();
        std::fs::write(root.join("src/lib.rs"), "pub fn ok() {}\n").unwrap();
        #[cfg(unix)]
        std::os::unix::fs::symlink(&outside, root.join("escape.txt")).unwrap();

        assert!(resolve_safe_path(&root, "src/lib.rs").is_ok());
        assert!(resolve_safe_path(&root, "../outside.txt").is_err());
        assert!(resolve_safe_path(&root, "/etc/passwd").is_err());
        #[cfg(unix)]
        assert!(resolve_safe_path(&root, "escape.txt").is_err());
    }

    #[test]
    fn test_syntect_highlight_and_markdown_and_image_decode() {
        let palette = ThemeId::HiveDark.resolve(WindowAppearance::Dark);
        let (lang, lines) = highlight_code("fn main() { println!(\"hi\"); }\n", "rs", &palette);
        assert!(lang.to_lowercase().contains("rust"));
        assert_eq!(lines.len(), 1);
        assert!(!lines[0].spans.is_empty());

        let md = "---\ntitle: Hive Docs\n---\n\n# 标题 **粗体**\n\n段落一\n续行 `code` 与 [链接](https://example.com) 及 ~~删除~~。\n\n> [!TIP]\n> 提示内容\n\n| 列A | 列B |\n| :--- | ---: |\n| **值1** | `42` |\n\n- [x] 已完成任务\n  - 嵌套子项\n\n```rs\nlet x = 1;\n```\n";
        let doc = parse_markdown_document(md, None, None, &palette);
        assert_eq!(doc.toc.len(), 1);
        assert_eq!(doc.toc[0].level, 1);
        assert!(doc.blocks.iter().any(|b| matches!(b, MarkdownBlock::Frontmatter(_))));
        assert!(doc.blocks.iter().any(|b| matches!(b, MarkdownBlock::Table { rows, .. } if rows.len() == 1)));
        assert!(doc.blocks.iter().any(|b| matches!(b, MarkdownBlock::Quote { callout: Some(CalloutKind::Tip), .. })));
        assert!(doc.blocks.iter().any(|b| matches!(b, MarkdownBlock::List(items) if items.len() == 2 && items[0].checked == Some(true) && items[1].indent == 1)));
        assert!(doc.blocks.iter().any(|b| matches!(b, MarkdownBlock::CodeBlock { raw_code, .. } if raw_code.contains("let x = 1;"))));

        // Inline spans must be strictly ascending, non-overlapping, and on UTF-8 char boundaries.
        let inline = parse_markdown_inline("中文**加粗**与`行内代码`和[Hive](https://hive.dev)~~旧~~");
        let mut prev_end = 0usize;
        for sp in &inline.spans {
            assert!(sp.range.start < sp.range.end);
            assert!(sp.range.start >= prev_end);
            assert!(inline.text.is_char_boundary(sp.range.start));
            assert!(inline.text.is_char_boundary(sp.range.end));
            prev_end = sp.range.end;
        }
        assert_eq!(inline.spans.len(), 4);

        // Generate a real 2x2 PNG and verify GPU RenderImage decoding.
        let tmp = tempfile::tempdir().unwrap();
        let img_path = tmp.path().join("tiny.png");
        let img = image::RgbaImage::from_pixel(2, 2, image::Rgba([45, 212, 191, 255]));
        img.save(&img_path).unwrap();
        let (ri, w, h) = decode_render_image(&img_path).unwrap();
        assert_eq!((w, h), (2, 2));
        assert!(ri.as_bytes(0).is_some());
    }

    #[test]
    fn test_expanded_file_tree_arbitrary_depth_and_large_sibling_isolation() {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path();
        // Create a huge sibling directory alphabetically before `src` with 1500 files
        let big_dir = root.join("aaa_massive");
        std::fs::create_dir_all(&big_dir).unwrap();
        for idx in 0..1500 {
            std::fs::write(big_dir.join(format!("f_{idx:04}.txt")), "x").unwrap();
        }
        // Create a 6-level deeply nested file under desktop/hive-gpui/src/a/b/c/deep.rs
        let deep_dir = root.join("desktop/hive-gpui/src/a/b/c");
        std::fs::create_dir_all(&deep_dir).unwrap();
        std::fs::write(deep_dir.join("deep.rs"), "pub fn deep() {}\n").unwrap();

        // 1. Default unexpanded scan: only root entries (aaa_massive, desktop)
        let mut expanded = HashSet::new();
        let top = scan_file_tree_with_expanded(root, &expanded, false);
        let top_paths: Vec<&str> = top.iter().map(|e| e.rel_path.as_str()).collect();
        assert_eq!(top_paths, vec!["aaa_massive", "desktop"]);

        // 2. Expand desktop -> desktop/hive-gpui -> desktop/hive-gpui/src -> a -> b -> c
        for dir in [
            "desktop",
            "desktop/hive-gpui",
            "desktop/hive-gpui/src",
            "desktop/hive-gpui/src/a",
            "desktop/hive-gpui/src/a/b",
            "desktop/hive-gpui/src/a/b/c",
        ] {
            expanded.insert(dir.to_string());
        }
        let expanded_entries = scan_file_tree_with_expanded(root, &expanded, false);
        assert!(
            expanded_entries
                .iter()
                .any(|e| e.rel_path == "desktop/hive-gpui/src/a/b/c/deep.rs" && e.depth == 6),
            "deeply nested src file must be visible when expanded: {:?}",
            expanded_entries.iter().map(|e| &e.rel_path).collect::<Vec<_>>()
        );

        // 3. Search finds deeply nested file even when nothing is expanded
        let searched = scan_file_tree_for_search(root, "deep.rs", false);
        assert!(searched
            .iter()
            .any(|e| e.rel_path == "desktop/hive-gpui/src/a/b/c/deep.rs"));
    }

    #[test]
    fn test_git_grouping_and_status_map_with_dirty_ancestors() {
        let files = vec![
            GitFileStatus {
                code: "MM".into(),
                path: "src/workspace/right_inspector.rs".into(),
            },
            GitFileStatus {
                code: "A ".into(),
                path: "src/new_mod.rs".into(),
            },
            GitFileStatus {
                code: " D".into(),
                path: "old/deleted.txt".into(),
            },
            GitFileStatus {
                code: "??".into(),
                path: "docs/scratch.md".into(),
            },
            GitFileStatus {
                code: "R ".into(),
                path: "a.rs -> src/b.rs".into(),
            },
        ];

        let groups = group_git_changed_files(&files);
        assert_eq!(groups.staged.len(), 3);
        assert_eq!(groups.unstaged.len(), 2);
        assert_eq!(groups.untracked.len(), 1);
        assert_eq!(groups.untracked[0].badge, "U");
        assert_eq!(groups.staged[2].path, "src/b.rs");

        let (file_map, dirty_dirs) = build_git_status_map(&files);
        assert_eq!(
            file_map.get("src/workspace/right_inspector.rs"),
            Some(&GitBadgeKind::Modified)
        );
        assert_eq!(file_map.get("src/new_mod.rs"), Some(&GitBadgeKind::Added));
        assert_eq!(file_map.get("old/deleted.txt"), Some(&GitBadgeKind::Deleted));
        assert_eq!(file_map.get("docs/scratch.md"), Some(&GitBadgeKind::Untracked));
        assert_eq!(file_map.get("src/b.rs"), Some(&GitBadgeKind::Renamed));
        assert!(dirty_dirs.contains("src"));
        assert!(dirty_dirs.contains("src/workspace"));
        assert!(dirty_dirs.contains("old"));
        assert!(dirty_dirs.contains("docs"));

        // Verify C-style octal escaped UTF-8 path (e.g. "docs/中文.md") decodes faithfully.
        assert_eq!(
            normalize_git_status_path("\"docs/\\344\\270\\255\\346\\226\\207.md\""),
            "docs/中文.md"
        );
    }

    #[test]
    fn test_git_stage_unstage_discard_commit_in_linked_worktree() {
        let tmp = tempfile::tempdir().unwrap();
        let main_repo = tmp.path().join("main-repo");
        let linked_wt = tmp.path().join("linked-wt");
        std::fs::create_dir_all(&main_repo).unwrap();

        let run = |dir: &Path, args: &[&str]| {
            let st = Command::new("git")
                .arg("-C")
                .arg(dir)
                .args(args)
                .status()
                .unwrap();
            assert!(st.success(), "git {:?} failed", args);
        };

        run(&main_repo, &["init", "-b", "main"]);
        run(&main_repo, &["config", "user.email", "test@hive.local"]);
        run(&main_repo, &["config", "user.name", "Hive Test"]);
        std::fs::write(main_repo.join("hello.txt"), "v1\n").unwrap();
        run(&main_repo, &["add", "hello.txt"]);
        run(&main_repo, &["commit", "-m", "init"]);
        run(
            &main_repo,
            &[
                "worktree",
                "add",
                "-b",
                "feat/inspector-wt",
                linked_wt.to_str().unwrap(),
            ],
        );

        // Modify tracked file & create untracked file strictly inside linked worktree
        std::fs::write(linked_wt.join("hello.txt"), "v2\n").unwrap();
        std::fs::write(linked_wt.join("temp.txt"), "scratch\n").unwrap();

        // Reject traversal path
        assert!(git_stage_file(&linked_wt, "../outside.txt").is_err());
        assert!(git_discard_file(&linked_wt, "../outside.txt", true).is_err());

        // Stage + Unstage single file
        git_stage_file(&linked_wt, "hello.txt").unwrap();
        let ctx = crate::daemon_client::inspect_git_context_local(linked_wt.to_str().unwrap(), false);
        assert!(ctx.is_linked_worktree);
        assert_eq!(ctx.branch, "feat/inspector-wt");
        assert_eq!(ctx.staged_count, 1);

        git_unstage_file(&linked_wt, "hello.txt").unwrap();
        let ctx = crate::daemon_client::inspect_git_context_local(linked_wt.to_str().unwrap(), false);
        assert_eq!(ctx.staged_count, 0);
        assert_eq!(ctx.modified_count, 1);

        // Group-scoped stage: only stage hello.txt without staging untracked temp.txt
        git_stage_paths(&linked_wt, &["hello.txt".to_string()]).unwrap();
        let ctx = crate::daemon_client::inspect_git_context_local(linked_wt.to_str().unwrap(), false);
        assert_eq!(ctx.staged_count, 1);
        assert_eq!(ctx.untracked_count, 1);
        git_unstage_all(&linked_wt).unwrap();
        let ctx = crate::daemon_client::inspect_git_context_local(linked_wt.to_str().unwrap(), false);
        assert_eq!(ctx.staged_count, 0);

        // Discard untracked file
        git_discard_file(&linked_wt, "temp.txt", true).unwrap();
        assert!(!linked_wt.join("temp.txt").exists());

        // Discard tracked modification
        git_discard_file(&linked_wt, "hello.txt", false).unwrap();
        assert_eq!(std::fs::read_to_string(linked_wt.join("hello.txt")).unwrap(), "v1\n");

        // Stage all + Commit inside linked worktree (must not affect main repo branch!)
        std::fs::write(linked_wt.join("hello.txt"), "v3\n").unwrap();
        git_stage_all(&linked_wt).unwrap();
        assert!(git_commit(&linked_wt, "   ").is_err());
        let summary = git_commit(&linked_wt, "feat: update in linked wt").unwrap();
        assert!(!summary.is_empty());

        let ctx_wt = crate::daemon_client::inspect_git_context_local(linked_wt.to_str().unwrap(), false);
        assert_eq!(ctx_wt.branch, "feat/inspector-wt");
        assert_eq!(ctx_wt.head_subject, "feat: update in linked wt");
        assert_eq!(ctx_wt.dirty_total(), 0);

        let ctx_main = crate::daemon_client::inspect_git_context_local(main_repo.to_str().unwrap(), false);
        assert_eq!(ctx_main.branch, "main");
        assert_eq!(ctx_main.head_subject, "init");
    }

    #[test]
    fn test_filter_visible_tree_entries_collapse_and_search() {
        let entries = vec![
            FsTreeEntry {
                name: "src".into(),
                rel_path: "src".into(),
                is_dir: true,
                size: 0,
                depth: 0,
                ext: String::new(),
            },
            FsTreeEntry {
                name: "workspace".into(),
                rel_path: "src/workspace".into(),
                is_dir: true,
                size: 0,
                depth: 1,
                ext: String::new(),
            },
            FsTreeEntry {
                name: "right_inspector.rs".into(),
                rel_path: "src/workspace/right_inspector.rs".into(),
                is_dir: false,
                size: 100,
                depth: 2,
                ext: ".rs".into(),
            },
            FsTreeEntry {
                name: "README.md".into(),
                rel_path: "README.md".into(),
                is_dir: false,
                size: 50,
                depth: 0,
                ext: ".md".into(),
            },
        ];

        let mut collapsed = HashSet::new();
        collapsed.insert("src".to_string());
        let vis = filter_visible_tree_entries(&entries, &collapsed, "");
        let paths: Vec<&str> = vis.iter().map(|e| e.rel_path.as_str()).collect();
        assert_eq!(paths, vec!["src", "README.md"]);

        // Search ignores collapsed state and keeps ancestor directories
        let searched = filter_visible_tree_entries(&entries, &collapsed, "inspector");
        let search_paths: Vec<&str> = searched.iter().map(|e| e.rel_path.as_str()).collect();
        assert_eq!(
            search_paths,
            vec!["src", "src/workspace", "src/workspace/right_inspector.rs"]
        );

        let all_dirs = collect_all_dir_paths(&entries);
        assert!(all_dirs.contains("src"));
        assert!(all_dirs.contains("src/workspace"));
        assert_eq!(all_dirs.len(), 2);
    }

    #[test]
    fn test_parse_lsof_listening_output_ipv4_ipv6_dedup_and_sort() {
        let sample = "\
p1234
cnode
n[::1]:5173
n127.0.0.1:5173
p2000
cpython3
n*:8000
p2002
cpython3
n*:8000
p999
chived
n127.0.0.1:3000 (LISTEN)
p2001
cbad
nno-colon
n127.0.0.1:0
";
        let ports = parse_lsof_listening_output(sample);
        assert_eq!(ports.len(), 3);
        assert_eq!(
            ports[0],
            ListeningPort {
                port: 3000,
                pid: 999,
                process: "hived".into(),
                addr: "127.0.0.1".into(),
            }
        );
        assert_eq!(ports[1].port, 5173);
        assert_eq!(ports[1].pid, 1234);
        assert_eq!(ports[1].process, "node");
        assert_eq!(ports[1].addr, "127.0.0.1");
        assert_eq!(ports[2].port, 8000);
        assert_eq!(ports[2].addr, "*");
    }

    #[test]
    fn test_parse_csv_table_quotes_tsv_and_bounds() {
        let csv = "name,role,note\n\"coord\",\"lead\",\"hello, \"\"hive\"\"\"\n\"agy\",\"worker\",\"ok\"\n\"extra\",\"worker\",\"skip\"\n";
        let tbl = parse_csv_table(csv, false, 2, 10);
        assert_eq!(tbl.headers, vec!["name", "role", "note"]);
        assert_eq!(tbl.rows.len(), 2);
        assert_eq!(tbl.rows[0], vec!["coord", "lead", "hello, \"hive\""]);
        assert!(tbl.truncated_rows);

        let tsv = "col1\tcol2\nv1\tv2\n";
        let ttbl = parse_csv_table(tsv, true, 10, 10);
        assert_eq!(ttbl.delimiter, '\t');
        assert_eq!(ttbl.headers, vec!["col1", "col2"]);
        assert_eq!(ttbl.rows, vec![vec!["v1", "v2"]]);
        assert!(!ttbl.truncated_rows);
    }

    #[test]
    fn test_collapse_single_line_and_split_path() {
        assert_eq!(
            collapse_single_line("  line1\n\t  line2\r\nline3  ", 64),
            "line1 line2 line3"
        );
        assert_eq!(collapse_single_line("abcdef", 4), "abcd…");
        assert_eq!(
            split_dir_and_filename("src/workspace/right_inspector.rs"),
            ("right_inspector.rs", "src/workspace")
        );
        assert_eq!(split_dir_and_filename("Cargo.toml"), ("Cargo.toml", ""));
    }

    #[test]
    fn test_parent_dir_join_abs_and_file_badges() {
        assert_eq!(
            parent_dir_of("/tmp/repo", "src/main.rs", false),
            "/tmp/repo/src"
        );
        assert_eq!(parent_dir_of("/tmp/repo", "src", true), "/tmp/repo/src");
        assert_eq!(
            join_abs_path("/tmp/repo", "src/main.rs"),
            "/tmp/repo/src/main.rs"
        );
        assert_eq!(join_abs_path("/tmp/repo", "."), "/tmp/repo");

        let rs = FsTreeEntry {
            name: "lib.rs".into(),
            rel_path: "src/lib.rs".into(),
            is_dir: false,
            size: 10,
            depth: 1,
            ext: ".rs".into(),
        };
        assert_eq!(file_type_badge(&rs), ("RS", FileBadgeTone::Warning));

        let docker = FsTreeEntry {
            name: "Dockerfile".into(),
            rel_path: "Dockerfile".into(),
            is_dir: false,
            size: 10,
            depth: 0,
            ext: String::new(),
        };
        assert_eq!(file_type_badge(&docker), ("DK", FileBadgeTone::Info));
    }

    #[test]
    fn test_git_unstage_on_unborn_repo_and_discard_untracked_dir() {
        let tmp = tempfile::tempdir().unwrap();
        let repo = tmp.path().join("fresh-repo");
        std::fs::create_dir_all(repo.join("tmp_dir")).unwrap();
        let st = Command::new("git")
            .arg("-C")
            .arg(&repo)
            .args(["init", "-b", "main"])
            .status()
            .unwrap();
        assert!(st.success());

        std::fs::write(repo.join("first.txt"), "hello\n").unwrap();
        std::fs::write(repo.join("tmp_dir/junk.log"), "junk\n").unwrap();

        // Stage then unstage before any commit exists (unborn HEAD)
        git_stage_file(&repo, "first.txt").unwrap();
        git_unstage_file(&repo, "first.txt").unwrap();
        let ctx = crate::daemon_client::inspect_git_context_local(repo.to_str().unwrap(), false);
        assert_eq!(ctx.staged_count, 0);
        assert!(ctx.untracked_count >= 1);

        // Discard untracked directory safely
        git_discard_file(&repo, "tmp_dir", true).unwrap();
        assert!(!repo.join("tmp_dir").exists());
    }

    #[test]
    fn test_scan_child_repos_local_ignores_plain_non_git_subfolders() {
        let tmp = tempfile::tempdir().unwrap();
        std::fs::create_dir_all(tmp.path().join("assets")).unwrap();
        std::fs::create_dir_all(tmp.path().join("src")).unwrap();
        std::fs::create_dir_all(tmp.path().join("backend-api/.git")).unwrap();
        std::fs::create_dir_all(tmp.path().join("mobile-app/.git")).unwrap();

        let repos = scan_child_repos_local(tmp.path());
        let names: Vec<&str> = repos.iter().map(|r| r.name.as_str()).collect();
        assert_eq!(names, vec!["backend-api", "mobile-app"]);
        assert!(repos.iter().all(|r| r.is_git));
    }

    #[test]
    fn test_scan_child_repos_local_returns_empty_for_standalone_git_repo() {
        let tmp = tempfile::tempdir().unwrap();
        std::fs::create_dir_all(tmp.path().join(".git")).unwrap();
        for dir in ["assets", "docs", "scripts", "src", "tests"] {
            std::fs::create_dir_all(tmp.path().join(dir)).unwrap();
        }
        let repos = scan_child_repos_local(tmp.path());
        assert!(repos.is_empty());
    }

    #[test]
    fn test_scan_child_entries_local_lists_git_and_folders_for_outer_dir_only() {
        let outer = tempfile::tempdir().unwrap();
        std::fs::create_dir_all(outer.path().join("api-py/.git")).unwrap();
        std::fs::create_dir_all(outer.path().join("docs")).unwrap();
        std::fs::create_dir_all(outer.path().join("node_modules")).unwrap();
        std::fs::create_dir_all(outer.path().join(".hidden")).unwrap();

        let entries = scan_child_entries_local(outer.path());
        assert_eq!(entries.len(), 2);
        assert_eq!(entries[0].name, "api-py");
        assert!(entries[0].is_git);
        assert_eq!(entries[1].name, "docs");
        assert!(!entries[1].is_git);

        // Once outer itself has `.git`, it is a standalone repo -> must return empty.
        std::fs::create_dir_all(outer.path().join(".git")).unwrap();
        assert!(scan_child_entries_local(outer.path()).is_empty());
    }
}
