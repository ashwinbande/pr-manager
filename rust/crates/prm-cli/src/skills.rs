//! `skills list|search|read|add`: built-in markdown guides, embedded from `skillsdata/` (Go `skills_cmd.go`).

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use crate::fsutil;
use serde::Serialize;
use std::path::{Path, PathBuf};

pub const SKILLS_USAGE: &str = "Usage: pr-manager skills <list|search|read|add> [options]

Commands:
  list [--json]                              List built-in skills (name, description)
  search <keywords...> [--json]              Search skills; ALL keywords must match (case-insensitive).
                                             No keywords is a usage error (exit 2); zero hits is an
                                             empty list with exit 0.
  read <name> [--json]                       Print one skill in full (markdown, or JSON with title/description/content)
  add <name> [--dir <skills-root>] [--force] Copy a skill to <skills-root>/<name>/SKILL.md.
                                             Default root: .claude/skills if ./.claude exists, else .agents/skills.

Global flags: --config-dir <path>, --json
";

/// The embedded skills, sorted by file name (Go `builtinSkills`).
const FILES: &[(&str, &str)] = &[
    (
        "pr-manager.md",
        include_str!("../../../../skillsdata/pr-manager.md"),
    ),
    (
        "stacked-pr-review.md",
        include_str!("../../../../skillsdata/stacked-pr-review.md"),
    ),
];

#[derive(Serialize, Clone)]
pub struct Skill {
    pub name: String,
    pub title: String,
    pub description: String,
    pub content: String,
}

#[derive(Serialize)]
struct Summary {
    name: String,
    description: String,
}

#[derive(Serialize)]
struct ListData {
    skills: Vec<Summary>,
}

#[derive(Serialize)]
struct ReadData {
    name: String,
    title: String,
    description: String,
    content: String,
}

#[derive(Serialize)]
struct AddData {
    name: String,
    path: String,
    overwritten: bool,
}

/// Go `parseBuiltinSkill`: name and description from the frontmatter, title from the first `# ` heading.
pub fn parse_skill(fallback: &str, content: &str) -> Skill {
    let mut skill = Skill {
        name: fallback.into(),
        title: fallback.into(),
        description: String::new(),
        content: content.into(),
    };
    let mut in_frontmatter = false;
    let mut frontmatter_done = false;
    for line in content.split('\n') {
        let trimmed = line.trim();
        if !frontmatter_done && trimmed == "---" {
            in_frontmatter = !in_frontmatter;
            if !in_frontmatter {
                frontmatter_done = true;
            }
            continue;
        }
        if in_frontmatter {
            if let Some(v) = trimmed.strip_prefix("name:") {
                let v = v.trim();
                if !v.is_empty() {
                    skill.name = v.into();
                }
            } else if let Some(v) = trimmed.strip_prefix("description:") {
                skill.description = v.trim().into();
            }
            continue;
        }
        if let Some(t) = trimmed.strip_prefix("# ") {
            skill.title = t.trim().into();
            break;
        }
    }
    skill
}

pub fn builtin() -> Vec<Skill> {
    FILES
        .iter()
        .map(|(file, text)| parse_skill(file.trim_end_matches(".md"), text))
        .collect()
}

fn find(name: &str) -> Option<Skill> {
    builtin().into_iter().find(|s| s.name == name)
}

fn summaries(list: &[Skill]) -> Vec<Summary> {
    list.iter()
        .map(|s| Summary {
            name: s.name.clone(),
            description: s.description.clone(),
        })
        .collect()
}

fn print_text(list: &[Summary]) {
    if list.is_empty() {
        println!("(no matching skills)");
    }
    for s in list {
        println!("{}\t{}", s.name, s.description);
    }
}

fn no_flags(args: &[String]) -> Result<Vec<String>, String> {
    flags::parse(
        args,
        &Spec {
            values: &[],
            bools: &[],
        },
    )
    .map(|p| p.positional)
}

fn is_help(args: &[String]) -> bool {
    args.iter().any(|a| a == "-h" || a == "--help")
}

/// `skills <subcommand> ...`
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.usage(
            "pr-manager skills: missing subcommand (list, search, read, add)".into(),
            "Run 'pr-manager skills --help' for usage",
        );
    };
    let rest = &args[1..];
    match sub.as_str() {
        "help" | "-h" | "--help" => {
            print!("{SKILLS_USAGE}");
            0
        }
        "list" => list(ctx, rest),
        "search" => search(ctx, rest),
        "read" => read(ctx, rest),
        "add" => add(ctx, rest),
        other => ctx.usage(
            format!("pr-manager skills: unknown subcommand {other:?}"),
            "Run 'pr-manager skills --help' for usage",
        ),
    }
}

fn list(ctx: &Ctx, args: &[String]) -> i32 {
    if is_help(args) {
        print!(
            "Usage: pr-manager skills list [--json]\n\nList built-in skills (name and description only; use 'skills read <name>' for the full guide).\n"
        );
        return 0;
    }
    match no_flags(args) {
        Err(e) => ctx.usage(
            format!("pr-manager skills list: {e}"),
            "Run 'pr-manager skills list --help' for usage",
        ),
        Ok(p) if !p.is_empty() => ctx.usage(
            format!("pr-manager skills list: unexpected argument {:?}", p[0]),
            "Run 'pr-manager skills list --help' for usage",
        ),
        Ok(_) => emit_list(ctx, summaries(&builtin())),
    }
}

