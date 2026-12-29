from __future__ import annotations

import hashlib
import json
import math
import os
import re
from collections.abc import Iterable, Iterator
from dataclasses import dataclass, field
from decimal import Decimal
from pathlib import Path
from typing import Any, BinaryIO

HFSS_SPARAMS_GENERATION_PREFIX = "hfss_sparams_"
HFSS_SPARAMS_MANIFEST = "hfss_sparams_manifest.json"
_MANIFEST_PATH = re.compile(
    rf"({re.escape(HFSS_SPARAMS_GENERATION_PREFIX)}[a-z0-9_]+)/{re.escape(HFSS_SPARAMS_MANIFEST)}"
)
_MANIFEST_SCHEMA = "mcphub.hfss.sparams.v1"
_ARTIFACT = re.compile(r"hfss_generalized\.s([1-9][0-9]*)p")
_SHA256 = re.compile(r"[0-9a-fA-F]{64}")
_NUMBER = re.compile(r"[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[Ee][+-]?[0-9]+)?")
_PORT = re.compile(r"port\[([1-9][0-9]*)\]\s*=\s*(\S.*)", re.IGNORECASE)
_METADATA = re.compile(r"(gamma|port\s+impedance)(?:\s+(.*))?", re.IGNORECASE)
_UNIT_EXPONENT = {"hz": 0, "khz": 3, "mhz": 6, "ghz": 9}


def _real(token: str) -> float:
    if not _NUMBER.fullmatch(token):
        raise ValueError("invalid numeric value in HFSS Touchstone data")
    number = float(token)
    if not math.isfinite(number):
        raise ValueError("non-finite numeric value in HFSS Touchstone data")
    return number


def _complex_pair(values: list[float], port_index: int) -> dict[str, float]:
    offset = 2 * port_index
    return {"real": values[offset], "imag": values[offset + 1]}


@dataclass
class _FrequencyBlock:
    frequency_hz: float
    remaining_matrix_values: int
    metadata: dict[str, list[float]] = field(default_factory=dict)
    continuation: str | None = None

    def add_metadata(self, name: str, payload: str, port_count: int) -> None:
        if name in self.metadata:
            raise ValueError(f"duplicate HFSS {name} comment for one frequency")
        self.metadata[name] = []
        self.continuation = name
        self.read_comment_values(payload, port_count)

    def read_comment_values(self, payload: str, port_count: int) -> None:
        assert self.continuation is not None
        values = self.metadata[self.continuation]
        values.extend(_real(token) for token in payload.split())
        if len(values) > 2 * port_count:
            raise ValueError("HFSS metadata contains too many complex port pairs")
        if len(values) == 2 * port_count:
            self.continuation = None

    def result(self, port_names: tuple[str, ...]) -> dict[str, Any]:
        if self.remaining_matrix_values:
            raise ValueError("incomplete HFSS S matrix for one frequency")
        if self.continuation is not None or set(self.metadata) != {"gamma", "port impedance"}:
            raise ValueError("incomplete HFSS Gamma and Port Impedance pairing for one frequency")
        return {
            "frequency_hz": self.frequency_hz,
            "ports": [
                {
                    "port": index + 1,
                    "name": name,
                    "gamma": _complex_pair(self.metadata["gamma"], index),
                    "port_impedance_ohm": _complex_pair(self.metadata["port impedance"], index),
                }
                for index, name in enumerate(port_names)
            ],
        }


def parse_hfss_port_metadata(lines: Iterable[str], port_count: int) -> list[dict[str, Any]]:
    """Read the HFSS native generalized RI layout without projecting its S matrix."""
    if type(port_count) is not int or port_count < 1:
        raise ValueError("invalid HFSS Touchstone port count")
    points: list[dict[str, Any]] = []
    port_labels: dict[int, str] = {}
    port_names: tuple[str, ...] = ()
    hfss_export = False
    generalized = False
    exponent: int | None = None
    block: _FrequencyBlock | None = None

    for line in lines:
        body, separator, comment = line.partition("!")
        body = body.strip()
        comment = comment.strip()
        if body.startswith("#"):
            options = body[1:].lower().split()
            if (
                exponent is not None
                or len(options) not in (3, 5)
                or options[0] not in _UNIT_EXPONENT
                or options[1:3] != ["s", "ri"]
                or (len(options) == 5 and options[3] != "r")
            ):
                raise ValueError("HFSS Touchstone options must declare native RI S data")
            if len(options) == 5:
                _real(options[4])
            exponent = _UNIT_EXPONENT[options[0]]
        elif body:
            if not hfss_export or not generalized or exponent is None:
                raise ValueError("HFSS Touchstone data is not verified native generalized RI output")
            if not port_names:
                if len(port_labels) != port_count:
                    raise ValueError("HFSS Touchstone port labels do not cover the declared ports")
                port_names = tuple(port_labels[index] for index in range(1, port_count + 1))
            values = iter(body.split())
            if block is None or not block.remaining_matrix_values:
                if block is not None:
                    points.append(block.result(port_names))
                token = next(values)
                _real(token)
                frequency = float(Decimal(token).scaleb(exponent))
                if (
                    not math.isfinite(frequency)
                    or frequency < 0
                    or (points and frequency <= points[-1]["frequency_hz"])
                ):
                    raise ValueError("HFSS Touchstone frequencies are invalid, duplicate or out of order")
                block = _FrequencyBlock(frequency, 2 * port_count * port_count)
            for token in values:
                _real(token)
                block.remaining_matrix_values -= 1
                if block.remaining_matrix_values < 0:
                    raise ValueError("too many HFSS S values for one frequency")

        if not separator or not comment:
            continue
        lowered = comment.casefold()
        if lowered.startswith("touchstone file exported from hfss "):
            hfss_export = True
            continue
        if lowered == "data is not renormalized":
            generalized = True
            continue
        if lowered.startswith("data is renormalized"):
            raise ValueError("renormalized HFSS Touchstone data does not carry qualified port metadata")
        if port := _PORT.fullmatch(comment):
            index = int(port[1])
            if block is not None or not 1 <= index <= port_count or index in port_labels:
                raise ValueError("HFSS Touchstone port label is misplaced, duplicate or out of range")
            port_labels[index] = port[2]
        elif metadata := _METADATA.fullmatch(comment):
            if block is None or block.remaining_matrix_values or block.continuation is not None:
                raise ValueError("HFSS port metadata must follow a complete S matrix at its frequency")
            label = " ".join(metadata[1].lower().split())
            block.add_metadata(label, metadata[2] or "", port_count)
        elif block is not None and block.continuation is not None:
            block.read_comment_values(comment, port_count)

    if block is None:
        raise ValueError("HFSS generalized Touchstone contains no frequency samples")
    points.append(block.result(port_names))
    return points


