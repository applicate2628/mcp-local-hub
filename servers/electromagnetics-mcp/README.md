# mcphub Electromagnetics MCP

Two operator-owned Model Context Protocol (MCP) servers for noninteractive local electromagnetic simulation:

- `mcphub-hfss-mcp` uses the installed Ansys Electronics Desktop batch/script interface with a private, non-graphical process.
- `mcphub-cst-mcp` uses the installed CST Studio Suite external-Python API with a private hidden Design Environment.

The table lists the default tools. An owner-provisioned, restart-loaded
policy can add one restricted CST saved-field sampler:

| Server | Tools |
|---|---|
| HFSS | `hfss_solve`, `hfss_export_mesh`, `hfss_export_sparams`, `hfss_port_info`, `hfss_query_saved_source` |
| CST, policy absent/invalid/disabled | `cst_solve`, `cst_export_mesh`, `cst_export_results` |
| CST, valid enabled policy after restart | The three tools above plus `cst_sample_saved_field` |

## Restricted CST saved-field sampler

`cst_sample_saved_field` is default-off. The only enablement input is
`MCPHUB_EM_CST_SAVED_FIELD_POLICY`, which must name an absolute, local,
owner-restricted canonical policy file using schema
`mcphub.cst.saved_field_authority.v1`. Create a replacement file completely,
atomically replace the prior policy, and restart the CST daemon. Missing,
disabled, invalid, unsupported, remotely stored, aliased, or broadly accessible
policy files leave the live CST catalogue at three tools. Revocation likewise
requires an atomic disabled-policy replacement and daemon restart; there is no
request flag, hub route, or client-side shortcut that enables the sampler.

Each enabled entry pins the project, mesh, and complete manifest-v2 bundle by
SHA-256 and Windows file identity. Calls are accepted only for the exact lexical
project entry. A helper copies the complete bounded inventory from stable handles
into one disposable workspace, proves exact destination equality, and gives CST
only committed workspace paths. Source paths never reach a write-capable CST API.

The call is synchronous, no-solve, and non-preemptible after admission. One active
call and one bounded waiter are permitted. The absolute budget is 60 seconds;
after termination begins, up to 10 additional seconds are cleanup-only. Failed
containment settlement quarantines the sampler until a clean restart and policy
revalidation. The helper and descendants run without a visible console. Responses
contain one redacted text item capped at 1,048,576 UTF-8 bytes; protocol bytes,
stderr, paths, command lines, and proprietary values are never returned.

## HFSS saved-source query

Set `MCPHUB_ANSYSEDT_EXE` to an absolute local path to `ansysedt.exe` to select
one installation. An invalid override stops selection. Otherwise the server
combines numbered `ANSYSEM_ROOT` environment entries, machine-wide AEDT
registrations and standard Program Files layouts. Batch jobs prefer the highest
numeric product version and use an unversioned executable only if no version
can be read. Saved-source queries require exactly one matching 2021 R2
installation (product version `2021.2.0`). Use the override to disambiguate
multiple copies of that release.

`hfss_query_saved_source` is a synchronous, source-declaration-only query. It
requires an exact SHA-256 for an existing `.aedt` project and a separate named
`.ngmesh` artifact, plus design, setup, nominal variation, release `2021 R2`,
and a finite timeout. The mesh is a byte witness only: the tool does not prove
which saved run produced it, never solves or saves, and always returns
`physical_complete=false`. It opens only a disposable copy of the project and
returns no declarations unless its contained AEDT children have settled.
If a saved declaration contains an embedded file reference or an unsupported
vendor record, the query returns a typed refusal without partial declarations.
The Windows provider checks the copy again after the sentinel exits and prevents
write or replacement access while AEDT opens it. The result is read through one
bounded file handle in the same owned workspace.

## Opt-in HFSS saved field query

hfss_sample_saved_field uses the owned AEDT script runner and native Fields
Calculator point export. The ordinary Hub façade does not register the tool.
A qualified server composition may call hfss.enable_saved_field_query with
its verified readiness callback. If that readiness is withdrawn, the tool
fails closed before reading source data.

The request specifies an exact project hash, the full companion result file
inventory with SHA-256 digests, a retained mesh member, and an explicit
Setup : LastAdaptive selection. This route supports the empty nominal
variation, exactly one saved frequency, global Cartesian coordinates and an
explicit no-solve flag. The required source-context list can be empty when
AEDT reports no contexts. It is checked independently of declared excitations.
Both geometry lookup and the point file use the verified model unit. Each
point must resolve to its specified body, and the native SI echo must equal
its requested position as binary64. Unsupported or unqualified inputs
produce a typed refusal.

Results contain the six complex-vector components in real-then-imaginary
Cartesian order, coordinates in metres, and E in V/m or H in A/m. The tool
uses AEDT's peak phasor and records native point evaluation. AEDT can
interpolate during native off-node field evaluation. The tool applies no
fitting, external interpolation, normalization, or phase conversion.
The time sign, port/mode normalization, and same-mesh association are
unqualified. A retained mesh member proves its bytes only.

## Job model

`hfss_solve` and `cst_solve` take an `action`:

