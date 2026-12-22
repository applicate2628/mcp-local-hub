"""Render a fresh DATA-only independent receiver using the published renderer."""
import sys
sys.dont_write_bytecode = True
import argparse, ast, json, os, runpy
from pathlib import Path

CONSTANTS = ("TASK", "TOP", "RUNTIME", "RUNS", "RUN", "SOURCE", "COMMIT", "TREE",
             "SOURCE_FILE_COUNT", "MANIFEST_SHA", "CONFIG_SHA")

def constants(raw):
    found = {}
    for node in ast.parse(raw).body:
        if isinstance(node, ast.Assign) and len(node.targets) == 1 and isinstance(node.targets[0], ast.Name):
            key = node.targets[0].id
            if key in CONSTANTS:
                if key in found:
                    raise RuntimeError("duplicate receiver constant")
                found[key] = ast.dump(node.value, include_attributes=False)
    if set(found) != set(CONSTANTS):
        raise RuntimeError("incomplete receiver constants")
    return found

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("workflow", "template-sha256", "old-receiver", "old-sha256",
                 "values", "values-sha256", "output"):
        parser.add_argument("--" + name, required=True)
    args = parser.parse_args()
    workflow = Path(args.workflow)
    prepare = runpy.run_path(str(workflow / "prepare.py"))
    read, sha, require = (prepare[name] for name in ("read", "sha", "require"))
    template = {"path": str(workflow / "runtime" / "receive_full_final_closed.py.in"),
                "sha256": args.template_sha256}
    old = {"path": args.old_receiver, "sha256": args.old_sha256}
    value_pin = {"path": args.values, "sha256": args.values_sha256}
    raw_old, raw_values, raw_template = read(old), read(value_pin), read(template)
    values = json.loads(raw_values)
    require(values.get("PROFILE") == "a", "exact A recovery profile required")
    output = Path(args.output)
    prepare["roles"]["_check_path"](output, future=True)
    require(output.parent.is_dir() and not os.path.lexists(output), "fresh output directory required")
    rendered = prepare["render"]("receive_full_final_closed.py", values)
    require(constants(rendered) == constants(raw_old), "recovery receiver retargeted an original constant")
    require(read(template) == raw_template and read(old) == raw_old, "rendering input changed")
    output.mkdir()
    path = output / "receive_full_final_closed.py"
    with path.open("xb") as stream:
        stream.write(rendered)
    receipt = {"schema": "fresh-original-receiver-render-v1", "native_or_test_started": False,
        "old_receiver": old, "template": template, "values": value_pin,
        "receiver": {"path": str(path), "sha256": sha(rendered)},
        "original_constants_unchanged": list(CONSTANTS)}
    data = prepare["encode"](receipt)
    with (output / "render-receipt.json").open("xb") as stream:
        stream.write(data)
    print(json.dumps({"receipt_sha256": sha(data), **receipt}))
    return 0

if __name__ == "__main__":
    raise SystemExit(main())
