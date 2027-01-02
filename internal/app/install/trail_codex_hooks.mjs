import * as fs from 'node:fs';
import path from 'node:path';
import { randomUUID } from 'node:crypto';
import { pathToFileURL } from 'node:url';

class ReconcileError extends Error {}

function requireEvidence(condition, reason) {
    if (!condition) throw new ReconcileError(reason);
}

function samePath(left, right) {
    if (typeof left !== 'string' || typeof right !== 'string') return false;
    const a = path.normalize(left);
    const b = path.normalize(right);
    return process.platform === 'win32' ? a.toLowerCase() === b.toLowerCase() : a === b;
}

function statIfPresent(file) {
    try {
        return fs.lstatSync(file, { bigint: true });
    } catch (error) {
        if (error.code !== 'ENOENT') throw error;
        return null;
    }
}

function sameObject(a, b) {
    return a && b && a.dev === b.dev && a.ino === b.ino && a.mode === b.mode;
}

function sameFile(a, b) {
    return sameObject(a, b) && a.size === b.size && a.mtimeNs === b.mtimeNs && a.ctimeNs === b.ctimeNs;
}

function stableFile(file) {
    const before = statIfPresent(file);
    if (!before) return null;
    requireEvidence(before.isFile() && samePath(fs.realpathSync.native(file), file), 'unsafe-file');
    const fd = fs.openSync(file, fs.constants.O_RDONLY | (fs.constants.O_NOFOLLOW ?? 0));
    try {
        const opened = fs.fstatSync(fd, { bigint: true });
        requireEvidence(sameFile(before, opened), 'file-drift');
        const bytes = fs.readFileSync(fd);
        requireEvidence(BigInt(bytes.length) === opened.size && sameFile(opened, fs.fstatSync(fd, { bigint: true })) &&
            sameFile(opened, statIfPresent(file)) && samePath(fs.realpathSync.native(file), file), 'file-drift');
        return { stat: opened, bytes };
    } finally {
        fs.closeSync(fd);
    }
}

function equalFile(a, b) {
    if (!a || !b) return a === b;
    return sameFile(a.stat, b.stat) && a.bytes.equals(b.bytes);
}

function ordinaryDir(dir) {
    const info = statIfPresent(dir);
    requireEvidence(info?.isDirectory() && samePath(fs.realpathSync.native(dir), dir), 'unsafe-directory');
    return info;
}

function readRegistration(logical, resolved) {
    const original = statIfPresent(logical);
    requireEvidence((original?.isSymbolicLink() || original?.isFile()) &&
        samePath(fs.realpathSync.native(logical), resolved), 'registration-target-changed');
    const file = stableFile(resolved);
    requireEvidence(file && sameFile(original, statIfPresent(logical)) &&
        samePath(fs.realpathSync.native(logical), resolved), 'registration-target-changed');
    return { original, file };
}

function sameRegistration(a, b) {
    return sameFile(a.original, b.original) && equalFile(a.file, b.file);
}

function checkRegistration(snapshot, expected) {
    const config = JSON.parse(snapshot.file.bytes.toString('utf8'));
    requireEvidence(config.hooks && typeof config.hooks === 'object' && !Array.isArray(config.hooks), 'registration-mismatch');
    const remaining = [...expected];
    const slash = (command) => command.replaceAll('\\', '/');
    for (const [event, groups] of Object.entries(config.hooks)) {
        requireEvidence(Array.isArray(groups), 'registration-mismatch');
        for (const group of groups) {
            requireEvidence(Array.isArray(group?.hooks), 'registration-mismatch');
            for (const handler of group.hooks) {
                if (typeof handler?.command !== 'string' || !/(?:trail|graft)-hooks\.cjs/i.test(handler.command)) continue;
                const index = remaining.findIndex((item) => item.event === event && item.entry.matcher === group.matcher &&
                    handler.type === 'command' && slash(item.entry.hooks[0].command) === slash(handler.command));
                requireEvidence(index >= 0, 'registration-mismatch');
                remaining.splice(index, 1);
            }
        }
    }
    requireEvidence(remaining.length === 0, 'registration-mismatch');
}

function hintBytes(dist) {
    // Match the bytes rememberInstall passes to the atomic JSON writer.
    return Buffer.from(JSON.stringify({ claudeDist: dist }, null, 2), 'utf8');
}

function readHint(file, targetDist, priorDist) {
    const snapshot = stableFile(file);
    requireEvidence(snapshot, 'hint-missing');
    const dist = JSON.parse(snapshot.bytes.toString('utf8'))?.claudeDist;
    const current = samePath(dist, targetDist);
    requireEvidence((current || samePath(dist, priorDist)) && snapshot.bytes.equals(hintBytes(dist)), 'hint-mismatch');
    return { ...snapshot, current, dist };
}

