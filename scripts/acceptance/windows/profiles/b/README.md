# B acceptance profile

Use the [Windows workflow](../../README.md) with `"profile": "b"` in the producer and full-run requests. The selector is part of the helper bindings, and the two requests must agree. The source under test is a separate clean component checkout. Pin its exact commit and tree when preparing the source maps. All helper and Product inputs must come from that same source.

For the complete ordinary migration group before the full run, use the [standalone migration diagnostic](migration-diagnostic.md). It preserves the five-minute package timeout and receives every original child before reading its captures. A diagnostic pass does not qualify either full command.

## Build and bind

1. Follow [source identity](../../README.md#source-identity) and [module inputs](../../README.md#module-inputs). Use the [stock interpreter workflow](../../STOCK.md) for the independent interpreter and uv inventory. Profiles A and B may read the same release descriptors. B only needs those descriptors for the stock checks.
2. Use the [producer](../../README.md#producer) with the default version pinned by the source `build.ps1`. The schema 3 profile accepts `0.4.65` for B and Reader and `0.4.66` for C. The B build creates a marked Product from the source export. It separately requests `TestStateIsolatedProduct` from the checkout. The native build uses `test_state_path_env` and lacks the marked publisher epoch. Each original three-file bundle must match its own publisher receipt.
3. Receive the original producer and its 12 commands. Derive `product` and `native_product` from the corresponding entries in `compiled_outputs.products`. For each entry, retain only `path` and `sha256` from `inputs`, `build_plan` and `fixture`. Read the pinned `inputs` file and set `bundle_root` to its `actual_product.path`. For the marked Product, set `compiler_resource` to the same file's `resource` pin. Preserve the contents of the stock tool input map, each compiled image and each bundle file in `input_files`. Omit `command_product`. Use `literal-foreground-cli-run-v1` as the CLI owner protocol.
4. Use the exact `MIGRATION_ROOTS`, `CANONICAL_ROOTS`, `API_STDERR_TESTS` and `CLI_STDERR_EXTRA_TESTS` from [the driver](driver_successor.py.in) as `migration_roots`, `canonical_roots`, `api_stderr_roots` and `cli_stderr_extra` in `acceptance`. Set `migration_fixture` to JSON `null`. Set `ordinary_context` to the actual host, active console session and user SID digest. The launcher checks the current non-elevated process and rejects a different active session.
5. Use [the full-run entry](../../README.md#full-run) to review and bind the exact manifest. The original owner must separately approve the closed producer and its single cache copy. Keep the generated full-run directory, short temporary root and parent outputs fresh.

## What the controllers receive

| Input | Location and check |
| --- | --- |
| Go test image | Inside `$Short\d`. The adapter verifies the incoming digest and recorded package, tags and linker flags. |
| CLI inventory and foreground suite | The adapter copies the same incoming image into `runs\<case>\bundle\mcphub-product\mcphub.exe`. It validates that bundle against the current marked Product and keeps the original digest. |
| Tagged API attach | The driver verifies a private bundle copy at `runs\<driver>\native-product`. The API namespace verifies the tagged image and its digest. |
| Helpers | The producer pins six controller paths and hashes. Their output directory has no permission to supply test images. |

The [independent receiver](receive_full_final_closed.py.in) checks the original process, stream and command records before accepting results. Preserve the literal default and tagged commands, the five-minute suite timeout, the required observations and the original integration children. A pre-child refusal can establish closure while failing the test. A rendered manifest, successful helper build or partial observation cannot establish functional acceptance.

## B wrong-digest control

Only after the fresh full run is accepted, preserve the original receiver, controls, retained API executable, source and closed cache owner. Both modes must have passed, all 44 mandatory observations and all 30 integration children included. Keep the helper, image, package directory and four default API test arguments unchanged. This control changes only the first character of the expected SHA-256 digest. A path refusal, malformed request or launch failure cannot satisfy it.

1. Use the files in [wrong-sha](wrong-sha/). In `$Inputs\full`, create a fresh issuer request and binding input using the two empty JSON templates. Each pin is an absolute `path` and lowercase `sha256`. In `positive_full`, pin the independent receiver, main receipt from `controls.main`, `plan-default.json`, original default API invocation receipt, its `owner.receipt` namespace proof and original `.request.json` from the default issuer channel. Match all five original controls against `metadata_pins`. Pin actual separate Root acceptance in the same full directory.
2. Copy `source` identity from the same reviewed checkout, `source-map.json` and the plan's `receiver_publisher_source.source_epoch`. Pin the runtime manifest and the retained image from `execution_binary` and `execution_sha256` in the namespace proof. The image must be `$Runs\n<12 hex>\n\r\bin\api.test.exe`. Copy its path and actual digest into the issuer request. For `expected_sha256`, change the first character to `0` or to `1` if already `0`. Use the positive request's `argv` for `args` and its `cwd`. Pin its request and positive receiver. Set a fresh nonce of 32 lowercase hexadecimal digits. The first 12 digits select new `$Runs\x<digits>` and `$Runs\n<digits>\n` for `caller_run` and `namespace_parent`. Neither case may exist.
3. Pin this issuer request in the binding input. Only after the owner reviews the actual evidence set `status` to `ROOT_POSITIVE_FULL_INPUTS_RECEIVED` and `root_binding_reviewed` to `true`. Bind once using the original workspace variables. The following command writes only the new packet.

```powershell
$Negative = Join-Path $Workflow 'profiles\b\wrong-sha'
$BindingInput = Join-Path $Inputs 'full\binding-input.json'
$Packet = Join-Path $Inputs 'full\negative-packet'
$Arguments = @('--source', $Source, '--workspace', $Workspace, '--runs', $Runs,
               '--inputs', $Inputs, '--maps', $Maps, '--input', $BindingInput,
               '--input-sha256', (Get-InputDigest $BindingInput))
& $Python -I -S -B "$Negative\compose_wrong_sha_packet.py" @Arguments
```

Review the packet manifest and every binding. A separate Root grant in `$Packet\grant.json` must have schema `root-owner664-wrong-sha-execution-grant-v1` and pin `bindings`, `positive_root_acceptance`, `positive_full_receiver` and the packet's `issuer_request`. Only the owner may authorize `native_execution_authorized` and `positive_cache_environment_only_after_closed`. Both `cache_payload_access` and `cache_copy` must be false. Keep the original non-elevated console session outside an enclosing Job. Never reuse a grant.

Run the approved outer script in a separate PowerShell process under the original execution owner. Use its reviewed hashes for `$BindingsSHA` and `$GrantSHA`, plus the approved PowerShell executable for `$PowerShell`. Keep the script's exit status. The helper, caller, parent and outer must each fail with exit 1. A missing control, deadline, unknown closure or changed input stops qualification. Retain the original owner and its streams until settled.

```powershell
& $PowerShell -NoProfile -NonInteractive -File "$Packet\launch_wrong_sha_outer_original.ps1" `
    -BindingsPath "$Packet\caller-bindings.json" -BindingsSHA $BindingsSHA `
    -GrantPath "$Packet\grant.json" -GrantSHA $GrantSHA
```

Once the original outer process and streams have closed, independently review and pin both returned control files. The data receiver only reads the closed controls and captures.

```powershell
$Receive = @('--packet', $Packet, '--bindings-sha256', $BindingsSHA, '--grant-sha256', $GrantSHA,
             '--outer-sha256', $OuterSHA, '--parent-sha256', $ParentSHA)
& $Python -I -S -B "$Negative\receive_closed.py" @Receive
```

The observation oracle requires the typed pre-child refusal, exact nine ordered admission marks within five seconds, empty stdout and the single expected stderr diagnostic. Its `data_oracle` result concerns that refusal alone. The helper remains `FAIL` and the observation grants no authority to launch, relabel or repeat any test. Run `test_wrong_sha.py` with isolated Python for offline checks only.
