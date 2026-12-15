# Reversible publication view of the final binding tail

## Contents

- [Scope and provenance](#scope-and-provenance)
- [Two exact filename roles](#two-exact-filename-roles)
- [Reconstructing the 210 originals](#reconstructing-the-210-originals)
- [Restoring the predecessor package](#restoring-the-predecessor-package)
- [Qualification and retained resources](#qualification-and-retained-resources)

## Scope and provenance

This is DATA_PUBLICATION_VIEW_DERIVED from an immutable 151-file DATA package.
Its base artifact manifest has SHA256
c8dfb7b8196d0a2858e9bdc60fb79ec9d3d46b5f4551ca8ed65439c70ec6d29d.
The derived view contains 156 physical files and the same 210 reconstruction
entries. It is not another materializer execution.

Source identity remains commit a81628ec65cd2d1946ff00dd6cd2b44725166a70,
tree a0e0ef6f94e5d10811c8761763e68c9ed5c94742, 4891 tracked files.
The detailed historical scope remains in [the predecessor README](predecessor/README.md).
Its authoring statements retain their original temporal meaning.

The constructor verifies the base manifest and all 150 listed members, derives
one payload template, and verifies both replacements and the entire predecessor
reconstruction before the first output write. Every new file is created
exclusively and read back. A partial output is not success and is never
overwritten or automatically cleaned up.

## Two exact filename roles

The received range diagnostic reported two simple-10 locations, lines 56722
and 56727, in the original cache-copy inventory. These are two whole relative
Go module source filenames used as JSON property names under GOMODCACHE.
Their records contain bytes, kind and SHA256 metadata, not source or key
contents. The original inventory role is
producer3/metadata/cache-copy-inventory.json; it has 2811130 bytes and SHA256
628b6907b01e507c98ebca4ad0472aa8668e5e2ecf77cb8fb5c461a2a710a18d.

Table 1 — Exact operator value fingerprints, UTF-8 without a newline

| Role | Bytes | SHA256 |
| --- | ---: | --- |
| crypto_packet_key_source | 57 | 94c0030e6e3aed82294607a7f6feb31e3ac928a3f4bea49cff40c290e6fe5995 |
| crypto_packet_key_test_source | 62 | 482ade8579045982ec12cf10eded7a3473e1d0945df2ab6f04cf6fa7ff20857d |

The values are supplied by the operator through a separate two-key JSON.
No value is embedded in the constructor, this README or new evidence metadata.
Each whole UTF-8 value must match Table 1 and occur exactly once in the pinned
original payload, at its recorded property-name line. No broad fragment,
directory, detector exemption or policy change is introduced.

The published representation uses two explicit literal role markers. The
binding records each role, transform and occurrence count. Exact reverse
substitution must reproduce the complete original inventory byte for byte.

## Reconstructing the 210 originals

Use the current [renderer](reconstruct_sources.py) and
[source bindings](source-bindings.json). Its private roles JSON must contain
exactly the 17 used keys listed in source-bindings.json.required_roles:
the predecessor's 15 used roles plus the two roles in Table 1. This is
different from the constructor's input JSON, which contains only two keys.

All original role paths, original byte counts and original SHA256 values are
unchanged. Only one entry's published path, published fingerprint, kind and
substitution list change. The current renderer's binding assignment names the
new bindings SHA256; its remaining bytes are unchanged.

Independent root reconstruction of all 210 originals is still required.
Neither the view nor its predecessor is a full-command acceptance receipt.

## Restoring the predecessor package

The five exact old core files are archived as ordinary DATA under predecessor/:
artifact-manifest.json, source-bindings.json, reconstruct_sources.py,
evidence.json and README.md. They are outside the 210 reconstruction entries.
This prevents archived marker-bearing metadata from becoming nested originals.

To restore the complete 151-file predecessor into another fresh directory:
take its manifest and four other core files from predecessor/, take each
unchanged member from the current view at the old relative path, and reverse
the two literal substitutions in the renamed inventory template to recover
its original .txt member. Verify the old manifest SHA256 and every old member's
size and SHA256. The constructor performs this exact mapping in memory before
writing. The archived renderer is DATA; reconstruct the full predecessor
directory before attempting to use that renderer.

The source materialize_evidence.py remains byte-identical, SHA256
882ff10082583b99c46d276ccec56f329509d288bbd6cefcd48e3db8641578d3.
Base root receipts remain separate and are not rewritten.

## Qualification and retained resources

The original FAIL/UNKNOWN scopes, unaccepted cache handoff and retained owners
remain unchanged. No held Source, cache, image or raw UNKNOWN capture is read.
This view grants no test PASS, native publication authority, cleanup permission
or optional RAM-scope approval. The canonical scanner and publication gate
remain unchanged. Root still receives the exact view and reconstruction and
publishes through the established native route.
