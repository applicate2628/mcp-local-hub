# HDF5 data and circuit tools on Windows

These providers use the Hub's existing shared stdio bridge. One listener serves several clients. Choose a project directory that every client of that listener may read. The CBuild and language server project selectors do not select the data roots for these services.

## Prepare the providers

| Server | Runtime | Startup contract |
| --- | --- | --- |
| HDF5 | Install the [CLIO Kit HDF5 package](https://github.com/iowarp/clio-kit/tree/b94e09486f462a9e458ccc1774ac29af5c7d9e7e/mcp-servers/hdf5) and its locked dependencies in a dedicated environment. | Keep [hub_hdf5.py](../servers/hdf5-mcp/hub_hdf5.py) and [confined_file.py](../servers/hdf5-mcp/confined_file.py) together in a trusted directory. Supply the absolute project directory with `--root`. |
| KiCad | Install [KiCad MCP Pro](https://github.com/oaslananka/kicad-mcp-pro) in a separate environment with a compatible Python and local KiCad installation. | Use `-I -B -X utf8 -m kicad_mcp.server serve` with the KiCad environment's Python. Select the `review` profile, `readonly` operating mode and `HEADLESS=true` under the `KICAD_MCP_` prefix. Set `KICAD_MCP_KICAD_CLI`, `KICAD_MCP_WORKSPACE_ROOT`, `KICAD_MCP_PROJECT_DIR` and a private `KICAD_MCP_READ_OUTPUT_DIR`. Disable telemetry. |
| ngspice | Use the KiCad environment and the native ngspice console executable. | Run the [ngspice provider](../servers/ngspice-mcp/README.md) as a separate service. Only a local operator may change the approved jobs, netlists, models and executable. Keep them outside any client-writable directory. |

Keep the environments, files and interpreter outside temporary storage. Precompile Python dependencies during provisioning so startup can complete the Hub's readiness exchange. Use a new private temporary directory for each provider. Keep the Hub's own user profile and application data directories intact when setting manifest variables. The supervisor also supplies those variables to the wrapper that locates the manifest.

## Register a local provider

Prepare a local manifest with absolute executable and working directory paths. Replace each placeholder and choose a free loopback port. This HDF5 example accepts the Python interpreter from the dedicated environment. The working directory contains the two provider modules.

```yaml
name: hdf5
kind: global
transport: stdio-bridge
command: '<absolute Python executable>'
base_args: ['-E', '-s', '-B', '-X', 'utf8', '<absolute hub_hdf5.py>', '--root', '<absolute data root>']
env:
  HDF5_PLUGIN_PRELOAD: '::'
  FASTMCP_CHECK_FOR_UPDATES: 'off'
  DO_NOT_TRACK: '1'
daemons:
  - name: default
    port: 9145
    cwd: '<absolute provider directory>'
client_bindings:
  - client: codex-cli
    daemon: default
    url_path: /mcp
weekly_refresh: false
```

Use the same manifest shape for the other providers with their own names, arguments, environments and ports. Create a manifest only if the name is unused. Inspect an existing registration with `mcphub manifest show` before changing anything.

```powershell
mcphub manifest create hdf5 --from-file ./hdf5.yaml
mcphub install --server hdf5 --no-client-config --dry-run
mcphub install --server hdf5 --no-client-config
mcphub status --json
```

The install leaves existing client settings untouched. For a client intended to use this service, select the loopback URL ending in `/mcp` on the configured port. Verify the running service and a real tool call. An install may persist a registration before readiness is established. Inspect its state and logs before retrying. Use the Hub's stop and uninstall commands for removal. Check dependent clients before removing the manifest.

## Read a dataset

Call `list_children` or `describe` with a project-relative `filename` and an object `path`. Each request names its file. There is no shared current-file selection. A read closes the file before returning.

For a large group, start with `list_children` using `offset: 0` and a positive `limit`. Continue with `next_offset` on the same unchanged file and group until it is null. The limit counts children per page. If a page exceeds the Hub's 1 MiB serialized response limit, lower the page size. Omitting the limit requests the whole group and returns an error if the response cannot fit.

For a four-row, five-column dataset containing 0 through 19 in row order, this call to `read_partial_dataset` returns `[[7,8,9],[12,13,14]]` in `values`.

```json
{"filename":"wave-a.h5","path":"/group/data","start":[1,2],"count":[2,3]}
```

A selection can also use `slice_spec`, for example `"1:3,2:5"`. The inline result budget comes from CLIO Kit. For larger datasets, request successive slices. Numeric and Boolean selections are supported. Complex data use a final real/imaginary pair. External storage, virtual datasets and redirects are refused. Use only trusted HDF5 files. The process runs with the local user's permissions.

## Terms and Abbreviations

- HDF5 means Hierarchical Data Format version 5.
- MCP means Model Context Protocol.
- Stdio means standard input and output.
- CLI means command-line interface.
