# Serena stock interpreter and uv

Both Windows profiles use [stock.py](stock.py) to bind a prepared Hub tool tree to a new [source freeze](README.md#source-identity). The outer controller uses its own isolated Python. Serena uses stock CPython 3.13.18 for 64-bit Windows, uv and uvx 0.13.9. Tool readiness grants no package, Product, or functional acceptance.

## Inputs

* Set `$Releases` to a checkout containing the release descriptors pinned by [Python](https://github.com/applicate2628/mcp-local-hub/blob/c20f25beb188086b076d1bd7ed8adf59281650bb/runtimes/python/release.yaml) and [uv](https://github.com/applicate2628/mcp-local-hub/blob/c20f25beb188086b076d1bd7ed8adf59281650bb/runtimes/uv/release.yaml). B can use a separate checkout at that commit for these two files. The B source identity remains the one in its own freeze.
* Set `$Tools` to the ordinary parent of the unmodified unpacked `python` and `uv` directories. Use Hub's upstream Windows distributions identified by those descriptors. Preserve the complete Python directory and all three uv executable files. Keep both trees immutable throughout the run. The script reads those files directly. It has no dependency on a saved download or an older run directory.
* Reuse `$Python`, `$Maps`, `$Workspace`, `$Workflow` and `Get-InputDigest` from the [Windows workflow](README.md). Use a fresh output path outside both checkouts and the supplied tools.

The inventory reads each file and binds its ordinary path, size, and SHA-256. It requires 3,316 files and 95,889,942 bytes. To compare different locations it hashes a sorted compact JSON object whose keys are relative paths with forward slashes and whose values are pairs of byte count and lowercase SHA-256. The file set and both descriptor digests must match.

## Review and prepare

Run in an authorized Windows terminal. The first command tests only the offline contract. The first `prepare` invocation prints the plan and candidate digest. It creates no output.

```powershell
$Stock = Join-Path $Workflow 'stock.py'
$StockOutput = Join-Path $Workspace 'stock-readiness'
$Freeze = Join-Path $Maps 'root-source-freeze.json'
$StockArgs = @('--output', $StockOutput, '--tools', $Tools, '--releases', $Releases,
               '--source-context', $Freeze, '--source-context-sha256', (Get-InputDigest $Freeze))
& $Python -I -S -B "$Workflow\test_stock.py"
if ($LASTEXITCODE) { throw 'Stock contract check failed' }
& $Python -I -S -B $Stock prepare @StockArgs
if ($LASTEXITCODE) { throw 'Stock preview failed' }
```

After reviewing the candidate, set `$ReviewedStock` to its printed SHA-256. The following command compares the same inputs again, then creates the plan, scope helper and inventory. Keep the resulting `plan_sha256` for the original owner.

```powershell
& $Python -I -S -B $Stock prepare @StockArgs --reviewed-candidate-sha256 $ReviewedStock
if ($LASTEXITCODE) { throw 'Stock binding failed' }
```

## Launch and receive

Set `$StockPlan` to the accepted plan digest. Only `run` launches the offline probes. Its original parent retains the worker process and stdout and stderr through terminal wait. Each probe uses the shared ordinary guard and Windows Job in `runtime`. The probes have a shared 90-second work budget, at most 30 seconds each, 10 seconds for cleanup and an 8 MiB cap per stream.

```powershell
& $Python -I -S -B $Stock run --output $StockOutput --plan-sha256 $StockPlan
if ($LASTEXITCODE) { throw 'Stock probe failed. Retain the original records.' }
```

The probes check the uv version, resolve the interpreter with downloads disabled and require the discovered path and image digest to match the supplied Python. They then check the interpreter version, platform, machine, application binary interface and standard library location. They install no package. Missing process or stream closure leaves the original owner responsible for its resources. A late close cannot convert a failure into readiness.

Use the original parent's `parent_sha256` as `$StockParent`. The receiver checks the complete command and closure records before reading any command output.

```powershell
& $Python -I -S -B $Stock receive --output $StockOutput --plan-sha256 $StockPlan --parent-sha256 $StockParent
if ($LASTEXITCODE) { throw 'Stock readiness was not established' }
```

Only after successful receiving, merge `serena_preparation_tools`, `serena_tool_materialization`, `serena_tool_receiving` and the entries of `input_files` from `stock-inputs.json` into the [full-run configuration](README.md#full-run). Preserve other input pins and reject conflicting digests. Keep the original tool and receipt paths unchanged through final receiving.
