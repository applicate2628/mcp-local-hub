"""Prepare two pinned Cargo directory sources as data, without running Cargo.

Run with the installed Windows Python (3.13+), --input <absolute JSON path>.
The admitted scope must exist; vendor, cargo-home and cargo-target must not.
Failure leaves any partial outputs in place and emits no PASS. Do not resume
into them. The original owner must retain and receive this process normally.
"""
import argparse
import hashlib
import io
import json
import ntpath
import os
import stat
import tarfile
import tomllib
from contextlib import ExitStack
from pathlib import Path

PACKAGES = {
    "windows-link-0.2.1": {
        "name": "windows-link", "version": "0.2.1", "bytes": 6133,
        "sha256": "f0805222e57f7521d6a62e36fa9163bc891acd422f971defe97d64e70d0a4fe5"},
    "windows-sys-0.61.2": {
        "name": "windows-sys", "version": "0.61.2", "bytes": 2517186,
        "sha256": "ae137229bcbd6cdf0f7b80a31df61766145077ddf49416a728b02cb3921ff3fc"},
}
RUST_ROOT = "experiments/rust-process-owner/"
SOURCE_PINS = {
    "Cargo.lock": (633, "4198fa4fdbc041142493b86b1183f3446b1e5c24236cfab1020a888bbb46c63c"),
    "Cargo.toml": (460, "4abbdc2936ced47001a6eb474143ddabad7a4235ca52e8920ae9e4d593299cdd"),
    "ffi/Cargo.lock": (746, "76b59b101ff09d63eca5fe56751167ef2dab1cbf1dfded80c771e0f7c475e30d"),
    "ffi/Cargo.toml": (325, "799e8e79ff6cd009ef9715b2c68b5c7a3d03e61ba3e2a5f69957f1848590f65f"),
}


def require(condition, message):
    if not condition:
        raise ValueError(message)


def sha256(raw):
    return hashlib.sha256(raw).hexdigest()


def ordinary(path, directory=False):
    info = path.lstat()
    require(not stat.S_ISLNK(info.st_mode) and not getattr(info, "st_file_attributes", 0) & 0x400,
            "symlink/reparse point: " + str(path))
    require(stat.S_ISDIR(info.st_mode) if directory else stat.S_ISREG(info.st_mode),
            "unexpected file kind: " + str(path))


def full_path(value):
    path = Path(value)
    require(path.is_absolute() and ".." not in path.parts and not ntpath.isreserved(str(path)),
            "absolute, ordinary path spelling required: " + str(path))
    path = Path(os.path.abspath(path))
    for parent in reversed(path.parents):
        ordinary(parent, directory=True)
    return path


def check_source(source):
    ordinary(source, directory=True)
    result = {}
    lock = None
    for relative, (size, digest) in SOURCE_PINS.items():
        path = full_path(source / (RUST_ROOT + relative))
        ordinary(path)
        raw = path.read_bytes()
        require((len(raw), sha256(raw)) == (size, digest), "Source pin differs: " + relative)
        result[RUST_ROOT + relative] = {"bytes": size, "sha256": digest}
        if relative == "ffi/Cargo.lock":
            lock = tomllib.loads(raw.decode("utf-8"))
    external = {p["name"] + "-" + p["version"]: p for p in lock["package"] if "source" in p}
    require(set(external) == set(PACKAGES), "locked external package set differs")
    for name, pin in PACKAGES.items():
        require(external[name]["source"] == "registry+https://github.com/rust-lang/crates.io-index"
                and external[name]["checksum"] == pin["sha256"], "locked archive checksum differs")
    return result


def inspect_archive(archive, package):
    members = archive.getmembers()
    explicit = set()
    nodes = {}
    expected = {}
    manifest = None
    for member in members:
        require(member.type in (tarfile.REGTYPE, tarfile.AREGTYPE, tarfile.DIRTYPE)
                and member.sparse is None, "link/special/sparse archive entry: " + member.name)
        name = member.name[:-1] if member.isdir() and member.name.endswith("/") else member.name
        parts = name.split("/")
        require(parts[0] == package and "\\" not in name
                and all(p not in ("", ".", "..") and not ntpath.isreserved(p) for p in parts),
                "unsafe archive path: " + name)
        require(name.casefold() not in explicit, "duplicate archive path: " + name)
        explicit.add(name.casefold())
        for length in range(1, len(parts) + 1):
            prefix = "/".join(parts[:length])
            kind = "dir" if length < len(parts) or member.isdir() else "file"
            value = (prefix, kind)
            require(nodes.get(prefix.casefold(), value) == value,
                    "archive case/kind collision: " + prefix)
            nodes[prefix.casefold()] = value
        if member.isdir():
            require(member.size == 0, "nonempty directory entry")
            continue
        relative = "/".join(parts[1:])
        require(relative and relative.casefold() != ".cargo-checksum.json",
                "archive occupies generated checksum path")
        with archive.extractfile(member) as stream:
            raw = stream.read()
        require(len(raw) == member.size, "truncated archive member: " + name)
        expected[relative] = {"bytes": len(raw), "sha256": sha256(raw)}
        if relative == "Cargo.toml":
            manifest = tomllib.loads(raw.decode("utf-8"))
    require(manifest is not None and manifest["package"]["name"] == PACKAGES[package]["name"]
            and manifest["package"]["version"] == PACKAGES[package]["version"],
            "extracted Cargo package identity differs")
    directories = {p[len(package) + 1:] for p, kind in nodes.values()
                   if kind == "dir" and p != package}
    return members, expected, directories


