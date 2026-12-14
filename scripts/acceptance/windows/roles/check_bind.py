"""Read-only binder tests. Run with Python -I -S -B check_bind.py CHECKOUT GO_EXE."""
import json
from pathlib import Path
import re
import runpy
import sys
import unittest

bind = runpy.run_path(str(Path(__file__).with_name("bind.py")))


class RoleBindings(unittest.TestCase):
    def setUp(self):
        self.workspace = source.parent / "future acceptance @@RUNS@@"
        self.runs = self.workspace / "runs"
        self.tmp = self.workspace.parent / "future short" / "d"
        self.args = (source, self.workspace, self.runs, self.tmp)

    def test_exact_role_inputs(self):
        files = bind["render_roles"](*self.args)
        self.assertEqual(len(files), 7)
        self.assertEqual(files["qualified-final-job/owner_windows.go"],
                         (source / bind["OWNER"]).read_bytes())

    def test_role_image_layout(self):
        # The adapter passes its own qualified copy to both CLI owners. The
        # tagged namespace receives the driver's copy of the native Product.
        case = self.runs / "x0123456789ab"
        product = Path("mcphub-product/mcphub.exe")
        producer = self.workspace / "producer-output"
        paths = [
            (source / "internal/cli", "acceptanceSource"),
            (self.tmp / "go-build123/b001/process.test.exe", "acceptanceGoTemp"),
            (case / "bundle" / product, "acceptanceRuns"),
            (case / "inventory", "acceptanceRuns"),
            (case / "suite", "acceptanceRuns"),
            (case / "job", "acceptanceRuns"),
            (self.runs / "n0123456789ab/n", "acceptanceRuns"),
            (self.runs / "full/native-product" / product, "acceptanceRuns"),
            (self.tmp.parent / case.name / "process.test.exe", None),
            (producer / "marked-bundle" / product, None),
        ]
        paths.extend((Path(c["argv"][-2]), None)
                     for c in bind["build_commands"](go, source, producer))
        files = bind["render_roles"](*self.args)
        for role in ("job", "namespace", "cli", "contained"):
            main = files[f"qualified-final-{role}/main_windows.go"].decode("utf-8")
            roots = {key: Path(json.loads(value)) for key, value in
                     re.findall(r'^\s*(acceptance\w+)\s*=\s*(".*")$', main, re.MULTILINE)}
            self.assertEqual(roots, {"acceptanceSource": source, "acceptanceRuns": self.runs,
                                     "acceptanceGoTemp": self.tmp})
            for image, scope in paths:
                with self.subTest(role=role, image=image):
                    owners = [k for k, root in roots.items() if root in image.parents]
                    self.assertEqual(owners, [] if scope is None else [scope])

    def test_exact_commands(self):
        producer = self.workspace / "producer-output"
        commands = bind["build_commands"](go, source, producer)
        self.assertEqual(len(commands), 6)
        for command in commands:
            role = command["name"].removeprefix("build-")
            argv = command["argv"]
            self.assertEqual(command["cwd"], str(source))
            self.assertEqual(argv[:5], [str(go), "build", "-p=1", "-mod=readonly", "-trimpath=false"])
            self.assertEqual(argv[5], "-ldflags=-H=windowsgui" if role == "namespace" else "-ldflags=")
            self.assertEqual(Path(argv[-2]).parent, producer)
            self.assertEqual(argv[-1], bind["role_targets"]()[role])

    def test_invalid_directory(self):
        for invalid in (Path("relative"), Path(source.anchor), Path(r"\\server\share\dir"),
                        self.workspace / ".." / "other", self.workspace / "nul",
                        self.workspace / "bad.", self.workspace / "out:stream", go):
            with self.subTest(path=invalid), self.assertRaises(ValueError):
                bind["render_roles"](source, self.workspace, self.runs, invalid)

    def test_misdirected_runs(self):
        for invalid in (self.workspace, self.workspace.parent / (self.workspace.name + "-sibling")):
            with self.subTest(path=invalid), self.assertRaises(ValueError):
                bind["render_roles"](source, self.workspace, invalid, self.tmp)

    def test_overlapping_scopes(self):
        for invalid in (source, source / "d", self.runs, self.runs / "d", self.workspace):
            with self.subTest(path=invalid), self.assertRaises(ValueError):
                bind["render_roles"](source, self.workspace, self.runs, invalid)
        with self.assertRaises(ValueError):
            bind["render_roles"](source, source, source / "runs", self.tmp)


if __name__ == "__main__":
    source, go = map(Path, sys.argv[1:3])
    unittest.main(argv=sys.argv[:1] + sys.argv[3:], verbosity=2)
