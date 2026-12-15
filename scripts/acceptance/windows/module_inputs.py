"""Project a completed Go module download into the producer's file-proxy inputs."""
import argparse
import json
from pathlib import Path
import runpy

P = runpy.run_path(str(Path(__file__).with_name("prepare.py")))
read = P["roles"]["_read"]
require, sha = P["require"], P["sha"]


BUILD_TOOLS = {("github.com/josephspurrier/goversioninfo", "v1.5.0"),
               ("github.com/akavel/rsrc", "v0.10.2")}


def modules(text, checksums, proxy):
    decoder = json.JSONDecoder()
    rows = {}
    while text.strip():
        text = text.lstrip()
        item, end = decoder.raw_decode(text)
        text = text[end:]
        name, version = item["Path"], item["Version"]
        require((name, version) not in rows and not item.get("Error"), "duplicate or incomplete Go module")
        for field in ("Info", "GoMod", "Zip"):
            path = Path(item[field])
            require(path.is_relative_to(proxy) and ".." not in path.parts,
                    "module file outside the supplied file proxy")
            P["roles"]["_check_path"](path, file=True)
        for field, suffix in (("Sum", ""), ("GoModSum", "/go.mod")):
            require(item[field].startswith("h1:"), "missing verified Go hash")
            if checksums is not None:
                require(f"{name} {version}{suffix} {item[field]}" in checksums,
                        f"{name} {version}{suffix} differs from checked-in go.sum")
        rows[name, version] = {"path": name, "version": version, "sum": item["Sum"], "go_mod_sum": item["GoModSum"]}
    require(rows, "empty module download")
    if checksums is None:
        require(set(rows) == BUILD_TOOLS, "build.ps1 requires pinned goversioninfo and rsrc downloads")
    return [rows[key] for key in sorted(rows)]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("source", "download-json", "tools-json", "proxy", "output"):
        parser.add_argument("--" + name, type=Path, required=True)
    args = parser.parse_args()
    proxy = args.proxy
    for path in (args.source, proxy, args.output.parent):
        P["roles"]["_check_path"](path)
    require(not args.output.is_relative_to(proxy) and not args.output.is_relative_to(args.source),
            "keep the module projection outside the source and file proxy")
    mod, sums = (read(args.source / name) for name in ("go.mod", "go.sum"))
    selected = modules(read(args.download_json).decode("utf-8-sig"), set(sums.decode().splitlines()), proxy)
    build_tools = modules(read(args.tools_json).decode("utf-8-sig"), None, proxy)
    files = {}
    for path in sorted(proxy.rglob("*")):
        if path.is_dir():
            P["roles"]["_check_path"](path)
            continue
        raw = read(path)
        files[path.relative_to(proxy).as_posix()] = {**P["pin"](path, raw), "bytes": len(raw)}
    for name, version in BUILD_TOOLS:
        require(all(f"{name}/@v/{version}{suffix}" in files for suffix in (".info", ".mod", ".zip")),
                f"incomplete build tool files for {name}@{version}")
    result = {"schema": "current-source-local-go-module-inputs-v1", "go_mod_sha256": sha(mod),
              "go_sum_sha256": sha(sums), "original_file_proxy": proxy.as_uri(),
              "original_file_sumdb": "sum.golang.org " + (proxy / "sumdb/sum.golang.org").as_uri(),
              "direct_modules": selected, "build_tools": build_tools, "files": files}
    with args.output.open("xb") as stream:
        stream.write(P["encode"](result))
    print(json.dumps(P["pin"](args.output, read(args.output))))


if __name__ == "__main__":
    main()
