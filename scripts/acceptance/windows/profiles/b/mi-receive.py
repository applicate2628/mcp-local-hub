"""Receive one closed B migration diagnostic without starting any process.

An original that failed keeps its failure. Missing terminal controls leave
capture access blocked. A positive result gives no full-suite credit.
"""

import datetime
import hashlib
import json
from pathlib import Path
import re
import sys


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def get(path):
    return json.loads(path.read_bytes())


def pin(path, entry):
    assert Path(entry["path"]) == path and path.stat().st_size == entry["bytes"], path
    assert sha(path) == entry["sha256"], path


def checked_inputs(control, config, original):
    rows = get(control / "mi-inputs.json")
    pins = {Path(row["path"]): row["sha256"] for row in rows}
    assert len(pins) == len(rows) and all(path.is_absolute() for path in pins)
    source = Path(config["source"])
    observed = {name: pins[source / name] for name in config["observed_files"]}
    assert original["step_inputs"] == [{"name": "migration", "files": observed}]
    # The parent resource can already be restored. Compare the original
    # step observation, without re-opening a temporary checkout path.
    table = source / "internal/cli/migrate_serena_integration_windows_test.go"
    assert sha(table) == pins[table]
    body = re.search(r"var migrateIntegrationRoots = map\[string\]bool\{([^}]*)\}", table.read_text("utf-8"))
    names = re.findall(r'"(Test\w+)":\s+true,', body.group(1))
    assert len(names) == len(set(names)) == 15
    return pins, names


def closed_parent(control, config_sha, inputs_sha):
    parent = control / "mi-all"
    outer = get(control / "mi-all-outer.json")
    assert outer["disposed"] and outer["runner_original_wait"]
    assert not outer["waitErrors"] and outer["ordinary"]
    assert outer["configSHA"] == config_sha == sha(control / "mi-all.json")
    assert outer["inputsSHA"] == inputs_sha == sha(control / "mi-inputs.json")
    config = get(control / "mi-all.json")
    assert config["run"] == "mi-all" and len(config["steps"]) == 1
    step = config["steps"][0]
    assert step["name"] == "migration" and step["timeout"] == 360
    received = get(parent / "root-receiving.json")
    assert received["original_controller_reaped"] and received["controller_capture_handles_closed"]
    assert received["receipt_sha256"] == sha(parent / "receipt.json")
    original = get(parent / "receipt.json")
    assert original["config_sha256"] == config_sha and original["source"] == config["source"]
    assert original["expected_head"] == config["head"] and len(original["commands"]) == 2
    for command in original["commands"]:
        native = command["native"]
        assert native["direct_reaped"] and native["active_zero"] and native["handles_closed"]
        assert command["original_readers_joined"]
        assert command["completion_receiving"]["lifecycle_state"] == "CLOSED"
        assert all(command["io"][s]["eof"] for s in ("stdout", "stderr"))
    argv = original["commands"][1]["argv"]
    assert argv == step["argv"]
    assert argv[1:7] == ["test", "-json", "-count=1", "-timeout", "5m", "-run"]
    assert len(argv) == 11 and argv[8] == "-ldflags" and argv[10] == "./internal/cli/"
    pins, names = checked_inputs(control, config, original)
    assert argv[7] == "^(" + "|".join(names) + ")$"
    assert outer["exit"] == received["controller_exit_code"]
    return config, original, set(names), outer["exit"], pins


