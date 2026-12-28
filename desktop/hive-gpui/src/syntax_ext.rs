use gpui::{Hsla, Rgba};
use parking_lot::Mutex;
use std::collections::HashMap;
use std::path::Path;
use std::sync::OnceLock;
use syntect::easy::HighlightLines;
use syntect::highlighting::{Theme, ThemeSet};
use syntect::parsing::{SyntaxReference, SyntaxSet};

use crate::fs_browser::{HighlightSpan, HighlightedLine};
use crate::theme::ThemePalette;

const MAX_HIGHLIGHT_LINES: usize = 4000;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CustomLang {
    Swift,
    Kotlin,
    TypeScript,
    Tsx,
    Vue,
    Dart,
    Toml,
    Dockerfile,
    Protobuf,
    GraphQl,
    Scss,
    Ini,
    Zig,
}

impl CustomLang {
    pub fn display_name(self) -> &'static str {
        match self {
            Self::Swift => "Swift",
            Self::Kotlin => "Kotlin",
            Self::TypeScript => "TypeScript",
            Self::Tsx => "TypeScript JSX",
            Self::Vue => "Vue",
            Self::Dart => "Dart",
            Self::Toml => "TOML",
            Self::Dockerfile => "Dockerfile",
            Self::Protobuf => "Protocol Buffers",
            Self::GraphQl => "GraphQL",
            Self::Scss => "SCSS",
            Self::Ini => "INI / Env",
            Self::Zig => "Zig",
        }
    }

    fn supports_slash_comments(self) -> bool {
        !matches!(self, Self::Toml | Self::Dockerfile | Self::GraphQl | Self::Ini)
    }

    fn supports_block_comments(self) -> bool {
        matches!(
            self,
            Self::Swift
                | Self::Kotlin
                | Self::TypeScript
                | Self::Tsx
                | Self::Vue
                | Self::Dart
                | Self::Protobuf
                | Self::Scss
        )
    }

    fn supports_nested_block_comments(self) -> bool {
        matches!(self, Self::Swift | Self::Kotlin)
    }

    fn supports_hash_comments(self) -> bool {
        matches!(self, Self::Toml | Self::Dockerfile | Self::GraphQl | Self::Ini)
    }

    fn supports_single_quote_string(self) -> bool {
        matches!(
            self,
            Self::TypeScript
                | Self::Tsx
                | Self::Vue
                | Self::Dart
                | Self::Toml
                | Self::Dockerfile
                | Self::Scss
                | Self::Ini
                | Self::Kotlin
                | Self::Zig
        )
    }

    fn supports_backtick_string(self) -> bool {
        matches!(self, Self::TypeScript | Self::Tsx | Self::Vue)
    }

    fn supports_triple_double_string(self) -> bool {
        matches!(
            self,
            Self::Swift | Self::Kotlin | Self::Dart | Self::Toml | Self::GraphQl
        )
    }

    fn supports_triple_single_string(self) -> bool {
        matches!(self, Self::Dart | Self::Toml)
    }

    fn supports_html_tags(self) -> bool {
        matches!(self, Self::Tsx | Self::Vue)
    }

    fn supports_at_annotations(self) -> bool {
        matches!(
            self,
            Self::Swift
                | Self::Kotlin
                | Self::TypeScript
                | Self::Tsx
                | Self::Dart
                | Self::GraphQl
                | Self::Scss
                | Self::Zig
        )
    }

    fn supports_dollar_vars(self) -> bool {
        matches!(
            self,
            Self::Scss | Self::Dockerfile | Self::Ini | Self::GraphQl
        )
    }

    fn supports_hash_colors(self) -> bool {
        matches!(self, Self::Scss | Self::Vue)
    }
}

enum SyntaxTarget<'a> {
    Custom(CustomLang),
    Syntect(&'a SyntaxReference),
}

#[derive(Debug, Clone, Copy)]
struct SyntaxColors {
    plain: Hsla,
    comment: Hsla,
    string: Hsla,
    escape: Hsla,
    keyword: Hsla,
    type_name: Hsla,
    func_name: Hsla,
    number: Hsla,
    constant: Hsla,
    attribute: Hsla,
    tag: Hsla,
    variable: Hsla,
    operator: Hsla,
}

static COLOR_CACHE: OnceLock<Mutex<HashMap<String, SyntaxColors>>> = OnceLock::new();

fn syntect_color_to_hsla(c: syntect::highlighting::Color) -> Hsla {
    Rgba {
        r: c.r as f32 / 255.0,
        g: c.g as f32 / 255.0,
        b: c.b as f32 / 255.0,
        a: c.a as f32 / 255.0,
    }
    .into()
}

/// Samples exact token colors from the active `syntect` theme using a tiny built-in Rust probe
/// so custom-highlighted languages match built-in `syntect` languages 1:1 across all themes.
fn extract_theme_colors(ss: &SyntaxSet, theme: &Theme, palette: &ThemePalette) -> SyntaxColors {
    let cache = COLOR_CACHE.get_or_init(|| Mutex::new(HashMap::new()));
    let key = palette.syntect_theme.to_string();
    if let Some(hit) = cache.lock().get(&key).copied() {
        return hit;
    }

    let mut colors = SyntaxColors {
        plain: palette.text_primary,
        comment: palette.text_muted,
        string: palette.success,
        escape: palette.accent,
        keyword: palette.accent,
        type_name: palette.warning,
        func_name: palette.accent,
        number: palette.warning,
        constant: palette.danger,
        attribute: palette.warning,
        tag: palette.danger,
        variable: palette.accent,
        operator: palette.text_secondary,
    };

    if let Some(rs_syn) = ss.find_syntax_by_extension("rs") {
        let probe = concat!(
            "// comment_tok\n",
            "#[derive(Debug)]\n",
            "pub struct MyType { field: i32 }\n",
            "fn demo_fn() -> bool { let s = \"str\\n\"; let n = 42; true }\n",
        );
        let mut h = HighlightLines::new(rs_syn, theme);
        for line in probe.lines() {
            let mut with_nl = String::with_capacity(line.len() + 1);
            with_nl.push_str(line);
            with_nl.push('\n');
            if let Ok(ranges) = h.highlight_line(&with_nl, ss) {
                for (style, part) in ranges {
                    let t = part.trim();
                    let hsla = syntect_color_to_hsla(style.foreground);
                    if t.starts_with("//") {
                        colors.comment = hsla;
                    } else if t == "pub" || t == "let" || t == "struct" {
                        colors.keyword = hsla;
                    } else if t == "MyType" || t == "i32" || t == "bool" {
                        colors.type_name = hsla;
                    } else if t == "demo_fn" {
                        colors.func_name = hsla;
                    } else if t == "str" {
                        colors.string = hsla;
                    } else if t == "\\n" {
                        colors.escape = hsla;
                    } else if t == "42" {
                        colors.number = hsla;
                    } else if t == "true" {
                        colors.constant = hsla;
                    } else if t == "derive" {
                        colors.attribute = hsla;
                    } else if t == "field" {
                        colors.variable = hsla;
                    } else if t == "->" {
                        colors.operator = hsla;
                    }
                }
            }
        }
    }

    if let Some(html_syn) = ss.find_syntax_by_extension("html") {
        let mut h = HighlightLines::new(html_syn, theme);
        if let Ok(ranges) = h.highlight_line("<div class=\"a\"></div>\n", ss) {
            for (style, part) in ranges {
                let t = part.trim();
                let hsla = syntect_color_to_hsla(style.foreground);
                if t == "div" {
                    colors.tag = hsla;
                } else if t == "class" {
                    colors.attribute = hsla;
                }
            }
        }
    }

    cache.lock().insert(key, colors);
    colors
}

