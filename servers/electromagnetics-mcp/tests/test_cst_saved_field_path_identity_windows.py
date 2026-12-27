from __future__ import annotations

import importlib.util
from dataclasses import replace
from pathlib import Path

import pytest


def _policy():
    name = "mcphub_em_mcp.cst_saved_field_policy"
    assert importlib.util.find_spec(name) is not None, "Windows path identity owner is missing"
    return __import__(name, fromlist=["*"])


ROLES = (
    "policy",
    "root",
    "project",
    "source_row",
    "destination_row",
    "vendor_payload",
    "clean_payload",
    "generated_header",
    "registration",
)


@pytest.mark.parametrize("role", ROLES)
@pytest.mark.parametrize(
    "component",
    [
        *(f"COM{digit}" for digit in range(1, 10)),
        *(f"LPT{digit}" for digit in range(1, 10)),
        "COM¹",
        "COM²",
        "COM³",
        "LPT¹",
        "LPT²",
        "LPT³",
        "com1.txt",
        "LpT².payload.bin",
        "NUL.txt",
        "CONIN$",
    ],
)
def test_saved_field_reserved_device_alias_properties(role: str, component: str) -> None:
    module = _policy()
    calls: list[str] = []

    class Provider:
        def prove(self, *_args, **_kwargs):
            calls.append("filesystem")
            raise AssertionError("lexically invalid path reached provider")

    with pytest.raises(module.PolicyFailure) as raised:
        module.prove_windows_path(f"C:\\allowed\\{component}", provider=Provider(), kind="file", role=role)
    assert raised.value.failure_id == "cst_saved_field.path_namespace_invalid"
    assert calls == []


@pytest.mark.parametrize(
    "raw",
    [
        r"\\server\share\model.cst",
        r"\\?\C:\allowed\model.cst",
        r"\\.\C:\allowed\model.cst",
        r"C:\allowed\model.cst:secret",
        r"C:\allowed\name. ",
        r"C:\allowed\PROGRA~1\model.cst",
        "C:\\allowed\\e\u0301.cst",
        r"C:\allowed\*.cst",
    ],
)
def test_saved_field_windows_path_identity_v1(raw: str) -> None:
    module = _policy()
    calls: list[str] = []

    class Provider:
        def prove(self, *_args, **_kwargs):
            calls.append("filesystem")

    for role in (
        "root",
        "project",
        "manifest",
        "ancillary",
        "source",
        "destination",
        "workspace",
        "vendor",
        "header",
        "payload",
        "registration",
    ):
        with pytest.raises(module.PolicyFailure) as raised:
            module.prove_windows_path(raw, provider=Provider(), kind="file", role=role)
        assert raised.value.failure_id == "cst_saved_field.path_namespace_invalid"
    assert calls == []


def test_saved_field_local_nofollow_boundary() -> None:
    module = _policy()

    class Provider:
        def __init__(self, evidence) -> None:
            self.evidence = evidence
            self.calls = 0

        def prove(self, path: Path, *, kind: str):
            self.calls += 1
            assert str(path) == "C:\\allowed\\project.cst"
            assert kind == "file"
            return self.evidence

    good = module.WindowsPathIdentityV1(
        canonical_path="C:\\allowed\\project.cst",
        volume_serial=7,
        file_id="f" * 32,
        link_count=1,
        reparse=False,
        streams=("::$DATA",),
        long_name_exact=True,
        short_name_present=False,
    )
    provider = Provider(good)
    proof = module.prove_windows_path(
        "C:\\allowed\\project.cst", provider=provider, kind="file", role="project"
    )
    assert proof == good
    assert provider.calls == 1

    mutations = (
        {"canonical_path": "C:\\allowed\\PROJECT.cst"},
        {"file_id": ""},
        {"link_count": 2},
        {"reparse": True},
        {"streams": ("::$DATA", ":secret:$DATA")},
        {"long_name_exact": False},
        {"short_name_present": True},
    )
    for role in ("project", "manifest", "source", "destination", "vendor", "payload"):
        for changes in mutations:
            invalid = replace(good, **changes)
            with pytest.raises(module.PolicyFailure) as raised:
                module.prove_windows_path(
                    "C:\\allowed\\project.cst",
                    provider=Provider(invalid),
                    kind="file",
                    role=role,
                )
            assert raised.value.failure_id == "cst_saved_field.path_identity_ambiguous"
            assert raised.value.stage == role


