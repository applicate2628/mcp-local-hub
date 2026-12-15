# C2 source inputs for the December C4 comparison

These inputs are stored directly in Git. The two verification copies in sources/ use .go.in filenames to keep historical code out of the current product package discovery; their bytes are unchanged. The stored names are listed in MANIFEST.json and stored-paths.json. No archive is required.

The four historical patches and two source files match the six source pins in the frozen C4 manifest. The original base commit is de5645f5095dcd0e07fd8a9c5520c1e489375de1 with tree a9d6ce03ea67e372fcd2b727b79126f5ca961119. The evidence index is the [C2 preservation record](https://github.com/applicate2628/mcp-local-hub/pull/631#issuecomment-7448823211). See verification.json for all expected hashes, the source of each file and the 13 postimages.

## Restoring the source comparison

1. Use a new isolated checkout of that base. Check the hashes and lengths in MANIFEST.json. Keep the repository index and worktree clean before applying any changes.
2. Apply the patches in the exact order listed under patch_order in verification.json. Test each patch in turn with git apply --check --index and apply it with git apply --index before checking the next one. The third historical patch has two index lines that refer to earlier source blobs. It still applies cleanly in the stated order. The full postimage check is essential.
3. The first three patches reproduce the comparison source. The fourth adds the candidate bridge change. Compare the resulting repository files with the postimages and the two pinned source files. The standalone files are verification copies and require no second application.

The verification used an isolated Git index containing the original blobs at the affected paths. Each patch passed git apply --check --cached and git apply --cached in order. The final file contents match the pinned inputs in 48 step maps across four C4 receipts. No original executable, compiler output or runtime state was reused. No native comparison was rerun. This is source recovery and evidence verification only.

## The November C3 provenance gap

The [C3 search record](https://github.com/applicate2628/mcp-local-hub/pull/631#issuecomment-7657422081) concerns a different source revision and six different originals. The November measurement plan, its original receipt and four stdout streams remain unavailable in the inspected evidence. Their expected hashes and the separate source commit are in verification.json. The published normalized measurement data remains available in Git. The cause of the seven zero timings remains unresolved. A later run cannot recover missing original bytes or explain those values on its own.