/// Unified entry point for syntax highlighting: uses native multi-language lexers for modern
/// languages absent from `syntect`'s default pack and `syntect` for all built-in languages.
pub fn highlight_code_extended(
    text: &str,
    ext_or_path: &str,
    palette: &ThemePalette,
    ss: &SyntaxSet,
    ts: &ThemeSet,
) -> (String, Vec<HighlightedLine>) {
    let theme = ts
        .themes
        .get(palette.syntect_theme)
        .or_else(|| ts.themes.values().next())
        .expect("syntect default themes");

    match classify_target(ss, ext_or_path, text.lines().next()) {
        SyntaxTarget::Custom(lang) => {
            let colors = extract_theme_colors(ss, theme, palette);
            let lines = highlight_custom_lang(text, lang, &colors);
            (lang.display_name().to_string(), lines)
        }
        SyntaxTarget::Syntect(syntax) => {
            let mut h = HighlightLines::new(syntax, theme);
            let mut lines = Vec::new();
            for (idx, raw_line) in text.lines().take(MAX_HIGHLIGHT_LINES).enumerate() {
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
                            Some(HighlightSpan {
                                text: clean.to_string(),
                                color: syntect_color_to_hsla(style.foreground),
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
    }
}

fn classify_target<'a>(
    ss: &'a SyntaxSet,
    hint: &str,
    first_line: Option<&str>,
) -> SyntaxTarget<'a> {
    let trimmed = hint.trim();
    if !trimmed.is_empty() {
        let lower_full = trimmed.to_ascii_lowercase();
        let file_name = Path::new(&lower_full)
            .file_name()
            .and_then(|s| s.to_str())
            .unwrap_or(&lower_full);

        // 1. Special filenames & compound suffixes (e.g. `Dockerfile.fc`, `.env.prod`, `Podfile`).
        if let Some(target) = match_special_filename(ss, file_name) {
            return target;
        }

        // 2. Extension or raw language token (from file path or Markdown fence).
        let ext_or_token = Path::new(file_name)
            .extension()
            .and_then(|e| e.to_str())
            .unwrap_or(file_name.trim_start_matches('.'));

        if let Some(custom) = match_custom_lang_token(ext_or_token) {
            return SyntaxTarget::Custom(custom);
        }

        if let Some(alias) = map_builtin_alias(ext_or_token) {
            if let Some(syn) = lookup_syntect(ss, alias) {
                return SyntaxTarget::Syntect(syn);
            }
        }

        if let Some(syn) = lookup_syntect(ss, ext_or_token) {
            return SyntaxTarget::Syntect(syn);
        }
        if ext_or_token != file_name {
            if let Some(custom) = match_custom_lang_token(file_name) {
                return SyntaxTarget::Custom(custom);
            }
            if let Some(syn) = lookup_syntect(ss, file_name) {
                return SyntaxTarget::Syntect(syn);
            }
        }
    }

    // 3. Shebang / first-line fallback for extensionless scripts.
    if let Some(line) = first_line {
        let first = line.trim();
        if first.starts_with("#!") {
            let lower = first.to_ascii_lowercase();
            if lower.contains("swift") {
                return SyntaxTarget::Custom(CustomLang::Swift);
            }
            if lower.contains("deno") || lower.contains("bun") || lower.contains("ts-node") {
                return SyntaxTarget::Custom(CustomLang::TypeScript);
            }
            if let Some(syn) = ss.find_syntax_by_first_line(first) {
                return SyntaxTarget::Syntect(syn);
            }
            if lower.contains("python") {
                if let Some(syn) = lookup_syntect(ss, "py") {
                    return SyntaxTarget::Syntect(syn);
                }
            } else if lower.contains("bash") || lower.contains("zsh") || lower.contains("/sh") {
                if let Some(syn) = lookup_syntect(ss, "sh") {
                    return SyntaxTarget::Syntect(syn);
                }
            }
        }
    }

    SyntaxTarget::Syntect(ss.find_syntax_plain_text())
}

fn lookup_syntect<'a>(ss: &'a SyntaxSet, token: &str) -> Option<&'a SyntaxReference> {
    let clean = token.trim().trim_start_matches('.');
    if clean.is_empty() {
        return None;
    }
    ss.find_syntax_by_extension(clean)
        .or_else(|| ss.find_syntax_by_token(clean))
        .or_else(|| ss.find_syntax_by_name(clean))
}

fn match_special_filename<'a>(ss: &'a SyntaxSet, file_name: &str) -> Option<SyntaxTarget<'a>> {
    if file_name == "dockerfile"
        || file_name.starts_with("dockerfile.")
        || file_name.ends_with(".dockerfile")
    {
        return Some(SyntaxTarget::Custom(CustomLang::Dockerfile));
    }
    if file_name == ".env"
        || file_name.starts_with(".env.")
        || file_name.ends_with(".env")
        || matches!(
            file_name,
            ".gitignore"
                | ".dockerignore"
                | ".npmignore"
                | ".npmrc"
                | ".yarnrc"
                | ".editorconfig"
                | ".gitconfig"
        )
    {
        return Some(SyntaxTarget::Custom(CustomLang::Ini));
    }
    if matches!(file_name, "cargo.lock" | "poetry.lock" | "uv.lock") {
        return Some(SyntaxTarget::Custom(CustomLang::Toml));
    }
    if matches!(
        file_name,
        "makefile" | "gnumakefile" | "justfile" | "cmakelists.txt"
    ) || file_name.ends_with(".mk")
        || file_name.ends_with(".cmake")
    {
        return lookup_syntect(ss, "Makefile").map(SyntaxTarget::Syntect);
    }
    if matches!(
        file_name,
        ".zshrc"
            | ".bashrc"
            | ".zprofile"
            | ".bash_profile"
            | ".profile"
            | ".zshenv"
            | ".bash_aliases"
    ) {
        return lookup_syntect(ss, "sh").map(SyntaxTarget::Syntect);
    }
    if matches!(
        file_name,
        "podfile"
            | "fastfile"
            | "appfile"
            | "matchfile"
            | "gymfile"
            | "scanfile"
            | "gemfile"
            | "rakefile"
            | "vagrantfile"
            | "brewfile"
    ) || file_name.ends_with(".podspec")
    {
        return lookup_syntect(ss, "rb").map(SyntaxTarget::Syntect);
    }
    if file_name == "jenkinsfile" || file_name.ends_with(".gradle") {
        return lookup_syntect(ss, "java").map(SyntaxTarget::Syntect);
    }
    if matches!(file_name, "go.mod" | "go.sum" | "go.work") {
        return lookup_syntect(ss, "go").map(SyntaxTarget::Syntect);
    }
    None
}