@pytest.mark.parametrize("entry", ("absolute", "relative", "component", "prove"))
def test_cst_malformed_unicode_maps_to_existing_namespace_id_and_stage(entry: str) -> None:
    module = _policy()
    component = "sensitive_" + chr(0xD800)
    calls = 0
    role = "source" if entry == "prove" else "project_relative"

    class Provider:
        def prove(self, *_args, **_kwargs):
            nonlocal calls
            calls += 1
            raise AssertionError("malformed path reached provider")

    with pytest.raises(module.PolicyFailure) as raised:
        if entry == "absolute":
            module.validate_windows_path_lexical("C:\\" + component, absolute=True, role=role)
        elif entry == "relative":
            module.validate_windows_path_lexical(component, absolute=False, role=role)
        elif entry == "component":
            module._validate_component(component, stage=role)
        else:
            module.prove_windows_path("C:\\" + component, provider=Provider(), kind="file", role=role)
    assert raised.value.failure_id == "cst_saved_field.path_namespace_invalid"
    assert raised.value.stage == role
    assert "sensitive_" not in str(raised.value)
    assert calls == 0


def test_cst_valid_unicode_remains_lexically_accepted() -> None:
    module = _policy()
    assert module.validate_windows_path_lexical("C:\\é\\𝄞.aedt", absolute=True, role="source") == (
        "é",
        "𝄞.aedt",
    )


@pytest.mark.parametrize(
    ("role", "kind", "streams", "accepted"),
    [
        ("root", "file", ("::$DATA",), False),
        ("root", "file", (), True),
        ("root", "directory", ("::$DATA",), False),
        ("root", "directory", (), True),
        ("source", "file", ("::$DATA",), True),
        ("source", "file", (), False),
        ("source", "directory", ("::$DATA",), True),
        ("source", "directory", (), False),
    ],
)
def test_cst_role_controls_legacy_stream_shape_independent_of_provider_kind(
    role: str, kind: str, streams: tuple[str, ...], accepted: bool
) -> None:
    module = _policy()
    raw = r"C:\allowed\source.aedt"
    evidence = module.WindowsPathIdentityV1(
        canonical_path=raw,
        volume_serial=7,
        file_id="f" * 32,
        link_count=1,
        reparse=False,
        streams=streams,
        long_name_exact=True,
        short_name_present=False,
    )
    expected_kind = kind

    class Provider:
        def prove(self, path: Path, *, kind: str):
            assert str(path) == raw
            assert kind == expected_kind
            return evidence

    if accepted:
        assert module.prove_windows_path(raw, provider=Provider(), kind=kind, role=role) == evidence
    else:
        with pytest.raises(module.PolicyFailure) as raised:
            module.prove_windows_path(raw, provider=Provider(), kind=kind, role=role)
        assert raised.value.failure_id == "cst_saved_field.path_identity_ambiguous"
        assert raised.value.stage == role


def test_cst_platform_legacy_bounded_read_and_oserror_failure(tmp_path: Path) -> None:
    policy = _policy()
    source = tmp_path / "policy.json"
    source.write_bytes(b"bounded-policy")
    platform = policy.WindowsPolicyPlatform()

    evidence, content, restricted = platform.read_verified_file(source, maximum=64)
    assert evidence.canonical_path == str(source)
    assert content == b"bounded-policy"
    assert isinstance(restricted, bool)
    with pytest.raises(OSError):
        platform.read_verified_file(source, maximum=3)