- `start`: validate an existing project and output root, require `confirm=true`, copy the project into an opaque job directory, and return immediately with a job ID.
- `status`: return the truthful stage and progress if the vendor API provides one. Indeterminate solver progress is `null`, never fabricated.
- `result`: return a terminal result or error.
- `cancel`: invoke only the stop/close boundary of the job-owned solver process.

Each solver has one worker. Concurrent starts queue instead of racing for the same license. `timeout_s`, `license_wait_timeout_s`, and `license_poll_s` are explicit. A busy license reports `*_license_unavailable`; it never waits forever.

## Artifact contract

- Inputs are never modified. Each job works on its own project copy.
- Job copies are confined to the local, per-user hub state directory
  (`%LOCALAPPDATA%\\mcp-local-hub\\electromagnetics-jobs` on Windows or the
  equivalent XDG state directory). Operators may choose another trusted local
  directory with `MCPHUB_EM_OUTPUT_ROOT`; requested output roots must be inside
  it, and Windows network/UNC destinations are rejected.
- Manifests contain the solver version, input and artifact SHA-256 hashes, complete settings, UTC timestamps, and a determinism declaration.
- Manifest artifact paths are relative to the job directory. Absolute workstation paths are excluded from generated exports.
- Open `manifest.path` and payload paths relative to the job directory. Each successful CST or HFSS
  export retains the files and manifest identified by its receipt, including after later exports.
  The root `hfss_mesh_manifest.json` and `cst_results_manifest.json` point to the latest publications.
- For `hfss_port_info`, pass the same successful `job_id` and the `manifest.sha256` from the current
  `hfss_export_sparams` publication. A failure after re-export begins revokes port-info access until another export
  succeeds. The response reports native generalized Gamma and selected Port Impedance per frequency and port.
- JSON, CSV, Gmsh, and HFSS network export requests use `%.17g` numeric precision.
- Mesh artifacts include a SHA-256 `mesh_hash` over canonical ordered coordinates and material-tagged tetrahedra.
- CST results include raw generalized S data, a 50-ohm renormalized two-port projection, port data, and convergence series from the result tree.

## Mesh capability boundary

CST 2026 has no official volume-tetrahedron export API. The server embeds the previously verified, fail-closed CST SLIM 1.4 reader and emits documented Gmsh 2.2 ASCII for the volume and port surfaces. Provenance names the source format; unsupported layouts fail instead of being guessed.

HFSS volume meshes are exported by an embedded, fail-closed reader for the validated AEDT solver cache and written as Gmsh 2.2 ASCII. The current AEDT installation exposes one validated latest-pass volume cache, so `adaptive_pass=-1` is supported. A specific non-negative pass returns `hfss_adaptive_pass_cache_unavailable`; it never silently substitutes the latest mesh. The mesh manifest records validation results and a canonical `mesh_hash`.

AEDT 2025 R1 cannot directly open legacy projects whose geometry is still stored with the ACIS kernel. The server first runs the official batch-upgrade operation on the job-local copy and returns `hfss_project_kernel_migration_required` when an intermediate AEDT 2023 R1 through 2024 R2 conversion is required. The input project is never modified.

For `cst_solve` actions `start` and `preflight`, both `frequency_range_ghz=[low, high]`
and `frequency_samples_ghz=[...]` are required; the server never invents a default grid. Every
sample must lie inside the global range, and the samples must include
`adaptation_frequency_ghz`. The `status`, `result`, and `cancel` actions require only `job_id`.
The exported result bundle includes the documented port-mode refinement progression from
`1D Results\\Convergence\\Portmodes\\Progression` when CST produced it.

## Installation and development

Use Python 3.11, 3.12, or 3.13. CST 2026's installed API does not support Python 3.14.

```powershell
uv sync --extra test --python 3.13
uv run pytest
uv run mcphub-hfss-mcp
uv run mcphub-cst-mcp
```

The package contains no vendor binaries, proprietary Python modules, projects, credentials, or license material. It embeds only the independently maintained mesh-decoding source needed by the server. Set `MCPHUB_ANSYSEDT_EXE` only when normal AEDT discovery is insufficient.

CST uses the newest complete installation from the 64-bit Windows machine uninstall records for Dassault Systemes and the standard Program Files directories. A complete installation includes CST Design Environment and the external Python modules for both interface and results. To select a specific installation, set `CST_INSTALL_ROOT` to its absolute installation directory. An invalid override stops discovery.

## Determinism

HFSS and CST adaptive meshers expose no server-controlled deterministic seed. CST is additionally sensitive to the order of mesh-setting commands. The server fixes its command order and records it, but declares the mesh nondeterministic. Same-mesh comparisons must bind the exported `mesh_hash`, not only the settings.

This project is not affiliated with or endorsed by Ansys or Dassault Systèmes.

## Terms and Abbreviations

- AEDT: Ansys Electronics Desktop.
- CST: CST Studio Suite.
- Gmsh: A documented text mesh format used for portable exports.
- HFSS: High Frequency Structure Simulator.
- MCP: Model Context Protocol.
- MVP: Minimum Viable Product.
- SLIM: CST's binary mesh container used as the verified fallback source.
- stdio: Standard input and standard output transport.