fn match_custom_lang_token(token: &str) -> Option<CustomLang> {
    match token {
        "swift" => Some(CustomLang::Swift),
        "kt" | "kts" | "kotlin" => Some(CustomLang::Kotlin),
        "ts" | "mts" | "cts" | "uts" | "typescript" => Some(CustomLang::TypeScript),
        "tsx" | "jsx" => Some(CustomLang::Tsx),
        "vue" | "nvue" | "uvue" | "svelte" | "astro" => Some(CustomLang::Vue),
        "dart" => Some(CustomLang::Dart),
        "toml" => Some(CustomLang::Toml),
        "dockerfile" | "docker" => Some(CustomLang::Dockerfile),
        "proto" | "protobuf" => Some(CustomLang::Protobuf),
        "graphql" | "gql" => Some(CustomLang::GraphQl),
        "scss" | "sass" | "less" => Some(CustomLang::Scss),
        "ini" | "cfg" | "conf" | "env" | "properties" | "editorconfig" => Some(CustomLang::Ini),
        "zig" => Some(CustomLang::Zig),
        _ => None,
    }
}

fn map_builtin_alias(ext: &str) -> Option<&'static str> {
    match ext {
        "js" | "mjs" | "cjs" | "wxs" | "javascript" => Some("js"),
        "json" | "jsonc" | "json5" | "arb" | "har" | "webmanifest" => Some("json"),
        "plist" | "storyboard" | "xib" | "xcscheme" | "xcworkspacedata" | "wxml" | "svg"
        | "csproj" | "props" | "targets" | "axml" => Some("xml"),
        "wxss" | "pcss" | "postcss" => Some("css"),
        "md" | "markdown" | "mdx" => Some("md"),
        "mm" | "objc++" | "objcpp" => Some("Objective-C++"),
        "m" | "objc" | "objective-c" => Some("Objective-C"),
        "h" | "hpp" | "hxx" | "hh" | "cc" | "cxx" | "cpp" | "c++" => Some("cpp"),
        "yml" | "yaml" => Some("yaml"),
        "py" | "pyi" | "pyw" | "python" => Some("py"),
        "rb" | "ruby" | "podspec" => Some("rb"),
        "rs" | "rust" => Some("rs"),
        "go" | "golang" => Some("go"),
        "sh" | "bash" | "zsh" | "shell" | "fish" | "ksh" => Some("sh"),
        "gradle" | "groovy" => Some("java"),
        "sql" | "psql" | "mysql" | "sqlite" => Some("sql"),
        "cs" | "csharp" => Some("cs"),
        "php" => Some("php"),
        "lua" => Some("lua"),
        "ex" | "exs" | "elixir" => Some("rb"),
        "diff" | "patch" => Some("diff"),
        _ => None,
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum MultiLineState {
    Normal,
    BlockComment { depth: usize },
    HtmlComment,
    TripleDoubleString,
    TripleSingleString,
    BacktickString,
}

fn push_span(spans: &mut Vec<HighlightSpan>, text: &str, color: Hsla) {
    if text.is_empty() {
        return;
    }
    if let Some(last) = spans.last_mut() {
        if last.color == color {
            last.text.push_str(text);
            return;
        }
    }
    spans.push(HighlightSpan {
        text: text.to_string(),
        color,
    });
}

fn is_ident_start(ch: char) -> bool {
    ch.is_ascii_alphabetic() || ch == '_' || ch == '$'
}

fn is_ident_continue(ch: char) -> bool {
    ch.is_ascii_alphanumeric() || ch == '_' || ch == '$'
}

fn highlight_custom_lang(
    text: &str,
    lang: CustomLang,
    colors: &SyntaxColors,
) -> Vec<HighlightedLine> {
    let mut state = MultiLineState::Normal;
    let mut out = Vec::new();

    for (idx, line) in text.lines().take(MAX_HIGHLIGHT_LINES).enumerate() {
        let mut spans = Vec::new();
        scan_line(line, lang, colors, &mut state, &mut spans);
        out.push(HighlightedLine {
            line_no: idx + 1,
            spans,
        });
    }
    out
}

fn scan_line(
    line: &str,
    lang: CustomLang,
    c: &SyntaxColors,
    state: &mut MultiLineState,
    spans: &mut Vec<HighlightSpan>,
) {
    let bytes = line.as_bytes();
    let len = bytes.len();
    let mut i = 0usize;

    // Fast line-level patterns when starting in Normal state (TOML/INI sections & keys, Dockerfile instructions)
    if *state == MultiLineState::Normal {
        let trimmed_start = line.trim_start();
        let lead = len - trimmed_start.len();

        if matches!(lang, CustomLang::Toml | CustomLang::Ini) {
            if trimmed_start.starts_with('#')
                || (lang == CustomLang::Ini && trimmed_start.starts_with(';'))
            {
                push_span(spans, line, c.comment);
                return;
            }
            if trimmed_start.starts_with('[') {
                if let Some(close_rel) = trimmed_start.rfind(']') {
                    push_span(spans, &line[..lead], c.plain);
                    push_span(spans, &trimmed_start[..=close_rel], c.type_name);
                    let rest = &trimmed_start[close_rel + 1..];
                    if !rest.is_empty() {
                        if let Some(cpos) = rest.find('#') {
                            push_span(spans, &rest[..cpos], c.plain);
                            push_span(spans, &rest[cpos..], c.comment);
                        } else {
                            push_span(spans, rest, c.plain);
                        }
                    }
                    return;
                }
            }
            // Match `export KEY = value` or `KEY = value`
            if let Some((key_end_abs, consumed_prefix)) = detect_key_eq_prefix(line, lead, lang) {
                if consumed_prefix > 0 {
                    push_span(spans, &line[..lead], c.plain);
                    push_span(spans, &line[lead..consumed_prefix], c.keyword);
                    let after_exp = consumed_prefix;
                    let ws_end = after_exp
                        + line[after_exp..]
                            .bytes()
                            .take_while(|b| *b == b' ' || *b == b'\t')
                            .count();
                    push_span(spans, &line[after_exp..ws_end], c.plain);
                    push_span(spans, &line[ws_end..key_end_abs], c.variable);
                } else {
                    push_span(spans, &line[..lead], c.plain);
                    push_span(spans, &line[lead..key_end_abs], c.variable);
                }
                i = key_end_abs;
            }
        } else if lang == CustomLang::Dockerfile {
            if trimmed_start.starts_with('#') {
                push_span(spans, line, c.comment);
                return;
            }
            let word_len = trimmed_start
                .bytes()
                .take_while(|b| b.is_ascii_alphabetic())
                .count();
            if word_len > 0 {
                let word = &trimmed_start[..word_len];
                if is_dockerfile_instruction(word) {
                    push_span(spans, &line[..lead], c.plain);
                    push_span(spans, word, c.keyword);
                    i = lead + word_len;
                }
            }
        }
    }

    while i < len {
        // 1. Handle active multi-line states first
        match *state {
            MultiLineState::BlockComment { depth } => {
                let mut cur_depth = depth;
                let start = i;
                while i < len {
                    if lang.supports_nested_block_comments()
                        && i + 1 < len
                        && bytes[i] == b'/'
                        && bytes[i + 1] == b'*'
                    {
                        cur_depth += 1;
                        i += 2;
                        continue;
                    }
                    if i + 1 < len && bytes[i] == b'*' && bytes[i + 1] == b'/' {
                        i += 2;
                        cur_depth = cur_depth.saturating_sub(1);
                        if cur_depth == 0 {
                            *state = MultiLineState::Normal;
                            break;
                        }
                        continue;
                    }
                    i += next_char_len(line, i);
                }
                if cur_depth > 0 {
                    *state = MultiLineState::BlockComment { depth: cur_depth };
                }
                push_span(spans, &line[start..i], c.comment);
                continue;
            }
            MultiLineState::HtmlComment => {
                let start = i;
                if let Some(rel) = line[i..].find("-->") {
                    i += rel + 3;
                    *state = MultiLineState::Normal;
                } else {
                    i = len;
                }
                push_span(spans, &line[start..i], c.comment);
                continue;
            }
            MultiLineState::TripleDoubleString => {
                i = scan_multiline_delimited_string(line, i, "\"\"\"", lang, c, state, spans);
                continue;
            }
            MultiLineState::TripleSingleString => {
                i = scan_multiline_delimited_string(line, i, "'''", lang, c, state, spans);
                continue;
            }
            MultiLineState::BacktickString => {
                i = scan_multiline_delimited_string(line, i, "`", lang, c, state, spans);
                continue;
            }
            MultiLineState::Normal => {}
        }

        let rest = &line[i..];

        // 2. Comments
        if lang.supports_html_tags() && rest.starts_with("<!--") {
            let start = i;
            i += 4;
            if let Some(rel) = line[i..].find("-->") {
                i += rel + 3;
            } else {
                i = len;
                *state = MultiLineState::HtmlComment;
            }
            push_span(spans, &line[start..i], c.comment);
            continue;
        }
        if lang.supports_slash_comments() && rest.starts_with("//") {
            push_span(spans, rest, c.comment);
            return;
        }
        if lang.supports_block_comments() && rest.starts_with("/*") {
            let start = i;
            i += 2;
            *state = MultiLineState::BlockComment { depth: 1 };
            push_span(spans, &line[start..i], c.comment);
            continue;
        }
        if lang.supports_hash_comments() && bytes[i] == b'#' {
            push_span(spans, rest, c.comment);
            return;
        }

        // 3. Strings (triple-quoted, backtick template, double/single quoted)
        if lang.supports_triple_double_string() && rest.starts_with("\"\"\"") {
            push_span(spans, "\"\"\"", c.string);
            i += 3;
            *state = MultiLineState::TripleDoubleString;
            continue;
        }
        if lang.supports_triple_single_string() && rest.starts_with("'''") {
            push_span(spans, "'''", c.string);
            i += 3;
            *state = MultiLineState::TripleSingleString;
            continue;
        }
        if lang.supports_backtick_string() && bytes[i] == b'`' {
            push_span(spans, "`", c.string);
            i += 1;
            *state = MultiLineState::BacktickString;
            continue;
        }
        if bytes[i] == b'"' {
            i = scan_single_line_string(line, i, b'"', lang, c, spans);
            continue;
        }
        if lang.supports_single_quote_string() && bytes[i] == b'\'' {
            i = scan_single_line_string(line, i, b'\'', lang, c, spans);
            continue;
        }

        // 4. Vue/Svelte mustache delimiters `{{` / `}}`
        if lang == CustomLang::Vue && (rest.starts_with("{{") || rest.starts_with("}}")) {
            push_span(spans, &line[i..i + 2], c.escape);
            i += 2;
            continue;
        }

        // 5. HTML / JSX / TSX / Vue opening & closing tags `<Component`, `<div`, `</div>`
        if lang.supports_html_tags() && bytes[i] == b'<' {
            let after_lt = i + 1;
            let is_close = after_lt < len && bytes[after_lt] == b'/';
            let name_start = if is_close { after_lt + 1 } else { after_lt };
            if name_start < len && bytes[name_start].is_ascii_alphabetic() {
                let mut name_end = name_start;
                while name_end < len
                    && (bytes[name_end].is_ascii_alphanumeric()
                        || matches!(bytes[name_end], b'-' | b'_' | b'.' | b':'))
                {
                    name_end += 1;
                }
                let tag_name = &line[name_start..name_end];
                push_span(spans, &line[i..name_start], c.operator);
                let tag_color = if lang == CustomLang::Vue
                    && matches!(tag_name, "template" | "script" | "style")
                {
                    c.keyword
                } else if bytes[name_start].is_ascii_uppercase() {
                    c.type_name
                } else {
                    c.tag
                };
                push_span(spans, tag_name, tag_color);
                i = name_end;
                continue;
            }
        }

        // 6. Vue directive attributes (`@click`, `:prop`, `#slot`, `v-if`)
        if lang == CustomLang::Vue
            && matches!(bytes[i], b'@' | b':' | b'#')
            && i + 1 < len
            && bytes[i + 1].is_ascii_alphabetic()
            && (i == 0 || bytes[i - 1].is_ascii_whitespace())
        {
            let start = i;
            i += 1;
            while i < len
                && (bytes[i].is_ascii_alphanumeric() || matches!(bytes[i], b'-' | b'_' | b'.' | b':'))
            {
                i += 1;
            }
            push_span(spans, &line[start..i], c.keyword);
            continue;
        }

        // 7. Annotations / Attributes / Builtins (`@MainActor`, `@Composable`, `@import`, `@mixin`)
        if lang.supports_at_annotations()
            && bytes[i] == b'@'
            && i + 1 < len
            && (bytes[i + 1].is_ascii_alphabetic() || bytes[i + 1] == b'_')
        {
            let start = i;
            i += 1;
            while i < len
                && (bytes[i].is_ascii_alphanumeric() || matches!(bytes[i], b'_' | b'-'))
            {
                i += 1;
            }
            let color = if lang == CustomLang::Scss {
                c.keyword
            } else {
                c.attribute
            };
            push_span(spans, &line[start..i], color);
            continue;
        }

        // 8. Swift compiler directives (`#if`, `#available`, `#selector`, `#warning`)
        if lang == CustomLang::Swift
            && bytes[i] == b'#'
            && i + 1 < len
            && bytes[i + 1].is_ascii_alphabetic()
        {
            let start = i;
            i += 1;
            while i < len && (bytes[i].is_ascii_alphanumeric() || bytes[i] == b'_') {
                i += 1;
            }
            push_span(spans, &line[start..i], c.attribute);
            continue;
        }

        // 9. Hex color literals (`#RRGGBB`) in SCSS / Vue
        if lang.supports_hash_colors()
            && bytes[i] == b'#'
            && i + 3 < len
            && bytes[i + 1].is_ascii_hexdigit()
        {
            let start = i;
            let mut end = i + 1;
            while end < len && bytes[end].is_ascii_hexdigit() && end - start <= 9 {
                end += 1;
            }
            if matches!(end - start - 1, 3 | 4 | 6 | 8) {
                push_span(spans, &line[start..end], c.number);
                i = end;
                continue;
            }
        }

        // 10. Dollar variables (`$var`, `${VAR}`) in SCSS / Dockerfile / INI / GraphQL
        if lang.supports_dollar_vars() && bytes[i] == b'$' {
            if rest.starts_with("${") {
                if let Some(rel) = rest.find('}') {
                    push_span(spans, &rest[..=rel], c.variable);
                    i += rel + 1;
                    continue;
                }
            } else if i + 1 < len && (bytes[i + 1].is_ascii_alphabetic() || bytes[i + 1] == b'_') {
                let start = i;
                i += 1;
                while i < len
                    && (bytes[i].is_ascii_alphanumeric() || matches!(bytes[i], b'_' | b'-'))
                {
                    i += 1;
                }
                push_span(spans, &line[start..i], c.variable);
                continue;
            }
        }

        // 11. Dockerfile CLI flags `--from=...`, `--chown=...`
        if lang == CustomLang::Dockerfile && rest.starts_with("--") && i + 2 < len && bytes[i + 2].is_ascii_alphabetic() {
            let start = i;
            i += 2;
            while i < len && (bytes[i].is_ascii_alphanumeric() || matches!(bytes[i], b'-' | b'_')) {
                i += 1;
            }
            push_span(spans, &line[start..i], c.attribute);
            continue;
        }

        // 12. Numbers (hex, binary, octal, decimal/float + CSS units + TOML ISO dates)
        if bytes[i].is_ascii_digit() {
            let start = i;
            if rest.starts_with("0x") || rest.starts_with("0X") {
                i += 2;
                while i < len && (bytes[i].is_ascii_hexdigit() || bytes[i] == b'_') {
                    i += 1;
                }
            } else if rest.starts_with("0b") || rest.starts_with("0B") {
                i += 2;
                while i < len && matches!(bytes[i], b'0' | b'1' | b'_') {
                    i += 1;
                }
            } else if rest.starts_with("0o") || rest.starts_with("0O") {
                i += 2;
                while i < len && ((b'0'..=b'7').contains(&bytes[i]) || bytes[i] == b'_') {
                    i += 1;
                }
            } else {
                while i < len && (bytes[i].is_ascii_digit() || bytes[i] == b'_') {
                    i += 1;
                }
                // TOML ISO date/time literal (e.g. `2026-12-28T10:00:00Z`)
                if lang == CustomLang::Toml && i - start == 4 && i < len && bytes[i] == b'-' {
                    while i < len
                        && (bytes[i].is_ascii_digit()
                            || matches!(bytes[i], b'-' | b':' | b'T' | b'Z' | b'.' | b'+'))
                    {
                        i += 1;
                    }
                    push_span(spans, &line[start..i], c.constant);
                    continue;
                }
                if i + 1 < len && bytes[i] == b'.' && bytes[i + 1].is_ascii_digit() {
                    i += 1;
                    while i < len && (bytes[i].is_ascii_digit() || bytes[i] == b'_') {
                        i += 1;
                    }
                }
                if i < len && matches!(bytes[i], b'e' | b'E') {
                    let save = i;
                    i += 1;
                    if i < len && matches!(bytes[i], b'+' | b'-') {
                        i += 1;
                    }
                    if i < len && bytes[i].is_ascii_digit() {
                        while i < len && (bytes[i].is_ascii_digit() || bytes[i] == b'_') {
                            i += 1;
                        }
                    } else {
                        i = save;
                    }
                }
                // Numeric type suffixes or CSS units
                if matches!(lang, CustomLang::Scss | CustomLang::Vue) {
                    for unit in ["rpx", "rem", "vmin", "vmax", "px", "em", "vh", "vw", "ms", "deg", "rad", "fr", "ch", "ex", "%", "s"] {
                        if line[i..].starts_with(unit) {
                            i += unit.len();
                            break;
                        }
                    }
                } else if i < len && matches!(bytes[i], b'f' | b'F' | b'd' | b'D' | b'l' | b'L' | b'u' | b'U' | b'n') {
                    i += 1;
                }
            }
            push_span(spans, &line[start..i], c.number);
            continue;
        }

        // 13. Identifiers, Keywords, Types, Functions, Attributes, CSS Properties
        let ch = line[i..].chars().next().unwrap_or(' ');
        if is_ident_start(ch) {
            let start = i;
            i += ch.len_utf8();
            while i < len {
                let c2 = line[i..].chars().next().unwrap_or(' ');
                if is_ident_continue(c2)
                    || (matches!(lang, CustomLang::Scss | CustomLang::Vue | CustomLang::Tsx)
                        && c2 == '-')
                {
                    i += c2.len_utf8();
                } else {
                    break;
                }
            }
            let word = &line[start..i];
            let next_non_ws = line[i..].trim_start().as_bytes().first().copied();

            let color = classify_word(lang, word, next_non_ws, c);
            push_span(spans, word, color);
            continue;
        }

        // 14. Multi-char operators or single punctuation/whitespace/UTF-8 character
        let char_len = next_char_len(line, i);
        let color = if matches!(
            bytes[i],
            b'=' | b'+' | b'-' | b'*' | b'/' | b'%' | b'!' | b'<' | b'>' | b'&' | b'|' | b'?' | b':'
        ) {
            c.operator
        } else {
            c.plain
        };
        push_span(spans, &line[i..i + char_len], color);
        i += char_len;
    }
}

fn next_char_len(s: &str, byte_idx: usize) -> usize {
    s[byte_idx..].chars().next().map_or(1, char::len_utf8)
}

fn detect_key_eq_prefix(line: &str, lead: usize, lang: CustomLang) -> Option<(usize, usize)> {
    let trimmed = &line[lead..];
    let mut cur = lead;
    let mut export_end = 0usize;
    if lang == CustomLang::Ini && trimmed.starts_with("export ") {
        export_end = lead + "export".len();
        cur = export_end
            + line[export_end..]
                .bytes()
                .take_while(|b| *b == b' ' || *b == b'\t')
                .count();
    }
    let key_start = cur;
    let bytes = line.as_bytes();
    while cur < bytes.len()
        && (bytes[cur].is_ascii_alphanumeric() || matches!(bytes[cur], b'_' | b'-' | b'.'))
    {
        cur += 1;
    }
    if cur == key_start {
        return None;
    }
    let after_key = cur
        + line[cur..]
            .bytes()
            .take_while(|b| *b == b' ' || *b == b'\t')
            .count();
    if after_key < bytes.len()
        && (bytes[after_key] == b'=' || (lang == CustomLang::Ini && bytes[after_key] == b':'))
    {
        Some((cur, export_end))
    } else {
        None
    }
}

fn scan_single_line_string(
    line: &str,
    start: usize,
    quote: u8,
    lang: CustomLang,
    c: &SyntaxColors,
    spans: &mut Vec<HighlightSpan>,
) -> usize {
    let bytes = line.as_bytes();
    let len = bytes.len();
    let mut i = start + 1;
    let mut seg_start = start;

    while i < len {
        if bytes[i] == b'\\' && i + 1 < len {
            // Swift `\(expr)` interpolation
            if lang == CustomLang::Swift && bytes[i + 1] == b'(' {
                push_span(spans, &line[seg_start..i], c.string);
                push_span(spans, "\\(", c.escape);
                i += 2;
                let expr_start = i;
                let mut depth = 1usize;
                while i < len && depth > 0 {
                    if bytes[i] == b'(' {
                        depth += 1;
                    } else if bytes[i] == b')' {
                        depth -= 1;
                        if depth == 0 {
                            break;
                        }
                    }
                    i += next_char_len(line, i);
                }
                push_span(spans, &line[expr_start..i], c.variable);
                if i < len && bytes[i] == b')' {
                    push_span(spans, ")", c.escape);
                    i += 1;
                }
                seg_start = i;
                continue;
            }
            push_span(spans, &line[seg_start..i], c.string);
            let esc_end = i + 1 + next_char_len(line, i + 1);
            push_span(spans, &line[i..esc_end], c.escape);
            i = esc_end;
            seg_start = i;
            continue;
        }
        // Kotlin / Dart / Dockerfile / INI `$var` or `${expr}` interpolation inside double quotes
        if quote == b'"'
            && matches!(
                lang,
                CustomLang::Kotlin | CustomLang::Dart | CustomLang::Dockerfile | CustomLang::Ini
            )
            && bytes[i] == b'$'
        {
            if line[i..].starts_with("${") {
                if let Some(rel) = line[i..].find('}') {
                    push_span(spans, &line[seg_start..i], c.string);
                    push_span(spans, &line[i..i + rel + 1], c.variable);
                    i += rel + 1;
                    seg_start = i;
                    continue;
                }
            } else if i + 1 < len && (bytes[i + 1].is_ascii_alphabetic() || bytes[i + 1] == b'_') {
                push_span(spans, &line[seg_start..i], c.string);
                let v_start = i;
                i += 1;
                while i < len && (bytes[i].is_ascii_alphanumeric() || bytes[i] == b'_') {
                    i += 1;
                }
                push_span(spans, &line[v_start..i], c.variable);
                seg_start = i;
                continue;
            }
        }
        if bytes[i] == quote {
            i += 1;
            push_span(spans, &line[seg_start..i], c.string);
            return i;
        }
        i += next_char_len(line, i);
    }

    push_span(spans, &line[seg_start..len], c.string);
    len
}

fn scan_multiline_delimited_string(
    line: &str,
    start: usize,
    delim: &str,
    lang: CustomLang,
    c: &SyntaxColors,
    state: &mut MultiLineState,
    spans: &mut Vec<HighlightSpan>,
) -> usize {
    let bytes = line.as_bytes();
    let len = bytes.len();
    let mut i = start;
    let mut seg_start = start;

    while i < len {
        if line[i..].starts_with(delim) {
            i += delim.len();
            push_span(spans, &line[seg_start..i], c.string);
            *state = MultiLineState::Normal;
            return i;
        }
        if bytes[i] == b'\\' && i + 1 < len {
            push_span(spans, &line[seg_start..i], c.string);
            let esc_end = i + 1 + next_char_len(line, i + 1);
            push_span(spans, &line[i..esc_end], c.escape);
            i = esc_end;
            seg_start = i;
            continue;
        }
        if matches!(lang, CustomLang::TypeScript | CustomLang::Tsx | CustomLang::Vue)
            && line[i..].starts_with("${")
        {
            if let Some(rel) = line[i..].find('}') {
                push_span(spans, &line[seg_start..i], c.string);
                push_span(spans, &line[i..i + rel + 1], c.variable);
                i += rel + 1;
                seg_start = i;
                continue;
            }
        }
        i += next_char_len(line, i);
    }

    push_span(spans, &line[seg_start..len], c.string);
    len
}

fn classify_word(lang: CustomLang, word: &str, next_non_ws: Option<u8>, c: &SyntaxColors) -> Hsla {
    if is_lang_constant(lang, word) {
        return c.constant;
    }
    if is_lang_keyword(lang, word) {
        return c.keyword;
    }
    if is_lang_builtin_type(lang, word) {
        return c.type_name;
    }
    if lang == CustomLang::Scss && next_non_ws == Some(b':') {
        return c.variable;
    }
    if lang.supports_html_tags() && next_non_ws == Some(b'=') {
        if lang == CustomLang::Vue && word.starts_with("v-") {
            return c.keyword;
        }
        return c.attribute;
    }
    if next_non_ws == Some(b'(') {
        return c.func_name;
    }
    if !matches!(lang, CustomLang::Ini | CustomLang::Toml | CustomLang::Dockerfile | CustomLang::Scss)
        && word.as_bytes().first().is_some_and(u8::is_ascii_uppercase)
        && word.chars().any(|ch| ch.is_ascii_lowercase())
    {
        return c.type_name;
    }
    c.plain
}

fn is_dockerfile_instruction(word: &str) -> bool {
    matches!(
        word.to_ascii_uppercase().as_str(),
        "FROM"
            | "RUN"
            | "CMD"
            | "LABEL"
            | "MAINTAINER"
            | "EXPOSE"
            | "ENV"
            | "ADD"
            | "COPY"
            | "ENTRYPOINT"
            | "VOLUME"
            | "USER"
            | "WORKDIR"
            | "ARG"
            | "ONBUILD"
            | "STOPSIGNAL"
            | "HEALTHCHECK"
            | "SHELL"
    )
}

fn is_lang_constant(lang: CustomLang, w: &str) -> bool {
    match lang {
        CustomLang::Swift => matches!(w, "true" | "false" | "nil" | "self" | "Self" | "super"),
        CustomLang::Kotlin => matches!(w, "true" | "false" | "null" | "this" | "super" | "it"),
        CustomLang::TypeScript | CustomLang::Tsx | CustomLang::Vue => {
            matches!(w, "true" | "false" | "null" | "undefined" | "NaN" | "Infinity" | "this" | "super")
        }
        CustomLang::Dart => matches!(w, "true" | "false" | "null" | "this" | "super"),
        CustomLang::Toml | CustomLang::Protobuf => matches!(w, "true" | "false"),
        CustomLang::GraphQl => matches!(w, "true" | "false" | "null"),
        CustomLang::Ini => matches!(w.to_ascii_lowercase().as_str(), "true" | "false" | "yes" | "no" | "on" | "off"),
        CustomLang::Zig => matches!(w, "true" | "false" | "null" | "undefined"),
        CustomLang::Dockerfile | CustomLang::Scss => false,
    }
}

fn is_lang_keyword(lang: CustomLang, w: &str) -> bool {
    match lang {
        CustomLang::Swift => matches!(
            w,
            "import" | "if" | "else" | "switch" | "case" | "default" | "for" | "in" | "while"
                | "repeat" | "do" | "try" | "catch" | "throw" | "throws" | "rethrows" | "defer"
                | "guard" | "return" | "break" | "continue" | "fallthrough" | "where" | "await"
                | "async" | "let" | "var" | "func" | "init" | "deinit" | "subscript" | "class"
                | "struct" | "enum" | "protocol" | "extension" | "actor" | "typealias"
                | "associatedtype" | "operator" | "macro" | "public" | "private" | "fileprivate"
                | "internal" | "open" | "package" | "static" | "final" | "override" | "mutating"
                | "nonmutating" | "lazy" | "weak" | "unowned" | "inout" | "some" | "any"
                | "convenience" | "required" | "dynamic" | "indirect" | "optional" | "isolated"
                | "nonisolated" | "get" | "set" | "willSet" | "didSet" | "is" | "as"
        ),
        CustomLang::Kotlin => matches!(
            w,
            "package" | "import" | "if" | "else" | "when" | "for" | "in" | "while" | "do"
                | "try" | "catch" | "finally" | "throw" | "return" | "break" | "continue" | "as"
                | "is" | "by" | "where" | "fun" | "val" | "var" | "class" | "interface" | "object"
                | "typealias" | "constructor" | "init" | "companion" | "public" | "private"
                | "protected" | "internal" | "open" | "final" | "abstract" | "sealed" | "data"
                | "enum" | "annotation" | "inner" | "inline" | "noinline" | "crossinline"
                | "reified" | "suspend" | "tailrec" | "operator" | "infix" | "external"
                | "override" | "lateinit" | "const" | "vararg" | "actual" | "expect" | "value"
        ),
        CustomLang::TypeScript | CustomLang::Tsx | CustomLang::Vue => matches!(
            w,
            "import" | "export" | "from" | "default" | "if" | "else" | "switch" | "case" | "for"
                | "of" | "in" | "while" | "do" | "try" | "catch" | "finally" | "throw" | "return"
                | "break" | "continue" | "async" | "await" | "yield" | "new" | "delete" | "typeof"
                | "instanceof" | "void" | "as" | "is" | "keyof" | "infer" | "satisfies"
                | "extends" | "implements" | "const" | "let" | "var" | "function" | "class"
                | "interface" | "type" | "enum" | "namespace" | "module" | "declare" | "public"
                | "private" | "protected" | "readonly" | "static" | "abstract" | "override"
                | "get" | "set"
        ),
        CustomLang::Dart => matches!(
            w,
            "import" | "export" | "part" | "library" | "show" | "hide" | "deferred" | "if"
                | "else" | "switch" | "case" | "default" | "for" | "in" | "while" | "do" | "try"
                | "on" | "catch" | "finally" | "throw" | "rethrow" | "return" | "break"
                | "continue" | "assert" | "async" | "await" | "sync" | "yield" | "as" | "is"
                | "new" | "extends" | "implements" | "with" | "var" | "final" | "const" | "late"
                | "required" | "static" | "abstract" | "sealed" | "base" | "interface" | "class"
                | "mixin" | "extension" | "enum" | "typedef" | "factory" | "operator" | "get"
                | "set"
        ),
        CustomLang::Dockerfile => matches!(w.to_ascii_uppercase().as_str(), "AS"),
        CustomLang::Protobuf => matches!(
            w,
            "syntax" | "edition" | "package" | "import" | "public" | "weak" | "option" | "message"
                | "enum" | "service" | "extend" | "rpc" | "returns" | "stream" | "reserved"
                | "to" | "max" | "extensions" | "oneof" | "map" | "repeated" | "optional"
                | "required"
        ),
        CustomLang::GraphQl => matches!(
            w,
            "query" | "mutation" | "subscription" | "fragment" | "on" | "type" | "interface"
                | "union" | "enum" | "input" | "scalar" | "directive" | "schema" | "extend"
                | "implements" | "repeatable"
        ),
        CustomLang::Scss => matches!(w, "and" | "or" | "not" | "only" | "from" | "to" | "through"),
        CustomLang::Zig => matches!(
            w,
            "pub" | "fn" | "const" | "var" | "struct" | "enum" | "union" | "opaque" | "error"
                | "try" | "catch" | "orelse" | "defer" | "errdefer" | "comptime" | "inline"
                | "noinline" | "extern" | "export" | "packed" | "threadlocal" | "volatile"
                | "allowzero" | "align" | "callconv" | "linksection" | "if" | "else" | "switch"
                | "while" | "for" | "break" | "continue" | "return" | "async" | "await"
                | "suspend" | "resume" | "nosuspend" | "and" | "or" | "unreachable" | "test"
        ),
        CustomLang::Toml | CustomLang::Ini => false,
    }
}

fn is_lang_builtin_type(lang: CustomLang, w: &str) -> bool {
    match lang {
        CustomLang::Swift => matches!(
            w,
            "String" | "Substring" | "Character" | "Int" | "Int8" | "Int16" | "Int32" | "Int64"
                | "UInt" | "UInt8" | "UInt16" | "UInt32" | "UInt64" | "Float" | "Double"
                | "CGFloat" | "CGPoint" | "CGSize" | "CGRect" | "CGColor" | "CGPath" | "Bool"
                | "Void" | "Any" | "AnyObject" | "Never" | "Optional" | "Result" | "Array"
                | "Dictionary" | "Set" | "Data" | "Date" | "URL" | "UUID" | "Error" | "View"
                | "Color" | "Image" | "Text" | "Path" | "Shape" | "UIView" | "UIImage"
                | "UIColor" | "UIBezierPath" | "CALayer" | "NSObject"
        ),
        CustomLang::Kotlin => matches!(
            w,
            "String" | "Char" | "Boolean" | "Byte" | "Short" | "Int" | "Long" | "Float"
                | "Double" | "Unit" | "Nothing" | "Any" | "List" | "MutableList" | "Map"
                | "MutableMap" | "Set" | "MutableSet" | "Array" | "Pair" | "Triple" | "Result"
                | "Flow" | "StateFlow" | "Modifier" | "Dp" | "Color" | "Path" | "Canvas"
                | "ImageVector"
        ),
        CustomLang::TypeScript | CustomLang::Tsx | CustomLang::Vue => matches!(
            w,
            "string" | "number" | "boolean" | "bigint" | "symbol" | "object" | "any" | "unknown"
                | "never" | "void" | "Array" | "ReadonlyArray" | "Record" | "Partial" | "Required"
                | "Pick" | "Omit" | "Exclude" | "Extract" | "ReturnType" | "Parameters"
                | "Promise" | "Map" | "Set" | "Date" | "RegExp" | "Error" | "Uint8Array"
                | "Buffer" | "React" | "ReactNode" | "FC" | "JSX"
        ),
        CustomLang::Dart => matches!(
            w,
            "void" | "dynamic" | "Object" | "String" | "int" | "double" | "num" | "bool" | "List"
                | "Map" | "Set" | "Iterable" | "Future" | "Stream" | "Widget" | "BuildContext"
                | "State" | "StatelessWidget" | "StatefulWidget" | "Key" | "Duration" | "Color"
        ),
        CustomLang::Protobuf => matches!(
            w,
            "double" | "float" | "int32" | "int64" | "uint32" | "uint64" | "sint32" | "sint64"
                | "fixed32" | "fixed64" | "sfixed32" | "sfixed64" | "bool" | "string" | "bytes"
        ),
        CustomLang::GraphQl => matches!(w, "Int" | "Float" | "String" | "Boolean" | "ID"),
        CustomLang::Zig => matches!(
            w,
            "u8" | "u16" | "u32" | "u64" | "u128" | "usize" | "i8" | "i16" | "i32" | "i64"
                | "i128" | "isize" | "f16" | "f32" | "f64" | "f80" | "f128" | "bool" | "void"
                | "noreturn" | "type" | "anyerror" | "anytype" | "anyopaque" | "comptime_int"
                | "comptime_float"
        ),
        CustomLang::Toml | CustomLang::Dockerfile | CustomLang::Scss | CustomLang::Ini => false,
    }
}

#[cfg(test)]
mod tests {
    use crate::fs_browser::highlight_code;
    use crate::theme::{ThemeId, ThemePalette};
    use std::collections::HashSet;

    fn distinct_span_colors(lines: &[crate::fs_browser::HighlightedLine]) -> usize {
        let colors: HashSet<u32> = lines
            .iter()
            .flat_map(|l| l.spans.iter())
            .map(|sp| {
                let rgba: gpui::Rgba = sp.color.into();
                ((rgba.r * 255.0) as u32) << 16
                    | ((rgba.g * 255.0) as u32) << 8
                    | ((rgba.b * 255.0) as u32)
            })
            .collect();
        colors.len()
    }

    fn assert_roundtrip_exact(code: &str, lines: &[crate::fs_browser::HighlightedLine]) {
        let expected: Vec<&str> = code.lines().collect();
        assert_eq!(lines.len(), expected.len());
        for (orig, hl) in expected.iter().zip(lines.iter()) {
            let rebuilt: String = hl.spans.iter().map(|s| s.text.as_str()).collect();
            assert_eq!(&rebuilt, orig, "highlighted spans must reconstruct source line losslessly");
        }
    }

    #[test]
    fn test_common_languages_syntax_highlighting_coverage() {
        let palette = ThemePalette::for_concrete(ThemeId::HiveDark);

        let samples: &[(&str, &str)] = &[
            ("Sources/CoverV2VectorIcons.swift", "Swift"),
            ("src/CoverVectorIcons.kt", "Kotlin"),
            ("src/index.ts", "TypeScript"),
            ("src/App.tsx", "TypeScript JSX"),
            ("src/Legacy.jsx", "TypeScript JSX"),
            ("pages/Home.vue", "Vue"),
            ("pages/App.nvue", "Vue"),
            ("lib/main.dart", "Dart"),
            ("Cargo.toml", "TOML"),
            ("deploy/Dockerfile.fc", "Dockerfile"),
            ("config/.env.prod", "INI / Env"),
            ("ios/Podfile", "Ruby"),
            ("ios/Info.plist", "XML"),
            ("proto/service.proto", "Protocol Buffers"),
            ("api/schema.graphql", "GraphQL"),
            ("styles/theme.scss", "SCSS"),
            ("build.zig", "Zig"),
            ("src/main.rs", "Rust"),
            ("cmd/hive/main.go", "Go"),
            ("server/app.py", "Python"),
            ("db/schema.sql", "SQL"),
        ];

        for (hint, expected_lang) in samples {
            let (lang, _) = highlight_code("let x = 1\n", hint, &palette);
            assert_ne!(lang, "Plain Text", "hint {hint} must NOT fall back to Plain Text");
            assert_eq!(&lang, expected_lang, "hint {hint} resolved to unexpected syntax {lang}");
        }

        // Swift with Chinese comment, nested block comment, attributes, types & string interpolation
        let swift_code = r#"import SwiftUI

/* 外层注释 /* 嵌套注释 */ 结束 */
@MainActor
public struct CoverV2VectorIcons: View {
    let strokeWidth: CGFloat = 1.75
    // 中文注释验证
    public var body: some View {
        let title = "封面图标 \(strokeWidth)\n"
        return Text(title)
    }
}
"#;
        let (lang, lines) = highlight_code(swift_code, "Sources/CoverV2VectorIcons.swift", &palette);
        assert_eq!(lang, "Swift");
        assert_roundtrip_exact(swift_code, &lines);
        assert!(
            distinct_span_colors(&lines) >= 4,
            "Swift code should render at least 4 distinct token colors, got {}",
            distinct_span_colors(&lines)
        );

        // TypeScript / TSX
        let tsx_code = r#"import React from "react";
// 组件渲染
export const Card = ({ title }: { title: string }) => {
    const count: number = 42;
    return <CustomBadge label={`Hi ${title}`} active={true} />;
};
"#;
        let (lang, lines) = highlight_code(tsx_code, "src/Card.tsx", &palette);
        assert_eq!(lang, "TypeScript JSX");
        assert_roundtrip_exact(tsx_code, &lines);
        assert!(distinct_span_colors(&lines) >= 4);

        // Vue SFC
        let vue_code = r#"<template>
  <!-- 标题 -->
  <MyHeader v-if="ready" @click="onTap">{{ title }}</MyHeader>
</template>
<script setup lang="ts">
const ready = true;
</script>
"#;
        let (lang, lines) = highlight_code(vue_code, "pages/Home.vue", &palette);
        assert_eq!(lang, "Vue");
        assert_roundtrip_exact(vue_code, &lines);
        assert!(distinct_span_colors(&lines) >= 4);

        // TOML
        let toml_code = r#"[package]
# 配置说明
name = "hive-gpui"
edition = "2024"
publish = false
port = 8080
"#;
        let (lang, lines) = highlight_code(toml_code, "Cargo.toml", &palette);
        assert_eq!(lang, "TOML");
        assert_roundtrip_exact(toml_code, &lines);
        assert!(distinct_span_colors(&lines) >= 4);
    }
}