def closed_children(private, config, roots):
    records = {}
    for folder in (private / "evidence").iterdir():
        path = folder / "owner-receipt.json"
        owner = get(path)
        request = get(folder / "request.json")
        root = request["root"]
        assert request == owner["request"] and root in roots and root not in records
        assert Path(request["evidence_directory"]) == folder
        assert Path(request["working_directory"]) == Path(config["source"]) / "internal" / "cli"
        pin(private / "fixture.json", request["fixture"])
        assert owner["schema"] == "serena-integration-test-owner-receipt-v1"
        assert owner["status"] in ("PASS", "FAIL") and owner["result"]["qualification"] != "UNKNOWN"
        assert owner["native_complete"] and owner["io_complete"], root
        native = owner["native"]
        assert native["RootWaitKnown"] and native["MembersExited"] and native["AccountingKnown"], root
        assert not native["NoChildKnown"] and native["Error"] is None, root
        assert native["HandlesClosed"] and native["FinalActive"] == 0, root
        io = owner["io"]
        for side in ("Stdin", "StdoutRead", "StdoutWrite", "StderrRead", "StderrWrite"):
            assert io[side]["Closed"] and io[side]["CloseError"] is None, (root, side)
        for side in ("Stdout", "Stderr"):
            assert io[side]["WorkerComplete"] and io[side]["EOF"], (root, side)
            assert io[side]["Error"] is None and not io[side]["LimitExceeded"], (root, side)
        records[root] = folder, owner, sha(path)
    assert roots == set(records), roots - set(records)
    return records


def checked_events(parent, original):
    for name, command in zip(("head", "migration"), original["commands"], strict=True):
        for side in ("stdout", "stderr"):
            path = parent / f"{name}.{side}.txt"
            assert Path(command[side]) == path and sha(path) == command[side + "_sha256"]
            assert path.stat().st_size == command["io"][side]["bytes_stored"]
    assert (parent / "head.stdout.txt").read_text("utf-8").strip() == original["expected_head"]
    data = (parent / "migration.stdout.txt").read_bytes()
    return [json.loads(line) for line in data.splitlines() if line.strip()]


def checked_product(private, fixture, pins):
    product = get(private / "product-fixture.json")
    assert product["source_epoch"] == fixture["source_epoch"]
    assert product["product_version"] == fixture["version"]
    bundle = private / "bundle"
    assert Path(product["product_root"]) == bundle
    members = {}
    for key, relative in (("canonical_entry", "mcphub.exe"), ("product", "mcphub-product/mcphub.exe"),
                          ("identity", "windows-product-identity.json")):
        file = bundle / relative
        assert sha(file) == product[key + "_sha256"] == pins[file]
        members[key] = {"path": str(file), "sha256": pins[file]}
    return {"build_id": product["build_id"], "reverse_projection": product["reverse_projection"], **members}


def check_child_product(actual, expected, fixture):
    assert actual["SourceEpoch"] == fixture["source_epoch"]
    entry = actual["EntrySet"]
    assert all(entry[k] == v for k, v in expected.items())
    artifact = entry["product_artifact"]
    assert artifact["role"] == "product"
    assert all(artifact[k] == fixture[k] for k in ("version", "commit", "build_date"))
    assert all(artifact[k] == expected["product"][k] for k in ("path", "sha256"))


def check_result(root, folder, owner, fixture, product):
    result = get(folder / "result.json")
    assert result == owner["result"] and result["root"] == root
    assert result["nonce"] == owner["request"]["nonce"]
    assert result["qualification"] == "PASS" and result["package_exit_code"] == 0
    assert owner["native"]["RootExitCode"] == 0
    assert result["fixture_sha256"] == owner["request"]["fixture"]["sha256"]
    assert result["mode"] == fixture["mode"] and result["root_entries"] == 1
    assert result["root_completed"] and not result["root_failed"] and not result["root_skipped"]
    publisher = result["publisher"]
    image = publisher["image"]
    assert publisher["purpose"] == "serena-integration-v1" and image["resources_closed"]
    assert image["image_sha256"] == fixture["image"]["sha256"]
    check_child_product(result["command_product"], product, fixture)
    assert all(image[k] == fixture[k] for k in ("source_epoch", "commit", "version", "build_date"))
    identity = owner["native"]["RootIdentity"]
    assert identity["Known"] and identity["PID"] == publisher["native"]["pid"]
    assert identity["NativeBirthFILETIME"] == publisher["native"]["native_birth_filetime"]
    names = {root}
    if root == "TestMigrateSerena_PostCommitTimeoutSupervisorNotAlive_FailsLoud":
        names = {root + "/" + leaf for leaf in ("dead_supervisor", "undeterminable_probe")}
    assert set(result["scopes"]) == names
    calls = int(root != "TestWorkspaceRegisterSerena_NativePreparationProducerToTerminalFrame")
    for name, scope in result["scopes"].items():
        assert scope["completed"] and not scope["failed"] and not scope["skipped"], name
        assert scope["api_created"] and scope["provider_calls"] == calls
        assert not scope["namespace_close_error"]
        namespace = scope["namespace"]
        assert namespace["acquired"] and namespace["own_handles_closed"]
        assert namespace["origin"] == "private-integration"
        assert namespace["source_epoch"] == fixture["source_epoch"]
        assert namespace["source_commit"] == fixture["commit"]
        assert namespace["principal_sid_sha256"] == publisher["native"]["principal_sid_sha256"]
    return len(names)


