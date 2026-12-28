"""Project-scoped, read-only HDF5 tools over MCP stdio."""

import argparse
from contextlib import closing, contextmanager
from math import prod
import os
from typing import Any

# HDF5's process startup switch prevents dynamic filter and VOL plugin loading.
os.environ["HDF5_PLUGIN_PRELOAD"] = "::"

import h5py
import numpy as np
from fastmcp import FastMCP
from fastmcp.exceptions import ToolError
from hdf5_mcp.exports import MAX_VALUES, json_safe
from hdf5_mcp.slice_spec import parse_slice_spec
from pydantic import StrictInt

from confined_file import FileScopeError, ProjectFiles


_READ_ONLY = {
    "readOnlyHint": True,
    "destructiveHint": False,
    "idempotentHint": True,
    "openWorldHint": False,
}


@contextmanager
def _open_hdf(files: ProjectFiles, filename: str):
    try:
        with files.open(filename) as stream:
            with h5py.File(stream, "r") as file:
                yield file
    except FileScopeError as error:
        raise ToolError(str(error)) from None
    except FileNotFoundError:
        raise ToolError("The project file does not exist.") from None
    except OSError as error:
        winerror = getattr(error, "winerror", None)
        if winerror is not None:
            raise ToolError(f"The project file could not be opened or read (Windows error {winerror}).") from None
        raise ToolError(f"HDF5 could not open or read the project file: {error.strerror or error}") from None
    except (OverflowError, RuntimeError) as error:
        raise ToolError(f"HDF5 could not read the requested object: {error}") from None


def _object_at(file: h5py.File, path: str):
    if path == "/":
        return file
    parts = path.split("/")
    if not path.startswith("/") or any(part in {"", ".", ".."} or "\0" in part for part in parts[1:]):
        raise ToolError("Use an absolute HDF5 object path such as '/group/dataset'.")
    current = file
    for name in parts[1:]:
        if not isinstance(current, h5py.Group):
            raise ToolError("An intermediate HDF5 object is not a group.")
        link = current.get(name, getlink=True, getclass=True)
        if link is None:
            raise ToolError("The HDF5 object does not exist.")
        if link is not h5py.HardLink:
            raise ToolError("Only hard links within the selected HDF5 file may be followed.")
        current = current[name]
    return current


def _check_dataset(dataset: h5py.Dataset) -> None:
    # Virtual datasets and external raw storage can open other host files at read time.
    with closing(dataset.id.get_create_plist()) as properties:
        if properties.get_layout() == h5py.h5d.VIRTUAL or properties.get_external_count():
            raise ToolError("Virtual datasets and datasets with external storage are outside the project file scope.")


def _object_kind(object_class: type) -> str:
    if issubclass(object_class, h5py.Group):
        return "group"
    if issubclass(object_class, h5py.Dataset):
        return "dataset"
    return "datatype"


def _child(group: h5py.Group, name: str | bytes) -> dict[str, Any]:
    link = group.get(name, getlink=True, getclass=True)
    if link is h5py.HardLink:
        kind = _object_kind(group.get(name, getclass=True))
    elif link is h5py.SoftLink:
        kind = "soft_link"
    elif link is h5py.ExternalLink:
        kind = "external_link"
    else:
        raise ToolError("An HDF5 group member's link type could not be verified.")
    if isinstance(name, bytes):
        return {"name_bytes_hex": name.hex(), "kind": kind}
    return {"name": name, "kind": kind}


def _indices(raw: list[int] | str, label: str) -> tuple[int, ...]:
    parts = raw
    if isinstance(raw, str):
        text = raw.strip()
        if not text:
            raise ToolError(f"{label} must contain integers, one per dataset axis.")
        if text.startswith("[") and text.endswith("]"):
            text = text[1:-1].strip()
        parts = text.split(",") if text else []
    try:
        return tuple(int(str(part).strip()) for part in parts)
    except ValueError:
        raise ToolError(f"{label} must contain integers, one per dataset axis.") from None


