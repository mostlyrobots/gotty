#!/usr/bin/env python3
"""Global Antigravity Stop hook enforcing git commits on completed agent work.

Runs on `Stop` across all workspaces and sessions (human + subagent):
- Allows stopping immediately on errors/cancels, running background tasks
  (`fullyIdle == false`), explicit user "do not commit" / "make no changes"
  requests, `ask_question` pauses, legal `SPEC_TEST_CONFLICT` / `STRIKE_2_HALT`
  aborts, or after 2 Stop-hook continuations in the same turn (`executionNum >= 2`).
- Otherwise inspects `transcript.jsonl` for files modified/created by this
  conversation inside any Git repository, filters out `.gitignore`d paths and
  `~/.gemini/` scratch/config files, and blocks `Stop` (`{"decision": "continue"}`)
  if any session-touched repo files remain uncommitted.
"""

from datetime import datetime
import json
import os
import re
import subprocess
import sys

EDIT_TOOLS = {
    "edit_file",
    "write_file",
    "replace_file_content",
    "multi_replace_file_content",
}

NO_COMMIT_USER_RE = re.compile(
    r"\b(?:do\s+not\s+commit|don'?t\s+commit|never\s+commit|no\s+commit|"
    r"skip\s+commit(?:ting)?|without\s+committing|leave\s+uncommitted|"
    r"make\s+no\s+changes|do\s+not\s+make\s+(?:any\s+)?changes)\b",
    re.IGNORECASE,
)

BG_START_RE = re.compile(r"Tool is running as a background task with task id:\s*(\S+)")
BG_END_RE = re.compile(
    r'Task id "([^"]+)" (?:finished|was canceled)|Task "([^"]+)" cancelled|'
    r"Task (\S+) killed|terminated (\S+)|\bsender=(\S+/task-\S+)"
)
USER_REQ_RE = re.compile(r"<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>", re.DOTALL)
ABS_PATH_RE = re.compile(r"(?<![\w.@+-])(/(?:[\w.@+-]+/)+[\w.@+-]+)")
SYSTEM_PATH_PREFIXES = ("/dev/", "/proc/", "/sys/", "/run/")


def emit(decision: str, reason: str = "") -> None:
    out = {"decision": decision}
    if reason:
        out["reason"] = reason
    sys.stdout.write(json.dumps(out))


def unwrap_arg_str(val: object) -> str:
    if val is None:
        return ""
    s = str(val).strip()
    if len(s) >= 2 and s[0] == '"' and s[-1] == '"':
        try:
            parsed = json.loads(s)
            if isinstance(parsed, str):
                return parsed
        except json.JSONDecodeError:
            pass
    return s


def extract_user_prompt(text: str) -> str:
    m = USER_REQ_RE.search(text)
    return m.group(1) if m else text


def parse_iso_ts(val: object) -> float | None:
    if not val:
        return None
    try:
        return datetime.fromisoformat(str(val)).timestamp()
    except ValueError:
        return None