function readPackage(root) {
    ordinaryDir(root);
    const manifest = stableFile(path.join(root, 'package.json'));
    requireEvidence(manifest, 'package-missing');
    const { name, version } = JSON.parse(manifest.bytes.toString('utf8'));
    requireEvidence((name === '@trailhq/trail-code' || name === '@nanonets/graft') &&
        typeof version === 'string' && version !== '', 'package-mismatch');
    return { manifest, name, version };
}

function checkHandlerDist(dist) {
    ordinaryDir(dist);
    for (const leaf of ['hooks.js', 'pre-bash.js']) {
        const file = path.join(dist, leaf);
        requireEvidence(statIfPresent(file)?.isFile() && samePath(fs.realpathSync.native(file), file), 'handler-missing');
    }
}

function shimParents(file) {
    return [path.dirname(path.dirname(file)), path.dirname(file)];
}

function publishShim(file, bytes, transaction) {
    for (const dir of shimParents(file)) {
        if (!statIfPresent(dir)) {
            fs.mkdirSync(dir);
            transaction.createdDirs.push({ dir, original: ordinaryDir(dir) });
        } else {
            ordinaryDir(dir);
        }
    }
    const staging = path.join(path.dirname(file), `.trail-shim-${randomUUID()}.tmp`);
    const fd = fs.openSync(staging, 'wx', 0o755);
    let stagingIdentity;
    try {
        try {
            stagingIdentity = fs.fstatSync(fd, { bigint: true });
            fs.writeFileSync(fd, bytes);
            fs.fsyncSync(fd);
        } finally {
            fs.closeSync(fd);
        }
        const ready = stableFile(staging);
        requireEvidence(ready?.bytes.equals(bytes) && sameObject(ready.stat, stagingIdentity), 'shim-staging-mismatch');
        // Publish a complete file with no overwrite if the destination appeared.
        try {
            fs.linkSync(staging, file);
        } catch (error) {
            if (error.code === 'EEXIST') throw new ReconcileError('component-drift');
            throw error;
        }
        transaction.shim = 'published';
        transaction.publishedIdentity = stagingIdentity;
    } finally {
        try {
            requireEvidence(sameObject(stagingIdentity, statIfPresent(staging)), 'shim-staging-drift');
            fs.unlinkSync(staging);
        } catch {
            transaction.settlement = 'unverified';
        }
    }
    requireEvidence(transaction.settlement === 'settled', 'shim-staging-cleanup-failed');
}

function reason(error) {
    return error instanceof ReconcileError ? error.message : 'component-io-or-format-error';
}

