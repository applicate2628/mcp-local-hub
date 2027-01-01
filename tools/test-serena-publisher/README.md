# Source-issued Serena qualification publisher

This Windows-only development tool compiles exactly `./internal/cli` with
`test_state_path_env,serena_qualification`. Its output has the explicit
`serena-qualification` PE (Portable Executable) role and cannot pass ordinary
Product admission. It does not run tests, install Serena, launch the Hub,
change the installed product, or alter the release builder.

## Build

Use the existing native Windows/amd64 Go toolchain and an already populated
module cache, including the pinned `goversioninfo@v1.5.0` resource generator.
Go reads module metadata and archives only from that cache through a local
`file://` proxy, with no network or direct fallback. The cache must also contain
the metadata used by Go's deprecation lookup; it does not change the pinned
generator version. Supply the compiler's actual `GOROOT`, which may differ
from the directory containing `go.exe`.
Before launching, direct the builder process's `TEMP`, `TMP` and `GOTMPDIR`
to an existing owned task directory: the shared source-preparation owner
launches local Git plumbing before the isolated Go child environment exists.

```text
go build -o <owned-tools>/test-serena-publisher.exe ./tools/test-serena-publisher
test-serena-publisher.exe --checkout <absolute-checkout> --expected-commit <40-hex-commit> --go <absolute-go.exe> --go-root <absolute-GOROOT> --module-cache <absolute-existing-cache> --work-root <fresh-absolute-directory>
```

The checkout's selected files must equal the expected commit. The shared
`PreparePublisherSource` owner exports the real Git-selected closure and
issues the source snapshot. This tool verifies that snapshot, generates a
VERSIONINFO resource with the issued epoch and current build tuple, and
compiles the fixed test target in the export. The exact registry bytes from
the verified snapshot must pass Windows Product V4 validation before the
tool links them into the test image. It moves the transient resource
to the work root's `trash` before verifying the entire source closure again.
The build uses a finite deadline and existing contained-process ownership;
each child must have successful root exit, native cleanup and settled output.

The work root is newly created with a protected discretionary access control
list (DACL) for the current user, LocalSystem and Administrators. Existing
inputs and directory ancestors are opened without following reparse points
and retained during the build. The output is parsed from its actual bytes
and matched to role, source epoch, build tuple, architecture and subsystem.
Input handles close before the final publisher receipt is written.

All generated source, binary, temporary files and build cache remain in the
work root. The explicitly supplied module cache can be used by Go. Failed
build evidence is retained for inspection; the tool never empties `trash`.

## Outputs and evidence

| Relative path | Meaning |
| --- | --- |
| `source/` | Exact exported selected source closure |
| `source-snapshot.json` | Existing source owner's persisted file table |
| `bin/serena-qualification.test.exe` | Qualified CLI test process, GUI subsystem |
| `proof/source-preparation.json` | Original Git/source preparation receipt |
| `proof/*.stdout.log`, `proof/*.stderr.log` | Complete stage output within explicit limits |
| `proof/*.settlement.json` | Native process and stream completion; `process_and_io_complete` concerns those resources only |
| `proof/publisher.json` | Final image hash and source/build binding, emitted only after all stages and input-handle closes succeed |

The source association is cooperative build provenance. It is not a code
signature, memory attestation or proof that tests have passed.

The separately reviewed namespace and CLI fixtures consume this image. The
builder receipt alone does not authorize ordinary product use or claim
successful package preparation or test execution.

## Windows registration and cold-start checks

Run these checks in a private Windows test profile through a controller that
retains the qualified command-test Product and the fixture throughout each
pair. Pass the exact issuer image, Product and fixture digests from the
same source snapshot. Require a clean exit, complete stream capture, and
a settled Windows Job with no remaining processes before starting the next
phase. An absent, skipped, failed or partial result fails the pair.

The test-only controller is compiled with the same validated registry bytes
as the builder. Use an approved local checkout and trusted, explicitly
selected test artifacts. Set HUB_PUBLISHER, HUB_FIXTURE and HUB_PRODUCT to
the absolute paths of the source-issued publisher, the command-test fixture
JSON and the command-test Product. For each variable set its matching
_SHA256 variable to the lowercase digest from the approved build. Supply
HUB_FIXTURE_UV as the Windows search path containing the managed Python, uv
and Git directories. HUB_PAIR_ROOT must be a new short absolute path under a
private test directory. Use a fresh root for each call. The controller saves
individual logs and settlement receipts in its proof directory.

From the repository root, set HUB_PAIR to registration, cold or maintenance and run the
following in PowerShell with the toolchain and module cache described above.

```powershell
$registry = [IO.File]::ReadAllBytes((Resolve-Path -LiteralPath 'windows-product-artifacts.json').Path)
$binding = '-X mcp-local-hub/internal/binaryadmission.compiledWindowsProductRegistryBase64=' + [Convert]::ToBase64String($registry)
go test -count=1 -timeout=16m -tags serena_qualification -ldflags $binding -run '^TestSerenaQualificationPair$' ./tools/test-serena-publisher
```

The controller requires both child results. A direct run of either child
alone is diagnostic. The pair timeout includes two seven-minute test budgets
plus bounded process shutdown and fixture verification.

For workspace registration, replace the former single-process
`TestWorkspaceRegisterSerena_NativePreparationProducerToTerminalFrame` gate with
both of these required checks, in order.

1. Run **TestWorkspaceRegisterSerena_ProductSelfAdmission** in the canonical
   command-test Product. It must resolve its own runtime image without a
   Product path override and match the original admitted entry set.
2. Recheck the retained Product. Run
   **TestWorkspaceRegisterSerena_SourceQualifiedPublisherToTerminalFrame**
   in the tagged publisher with empty private state. It checks preparation,
   the terminal IPC response and a repeat with no second append. The normal
   Product continues to resolve the Windows known folder. Only the publisher
   can open the private qualification namespace.

For cold startup, run **TestMigrateSerena_CallsInstallParsedManifest_NotDiskWrite**
in the tagged publisher. After observing complete exit, hash the resulting
supervisor-intent.json with SHA-256. Start the same publisher in a new process
using the retained root, profile and entry set. Supply the lowercase digest
in MCPHUB_SERENA_COLD_INTENT_SHA256 and select **TestSerenaColdWorkspaceConsumer**.
The second process must recover the original Ready generation without another
install, open and close a new MCP session and persist its own terminal record.
Keep the two process receipts separate.

For stopped maintenance, use the maintenance pair. It creates an isolated
workspace registration and runs the real migration with client configuration
disabled. Once the first publisher has exited, a new publisher must verify
the exact intent without preparing another package or rewriting the registry,
manifest, client files or existing intent. Activation remains pending.

## Terms and Abbreviations

IPC means interprocess communication. MCP means Model Context Protocol.
A Windows Job is the process group retained by the test controller.
