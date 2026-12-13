"""Unprivileged host inventory. Called by host-snapshot.sh, never installs or pulls."""
import concurrent.futures
import fcntl
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time


def run(*args):
    return subprocess.check_output(args, text=True, stderr=subprocess.DEVNULL, timeout=15).strip()


def security_upgrade(package):
    # A newer -updates candidate can supersede a fix in the security pocket.
    for version in package.versions:
        if version <= package.installed or version > package.candidate:
            continue
        if any(o.archive.endswith("-security") and o.trusted for o in version.origins):
            return True
    return False


def packages():
    import apt
    result = {}
    holds = set(run("apt-mark", "showhold").split())
    for pkg in apt.Cache():
        if not pkg.is_installed:
            continue
        item = {"version": pkg.installed.version}
        if pkg.is_upgradable and pkg.candidate and pkg.candidate > pkg.installed:
            item["update"] = pkg.candidate.version
            if security_upgrade(pkg):
                item["security"] = True
            if pkg.name in holds or pkg.fullname in holds:
                item["held"] = True
        result[pkg.fullname] = item
    return result


def remote_digest(ref):
    try:
        manifest = json.loads(run("docker", "buildx", "imagetools", "inspect",
                                  "--format", "{{json .Manifest}}", ref))
        return [manifest["digest"]] + [m["digest"] for m in manifest.get("manifests", [])]
    except (subprocess.SubprocessError, OSError, ValueError, KeyError, TypeError):
        return []


def images(previous, force, now):
    # Use container image IDs. The local tag may have moved since container creation.
    ids = run("docker", "ps", "-q").split()
    if not ids:
        return {}
    fmt = '{{.Name}} {{.Config.Image}} {{.Image}} {{index .Config.Labels "monitor.ignore"}}'
    try:
        rows = run("docker", "inspect", "--type=container", "--format",
                   fmt + ' {{if .ImageManifestDescriptor}}{{.ImageManifestDescriptor.Digest}}{{end}}', *ids).splitlines()
    except subprocess.CalledProcessError:  # Older Docker engines
        rows = run("docker", "inspect", "--type=container", "--format", fmt, *ids).splitlines()
    items, pending = {}, set()
    for row in rows:
        name, ref, image_id, *ignore = row.split()
        if "true" in ignore:
            continue
        name = name.lstrip("/")
        item = items[name] = {"ref": ref, "version": image_id}
        if "@" in ref or re.search(r":(?:sha-)?[a-f0-9]{7,64}$", ref):
            item["status"] = "Pinned"
            continue
        if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_./:-]*", ref):
            item["status"] = "Unsupported"
            continue
        platform = next((v for v in ignore if v.startswith("sha256:")), "")
        try:
            local = json.loads(run("docker", "image", "inspect", "--format", "{{json .RepoDigests}}", image_id))
        except (OSError, subprocess.SubprocessError, ValueError):
            item["status"] = "Unavailable"
            continue
        item["digests"] = [s.split("@")[-1] for s in local or []]
        if platform:
            item["digests"].append(platform)
        if not item["digests"]:
            item["status"] = "No digest"
            continue
        prev = previous.get(name, {})
        ttl = 3600 if prev.get("status") == "Unavailable" else 21600
        if not force and prev.get("ref") == ref and prev.get("version") == image_id and prev.get("digests") == item["digests"] and now - prev.get("checked", 0) < ttl:
            items[name] = prev
        else:
            pending.add(ref)
    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
        results = dict(zip(sorted(pending), pool.map(remote_digest, sorted(pending))))
    for item in items.values():
        if "status" in item:
            continue
        digests = results[item["ref"]]
        item["checked"] = now
        if not digests:
            item["status"] = "Unavailable"
        elif set(digests).intersection(item["digests"]):
            item["status"] = "Current"
        else:
            item["status"] = "Tag changed"
            item["update"] = digests[0]
    return items


def changes(old, new, now):
    history = old.get("history", [])
    events = []
    for group in ("packages", "images", "runtimes"):
        if group not in old or group not in new or group in new["errors"]:
            continue
        before, after = old[group], new[group]
        for name in sorted(set(before) | set(after)):
            def version(items):
                item = items.get(name, {})
                if group == "images" and item:
                    return item["ref"] + " · " + item["version"].removeprefix("sha256:")[:12]
                return item.get("version", "")
            a, b = version(before), version(after)
            if a != b:
                events.append(dict(ts=now, group=group, name=name, old=a, new=b))
    return (events + history)[:500]


def scan(out, request):
    target = out / "updates.json"
    try:
        old = json.loads(target.read_text())
    except (FileNotFoundError, ValueError):
        old = {}
    now = int(time.time())
    # Only use the timestamp. Never interpret data from the container as a command.
    stamp = int(request.stat().st_mtime * 1000) if request.is_file() else 0
    force = stamp != old.get("request", 0) and stamp > 0
    reboot = Path("/var/run/reboot-required")
    reasons = Path("/var/run/reboot-required.pkgs")
    report = dict(checked=now, request=stamp, reboot=reboot.exists(), errors=[],
                  reasons=sorted(set(reasons.read_text().split())) if reboot.exists() and reasons.exists() else [],
                  kernel=os.uname().release)
    lists = Path("/var/lib/apt/lists")
    report["indexes"] = int(lists.stat().st_mtime) if lists.exists() else 0
    for key, collect in (
        ("packages", packages),
        ("runtimes", lambda: {k: {"version": v} for k, v in json.loads((out / "versions.json").read_text()).items()
                               if not k.endswith(("_candidate", "_deb"))}),
        ("images", lambda: images(old.get("images", {}), force, now)),
    ):
        try:
            report[key] = collect()
            report[key + "_at"] = now
        except Exception as err:
            print(key, type(err).__name__, file=sys.stderr)
            report["errors"].append(key)
            if key in old:
                report[key] = old[key]
                report[key + "_at"] = old.get(key + "_at", 0)
    report["history"] = changes(old, report, now)
    with tempfile.NamedTemporaryFile("w", dir=out, delete=False) as tmp:
        json.dump(report, tmp, separators=(",", ":"))
        os.fchmod(tmp.fileno(), 0o644)
    os.replace(tmp.name, target)


if __name__ == "__main__":
    folder = Path(sys.argv[1])
    with (folder / ".updates.lock").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            sys.exit(0)
        scan(folder, Path(__file__).resolve().parent.parent / ".monitor-requests" / "check")
