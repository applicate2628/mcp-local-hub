# Additional historical B source variants

Both files are source patches against the same historical B source `9eeb460e`. They are alternatives; apply only the selected one.

The base projection can be reconstructed from the public base `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82` using [01](../b-source/01-f780-to-2197-source.patch) and then [02](../b-source/02-2197-to-9eeb-source.patch). Follow the base and postimage checks in [b-source/README.md](../b-source/README.md).

| Variant | Plain source patch | SHA-256 |
| --- | --- | --- |
| `5bf248a9` | [9eeb-to-5bf248a9.patch](9eeb-to-5bf248a9.patch) | `02f48b179a28f35bb2b27e007318e926658a10b5f817449fd6912d41d13fe789` |
| `6e54f337` | [9eeb-to-6e54f337.patch](9eeb-to-6e54f337.patch) | `514962c77830d7caa62075ab84d7caefe3c8703b268e04f5626419534ea6bb5a` |

Each stored patch was checked byte for byte when moved to plain source. This does not qualify a new build or runtime. Current B development uses the published source in [PR #666](https://github.com/applicate2628/mcp-local-hub/pull/666). These alternatives do not need an archive.
