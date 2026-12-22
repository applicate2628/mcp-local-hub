# Ordinary Windows Product build for the A successor

## Contents

1. [Source and original build](#1-source-and-original-build)
2. [Received artifacts](#2-received-artifacts)
3. [Runtime and closure](#3-runtime-and-closure)
4. [Applicability and remaining acceptance](#4-applicability-and-remaining-acceptance)
5. [Sources](#5-sources)

## 1. Source and original build

Root accepted one ordinary Windows build from commit `7e58395e16d5c1bc450044b8476558be1fdba5f9`, tree `5f220361273218cb380bed75f485c97042171c5d`. This is the final source after the reservation diagnostic and GUI shutdown propagation changes described in [README.md](README.md).

The original source issuer exported and verified all 3,873 source files. Its snapshot is 493,452 bytes with SHA-256 `03ccaf8082a67c6bf6ff030cea32a3d95b27b150de56674ff3720f90238a9799`. The new source epoch is `a9bdbfa05b1a3daef19271918e3226bcb5062cd5090d33fd8379dc98e579f3bd`. The same epoch appears in the actual Product identity and complete entry-set observation.

The unchanged `build.ps1 -CurrentWindowsPackage -WindowsTargetArch amd64` produced version `0.4.67+qa.20261130` without test state flags. The original command captured build time `2026-11-30T21:04:01Z` and build ID `e1846ce6dc1349ca839548b289cdec4f`. This record binds that particular build; its timestamp and generated build ID belong to the original execution.

## 2. Received artifacts

Table 1. Actual launcher, Product and metadata bytes.

| Relative path | Bytes | SHA-256 |
| --- | ---: | --- |
| `mcphub.exe` | 10,361,856 | `6d4a031bfd62de8f7811daba6f51b41182cca8a55537c29e956f790c7f3698c0` |
| `mcphub-product/mcphub.exe` | 49,456,640 | `33b57f16ae08ffc6625e40a732440d91428f8ee08c616badc171d7cec006472a` |
| `mcphub-product/windows-product-identity.json` | 612 | `3f5a913b8a2a9c4b8d476112ae960cfb2bc6ae6968c8362cbf3542ac27ebafc0` |
| `mcphub-product/runtime-payload.json` | 1,062 | `7f5561da5892891bcf622bd831a95500008b7fdca0cf1649982eb32f9e9170bb` |

The first executable is the waiting console launcher. The nested executable is the graphical Windows Product. The original Product V2 identity reports PE (Portable Executable) subsystem 2 and machine 34404 (`0x8664`, AMD64). The complete entry-set observation binds the launcher hash, Product hash, identity manifest hash and source epoch under one build ID.

The registry projection is `4b90539cb5458a4e2026ace9d736452b117f8a5a0c2fdbcabbcf78aaace81228`. The original unchanged builder validated the complete canonical entry set before reporting success. [build-output.json](build-output.json) preserves that original result and the read-back bytes in Table 1.

## 3. Runtime and closure

The runtime plan reused the two already retained archives: Python release `20261026`, archive 22,023,022 bytes, and uv release `0.13.9`, archive 15,567,875 bytes. Their exact SHA-256 values and descriptor/inventory pins are in [source.json](source.json) and [build-output.json](build-output.json). No archive download was repeated.

Table 2. The original staged runtime inventory.

| Component | Runtime files | Directories | Inventory SHA-256 |
| --- | ---: | ---: | --- |
| Python | 921 | 60 | `6f57a5cf3a81c1502241d38b5f2cc560e48363baadcd2f9fac8c4c7cad46386d` |
| uv | 14 | 14 | `9fc0107fcdc83b3991f2c1723ed12ad1da3285a41c4ac56dfcd1674a306a292b` |

The Stage result counts 940 files including the payload index and both descriptors/inventories. These are runtime counts, not a count of every artifact in the complete build directory.

Root received all five original native commands and ten capture readers CLOSED, with controller exit 0, no deadline expiry or forced termination, and 33 observed inputs unchanged across the four build steps. Build receipt SHA-256: `4fb9d0bb514af204bf15a9b930a5dc87f72afec6ad1e3179ceadeed7630d02d7`.

The independent preceding source-preparation receipt is `b9f4b6d767c097b9f499c2a9c8ac891d1b7a14bc5d8b2cd76a55a42809d1e7f6` (eight commands, sixteen readers). Runtime-plan receipt is `29a9e5a9bd47bb6d166d6bcd15ebf8575232dfc0990c50a9e0d129b014f84482` (four commands, eight readers). Their original outputs bind the new source snapshot/epoch before this build.

## 4. Applicability and remaining acceptance

This evidence establishes the source, build metadata, runtime staging and canonical launcher/Product binding received from the original ordinary builder. It does not establish installed GUI startup/quit, A01 setup, scheduler scenarios, the full standard/tagged test suites, interpreter execution or release readiness.

The targeted diagnostic and GUI tests retain their separate exact-overlay applicability. The historical installed C9 reservation failure, earlier fixture failures and HELD originals remain distinct evidence. The next installed scenario must use this exact received Product and retain its original caller/process outcomes.

## 5. Sources

1. [Exact source chain and behavioral evidence](README.md).
2. [Source, test, preparation and original native receipt mapping](source.json).
3. [Unchanged original build output binding](build-output.json): 6,747 bytes; SHA-256 `689a26fd892ec233300b06d8e83a5c20a0dbe3a6f94b43992c5c55300e0536f3`.