def inspect_transcript(transcript_path: str, default_cwd: str) -> dict:
    info = {
        "is_human": False,
        "last_user_text": "",
        "last_planner_text": "",
        "last_called_ask_question": False,
        "has_running_bg_task": False,
        "touched_files": [],
        "current_turn_edited": False,
    }
    if not transcript_path or not os.path.isfile(transcript_path):
        return info

    running_tasks: set[str] = set()
    seen_paths: set[str] = set()
    gemini_dir = os.path.expanduser("~/.gemini") + os.sep

    try:
        with open(transcript_path, "r", encoding="utf-8", errors="replace") as fh:
            for raw_line in fh:
                line = raw_line.strip()
                if not line:
                    continue
                try:
                    step = json.loads(line)
                except json.JSONDecodeError:
                    continue

                stype = str(step.get("type") or "")
                source = str(step.get("source") or "")
                content = str(step.get("content") or "")
                step_ts = parse_iso_ts(step.get("created_at"))

                if stype == "USER_INPUT" and source == "USER_EXPLICIT":
                    info["is_human"] = True
                    info["last_user_text"] = extract_user_prompt(content)
                    info["current_turn_edited"] = False
                    info["last_called_ask_question"] = False

                for m in BG_START_RE.finditer(content):
                    running_tasks.add(m.group(1))
                for m in BG_END_RE.finditer(content):
                    for g in m.groups():
                        if g:
                            running_tasks.discard(g)

                if stype == "PLANNER_RESPONSE":
                    if content.strip():
                        info["last_planner_text"] = content.strip()
                    tcalls = step.get("tool_calls") or []
                    if tcalls:
                        info["last_called_ask_question"] = any(
                            str(tc.get("name") or tc.get("tool_name") or "") == "ask_question"
                            for tc in tcalls
                        )
                    for tc in tcalls:
                        tname = str(tc.get("name") or tc.get("tool_name") or "")
                        targs = tc.get("args") or tc.get("arguments") or tc.get("tool_input") or {}
                        if isinstance(targs, str):
                            try:
                                targs = json.loads(targs)
                            except json.JSONDecodeError:
                                targs = {}
                        if not isinstance(targs, dict):
                            continue

                        if tname in EDIT_TOOLS:
                            raw_p = unwrap_arg_str(targs.get("Path") or targs.get("path"))
                            if not raw_p:
                                continue
                            abs_p = os.path.normpath(
                                os.path.expanduser(raw_p)
                                if os.path.isabs(os.path.expanduser(raw_p))
                                else os.path.join(default_cwd, raw_p)
                            )
                            if abs_p.startswith(gemini_dir):
                                continue
                            info["current_turn_edited"] = True
                            if abs_p not in seen_paths:
                                seen_paths.add(abs_p)
                                info["touched_files"].append(abs_p)
                        elif tname == "run_command" and step_ts is not None:
                            cmd = unwrap_arg_str(targs.get("CommandLine") or targs.get("command"))
                            for m in ABS_PATH_RE.finditer(cmd):
                                abs_p = os.path.normpath(m.group(1))
                                if abs_p in seen_paths or abs_p.startswith(gemini_dir) or abs_p.startswith(SYSTEM_PATH_PREFIXES):
                                    continue
                                try:
                                    st = os.lstat(abs_p)
                                except OSError:
                                    continue
                                if not os.path.isdir(abs_p) and st.st_mtime >= step_ts - 2.0:
                                    seen_paths.add(abs_p)
                                    info["touched_files"].append(abs_p)
    except OSError:
        pass

    info["has_running_bg_task"] = bool(running_tasks)
    return info


def find_git_root(path: str) -> str | None:
    probe_dir = path if os.path.isdir(path) else os.path.dirname(path)
    while probe_dir and not os.path.isdir(probe_dir):
        parent = os.path.dirname(probe_dir)
        if parent == probe_dir:
            return None
        probe_dir = parent
    if not probe_dir:
        return None
    try:
        proc = subprocess.run(
            ["git", "-C", probe_dir, "rev-parse", "--show-toplevel"],
            capture_output=True,
            text=True,
            timeout=3,
        )
        if proc.returncode == 0:
            root = proc.stdout.strip()
            return os.path.normpath(root) if root else None
    except (OSError, subprocess.SubprocessError):
        pass
    return None