def _check_sha256(value: object, label: str) -> str:
    if not isinstance(value, str) or not _SHA256.fullmatch(value):
        raise ValueError(f"invalid HFSS {label} SHA-256")
    return value.lower()


def _job_file(root: Path, name: str) -> Path:
    path = root / name
    if path.resolve(strict=True) != path or not path.is_file():
        raise ValueError("HFSS export artifact must be a regular file in the successful job directory")
    return path


def _verified_lines(stream: BinaryIO, *, sha256: str, size: int) -> Iterator[str]:
    digest = hashlib.sha256()
    read_size = 0
    if os.fstat(stream.fileno()).st_size != size:
        raise ValueError("HFSS generalized artifact size does not match the export manifest")
    while raw := stream.readline(size - read_size + 1):
        read_size += len(raw)
        if read_size > size:
            raise ValueError("HFSS generalized artifact size does not match the export manifest")
        digest.update(raw)
        yield raw.decode("utf-8")
    if read_size != size or digest.hexdigest() != sha256:
        raise ValueError("HFSS generalized artifact hash or size does not match the export manifest")


def read_hfss_port_metadata(
    job_id: str, output_dir: Path, manifest_sha256: str, *, manifest_path: str
) -> dict[str, Any]:
    """Read the exact generalized artifact recorded by the existing S export."""
    expected = _check_sha256(manifest_sha256, "S export manifest")
    root = output_dir.resolve(strict=True)
    generation = _MANIFEST_PATH.fullmatch(manifest_path)
    if generation is None:
        raise ValueError("invalid HFSS S export manifest path")
    raw = _job_file(root, manifest_path).read_bytes()
    if hashlib.sha256(raw).hexdigest() != expected:
        raise ValueError("HFSS S export manifest SHA-256 does not match")
    manifest = json.loads(raw)
    if (
        not isinstance(manifest, dict)
        or manifest.get("schema") != _MANIFEST_SCHEMA
        or manifest.get("job_id") != job_id
    ):
        raise ValueError("HFSS S export manifest does not identify this successful job")
    source = manifest.get("generalized")
    if not isinstance(source, dict) or source.get("media_type") != "application/touchstone":
        raise ValueError("HFSS S export manifest does not identify a generalized Touchstone artifact")
    artifact = source.get("path")
    if not isinstance(artifact, str):
        raise ValueError("invalid generalized HFSS S export artifact path")
    directory, _, leaf = artifact.partition("/")
    filename = _ARTIFACT.fullmatch(leaf)
    if directory != generation[1] or filename is None:
        raise ValueError("invalid generalized HFSS S export artifact path")
    artifact_sha256 = _check_sha256(source.get("sha256"), "generalized artifact")
    size = source.get("bytes")
    if type(size) is not int or size < 1:
        raise ValueError("invalid generalized HFSS S export artifact size")
    port_count = int(filename[1])
    with _job_file(root, artifact).open("rb") as stream:
        verified_lines = _verified_lines(stream, sha256=artifact_sha256, size=size)
        points = parse_hfss_port_metadata(verified_lines, port_count)
    return {
        "job_id": job_id,
        "outcome": "partial",
        "manifest_sha256": expected,
        "generalized": {
            "path": artifact,
            "sha256": artifact_sha256,
            "bytes": size,
            "media_type": "application/touchstone",
        },
        "port_count": port_count,
        "points": points,
        "unavailable": {
            "Zpv": "The native Port Impedance comment does not identify a voltage-power definition.",
            "Zpi": "The native Port Impedance comment does not identify a power-current definition.",
            "Zvi": "The native Port Impedance comment does not identify a voltage-current definition.",
            "eps_eff": "The generalized export does not declare effective permittivity.",
            "integration_line": "The generalized export does not declare the port integration line.",
            "convergence": "S-parameter export does not include adaptive convergence evidence.",
            "gamma_unit": "The native Gamma comments do not carry a unit annotation.",
            "gamma_convention": "The native Gamma comments do not declare a phasor convention.",
        },
    }
