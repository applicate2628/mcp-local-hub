import childProcess from 'node:child_process';
import { createHash } from 'node:crypto';
import { closeSync, openSync, readFileSync, writeSync } from 'node:fs';
import { isBuiltin, registerHooks, syncBuiltinESMExports } from 'node:module';
import { win32 as path } from 'node:path';
import { fileURLToPath } from 'node:url';

const receipt = process.env.MCPHUB_TRAIL_INIT_RECEIPT;
const stop = process.exit.bind(process);

function record(value, offset) {
    const fd = openSync(receipt, 'r+');
    try {
        if (writeSync(fd, Buffer.from(value), 0, 1, offset) !== 1) {
            throw new Error('Trail init loader observation incomplete');
        }
    } finally {
        closeSync(fd);
    }
}

function deny() {
    try {
        record('D', 4);
    } finally {
        // An optional import's catch handler must not recover an unsafe load.
        stop(83);
    }
}

// Windows drive letters have no distinct case identity. Preserve all other
// spelling, including names in case-sensitive directories.
function pathKey(file) {
    return path.normalize(file).replace(/^[a-z]:/, drive => drive.toUpperCase());
}

function receiveBranchCompletion(admitted) {
    const spawn = childProcess.spawn;
    const node = pathKey(process.execPath);
    const project = pathKey(process.cwd());
    let launched = false;
    childProcess.spawn = function (command, args, options) {
        const branch = Array.isArray(args) && args[1] === '_trail-branches';
        const runsNode = typeof command === 'string' && pathKey(command) === node;
        if (!branch && !runsNode) return Reflect.apply(spawn, this, arguments);
        if (!branch || !runsNode || launched || args.length !== 3 ||
            typeof args[0] !== 'string' || typeof args[2] !== 'string' ||
            !path.isAbsolute(args[0]) || !admitted.has(pathKey(args[0])) ||
            !path.isAbsolute(args[2]) || pathKey(args[2]) !== project ||
            options?.detached !== true || options.stdio !== 'ignore' || options.windowsHide !== true ||
            Object.keys(options).some(key => key !== 'detached' && key !== 'stdio' && key !== 'windowsHide')) {
            deny();
        }

        // An absent optional worker is distinct from a failed or unobserved
        // launch. Record intent before calling the actual process creator.
        try {
            record('L', 1);
        } catch {
            deny();
        }
        launched = true;
        const child = Reflect.apply(spawn, this, arguments);
        let failed = false;
        child.once('error', () => {
            failed = true;
            record('F', 3);
        });
        child.once('exit', (code, signal) => {
            if (!failed) record(code === 0 && signal === null ? 'S' : 'F', 3);
        });
        // Trail normally unrefs this exact detached worker. For the Hub's
        // one-shot operation, leave the original handle referenced until
        // its exit notification. The native Job still owns cancellation.
        child.unref = () => {};
        return child;
    };
    syncBuiltinESMExports();
}

try {
    if (process.platform !== 'win32' || !path.isAbsolute(receipt) ||
        typeof registerHooks !== 'function') {
        deny();
    }
    const bytes = readFileSync(process.env.MCPHUB_TRAIL_INIT_MODULES);
    if (createHash('sha256').update(bytes).digest('hex') !== process.env.MCPHUB_TRAIL_INIT_MODULES_SHA256) {
        deny();
    }
    const { installation, files } = JSON.parse(bytes.toString('utf8'));
    if (!path.isAbsolute(installation) || !Array.isArray(files) || files.length === 0) {
        deny();
    }
    const admitted = new Set(files.map(file => pathKey(path.join(installation, file))));
    if (admitted.size !== files.length || !admitted.has(pathKey(process.argv[1]))) {
        deny();
    }

    function check(value) {
        if (isBuiltin(value)) return;
        try {
            const url = new URL(value);
            if (url.protocol === 'file:' && !url.hostname && !url.search && !url.hash &&
                admitted.has(pathKey(fileURLToPath(url)))) {
                return;
            }
        } catch { /* Unrecognized URLs have no admission. */ }
        deny();
    }

    registerHooks({
        resolve(specifier, context, nextResolve) {
            const resolution = nextResolve(specifier, context);
            check(resolution.url);
            return resolution;
        },
        load(url, context, nextLoad) {
            check(url);
            return nextLoad(url, context);
        },
    });

    switch (process.argv[2]) {
        case 'init':
            receiveBranchCompletion(admitted);
            record('R', 0);
            break;
        case '_trail-branches':
            record('C', 2);
            break;
        default:
            deny();
    }
} catch {
    deny();
}
