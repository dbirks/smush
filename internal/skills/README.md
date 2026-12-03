# Embedded agent skills (CLI-02, AC-18)

`skills/<name>/` at the repository root is the authoring source. Go cannot
embed files from outside its own package directory, so
`scripts/sync-templates.sh` copies every skill directory into
`internal/skills/embedded/` and `TestEmbeddedSkillsInSync`
(`internal/skills/skills_test.go`) fails CI if the two trees drift. Only
directories containing `SKILL.md` are skills; everything else in `skills/` is
ignored by the copy.

Edit `skills/…`, then run `scripts/sync-templates.sh` (invoked by
`make generate`). Nothing here is hand-edited.

## Install targets (verified against official docs, 2026-12-03)

| `--agent` | `--scope project` | `--scope user` | Source |
|---|---|---|---|
| `claude-code` | `<project>/.claude/skills/<name>/` | `$HOME/.claude/skills/<name>/` | https://code.claude.com/docs/en/skills ("Where skills live": Project `.claude/skills/<skill-name>/SKILL.md`, Personal `~/.claude/skills/<skill-name>/SKILL.md`) |
| `codex` | `<project>/.agents/skills/<name>/` | `$HOME/.agents/skills/<name>/` | https://learn.chatgpt.com/docs/build-skills.md ("Where Codex loads local skills": `REPO` = `$CWD/.agents/skills` (scanned from CWD up to the repo root), `USER` = `$HOME/.agents/skills`; only `ADMIN` uses `/etc/codex/skills`, which this command never writes) |
| `generic` | `<project>/.agents/skills/<name>/` | `$HOME/.agents/skills/<name>/` | https://agentskills.io/specification and https://github.com/agentskills/agentskills/blob/main/docs/client-implementation/adding-skills-support.mdx (project-level and user-level `.agents/skills`) |

Notes from the same reading:

- Codex and the generic Agent Skills target are currently the **same**
  directory (`.agents/skills`); the two `--agent` values are kept separate so a
  later Codex-specific location (for example an optional `agents/openai.yaml`
  companion file) can be added without changing anyone's command line. Codex
  also documents `--home`-relative disabling via `~/.codex/config.toml`
  `[[skills.config]]`; we never write that file.
- Claude Code reads enterprise skills from the managed-settings directory; we
  never write there.
- Cursor/VS Code document `.agents/skills` as the portable project location, so
  `generic` also works for them (https://cursor.com/docs/skills,
  https://code.visualstudio.com/docs/agents/reference/agent-skills-reference).
- Skill names follow the Agent Skills standard: 1–64 characters,
  `a-z0-9` and single hyphens, and the front matter `name` must equal the
  directory name (`internal/skills` rejects anything else).

## Ownership marker

Each installed skill directory gets `.smush-skill.json`:

```json
{
  "name": "smush-app-development",
  "version": "0.1.0-dev",
  "agent": "claude-code",
  "scope": "project",
  "files": [{ "path": "SKILL.md", "sha256": "…" }]
}
```

- `smush skills install` writes or replaces only files listed in that marker.
  An existing file with different content and no marker (or not listed in it)
  is a conflict and is refused **even with `--force`**; `--force` only permits
  replacing a file we own that the user edited afterwards.
- `smush skills uninstall` removes only marker entries whose on-disk sha256
  still matches, then the marker, then directories that became empty. Anything
  else in the directory is left untouched.
- Every path (embedded entry, marker entry, computed target) is validated: no
  absolute paths, no `..`, no backslashes, and no path component may be a
  symlink. Shell profiles, `~/.claude/settings.json`, `~/.codex/config.toml`
  and any other agent configuration file are never written.
- Installs are deterministic: file order in the marker is sorted, JSON is
  pretty-printed with a fixed field order, and no timestamps are recorded, so
  reinstalling the same CLI version produces byte-identical output.
