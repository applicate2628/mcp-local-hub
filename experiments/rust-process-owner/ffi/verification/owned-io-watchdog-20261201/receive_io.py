"""Data-only receipt and Go-event validation; never starts a process."""
import argparse
import collections
import hashlib
import importlib.util
import json
from pathlib import Path
import sys

RECEIVER_SHA = "571d391a2b1377fef8f93ee8f8abb93f12ffbb2ad652a6d35f791d2c0ed9ae1e"
ORDINARY = [
    "TestIOCancelWaitDoesNotCloseBlockedWriter",
    "TestIOCanceledObserverCanResumeNormalDrainWithoutStop",
    "TestIORootExitIsNotOutputEOFWhileDescendantLives",
    "TestIONativeSettlementDoesNotDiscardUnreadFinalBytes",
    "TestIOEndpointOwnerCanInterruptReadWithoutStoppingChild",
]
CONTROLLED = {
    "TestOwnedIOControlledTimeouts": "fail",
    "TestOwnedIOControlledTimeouts/reader": "fail",
    "TestOwnedIOControlledTimeouts/closer": "fail",
    "TestOwnedIOControlledStickyDeadline": "fail",
    "TestOwnedIOControlledStickyDeadline/work": "fail",
    "TestOwnedIOControlledStickyDeadline/cleanup": "fail",
    "TestOwnedIOControlledInterruption": "pass",
}
MARKERS = [
    "OWNED_IO_CONTROL_PASS held_reader originals_received=true close_attempts=1 timeout_preserved=true",
    "OWNED_IO_CONTROL_PASS held_closer originals_received=true close_attempts=1 timeout_preserved=true",
    "OWNED_IO_CONTROL_PASS late_work original_received=true timeout_preserved=true",
    "OWNED_IO_CONTROL_PASS late_cleanup originals_received=true timeout_preserved=true",
    "OWNED_IO_CONTROL_PASS interruption originals_received=true close_attempts=1 expected_error_preserved=true",
]


def events(path, expected, package_action):
    raw = Path(path).read_bytes()
    rows = [json.loads(line) for line in raw.decode("utf-8").splitlines()]
    runs = collections.Counter(row["Test"] for row in rows if row.get("Action") == "run")
    assert runs == collections.Counter({name: 1 for name in expected})
    terminals = [row for row in rows if row.get("Action") in ("pass", "fail", "skip")]
    actual = collections.Counter((row["Test"], row["Action"]) for row in terminals if "Test" in row)
    assert actual == collections.Counter({(name, status): 1 for name, status in expected.items()})
    packages = [row for row in terminals if "Test" not in row]
    assert len(packages) == 1 and packages[0]["Action"] == package_action
    output = "".join(row.get("Output", "") for row in rows)
    assert "DATA RACE" not in output and "race detected during execution" not in output
    return {"test_results": [{"name": row["Test"], "actual_status": row["Action"],
                              "elapsed_seconds": row.get("Elapsed")}
                             for row in terminals if "Test" in row],
            "package_actual_status": package_action,
            "package_elapsed_seconds": packages[0].get("Elapsed"),
            "event_count": len(rows)}, output


def main():
    parser = argparse.ArgumentParser()
    for name in ("config", "original", "maps", "receiver"):
        parser.add_argument("--" + name, type=Path, required=True)
    args = parser.parse_args()
    assert hashlib.sha256(args.receiver.read_bytes()).hexdigest() == RECEIVER_SHA
    definition = importlib.util.spec_from_file_location("original_receiver", args.receiver)
    receiver = importlib.util.module_from_spec(definition)
    definition.loader.exec_module(receiver)
    config = json.loads(args.config.read_bytes())
    pins = json.loads(args.maps.read_bytes())
    captures = args.original / "captures"
    original = receiver.receive(args.config, args.original / "receipt.json",
                                args.original / "root-receiving.json", captures,
                                [pins] * len(config["steps"]))
    assert [row["exit_code"] for row in original["commands"]] == [0, 0, 0, 1, 0]
    assert original["capture_files"] == original["reader_joins"] == 10
    assert len(pins) == 91 and len(config["steps"]) == 4
    ordinary, _ = events(captures / "ordinary-five-io-roots.stdout.txt",
                         {name: "pass" for name in ORDINARY}, "pass")
    controlled, output = events(captures / "controlled-io-receiving.stdout.txt", CONTROLLED, "fail")
    assert all(output.count(marker) == 1 for marker in MARKERS)
    assert output.count("OWNED_IO_CONTROL_PASS") == len(MARKERS)
    assert output.count("owned test I/O previously exceeded its receipt deadline") == 2
    assert output.count("owned test I/O: pipe EOF watchdog expired") == 2
    for path in captures.glob("*.stderr.txt"):
        assert path.read_bytes() == b"", str(path)
    report = {"schema": "c631-owned-io-runtime-qualification-v1",
              "status": "SCOPED_FUNCTIONAL_ACCEPTED", "ordinary_go_exit": 0,
              "controlled_go_exit": 1, "controlled_scope": "Expected failures remain actual FAIL; originals received.",
              "original_receiving": original, "maps": 4, "pins_per_map": 91,
              "ordinary": ordinary, "controlled": controlled, "control_observations": MARKERS,
              "native_receipt": receiver.pin(args.original / "receipt.json"),
              "controller_receipt": receiver.pin(args.original / "root-receiving.json"),
              "config": receiver.pin(args.config), "input_pins": receiver.pin(args.maps),
              "receiver_sha256": RECEIVER_SHA,
              "limits": "Five affected IO roots only; no full ordinary rerun, Rust rebuild, natural FreeLibrary failure, old-v6 recovery, or whole-C acceptance."}
    print(json.dumps(report, indent=2, ensure_ascii=False))


if __name__ == "__main__":
    if not (sys.flags.isolated and sys.flags.no_site and sys.flags.dont_write_bytecode):
        raise RuntimeError("isolated interpreter flags required")
    main()
