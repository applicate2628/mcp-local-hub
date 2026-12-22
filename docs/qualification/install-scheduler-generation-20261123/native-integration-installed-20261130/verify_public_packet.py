"""Verify packet data and reversible source-table representations, offline only."""
from pathlib import Path
import argparse
import base64
import hashlib
import json


def identity(raw):
    return dict(bytes=len(raw), sha256=hashlib.sha256(raw).hexdigest(),
                git_blob=hashlib.sha1(b'blob ' + str(len(raw)).encode() + b'\0' + raw).hexdigest())


def verify(repository_root, manifest):
    root = repository_root.resolve()
    value = json.loads(manifest.read_bytes())
    files = {}
    for row in value['files']:
        path = root / row['path']
        assert path.resolve().is_relative_to(root), row['path']
        raw = path.read_bytes()
        found = identity(raw)
        assert found['bytes'] == row['bytes'] and found['sha256'] == row['sha256'], row['path']
        assert found['git_blob'] == value['public_git_blobs'][row['path']], row['path']
        assert row['path'] not in files
        files[row['path']] = raw
    for row in value['standalone_artifacts']:
        raw = files[row['public_path']]
        if row['method'] == 'NUL_TO_LF_BIJECTION':
            assert b'\0' not in raw and raw.endswith(b'\n')
            original = raw.replace(b'\n', b'\0')
        elif row['method'] == 'BASE64_ENCODEBYTES_OF_RECONSTRUCTED_NUL_TREE':
            original = base64.encodebytes(raw.replace(b'\n', b'\0'))
        else:
            continue
        assert {k:identity(original)[k] for k in ('bytes', 'sha256')} == row['original'], row['role']
    tree = files[value['repository_prefix'] + 'source-final-tree.tsv'].decode('utf-8')
    paths = []
    for line in tree.splitlines():
        header, path = line.split('\t', 1)
        mode, kind, blob = header.split(' ')
        assert mode in ('100644', '100755', '120000') and kind == 'blob'
        assert len(blob) == 40 and all(c in '0123456789abcdef' for c in blob)
        paths.append(path)
    snapshot = json.loads(files[value['repository_prefix'] + 'source-snapshot.json'])
    assert len(paths) == len(set(paths)) == 3484
    assert set(paths) == set(snapshot['files'])
    return dict(status='PUBLIC_DATA_BYTES_VERIFIED', files_excluding_manifest=len(files),
                bytes_excluding_manifest=sum(map(len, files.values())), source_paths=len(paths),
                native_execution=False, ordinary_qualification_reclassified=False)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--repository-root', type=Path, required=True)
    args = parser.parse_args()
    print(json.dumps(verify(args.repository_root, Path(__file__).with_name('artifact-bindings.json'))))