// The host binds all paths to a qualified provider and profile and owns the
// deadline and exclusive interval across affected setup/upkeep writers.
// rememberInstall does not offer a cross-owner compare-and-swap. `prepared`
// verifies files; the host separately verifies trust and actual dispatch.
export async function reconcileTrailCodexHooks(input) {
    const transaction = { hint: 'unchanged', shim: 'unchanged', settlement: 'settled', createdDirs: [] };
    const result = (state, detail) => ({ state, reason: detail, hint: transaction.hint, shim: transaction.shim, settlement: transaction.settlement });
    try {
        const { apply, exclusive, home, trailHome, packageRoot, version, hooksPath, hooksRealPath, shimPath, hintPath, priorDist } = input;
        const paths = [home, trailHome, packageRoot, hooksPath, hooksRealPath, shimPath, hintPath, priorDist];
        requireEvidence(typeof apply === 'boolean' && typeof version === 'string' && version.length > 0 &&
            paths.every((value) => typeof value === 'string' && path.isAbsolute(value) && !value.includes('\0')), 'invalid-input');
        requireEvidence(!apply || exclusive === true, 'exclusive-owner-required');
        ordinaryDir(home);
        ordinaryDir(path.join(home, '.codex'));
        ordinaryDir(trailHome);
        const selected = readPackage(packageRoot);
        requireEvidence(selected.name === '@trailhq/trail-code' && selected.version === version, 'package-mismatch');
        const targetDist = path.join(packageRoot, 'dist', 'claude');
        checkHandlerDist(targetDist);
        const hookSource = path.join(packageRoot, 'dist', 'hosts', 'codex-hooks.js');
        const shimSource = path.join(targetDist, 'shim-template.js');
        const hookModule = stableFile(hookSource);
        const shimModule = stableFile(shimSource);
        requireEvidence(hookModule && shimModule, 'package-module-missing');
        const { hookTargets, desiredCodexEntries } = await import(pathToFileURL(hookSource).href);
        const { hooksShim, installHintPath, rememberInstall } = await import(pathToFileURL(shimSource).href);
        const env = { TRAIL_HOME: trailHome };
        const targets = hookTargets(home);
        const shimTarget = targets.find((item) => item.id === 'codex-hook-shim');
        const registrationTarget = targets.find((item) => item.id === 'codex-hooks');
        requireEvidence(samePath(shimTarget?.path, shimPath) && samePath(registrationTarget?.path, hooksPath) &&
            samePath(installHintPath(home, env), hintPath), 'component-target-mismatch');
        const expected = desiredCodexEntries(shimTarget.path);
        requireEvidence(Array.isArray(expected) && expected.length > 0, 'registration-contract-changed');
        const expectedShim = Buffer.from(hooksShim(), 'utf8');
        const registration = readRegistration(hooksPath, hooksRealPath);
        checkRegistration(registration, expected);
        const originalHint = readHint(hintPath, targetDist, priorDist);
        const originalShim = stableFile(shimPath);
        if (originalShim) {
            requireEvidence(originalHint.current && originalShim.bytes.equals(expectedShim), 'unexpected-existing-shim');
            return result('prepared', 'current');
        }
        for (const dir of shimParents(shimPath)) {
            if (statIfPresent(dir)) ordinaryDir(dir);
        }
        let previous = null;
        const previousRoot = path.dirname(path.dirname(priorDist));
        if (!originalHint.current) {
            requireEvidence(samePath(path.join(previousRoot, 'dist', 'claude'), priorDist), 'previous-package-mismatch');
            previous = readPackage(previousRoot);
            checkHandlerDist(priorDist);
        }
        if (!apply) return result('missing', 'shim-absent');

        requireEvidence(equalFile(selected.manifest, readPackage(packageRoot).manifest) &&
            equalFile(hookModule, stableFile(hookSource)) && equalFile(shimModule, stableFile(shimSource)), 'package-drift');
        requireEvidence(sameRegistration(registration, readRegistration(hooksPath, hooksRealPath)) &&
            equalFile(originalHint, stableFile(hintPath)) && stableFile(shimPath) === null, 'component-drift');
        let ourHint = null;
        try {
            if (previous) {
                requireEvidence(equalFile(previous.manifest, readPackage(previousRoot).manifest), 'package-drift');
                checkHandlerDist(priorDist);
                transaction.hint = 'unverified';
                rememberInstall(home, env, targetDist);
                const installed = stableFile(hintPath);
                if (equalFile(originalHint, installed)) transaction.hint = 'unchanged';
                requireEvidence(installed?.bytes.equals(hintBytes(targetDist)), 'hint-readback-failed');
                ourHint = installed;
                transaction.hint = 'updated';
            }
            requireEvidence(sameRegistration(registration, readRegistration(hooksPath, hooksRealPath)) &&
                equalFile(ourHint ?? originalHint, stableFile(hintPath)) && stableFile(shimPath) === null, 'component-drift');
            publishShim(shimPath, expectedShim, transaction);
            const published = stableFile(shimPath);
            requireEvidence(published?.bytes.equals(expectedShim) && sameObject(published.stat, transaction.publishedIdentity) &&
                equalFile(ourHint ?? originalHint, stableFile(hintPath)) &&
                sameRegistration(registration, readRegistration(hooksPath, hooksRealPath)), 'component-readback-failed');
            return result('prepared', 'reconciled');
        } catch (error) {
            if (transaction.shim === 'unchanged') {
                if (ourHint) {
                    transaction.hint = 'unverified';
                    try {
                        requireEvidence(equalFile(ourHint, stableFile(hintPath)) && stableFile(shimPath) === null &&
                            sameRegistration(registration, readRegistration(hooksPath, hooksRealPath)) &&
                            equalFile(previous.manifest, readPackage(previousRoot).manifest), 'hint-rollback-drift');
                        checkHandlerDist(priorDist);
                        rememberInstall(home, env, originalHint.dist);
                        requireEvidence(stableFile(hintPath)?.bytes.equals(originalHint.bytes), 'hint-rollback-failed');
                        transaction.hint = 'restored';
                    } catch {
                        transaction.settlement = 'unverified';
                    }
                }
                for (const { dir, original } of transaction.createdDirs.reverse()) {
                    try {
                        requireEvidence(sameObject(original, ordinaryDir(dir)), 'directory-rollback-drift');
                        fs.rmdirSync(dir);
                    } catch {
                        transaction.settlement = 'unverified';
                    }
                }
            }
            if (transaction.shim === 'published' || transaction.hint === 'unverified') transaction.settlement = 'unverified';
            return result('unverified', reason(error));
        }
    } catch (error) {
        return result('unverified', reason(error));
    }
}
