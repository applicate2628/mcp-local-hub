# Binding-tail publication-view candidate

Status: PREPARED_NOT_EXECUTED. Root reviews and runs this DATA constructor.
No materializer, scanner, Git operation or full test was executed by authoring it.

## Contents

- [Fixed input and output](#fixed-input-and-output)
- [Exact operator values](#exact-operator-values)
- [Changes and fidelity](#changes-and-fidelity)
- [Execution and receiving](#execution-and-receiving)

## Fixed input and output

The immutable input is final-binding-publication-tail-evidence-v2:
151 physical files, 210 reconstruction entries, and base manifest SHA256
c8dfb7b8196d0a2858e9bdc60fb79ec9d3d46b5f4551ca8ed65439c70ec6d29d
(32544 bytes).

The intended fresh output is final-binding-publication-tail-publication-view-v3.
It is a sibling of the input directory, with 156 physical files and the same
210 original reconstruction entries. The public docs basename remains
final-binding-publication-tail-20261128.

The constructor is platform-neutral. Root invokes it inside the authorized
workspace on drive D, through the established route and reviewed operands.
The source contains no embedded absolute machine path.

## Exact operator values

The constructor roles JSON has exactly these two keys:

- crypto_packet_key_source
- crypto_packet_key_test_source

These identify whole relative Go module source filenames, not fragments or
directories. The values are supplied separately. They are not embedded in
candidate code or public metadata.

Table 1 — Expected UTF-8 bytes without a newline

| Role | Bytes | SHA256 |
| --- | ---: | --- |
| crypto_packet_key_source | 57 | 94c0030e6e3aed82294607a7f6feb31e3ac928a3f4bea49cff40c290e6fe5995 |
| crypto_packet_key_test_source | 62 | 482ade8579045982ec12cf10eded7a3473e1d0945df2ab6f04cf6fa7ff20857d |

The confirmed original locations are lines 56722 and 56727 of
producer3/metadata/cache-copy-inventory.json, SHA256
628b6907b01e507c98ebca4ad0472aa8668e5e2ecf77cb8fb5c461a2a710a18d.
They are two JSON property names under GOMODCACHE. Their records contain only
bytes, kind and SHA256 metadata. Underlying cache and source files were not read.

## Changes and fidelity

Before writing, the constructor verifies the base manifest and every listed
member, both operator fingerprints, exactly one occurrence of each whole value,
the recorded filename-property lines, and exact inverse substitution.

Only one payload becomes a template. Source bindings keep the same 210 original
paths, byte counts and SHA256 values. Exactly two used roles and their literal
substitutions are added; the renderer binding SHA is replaced once. The current
evidence, README and artifact manifest describe a derived publication view.

The five old core files are preserved byte-for-byte under predecessor/:
artifact-manifest.json, source-bindings.json, reconstruct_sources.py,
evidence.json and README.md. They are excluded from bindings.files.
The complete 151-file predecessor is reconstructed and compared in memory
before the first output write. The original materialize_evidence.py is unchanged
at SHA256 882ff10082583b99c46d276ccec56f329509d288bbd6cefcd48e3db8641578d3.

The old base package, old root receipts and held resources are never changed.
There is no broad spelling exemption or native scanner/gate change.

## Execution and receiving

After root reviews the exact candidate:

    python create_publication_view.py --base BASE --roles-json TWO_ROLE_JSON --output FRESH_SIBLING_OUTPUT

All new files are created exclusively and read back; the new artifact manifest
is written last. Failure leaves a partial output for separate review and does
not authorize retrying over it or cleaning anything up.

The output status is DATA_PUBLICATION_VIEW_DERIVED. It does not claim a new
materializer execution, root reconstruction, native publication or full PASS.
Root still verifies the 156-file view, reconstructs all 210 originals with the
current renderer, and verifies exact restoration of all 151 predecessor files.

The renderer's private roles JSON must contain exactly the 17 used keys in the
new source-bindings.json: the predecessor's 15 used roles plus these two.
It must not be confused with the constructor's two-key input JSON or with
the predecessor inventory's larger packaging role set.

The constructor and this candidate README are not additional originals in
the 210-entry bindings. Root preserves this reviewed candidate through the
existing PR publication route alongside the derived-view evidence.