fn emit_list(ctx: &Ctx, list: Vec<Summary>) -> i32 {
    if ctx.json() {
        return ctx.success(&ListData { skills: list }, &[], &[]);
    }
    print_text(&list);
    0
}

fn search(ctx: &Ctx, args: &[String]) -> i32 {
    if is_help(args) {
        print!(
            "Usage: pr-manager skills search <keywords...> [--json]\n\nSearch built-in skills: case-insensitive, and ALL keywords must match somewhere in the skill name, description, or content. With no keywords this is a usage error (exit 2). With zero matching skills it prints an empty list and exits 0.\n"
        );
        return 0;
    }
    let positional = match no_flags(args) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager skills search: {e}"),
                "Run 'pr-manager skills search --help' for usage",
            );
        }
    };
    if positional.is_empty() {
        return ctx.usage(
            "pr-manager skills search: at least one keyword is required".into(),
            "Run 'pr-manager skills search --help' for usage",
        );
    }
    let keywords: Vec<String> = positional.iter().map(|k| k.to_lowercase()).collect();
    let matched: Vec<Skill> = builtin()
        .into_iter()
        .filter(|s| {
            let hay = format!("{}\n{}\n{}", s.name, s.description, s.content).to_lowercase();
            keywords.iter().all(|k| hay.contains(k.as_str()))
        })
        .collect();
    emit_list(ctx, summaries(&matched))
}

fn read(ctx: &Ctx, args: &[String]) -> i32 {
    if is_help(args) {
        print!(
            "Usage: pr-manager skills read <name> [--json]\n\nPrint one built-in skill in full. Text mode prints the markdown body exactly; --json returns {{name, title, description, content}}.\n"
        );
        return 0;
    }
    let positional = match no_flags(args) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager skills read: {e}"),
                "Run 'pr-manager skills read --help' for usage",
            );
        }
    };
    if positional.len() != 1 {
        return ctx.usage(
            "pr-manager skills read: exactly one skill name is required".into(),
            "Run 'pr-manager skills read --help' for usage",
        );
    }
    let Some(skill) = find(&positional[0]) else {
        return unknown_skill(ctx, &positional[0]);
    };
    if ctx.json() {
        let data = ReadData {
            name: skill.name,
            title: skill.title,
            description: skill.description,
            content: skill.content,
        };
        return ctx.success(&data, &[], &[]);
    }
    print!("{}", skill.content);
    0
}

fn unknown_skill(ctx: &Ctx, name: &str) -> i32 {
    ctx.usage(
        format!("unknown skill {name:?}"),
        "List built-in skills with 'pr-manager skills list'",
    )
}

/// Go `defaultSkillsRoot`: `.claude/skills` when `./.claude` exists, else `.agents/skills`.
fn default_root(cwd: &Path) -> PathBuf {
    if cwd.join(".claude").exists() {
        cwd.join(".claude").join("skills")
    } else {
        cwd.join(".agents").join("skills")
    }
}

fn add(ctx: &Ctx, args: &[String]) -> i32 {
    if is_help(args) {
        print!(
            "Usage: pr-manager skills add <name> [--dir <skills-root>] [--force] [--json]\n\nCopy a built-in skill to <skills-root>/<name>/SKILL.md (created 0644). Default root: .claude/skills if ./.claude exists, else .agents/skills. An existing file requires --force (otherwise error already_exists, exit 1).\n"
        );
        return 0;
    }
    let spec = Spec {
        values: &[("dir", false)],
        bools: &["force"],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager skills add: {e}"),
                "Run 'pr-manager skills add --help' for usage",
            );
        }
    };
    if parsed.positional.len() != 1 {
        return ctx.usage(
            "pr-manager skills add: exactly one skill name is required".into(),
            "Run 'pr-manager skills add --help' for usage",
        );
    }
    let Some(skill) = find(&parsed.positional[0]) else {
        return unknown_skill(ctx, &parsed.positional[0]);
    };
    let force = parsed.flag("force");
    let cwd = match std::env::current_dir() {
        Ok(d) => d,
        Err(e) => return ctx.usage(format!("pr-manager skills add: {e}"), ""),
    };
    let dir = parsed.single("dir");
    let root = if dir.is_empty() {
        default_root(&cwd)
    } else {
        fsutil::under_cwd(&cwd, dir)
    };
    let target_dir = root.join(&skill.name);
    let target = target_dir.join("SKILL.md");
    let target_text = target.display().to_string();

    let overwritten = match std::fs::metadata(&target) {
        Ok(_) if !force => {
            return ctx.fail(
                "already_exists",
                format!("skill file already exists: {target_text}"),
                "Re-run with --force to overwrite it",
                1,
            );
        }
        Ok(_) => true,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => false,
        Err(e) => {
            return ctx.fail(
                "skills_add_failed",
                format!("pr-manager skills add: {e}"),
                "",
                2,
            );
        }
    };
    let written = std::fs::create_dir_all(&target_dir)
        .and_then(|()| std::fs::write(&target, skill.content.as_bytes()));
    if let Err(e) = written {
        return ctx.fail(
            "skills_add_failed",
            format!("pr-manager skills add: {e}"),
            "",
            2,
        );
    }
    if ctx.json() {
        let data = AddData {
            name: skill.name.clone(),
            path: target_text,
            overwritten,
        };
        return ctx.success(&data, &[], &[]);
    }
    if overwritten {
        println!("Overwrote skill {} at {target_text}", skill.name);
    } else {
        println!("Added skill {} at {target_text}", skill.name);
    }
    0
}