def _selection(
    shape: tuple[int, ...], start: list[int] | str | None,
    count: list[int] | str | None, slice_spec: str | None,
) -> tuple:
    if slice_spec is None and start is not None and count is not None:
        starts, counts = _indices(start, "start"), _indices(count, "count")
        if len(starts) != len(shape) or len(counts) != len(shape):
            raise ToolError("Supply one start and one count per dataset axis.")
        if any(s < 0 or c <= 0 or s + c > dim for s, c, dim in zip(starts, counts, shape)):
            raise ToolError("Each start must be nonnegative and each positive count must fit in its dataset axis.")
        items = tuple(slice(s, s + c) for s, c in zip(starts, counts))
    elif slice_spec is not None and start is None and count is None:
        try:
            items = parse_slice_spec(slice_spec)
        except ValueError as error:
            raise ToolError(str(error)) from None
        specified = sum(item is not Ellipsis for item in items)
        if specified > len(shape):
            raise ToolError("The slice has more axes than the dataset.")
        omitted = (slice(None),) * (len(shape) - specified)
        if Ellipsis in items:
            index = items.index(Ellipsis)
            items = items[:index] + omitted + items[index + 1:]
        else:
            items += omitted
    else:
        raise ToolError("Provide an explicit slice_spec or both start and count.")

    selection, dimensions = [], []
    for item, extent in zip(items, shape):
        if isinstance(item, int):
            index = item if item >= 0 else extent + item
            if not 0 <= index < extent:
                raise ToolError("A slice index is outside its dataset axis.")
            selection.append(index)
        else:
            first, stop, step = item.indices(extent)
            if step <= 0 or stop <= first:
                raise ToolError("Each sliced axis must select values with a positive step.")
            selection.append(slice(first, stop, step))
            dimensions.append((stop - first - 1) // step + 1)
    selected_count = prod(dimensions)
    if selected_count > MAX_VALUES:
        raise ToolError(f"The selection has {selected_count} values. Request smaller slices of at most {MAX_VALUES} values each.")
    return tuple(selection)


def create_server(files: ProjectFiles) -> FastMCP:
    mcp = FastMCP("HDF5", instructions="Read HDF5 data files located in the configured project root.")

    @mcp.tool(annotations=_READ_ONLY)
    def list_children(filename: str, path: str = "/") -> dict[str, Any]:
        """List direct children of a group in a project-relative HDF5 file. Reports link kind without following soft or external links."""
        with _open_hdf(files, filename) as file:
            group = _object_at(file, path)
            if not isinstance(group, h5py.Group):
                raise ToolError("The requested HDF5 object is not a group.")
            return {"path": path, "children": [_child(group, name) for name in group]}

    @mcp.tool(annotations=_READ_ONLY)
    def describe(filename: str, path: str = "/") -> dict[str, Any]:
        """Describe an object in a project-relative HDF5 file. Dataset metadata includes shape and dtype and never reads sample values."""
        with _open_hdf(files, filename) as file:
            obj = _object_at(file, path)
            result: dict[str, Any] = {"path": path, "kind": _object_kind(type(obj))}
            if isinstance(obj, h5py.Dataset):
                _check_dataset(obj)
                result.update(shape=obj.shape, dtype=str(obj.dtype))
            if isinstance(obj, h5py.Datatype):
                result["dtype"] = str(obj.dtype)
            return result

    @mcp.tool(
        annotations=_READ_ONLY,
        description=f"""Read up to {MAX_VALUES} values from a numeric or Boolean dataset in a project-relative HDF5 file.

Supply start and count (integer lists or comma-separated strings with one nonnegative start
and positive count per axis) or slice_spec (for example, '0:4, 2'). Use '...' for a scalar.
The result includes dataset shape, selected shape, dtype and values. Nonfinite numbers become
null and complex values are represented as [real, imaginary] pairs.""",
    )
    def read_partial_dataset(
        filename: str, path: str, start: list[StrictInt] | str | None = None,
        count: list[StrictInt] | str | None = None, slice_spec: str | None = None,
    ) -> dict[str, Any]:
        with _open_hdf(files, filename) as file:
            dataset = _object_at(file, path)
            if not isinstance(dataset, h5py.Dataset):
                raise ToolError("The requested HDF5 object is not a dataset.")
            _check_dataset(dataset)
            if dataset.shape is None:
                raise ToolError("A null HDF5 dataset has no selectable values.")
            if dataset.dtype.kind not in "biufc":
                raise ToolError("Only numeric and Boolean dataset values are available for inline reads. Use describe for metadata.")
            selected = _selection(dataset.shape, start, count, slice_spec)
            data = np.asarray(dataset[selected])
            values = np.stack((data.real, data.imag), axis=-1) if data.dtype.kind == "c" else data
            return {
                "path": path, "shape": dataset.shape, "selected_shape": data.shape,
                "dtype": str(dataset.dtype), "values": json_safe(values),
            }

    return mcp


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", required=True, help="Absolute Windows path to the project data root")
    args = parser.parse_args()
    try:
        files = ProjectFiles(args.root)
    except (FileScopeError, OSError) as error:
        parser.error(f"cannot verify the configured project root: {error}")
    create_server(files).run(transport="stdio", show_banner=False)


if __name__ == "__main__":
    main()