def raise_walk_error(error):
    raise error


def verify_extracted(root, expected, expected_dirs):
    actual = set()
    actual_dirs = set()
    for directory, dirs, files in os.walk(root, followlinks=False, onerror=raise_walk_error):
        directory = Path(directory)
        ordinary(directory, directory=True)
        for name in dirs:
            path = directory / name
            ordinary(path, directory=True)
            actual_dirs.add(path.relative_to(root).as_posix())
        for name in files:
            path = directory / name
            ordinary(path)
            relative = path.relative_to(root).as_posix()
            require(relative in expected, "unexpected extracted file: " + relative)
            raw = path.read_bytes()
            require({"bytes": len(raw), "sha256": sha256(raw)} == expected[relative],
                    "extracted file readback differs: " + relative)
            actual.add(relative)
    require(actual == set(expected) and actual_dirs == expected_dirs, "extraction census differs")


def create_readback(path, raw):
    with path.open("xb") as stream:
        stream.write(raw)
    ordinary(path)
    require(path.read_bytes() == raw, "generated file readback differs: " + str(path))
    return {"path": str(path), "bytes": len(raw), "sha256": sha256(raw)}


def cargo_config(vendor):
    # Forward slashes avoid Windows backslash escapes. JSON quoting produces a
    # valid TOML basic string here; parse it back before writing the configuration.
    text = ('[source.crates-io]\nreplace-with = "vendored-sources"\n\n'
            '[source.vendored-sources]\ndirectory = ' + json.dumps(vendor.as_posix(), ensure_ascii=False) + '\n')
    require(tomllib.loads(text) == {"source": {
        "crates-io": {"replace-with": "vendored-sources"},
        "vendored-sources": {"directory": vendor.as_posix()}}}, "Cargo config roundtrip differs")
    return text.encode("utf-8")


def prepare(config):
    authorized = full_path(config["authorized_work_root"])
    scope = full_path(config["scope_root"])
    ordinary(authorized, directory=True)
    ordinary(scope, directory=True)
    require(scope != authorized and scope.is_relative_to(authorized), "scope is not a strict authorized child")
    require(set(config["archives"]) == set(PACKAGES), "exactly the two pinned archive paths required")
    source_before = check_source(scope / "source")
    vendor, cargo_home, target = (scope / name for name in ("vendor", "cargo-home", "cargo-target"))
    for path in (vendor, cargo_home, target):
        require(not os.path.lexists(path), "output already exists; preserve it: " + str(path))
    prepared = []
    packages = []
    with ExitStack() as stack:
        # Read each .crate once; preflight both in-memory archives before creating
        # outputs. Never write the installed registry or execute package sources.
        for package, pin in PACKAGES.items():
            path = full_path(config["archives"][package])
            ordinary(path)
            raw = path.read_bytes()
            require((len(raw), sha256(raw)) == (pin["bytes"], pin["sha256"]),
                    "archive bytes differ: " + package)
            archive = stack.enter_context(tarfile.open(fileobj=io.BytesIO(raw), mode="r:gz", errorlevel=2))
            members, expected, directories = inspect_archive(archive, package)
            prepared.append((package, path, archive, members, expected, directories))
        for path in (vendor, cargo_home, target):
            path.mkdir()  # CreateNew; no exist_ok and no cleanup on failure.
        for package, path, archive, members, expected, directories in prepared:
            root = vendor / package
            require(not os.path.lexists(root), "package output already exists")
            # A newly created vendor root, one package prefix per archive and
            # preflight rejection of all duplicate/link aliases prevent overwrites.
            archive.extractall(path=vendor, members=members, filter="data")
            verify_extracted(root, expected, directories)
            checksum = {"files": {name: row["sha256"] for name, row in expected.items()},
                        "package": PACKAGES[package]["sha256"]}
            checksum_file = create_readback(root / ".cargo-checksum.json",
                (json.dumps(checksum, sort_keys=True, separators=(",", ":")) + "\n").encode("utf-8"))
            packages.append({"package": package, "archive": str(path), **PACKAGES[package],
                "directory": str(root), "files": len(expected), "directories": len(directories),
                "extracted_bytes": sum(row["bytes"] for row in expected.values()),
                "checksum_file": checksum_file})
    config_file = create_readback(cargo_home / "config.toml", cargo_config(vendor))
    require(check_source(scope / "source") == source_before, "Source Cargo inputs changed")
    require(not any(target.iterdir()), "new Cargo target unexpectedly populated")
    return {"schema": "c-clock-offline-cargo-vendor-v1", "status": "PASS", "scope": str(scope),
        "packages": packages, "config_file": config_file,
        "environment": {"CARGO_HOME": str(cargo_home), "CARGO_TARGET_DIR": str(target)},
        "source_cargo_inputs_before_after": source_before,
        "archive_reads": 2, "source_code_executed": False, "cargo_or_build_run": False}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", type=Path, required=True)
    args = parser.parse_args()
    path = full_path(args.input)
    ordinary(path)
    print(json.dumps(prepare(json.loads(path.read_bytes())), sort_keys=True))


if __name__ == "__main__":
    main()
