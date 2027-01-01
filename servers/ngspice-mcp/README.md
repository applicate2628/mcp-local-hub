# ngspice provider

The provider runs an operator-maintained catalog of simulations using the native ngspice executable and KiCad MCP Pro 4.44.0 with the Windows ngspice argument patch. Use the dedicated Python environment for that patched package with the MCP Python SDK 2.4.1 and without the optional InSpice dependency.

Launch the provider over standard input and output with the following command and absolute paths.

```text
<python.exe> -I -B <server.py> --jobs <private-jobs.json>
```

Set these variables in the provider process environment.

| Variable | Required value |
|---|---|
| `KICAD_MCP_PROJECT_DIR` | Existing, operator-controlled project directory containing the approved decks and any local model files. |
| `KICAD_MCP_READ_OUTPUT_DIR` | Existing, private writable directory disjoint from the project. Temporary solver files are created here and removed after each run. |
| `KICAD_MCP_NGSPICE_CLI` | Verified native solver executable outside the project and output directories. |

Keep the catalog outside both directories. Protect the catalog, project, output directory, and their ancestors from writes by MCP callers and other untrusted actors. On Windows, the upstream solver path runs trusted local inputs and does not provide isolation from the user's operating system permissions. Give each deployment its own private output directory and restart the provider to reload catalog changes.

On Windows, launch with ASCII paths for the solver's private profile and system temporary environment. The tested native build supports spaces and Unicode in the project and output paths. For the bundled solver distribution, set `SPICE_LIB_DIR` to its `share/ngspice` directory.

To try the examples, place [divider.cir](examples/divider.cir) in the project root and use [divider-jobs.json](examples/divider-jobs.json) as the private catalog. Each job defines the analysis, project-relative netlist, voltage probe nodes, and any analysis settings. `max_result_points` applies to the sample count for every returned series. The provider rejects oversized nominal sweeps at catalog load and checks actual sample counts before returning data. Transient analysis uses adaptive time steps and may exceed a nominal estimate. Serialized tool responses must fit the Hub's 1 MiB standard-output line limit. Each ngspice invocation has a 50-second deadline within the Hub's 60-second aggregate request limit. A second call while the solver is active receives `solver_busy` and the provider makes no automatic retries.

| MCP tool | Arguments | Result |
|---|---|---|
| `list_approved_jobs` | `{}` | Job IDs in ascending order and their analysis names. |
| `run_approved_job` | `{"job_id":"divider-op"}` | Analysis, backend, optional scale label, scale values, and voltage traces in the approved probe order. |

Operating point has no scale. AC reports frequency in hertz, voltage magnitude in volts, and phase in degrees. Transient reports time in seconds and voltage in volts. A DC voltage sweep reports source voltage and probe voltage in volts. The provider reports tool failures as MCP `isError` results with a diagnostic and omits local paths. It exposes only the two listed tools.

Run `test_server.py` with the patched environment and `--workspace <private-test-directory> --solver <ngspice.exe>` for a real standard-input/output smoke test using a disposable copy of the example. The check covers all four analyses, numeric voltages, non-approved arguments, failure recovery, and output cleanup.

## Terms and Abbreviations

- MCP means Model Context Protocol.
- AC means alternating current. DC means direct current.