def dirty_touched_files_by_repo(touched_files: list[str]) -> dict[str, list[str]]:
    by_repo: dict[str, list[str]] = {}
    root_cache: dict[str, str | None] = {}

    for abs_p in touched_files:
        parent = os.path.dirname(abs_p)
        if parent not in root_cache:
            root_cache[parent] = find_git_root(abs_p)
        repo = root_cache[parent]
        if not repo:
            continue
        if abs_p == repo or not abs_p.startswith(repo + os.sep):
            continue
        rel = os.path.relpath(abs_p, repo)
        if rel.startswith(".git" + os.sep) or rel == ".git":
            continue
        by_repo.setdefault(repo, []).append(rel)

    dirty: dict[str, list[str]] = {}
    for repo, rel_paths in by_repo.items():
        # Filter out git-ignored paths so gitignored local configs/secrets are never flagged.
        ignored: set[str] = set()
        try:
            ign = subprocess.run(
                ["git", "-C", repo, "check-ignore", "--stdin"],
                input="\n".join(rel_paths) + "\n",
                capture_output=True,
                text=True,
                timeout=3,
            )
            if ign.stdout:
                ignored = {ln.strip() for ln in ign.stdout.splitlines() if ln.strip()}
        except (OSError, subprocess.SubprocessError):
            pass

        candidates = [r for r in rel_paths if r not in ignored]
        if not candidates:
            continue

        try:
            st = subprocess.run(
                ["git", "-C", repo, "status", "--porcelain", "--", *candidates],
                capture_output=True,
                text=True,
                timeout=5,
            )
            if st.returncode != 0 or not st.stdout.strip():
                continue
            repo_dirty: list[str] = []
            for ln in st.stdout.splitlines():
                if len(ln) > 3:
                    entry = ln[3:].strip()
                    if " -> " in entry:
                        entry = entry.split(" -> ", 1)[1].strip()
                    entry = entry.strip('"')
                    if entry not in repo_dirty:
                        repo_dirty.append(entry)
            if repo_dirty:
                dirty[repo] = repo_dirty
        except (OSError, subprocess.SubprocessError):
            continue

    return dirty


def evaluate(data: dict) -> tuple[str, str]:
    term_reason = str(data.get("terminationReason") or "NO_TOOL_CALL")
    if term_reason != "NO_TOOL_CALL":
        return "allow", ""

    if data.get("fullyIdle") is False:
        return "allow", ""

    exec_num = int(data.get("executionNum") or 0)
    if exec_num >= 2:
        return "allow", ""

    ws_paths = data.get("workspacePaths") or []
    default_cwd = str(data.get("cwd") or (ws_paths[0] if ws_paths else os.getcwd()))
    transcript_path = str(data.get("transcriptPath") or "")

    t_info = inspect_transcript(transcript_path, default_cwd)

    if t_info["last_called_ask_question"]:
        return "allow", ""
    if "fullyIdle" not in data and t_info["has_running_bg_task"]:
        return "allow", ""

    last_planner = t_info["last_planner_text"]
    if any(tok in last_planner for tok in ("SPEC_TEST_CONFLICT", "STRIKE_2_HALT", "BLOCKED")):
        return "allow", ""

    user_text = extract_user_prompt(str(data.get("lastUserInput") or t_info["last_user_text"] or ""))
    if NO_COMMIT_USER_RE.search(user_text):
        return "allow", ""

    if not t_info["touched_files"]:
        return "allow", ""

    dirty = dirty_touched_files_by_repo(t_info["touched_files"])
    if not dirty:
        return "allow", ""

    # Respect repos where non-human worker subagents are barred from running `git commit`
    # (e.g. imposterartist's Cryptographic Commit Gate where the Lead commits post-HMAC).
    if not t_info["is_human"]:
        filtered: dict[str, list[str]] = {}
        for repo, files in dirty.items():
            cmd_guard = os.path.join(repo, "tools", "agent_cmd_guard.py")
            if os.path.isfile(cmd_guard):
                try:
                    txt = open(cmd_guard, "r", encoding="utf-8", errors="replace").read()
                    if "--verify-git-commit" in txt:
                        continue
                except OSError:
                    pass
            filtered[repo] = files
        dirty = filtered
        if not dirty:
            return "allow", ""

    lines = [
        "COMMIT GATE: Uncommitted changes from this session remain in Git and must be committed before ending your turn:"
    ]
    for repo, files in sorted(dirty.items()):
        shown = ", ".join(files[:12])
        if len(files) > 12:
            shown += f" (+{len(files) - 12} more)"
        lines.append(f"  - {repo}: {shown}")
    lines.append(
        "Stage ONLY your intended task files explicitly by path (`git -C <repo> add <file>...` — never `git add -A` or `.`, and never stage secrets or build artifacts) and run `git -C <repo> commit -m \"...\"` now."
    )
    return "continue", "\n".join(lines)


def main() -> None:
    raw = sys.stdin.read().strip()
    try:
        data = json.loads(raw) if raw else {}
    except json.JSONDecodeError:
        return emit("allow")
    decision, reason = evaluate(data)
    emit(decision, reason)


if __name__ == "__main__":
    main()
