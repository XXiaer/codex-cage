"""Restore local Desktop Code history for verified identities."""
import fcntl
import hashlib
from io import BytesIO
import json
import os
from pathlib import Path
import re
import shutil
import tempfile


UUID = re.compile(r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}")


def directory(path):
    return not path.is_symlink() and path.is_dir()


def regular(path):
    return not path.is_symlink() and path.is_file()


def ensure_directory(path):
    path.mkdir(mode=0o700, exist_ok=True)
    if not directory(path):
        raise OSError("History directory is unavailable")


def session_ids(index, account, organization):
    owned, others = set(), set()
    if not directory(index):
        return owned
    for user in index.iterdir():
        if not UUID.fullmatch(user.name) or not directory(user):
            continue
        for org in user.iterdir():
            if not UUID.fullmatch(org.name) or not directory(org):
                continue
            target = owned if (user.name, org.name) == (account, organization) else others
            for path in org.glob("local_*.json"):
                session_id = read_object(path).get("cliSessionId")
                if isinstance(session_id, str) and UUID.fullmatch(session_id):
                    target.add(session_id)
    return owned - others


def copy_file(source, target):
    if not regular(source) or target.exists() or target.is_symlink():
        return False
    with source.open("rb") as stream:
        return install_file(stream, target)


def install_file(stream, target):
    # Publish complete entries without replacing a concurrently created one.
    with tempfile.NamedTemporaryFile(dir=target.parent) as temporary:
        shutil.copyfileobj(stream, temporary)
        temporary.flush()
        try:
            os.link(temporary.name, target)
        except FileExistsError:
            return False
    return True


def copy_tree(source, target):
    if not directory(source):
        return
    ensure_directory(target)
    for item in source.iterdir():
        if directory(item):
            copy_tree(item, target / item.name)
        else:
            copy_file(item, target / item.name)


