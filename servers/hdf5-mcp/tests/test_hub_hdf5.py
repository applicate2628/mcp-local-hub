"""Exercise the project HDF5 tools through their normal MCP entry point."""

import asyncio
import json
import os
from pathlib import Path
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from fastmcp import Client
from fastmcp.client.transports import StdioTransport
from fastmcp.exceptions import ToolError

ADAPTER = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ADAPTER))
from hub_hdf5 import ProjectFiles, create_server

import h5py
import numpy as np


class Hdf5ProviderTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        directory = self.enterContext(TemporaryDirectory(prefix="hdf5-provider-"))
        self.scratch = Path(directory)
        self.root = self.scratch / "project"
        self.root.mkdir()
        self.nested = self.root / "nested"
        self.nested.mkdir()

        self.outside = self.scratch / "outside.h5"
        with h5py.File(self.outside, "w") as file:
            file["unrelated/values"] = np.array([900, 901], dtype="<i4")
        self.first = self.root / "a.h5"
        with h5py.File(self.first, "w") as file:
            file.create_dataset("group/values", data=np.arange(12, dtype="<i4").reshape(3, 4), compression="gzip")
            file["large"] = np.arange(10_001, dtype="<i8")
            file["scalar"] = np.int16(19)
            file["bools"] = [True, False]
            file["complex"] = np.array([2 + 3j])
            file["nonfinite"] = [np.nan, np.inf, 1.25]
            file["strings"] = np.array([b"aluminum"], dtype="S8")
            file["null"] = h5py.Empty("int32")
            file["soft"] = h5py.SoftLink("/group")
            file["outside_file"] = h5py.ExternalLink(str(self.outside), "/unrelated")
            file.create_dataset("external_data", shape=(2,), dtype="<i4", external=[(str(self.scratch / "raw.bin"), 0, 8)])
            layout = h5py.VirtualLayout((2,), dtype="<i4")
            layout[:] = h5py.VirtualSource(str(self.outside), "/unrelated/values", (2,))
            file.create_virtual_dataset("virtual", layout)
        self.second = self.nested / "b.h5"
        with h5py.File(self.second, "w") as file:
            file["group/values"] = np.arange(12, dtype="<i4").reshape(3, 4) + 100
        self.invalid = self.root / "invalid.h5"
        self.invalid.write_text("not an HDF5 file", encoding="ascii")

    def client(self):
        transport = StdioTransport(
            command=sys.executable,
            args=["-E", "-s", "-B", str(ADAPTER / "hub_hdf5.py"), "--root", str(self.root)],
            env={name: os.environ[name] for name in ("TEMP", "TMP", "APPDATA", "LOCALAPPDATA", "USERPROFILE") if name in os.environ},
        )
        return Client(transport)

    async def test_catalog_does_not_open_data_files(self):
        files = ProjectFiles(str(self.root))
        with patch.object(files, "open", side_effect=AssertionError("tools/list opened a data file")):
            async with Client(create_server(files)) as client:
                tools = {tool.name: tool for tool in await client.list_tools()}
        self.assertEqual(set(tools), {"list_children", "describe", "read_partial_dataset"})
        for tool in tools.values():
            self.assertIn("filename", tool.input_schema["required"])
            self.assertTrue(tool.annotations.read_only_hint)
        self.assertIn("1000", tools["read_partial_dataset"].description)

    async def test_two_files_return_actual_values_and_release_handles(self):
        async with self.client() as client:
            metadata = await client.call_tool("describe", {"filename": "a.h5", "path": "/group/values"})
            self.assertEqual(metadata.data, {
                "path": "/group/values", "kind": "dataset", "shape": [3, 4], "dtype": "int32",
            })
            first = await client.call_tool("read_partial_dataset", {
                "filename": "a.h5", "path": "/group/values", "start": [1, 1], "count": [2, 2],
            })
            second = await client.call_tool("read_partial_dataset", {
                "filename": "nested/b.h5", "path": "/group/values", "slice_spec": "1:3, 1:3",
            })
            self.assertEqual(first.data, {
                "path": "/group/values", "shape": [3, 4], "selected_shape": [2, 2], "dtype": "int32",
                "values": [[5, 6], [9, 10]],
            })
            self.assertEqual(second.data["values"], [[105, 106], [109, 110]])
            for name in (self.first, self.second):
                self.assertTrue(name.rename(name.with_suffix(".renamed")).exists())

    async def test_wide_group_replies_fit_on_stdio(self):
        # Over one MiB in UTF-8 child names alone. Preserve creation order
        # and account for the text copy, JSON escaping, ID and delimiter.
        names = [f'{index:04d}é"' + "x" * 2048 for index in reversed(range(520))]
        with h5py.File(self.first, "a") as file:
            wide = file.create_group("wide", track_order=True)
            for name in names:
                wide[name] = h5py.SoftLink("/group")

        boundary = 1024 * 1024
        proc = await asyncio.create_subprocess_exec(
            sys.executable, "-E", "-s", "-B", "-X", "utf8", str(ADAPTER / "hub_hdf5.py"),
            "--root", str(self.root), stdin=asyncio.subprocess.PIPE,
            stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.DEVNULL,
            limit=4 * boundary,
        )

        async def send(message):
            proc.stdin.write(json.dumps({"jsonrpc": "2.0", **message}).encode() + b"\n")
            await proc.stdin.drain()

        async def exchange(method, params, request_id=-(2**63)):
            await send({"id": request_id, "method": method, "params": params})
            line = await asyncio.wait_for(proc.stdout.readline(), timeout=15)
            self.assertTrue(line.endswith(b"\n"), "a complete reply must be sent")
            reply = json.loads(line)
            self.assertEqual(reply["id"], request_id)
            self.assertLessEqual(len(line), boundary)
            return reply["result"]

        async def tool(name, **arguments):
            return await exchange("tools/call", {"name": name, "arguments": {"filename": "a.h5", **arguments}})

        try:
            await exchange("initialize", {
                "protocolVersion": "2025-11-25", "capabilities": {},
                "clientInfo": {"name": "hdf5-fixture", "version": "1"},
            })
            await send({"method": "notifications/initialized"})
            small = await tool("list_children", path="/group")
            self.assertEqual(small["structuredContent"], {
                "path": "/group", "children": [{"name": "values", "kind": "dataset"}],
            })
            rejected = await tool("list_children", path="/wide")
            self.assertTrue(rejected["isError"])
            self.assertIn("offset", rejected["content"][0]["text"])
            self.assertIn("limit", rejected["content"][0]["text"])
            # This page fits as structured data alone, but the additional
            # JSON-in-text copy makes the actual response too large.
            rejected_page = await tool("list_children", path="/wide", limit=300)
            self.assertTrue(rejected_page["isError"])
            self.assertIn("smaller", rejected_page["content"][0]["text"])
            metadata = await tool("describe", path="/group/values")
            self.assertEqual(metadata["structuredContent"]["shape"], [3, 4])

            offset = 0
            returned = []
            while offset is not None:
                page = (await tool("list_children", path="/wide", offset=offset, limit=120))["structuredContent"]
                self.assertEqual({child["kind"] for child in page["children"]}, {"soft_link"})
                returned.extend(child["name"] for child in page["children"])
                offset = page["next_offset"]
                if offset is not None:
                    self.assertEqual(offset, len(returned))
                    self.assertLess(offset, len(names))
            self.assertEqual(returned, names)
        finally:
            proc.stdin.close()
            try:
                await asyncio.wait_for(proc.wait(), timeout=10)
            except TimeoutError:
                proc.kill()
                await proc.wait()

    async def test_selection_and_json_contract(self):
        async with self.client() as client:
            for path, spec, expected_shape, expected in (
                ("/scalar", "...", [], 19),
                ("/bools", "0:2", [2], [True, False]),
                ("/complex", "0:1", [1], [[2.0, 3.0]]),
                ("/nonfinite", ":", [3], [None, None, 1.25]),
                ("/large", "9998:10001", [3], [9998, 9999, 10000]),
                ("/group/values", "-1, 0:4:2", [2], [8, 10]),
            ):
                with self.subTest(path=path, selection=spec):
                    result = await client.call_tool("read_partial_dataset", {
                        "filename": "a.h5", "path": path, "slice_spec": spec,
                    })
                    self.assertEqual(result.data["selected_shape"], expected_shape)
                    self.assertEqual(result.data["values"], expected)

            for supplied, message in (
                ({}, "explicit"),
                ({"slice_spec": ":"}, "at most 1000"),
                ({"slice_spec": "0:0"}, "select values"),
                ({"slice_spec": "0:10:-1"}, "positive step"),
                ({"start": "", "count": "1"}, "integers"),
                ({"start": "0", "count": "0"}, "positive count"),
                ({"start": "10000", "count": "2"}, "fit in"),
                ({"start": [0], "count": [1], "slice_spec": "0:1"}, "explicit"),
            ):
                with self.subTest(selection=supplied), self.assertRaisesRegex(ToolError, message):
                    await client.call_tool("read_partial_dataset", {"filename": "a.h5", "path": "/large", **supplied})
            strings = await client.call_tool("describe", {"filename": "a.h5", "path": "/strings"})
            self.assertEqual(strings.data["dtype"], "|S8")
            for path, message in (("/null", "no selectable values"), ("/strings", "inline reads"), ("", "absolute HDF5")):
                with self.subTest(path=path), self.assertRaisesRegex(ToolError, message):
                    await client.call_tool("read_partial_dataset", {"filename": "a.h5", "path": path, "slice_spec": "..."})

    async def test_refuses_hdf5_links_and_external_dataset_storage(self):
        async with self.client() as client:
            listing = await client.call_tool("list_children", {"filename": "a.h5"})
            kinds = {item["name"]: item["kind"] for item in listing.data["children"]}
            self.assertEqual(kinds["soft"], "soft_link")
            self.assertEqual(kinds["outside_file"], "external_link")
            self.assertEqual(kinds["group"], "group")
            self.assertEqual(kinds["virtual"], "dataset")
            for path in ("/soft/values", "/outside_file/values", "/external_data", "/virtual"):
                with self.subTest(path=path), self.assertRaisesRegex(ToolError, "hard links|external storage"):
                    await client.call_tool("read_partial_dataset", {
                        "filename": "a.h5", "path": path, "slice_spec": "0:1",
                    })
            self.assertTrue(self.first.rename(self.first.with_suffix(".renamed")).exists())

    async def test_refuses_outside_and_malformed_files_then_releases_handles(self):
        hardlink = self.root / "other-name.h5"
        os.link(self.outside, hardlink)
        async with self.client() as client:
            for filename, message in (
                ("../outside.h5", "relative"),
                (str(self.outside), "relative"),
                ("a.h5:stream", "relative"),
                ("missing.h5", "does not exist"),
                ("other-name.h5", "single Windows file name"),
                ("invalid.h5", "HDF5 could not open"),
            ):
                with self.subTest(filename=filename), self.assertRaisesRegex(ToolError, message):
                    await client.call_tool("describe", {"filename": filename})
            self.assertTrue(self.invalid.rename(self.invalid.with_suffix(".renamed")).exists())

    async def test_refuses_host_symlink(self):
        link = self.root / "redirect.h5"
        try:
            link.symlink_to(self.outside)
        except OSError as error:
            if getattr(error, "winerror", None) == 1314:
                self.skipTest("The host did not grant symbolic link creation.")
            raise
        async with self.client() as client:
            with self.assertRaisesRegex(ToolError, "reparse points"):
                await client.call_tool("describe", {"filename": link.name})

    async def test_refuses_a_replaced_root(self):
        async with self.client() as client:
            original = self.root.rename(self.root.with_name("original"))
            self.root.mkdir()
            try:
                with self.assertRaisesRegex(ToolError, "root has changed"):
                    await client.call_tool("describe", {"filename": "a.h5"})
            finally:
                self.root.rmdir()
                original.rename(self.root)


if __name__ == "__main__":
    unittest.main()