def receive_children(records, fixture, product):
    earliest = min((f / "request.json").stat().st_birthtime_ns for f, _, _ in records.values())
    failures = []
    leaves = 0
    for root, (folder, owner, digest) in sorted(records.items()):
        for side in ("stdout", "stderr"):
            pin(folder / (side + ".txt"), owner[side])
            assert owner[side]["bytes"] == owner["io"][side.title()]["Bytes"]
        # File creation times are diagnostic estimates, never the exit or cleanup proof.
        begin = (folder / "request.json").stat().st_birthtime_ns
        end = (folder / "owner-receipt.json").stat().st_birthtime_ns
        cutoff = datetime.datetime.fromisoformat(owner["request"]["work_deadline"]).timestamp()
        print("child", root, owner["status"], owner["native"]["RootExitCode"],
              "start", round((begin - earliest) / 1e9, 3),
              "duration", round((end - begin) / 1e9, 3),
              "before_work_cutoff", round(cutoff - end / 1e9, 3), digest)
        if owner["status"] == "PASS":
            leaves += check_result(root, folder, owner, fixture, product)
        else:
            failures.append(root)
    assert not failures and leaves == 16, (failures, leaves)
    return leaves


def main():
    if not __debug__:
        raise RuntimeError("Optimization disables receipt checks")
    if len(sys.argv) != 5:
        raise SystemExit("Use mi-receive.py CONTROL PRIVATE CONFIG_SHA256 INPUTS_SHA256")
    control, private = map(Path, sys.argv[1:3])
    assert control.is_absolute() and private.is_absolute() and control != private
    config, original, roots, exit_code, pins = closed_parent(control, *sys.argv[3:])
    env = config["environment"]
    assert Path(env["MCPHUB_SERENA_INTEGRATION_EVIDENCE"]) == private / "evidence"
    assert Path(env["MCPHUB_SERENA_INTEGRATION_FIXTURE"]) == private / "fixture.json"
    assert env["MCPHUB_SERENA_INTEGRATION_FIXTURE_SHA256"] == sha(private / "fixture.json")
    for file in ("fixture.json", "integration.exe", "product-fixture.json"):
        assert sha(private / file) == pins[private / file], file
    fixture = get(private / "fixture.json")
    assert fixture["commit"] == config["head"] and fixture["mode"] == "default"
    pin(private / "integration.exe", fixture["image"])
    pin(private / "product-fixture.json", fixture["command_product_fixture"])
    product = checked_product(private, fixture, pins)
    records = closed_children(private, config, roots)
    print("closed original native children", len(records), "controller", original["status"], exit_code)

    # Neither parent nor child captures are opened until every original has closed.
    events = checked_events(control / "mi-all", original)
    leaves = receive_children(records, fixture, product)
    terminals = [e["Test"] for e in events if "Test" in e and e["Action"] in ("pass", "skip", "fail")]
    assert len(terminals) == 15 and set(terminals) == roots
    assert not any(e["Action"] in ("skip", "fail") for e in events)
    assert original["status"] == "PASS" and not exit_code
    assert all(command["exit_code"] == 0 for command in original["commands"])
    assert events[-1]["Action"] == "pass" and "Test" not in events[-1]
    print("PASS", len(roots), "parents,", len(records), "native children,",
          leaves, "namespace leaves, elapsed seconds", events[-1]["Elapsed"])


if __name__ == "__main__":
    main()