def recover(home, config, account, organization):
    if not UUID.fullmatch(account) or not UUID.fullmatch(organization):
        raise ValueError("Invalid Desktop history identity")
    # Keep the receipt outside the application's configuration directory so an
    # intentional deletion after migration remains effective.
    receipt = config.parent / f".desktop-history-{account}-{organization}"
    with (config.parent / ".desktop-history.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if receipt.is_file():
            return 0
        source = home / ".claude"
        projects = source / "projects"
        profile = home / ".config" / "Claude"
        if not all(directory(path) for path in (source, projects, profile.parent, profile)):
            return 0
        sessions = session_ids(profile / "claude-code-sessions", account, organization)
        count = 0
        for project in projects.iterdir():
            if not directory(project):
                continue
            for transcript in project.glob("*.jsonl"):
                session_id = transcript.stem
                if session_id not in sessions or not regular(transcript):
                    continue
                ensure_directory(config)
                ensure_directory(config / "projects")
                target = config / "projects" / project.name
                ensure_directory(target)
                destination = target / transcript.name
                if destination.exists() or destination.is_symlink():
                    continue
                copy_tree(project / session_id, target / session_id)
                if directory(source / "file-history") and directory(source / "file-history" / session_id):
                    ensure_directory(config / "file-history")
                    copy_tree(source / "file-history" / session_id, config / "file-history" / session_id)
                count += copy_file(transcript, destination)
        receipt.touch(mode=0o600)
        return count


# Only the local index moves. Both identities use the original profile's
# transcript store. Never carry a session's grants, hooks, tasks or MCP config.
INDEX_FIELDS = ("sessionId", "cliSessionId", "title", "createdAt", "lastActivityAt",
                "cwd", "originCwd", "worktreePath", "worktreeName", "branch",
                "sourceBranch", "completedTurns", "titleSource")


def read_object(path):
    if regular(path):
        try:
            value = json.loads(path.read_bytes())
            if isinstance(value, dict):
                return value
        except (UnicodeError, ValueError):
            pass
    return {}


def subject(email, org):
    return hashlib.sha256((email.strip().lower() + "\n" + org).encode()).hexdigest()


def transfer(home, profile, config, runtime, old, old_org, new):
    if not UUID.fullmatch(old_org) or not re.fullmatch("[0-9a-f]{64}", old) or old == new:
        raise ValueError("Invalid source")
    desktop = read_object(runtime)
    org = desktop.get("organization", "")
    code = read_object(config / ".claude.json").get("oauthAccount") or {}
    user = code.get("accountUuid", "")
    if (not desktop.get("logged_in") or not UUID.fullmatch(org) or not UUID.fullmatch(user)
            or subject(desktop["email"], org) != new or code.get("organizationUuid") != org
            or subject(code["emailAddress"], org) != new):
        raise ValueError("Login changed")
    index = profile / "claude-code-sessions"
    projects = config / "projects"
    if not all(directory(p) for p in (home, profile.parent, profile, config.parent, config, index, projects)):
        return 0
    if not any(directory(p) and directory(p / old_org) for p in index.iterdir()):
        return 0
    # Native login observations link the old email + organization to one UUID.
    # Earlier default profiles already have receipts from verified recovery.
    marker = home / ".local/state/desktop-identities" / old
    if regular(marker):
        owner = marker.read_text().strip()
    else:
        receipts = [p.name.removeprefix(".desktop-history-").removesuffix("-" + old_org)
                    for p in config.parent.glob(f".desktop-history-*-{old_org}") if regular(p)]
        if len(receipts) != 1 or org == old_org:
            raise ValueError("Cannot identify the previous Desktop login")
        owner = receipts[0]
    if not UUID.fullmatch(owner) or (user, org) == (owner, old_org):
        raise ValueError("Invalid previous account")
    source = index / owner / old_org
    if not directory(source.parent) or not directory(source):
        return 0
    target = index / user / org
    with (config.parent / ".desktop-history.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        ensure_directory(target.parent)
        ensure_directory(target)
        used = {cli for p in target.glob("local_*.json")
                if isinstance(cli := read_object(p).get("cliSessionId"), str)}
        transcripts = {f.stem for project in projects.iterdir() if directory(project)
                       for f in project.glob("*.jsonl") if regular(f) and f.stat().st_size}
        count = 0
        for path in source.glob("local_*.json"):
            row = read_object(path)
            cli = row.get("cliSessionId")
            if (row.get("sessionId") != path.stem or not UUID.fullmatch(path.stem[6:])
                    or not isinstance(cli, str) or not UUID.fullmatch(cli) or cli in used
                    or row.get("isArchived") or row.get("isDeleted") or not row.get("cwd")
                    or (target / path.name).exists() or (target / ("deleted_" + cli)).exists()
                    or (source / ("deleted_" + cli)).exists()):
                continue
            if cli not in transcripts:
                continue
            entry = {k: row[k] for k in INDEX_FIELDS if isinstance(row.get(k), (str, int))}
            prior = row.get("priorCliSessionIds")
            if isinstance(prior, list):
                entry["priorCliSessionIds"] = [sid for sid in prior if isinstance(sid, str) and sid in transcripts and UUID.fullmatch(sid)]
            folder = row.get("folderPlace")
            if isinstance(folder, dict):
                entry["folderPlace"] = {k: folder[k] for k in ("cwd", "realPath") if isinstance(folder.get(k), str)}
            if read_object(runtime) != desktop:
                raise ValueError("Desktop account changed")
            if install_file(BytesIO(json.dumps(entry, ensure_ascii=False).encode()), target / path.name):
                used.add(cli)
                count += 1
        return count


if __name__ == "__main__":
    import sys
    instance, guest, old, old_org, new = sys.argv[1:]
    home = root = Path.home()
    profile = home / ".config/Claude"
    runtime = Path("/run/desktop-session/account.json")
    if instance != "default":
        base = root / ".local/share/desktop-profiles" / instance
        home, profile = base / "home", base / "data"
        runtime = Path("/run/desktop-" + instance + "/account.json")
    config = root / ".local/share/workbench/claude-accounts" / guest / "config"
    print(transfer(home, profile, config, runtime, old, old_org, new))
