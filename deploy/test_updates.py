"""Unit tests for deploy/updates.py using stdlib unittest and mocks."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import types
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import updates  # noqa: E402


class FakeOrigin:
    def __init__(self, archive, trusted=True):
        self.archive = archive
        self.trusted = trusted


class FakeVersion:
    def __init__(self, ver, origins=()):
        self.ver = ver
        self.origins = list(origins)

    def _key(self):
        return tuple(int(p) if p.isdigit() else p for p in self.ver.replace("-", ".").split("."))

    def __lt__(self, other):
        return self._key() < other._key()

    def __le__(self, other):
        return self._key() <= other._key()

    def __gt__(self, other):
        return self._key() > other._key()

    def __ge__(self, other):
        return self._key() >= other._key()


class FakePackage:
    def __init__(self, name, installed, candidate, versions, upgradable=True, fullname=None):
        self.name = name
        self.fullname = fullname or name
        self.is_installed = True
        self.is_upgradable = upgradable
        self.installed = installed
        self.candidate = candidate
        self.versions = versions


class SecurityUpgradeTest(unittest.TestCase):
    def test_detects_security_pocket_superseded_by_updates(self):
        installed = FakeVersion("1.0.0")
        sec = FakeVersion("1.0.1", [FakeOrigin("noble-security", trusted=True)])
        candidate = FakeVersion("1.0.2", [FakeOrigin("noble-updates", trusted=True)])
        pkg = FakePackage("openssl", installed, candidate, [installed, sec, candidate])
        self.assertTrue(updates.security_upgrade(pkg))

    def test_ignores_untrusted_and_out_of_range_versions(self):
        installed = FakeVersion("1.0.1")
        older = FakeVersion("1.0.0", [FakeOrigin("noble-security", trusted=True)])
        untrusted = FakeVersion("1.0.2", [FakeOrigin("noble-security", trusted=False)])
        above = FakeVersion("1.0.5", [FakeOrigin("noble-security", trusted=True)])
        candidate = FakeVersion("1.0.3", [FakeOrigin("noble-updates", trusted=True)])
        pkg = FakePackage("curl", installed, candidate, [older, installed, untrusted, candidate, above])
        self.assertFalse(updates.security_upgrade(pkg))


class ImagesTest(unittest.TestCase):
    def test_multiarch_platform_digest_match_is_current(self):
        def fake_run(*args):
            if args[:3] == ("docker", "ps", "-q"):
                return "cid1\ncid2\ncid3\ncid4\ncid5"
            if args[:3] == ("docker", "inspect", "--type=container"):
                return "\n".join([
                    "/web nginx:latest sha256:aaa111 false sha256:plat1",
                    "/api ghcr.io/org/api:latest sha256:bbb222 false sha256:plat2",
                    "/ignored busybox:latest sha256:ccc333 true sha256:plat3",
                    "/pinned redis@sha256:1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef sha256:ddd444 false",
                    "/bad invalid$ref sha256:eee555 false",
                ])
            if args[:3] == ("docker", "image", "inspect"):
                img_id = args[-1]
                if img_id == "sha256:aaa111":
                    return json.dumps(["nginx@sha256:oldindex"])
                if img_id == "sha256:bbb222":
                    return json.dumps(["ghcr.io/org/api@sha256:oldapi"])
            if args[:4] == ("docker", "buildx", "imagetools", "inspect"):
                ref = args[-1]
                if ref == "nginx:latest":
                    return json.dumps({
                        "digest": "sha256:newindex",
                        "manifests": [{"digest": "sha256:plat1"}, {"digest": "sha256:otherarch"}],
                    })
                if ref == "ghcr.io/org/api:latest":
                    return json.dumps({
                        "digest": "sha256:newapi",
                        "manifests": [{"digest": "sha256:newplat2"}],
                    })
            raise AssertionError(f"unexpected command: {args}")

        with mock.patch.object(updates, "run", side_effect=fake_run):
            res = updates.images({}, force=False, now=1000)

        self.assertNotIn("ignored", res)
        self.assertEqual(res["web"]["status"], "Current")
        self.assertEqual(res["api"]["status"], "Tag changed")
        self.assertEqual(res["api"]["update"], "sha256:newapi")
        self.assertEqual(res["pinned"]["status"], "Pinned")
        self.assertEqual(res["bad"]["status"], "Unsupported")

    def test_pinned_sha_tag_and_no_digest(self):
        def fake_run(*args):
            if args[:3] == ("docker", "ps", "-q"):
                return "c1\nc2"
            if args[:3] == ("docker", "inspect", "--type=container"):
                return "\n".join([
                    "/mon ghcr.io/org/mon:sha-abcdef1 sha256:111 false",
                    "/local myapp:dev sha256:222 false",
                ])
            if args[:3] == ("docker", "image", "inspect"):
                return "[]"
            raise AssertionError(f"unexpected command: {args}")

        with mock.patch.object(updates, "run", side_effect=fake_run):
            res = updates.images({}, force=False, now=1000)

        self.assertEqual(res["mon"]["status"], "Pinned")
        self.assertEqual(res["local"]["status"], "No digest")

    def test_cache_ttl_force_and_digests_change(self):
        calls = []

        def fake_run(*args):
            calls.append(args)
            if args[:3] == ("docker", "ps", "-q"):
                return "c1\nc2"
            if args[:3] == ("docker", "inspect", "--type=container"):
                return "\n".join([
                    "/ok app:latest sha256:111 false sha256:plat1",
                    "/down down:latest sha256:222 false sha256:plat2",
                ])
            if args[:3] == ("docker", "image", "inspect"):
                return json.dumps(["repo@sha256:repo1"])
            if args[:4] == ("docker", "buildx", "imagetools", "inspect"):
                return json.dumps({"digest": "sha256:plat1", "manifests": []})
            raise AssertionError(f"unexpected command: {args}")

        prev = {
            "ok": {
                "ref": "app:latest",
                "version": "sha256:111",
                "digests": ["sha256:repo1", "sha256:plat1"],
                "status": "Current",
                "checked": 1000,
            },
            "down": {
                "ref": "down:latest",
                "version": "sha256:222",
                "digests": ["sha256:repo1", "sha256:plat2"],
                "status": "Unavailable",
                "checked": 1000,
            },
        }

        with mock.patch.object(updates, "run", side_effect=fake_run):
            # Within 1h TTL for Unavailable and 6h TTL for Current: no remote inspect
            updates.images(prev, force=False, now=1000 + 1800)
            self.assertFalse(any(c[:3] == ("docker", "buildx", "imagetools") for c in calls))

            # After 1h TTL (3601s): Unavailable refreshes, Current stays cached
            calls.clear()
            updates.images(prev, force=False, now=1000 + 3601)
            imagetools_refs = [c[-1] for c in calls if c[:3] == ("docker", "buildx", "imagetools")]
            self.assertEqual(imagetools_refs, ["down:latest"])

            # When digests differ (e.g., newly captured platform digest): cache misses
            calls.clear()
            prev_no_plat = dict(prev)
            prev_no_plat["ok"] = dict(prev["ok"], digests=["sha256:repo1"])
            updates.images(prev_no_plat, force=False, now=1000 + 1800)
            imagetools_refs = [c[-1] for c in calls if c[:3] == ("docker", "buildx", "imagetools")]
            self.assertIn("app:latest", imagetools_refs)

            # Force=True refreshes both
            calls.clear()
            updates.images(prev, force=True, now=1000 + 10)
            imagetools_refs = sorted(c[-1] for c in calls if c[:3] == ("docker", "buildx", "imagetools"))
            self.assertEqual(imagetools_refs, ["app:latest", "down:latest"])

    def test_older_docker_engine_fallback(self):
        def fake_run(*args):
            if args[:3] == ("docker", "ps", "-q"):
                return "c1"
            if args[:3] == ("docker", "inspect", "--type=container"):
                if "ImageManifestDescriptor" in args[4]:
                    raise subprocess.CalledProcessError(1, "docker")
                return "/web nginx:latest sha256:111 false"
            if args[:3] == ("docker", "image", "inspect"):
                return json.dumps(["nginx@sha256:idx"])
            if args[:4] == ("docker", "buildx", "imagetools", "inspect"):
                return json.dumps({"digest": "sha256:idx", "manifests": []})
            raise AssertionError(f"unexpected command: {args}")

        with mock.patch.object(updates, "run", side_effect=fake_run):
            res = updates.images({}, force=False, now=1000)
        self.assertEqual(res["web"]["status"], "Current")


class ChangesAndScanTest(unittest.TestCase):
    def test_changes_diff_and_cap(self):
        old = {
            "packages": {"curl": {"version": "8.0"}, "oldpkg": {"version": "1.0"}},
            "images": {"web": {"ref": "nginx:1", "version": "sha256:111111111111aaaa"}},
            "runtimes": {"node": {"version": "v20.0.0"}},
            "history": [{"ts": i, "group": "packages", "name": f"p{i}", "old": "1", "new": "2"} for i in range(498)],
        }
        new = {
            "errors": ["runtimes"],
            "packages": {"curl": {"version": "8.1"}, "newpkg": {"version": "2.0"}},
            "images": {"web": {"ref": "nginx:1", "version": "sha256:222222222222bbbb"}},
            "runtimes": {"node": {"version": "v22.0.0"}},
        }
        hist = updates.changes(old, new, now=9999)
        self.assertEqual(len(hist), 500)
        events = [e for e in hist if e["ts"] == 9999]
        names = {(e["group"], e["name"]): (e["old"], e["new"]) for e in events}
        self.assertEqual(names[("packages", "curl")], ("8.0", "8.1"))
        self.assertEqual(names[("packages", "newpkg")], ("", "2.0"))
        self.assertEqual(names[("packages", "oldpkg")], ("1.0", ""))
        self.assertEqual(names[("images", "web")], ("nginx:1 · 111111111111", "nginx:1 · 222222222222"))
        # runtimes had an error, so it must be skipped
        self.assertNotIn(("runtimes", "node"), names)

    def test_scan_force_and_error_preservation(self):
        with tempfile.TemporaryDirectory() as td:
            out = Path(td)
            req = out / "check"
            req.write_text("")
            (out / "versions.json").write_text(json.dumps({
                "node": "v22.11.0",
                "nginx_deb": "1.24.0-1ubuntu1",
                "nginx_candidate": "1.24.0-1ubuntu2",
            }))
            (out / "updates.json").write_text(json.dumps({
                "request": 0,
                "packages": {"bash": {"version": "5.2"}},
                "packages_at": 100,
                "history": [],
            }))
            reboot_flag = out / "reboot-required"
            reboot_pkgs = out / "reboot-required.pkgs"
            reboot_flag.write_text("*** System restart required ***\n")
            reboot_pkgs.write_text("linux-image-6.8\nlibc6\nlinux-image-6.8\n")

            seen_force = []

            def fake_images(prev, force, now):
                seen_force.append(force)
                return {"app": {"ref": "app:1", "version": "sha256:123456789012", "status": "Current"}}

            def fail_packages():
                raise RuntimeError("no apt")

            real_path = updates.Path

            def path_override(p):
                if p == "/var/run/reboot-required":
                    return reboot_flag
                if p == "/var/run/reboot-required.pkgs":
                    return reboot_pkgs
                return real_path(p)

            with mock.patch.object(updates, "packages", side_effect=fail_packages), \
                 mock.patch.object(updates, "images", side_effect=fake_images), \
                 mock.patch.object(updates, "Path", side_effect=path_override):
                updates.scan(out, req)

            self.assertEqual(seen_force, [True])
            data = json.loads((out / "updates.json").read_text())
            self.assertTrue(data["reboot"])
            self.assertEqual(data["reasons"], ["libc6", "linux-image-6.8"])
            self.assertIn("packages", data["errors"])
            self.assertEqual(data["packages"], {"bash": {"version": "5.2"}})
            self.assertEqual(data["packages_at"], 100)
            self.assertEqual(data["runtimes"], {"node": {"version": "v22.11.0"}})


if __name__ == "__main__":
    unittest.main()
