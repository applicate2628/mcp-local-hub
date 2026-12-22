"""Read two exact saved-policy files as metadata. Windows, stdlib only, no writes."""
import ctypes
from ctypes import wintypes
import json
import ntpath
import os
import re
import sys
import uuid


LIMIT = 4 * 1024 * 1024
WANTED = ('gui.autorun_enabled', 'gui.run_desired')


def known_folder_local_app_data():
    class GUID(ctypes.Structure):
        _fields_ = [('Data1', wintypes.DWORD), ('Data2', wintypes.WORD),
                    ('Data3', wintypes.WORD), ('Data4', ctypes.c_ubyte * 8)]
    folder_id = GUID.from_buffer_copy(uuid.UUID('f1b32785-6fba-4fcf-9d55-7b8e7f157091').bytes_le)
    shell = ctypes.WinDLL('shell32', use_last_error=True)
    ole = ctypes.WinDLL('ole32', use_last_error=True)
    shell.SHGetKnownFolderPath.argtypes = [ctypes.POINTER(GUID), wintypes.DWORD,
                                          wintypes.HANDLE, ctypes.POINTER(ctypes.c_void_p)]
    shell.SHGetKnownFolderPath.restype = wintypes.LONG
    ole.CoTaskMemFree.argtypes = [ctypes.c_void_p]
    ole.CoTaskMemFree.restype = None
    pointer = ctypes.c_void_p()
    result = shell.SHGetKnownFolderPath(ctypes.byref(folder_id), 0, None, ctypes.byref(pointer))
    try:
        if result != 0:
            return None, {'observation': 'known-folder-unavailable', 'hresult': f'0x{result & 0xffffffff:08X}'}
        value = ctypes.wstring_at(pointer)
        return value, None
    finally:
        if pointer.value:
            ole.CoTaskMemFree(pointer)


def settings_path():
    for key in ('LOCALAPPDATA', 'XDG_DATA_HOME'):
        value = os.environ.get(key)
        if value:
            return ntpath.join(value, 'mcp-local-hub', 'gui-preferences.yaml'), key
    home = os.environ.get('USERPROFILE')
    if home:
        return ntpath.join(home, '.local', 'share', 'mcp-local-hub', 'gui-preferences.yaml'), 'USERPROFILE fallback'
    return ntpath.abspath('gui-preferences.yaml'), 'relative fallback: no user home'


def read_exact(path):
    try:
        with open(path, 'rb') as stream:
            before = os.fstat(stream.fileno())
            raw = stream.read(LIMIT + 1)
            after = os.fstat(stream.fileno())
        if len(raw) > LIMIT:
            return None, {'observation': 'oversized', 'limit_bytes': LIMIT}
        if (before.st_size, before.st_mtime_ns) != (after.st_size, after.st_mtime_ns):
            return None, {'observation': 'changed-during-read'}
        return raw, {'observation': 'present', 'bytes': len(raw)}
    except FileNotFoundError:
        return None, {'observation': 'absent'}
    except OSError as error:
        return None, {'observation': 'unreadable', 'error_type': type(error).__name__, 'winerror': getattr(error, 'winerror', None)}


def scalar(text):
    text = text.strip()
    if text.startswith('"'):
        # JSON-compatible quoted scalars cover the canonical simple writer form.
        value = json.loads(text)
        if not isinstance(value, str): raise ValueError('not a string')
        return value
    if text.startswith("'"):
        if len(text) < 2 or not text.endswith("'"): raise ValueError('unsupported scalar')
        return text[1:-1].replace("''", "'")
    if re.search(r'[\[\]{}&*!|>\t]', text): raise ValueError('unsupported scalar')
    return text.split(' #', 1)[0].rstrip()


def flat_policy_metadata(raw):
    # Conservative observation parser, not a replacement for yaml.v3.
    # Complex/multidocument/indented YAML remains unknown instead of inferred.
    fields = {}
    seen = set()
    doc_started = False
    for line in raw.decode('utf-8-sig').splitlines():
        if not line.strip() or line.lstrip().startswith('#'): continue
        if line == '---' and not doc_started:
            doc_started = True
            continue
        doc_started = True
        if line[:1].isspace() or line in ('---', '...'):
            raise ValueError('unsupported YAML form')
        match = re.fullmatch(r'([A-Za-z0-9_.-]+|"[^"\r\n]+"|\x27[^\x27\r\n]+\x27)\s*:\s*(.*)', line)
        if not match: raise ValueError('unsupported YAML form')
        key, value = scalar(match[1]), scalar(match[2])
        if key in seen: raise ValueError('duplicate key')
        seen.add(key)
        if key in WANTED: fields[key] = value
    autorun = fields.get(WANTED[0])
    desired = fields.get(WANTED[1])
    return {
        'gui.autorun_enabled': {'present': WANTED[0] in fields,
            'value': autorun == 'true' if autorun in ('true', 'false') else None,
            'interpretation': 'legacy-absent' if WANTED[0] not in fields else 'explicit' if autorun in ('true', 'false') else 'unrecognized'},
        'gui.run_desired': {'present': WANTED[1] in fields,
            'value': desired if desired in ('running', 'stopped') else None,
            'absent_default': 'running' if WANTED[1] not in fields else None},
        'parser_scope': 'Simple flat map only; no full production YAML validation or locking admission is claimed.',
    }


def unique_json(pairs):
    result = {}
    for key, value in pairs:
        if key in result: raise ValueError('duplicate JSON key')
        result[key] = value
    return result


def intent_metadata(raw):
    data = json.loads(raw.decode('utf-8'), object_pairs_hook=unique_json)
    if not isinstance(data, dict): raise ValueError('non-object intent')
    strict = data.get('strict_mode')
    owner = data.get('owner_mode')
    return {
        'strict_mode': {'present': 'strict_mode' in data, 'value': strict if type(strict) is bool else None},
        'owner_mode': {'present': 'owner_mode' in data, 'value': owner if owner in ('gui', 'supervise') else None,
            'absent_or_empty_default': 'gui' if owner in (None, '') else None},
        'scope': 'Only these top-level fields; no daemons, environment, commands, tokens, or payload are printed.',
    }


def observe(path, parser):
    raw, meta = read_exact(path)
    result = {'path': path, **meta}
    if raw is not None:
        try:
            result['fields'] = parser(raw)
        except (ValueError, UnicodeError, TypeError, RecursionError):
            result['field_observation'] = 'unknown: unsupported or invalid document; no content printed'
    return result


def main():
    if os.name != 'nt': raise SystemExit('Windows-only inventory; not executed')
    sys.stdout.reconfigure(encoding='utf-8', newline='\n')
    settings, settings_source = settings_path()
    known, error = known_folder_local_app_data()
    result = {'schema': 'a-installed-saved-policy-observation-v1',
        'settings_resolution': settings_source,
        'settings': observe(settings, flat_policy_metadata),
        'scope': 'Two exact files, read only, no lockfile/state creation and no recursive scan. This process environment is observed; a running Product environment is not inferred.'}
    if error:
        result['intent'] = error
    else:
        state = ntpath.join(known, 'mcp-local-hub')
        result['production_state_resolution'] = 'SHGetKnownFolderPath(FOLDERID_LocalAppData), flags=0'
        result['intent'] = observe(ntpath.join(state, 'supervisor-intent.json'), intent_metadata)
        result['settings_and_intent_directory_paths_equal'] = ntpath.normcase(ntpath.abspath(ntpath.dirname(settings))) == ntpath.normcase(ntpath.abspath(state))
    print(json.dumps(result, ensure_ascii=False, separators=(',', ':')))


if __name__ == '__main__':
    main()
