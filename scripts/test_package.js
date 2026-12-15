const { spawnSync } = require('child_process');
const assert = require('assert');
const fs = require('fs');
const os = require('os');
const path = require('path');

const ROOT = path.join(__dirname, '..');
const EXPECTED_PREBUILDS = [
    'darwin-arm64',
    'darwin-x64',
    'linux-arm',
    'linux-arm64',
    'linux-ia32',
    'linux-x64',
    'win32-arm64.exe',
    'win32-ia32.exe',
    'win32-x64.exe',
];

function run(cmd, args, opts = {}) {
    const result = spawnSync(cmd, args, {
        encoding: 'utf8',
        shell: process.platform === 'win32' && (cmd === 'npm' || cmd === 'npx'),
        ...opts,
    });
    if (result.error) {
        throw result.error;
    }
    if (result.status !== 0) {
        const stderr = result.stderr ? `\nSTDERR:\n${result.stderr}` : '';
        const stdout = result.stdout ? `\nSTDOUT:\n${result.stdout}` : '';
        throw new Error(`Command failed (${result.status}): ${cmd} ${args.join(' ')}${stdout}${stderr}`);
    }
    return result;
}

function nativeGoBinaryName() {
    const suffix = process.platform === 'win32' ? '.exe' : '';
    return `${process.platform}-${process.arch}${suffix}`;
}

async function main() {
    assert.ok(fs.existsSync(path.join(ROOT, 'dist', 'binding.js')), 'dist/binding.js missing — run npm run build first');
    assert.ok(fs.existsSync(path.join(ROOT, 'dist', 'binding.d.ts')), 'dist/binding.d.ts missing — run npm run build first');
    assert.ok(fs.existsSync(path.join(ROOT, 'prebuilds')), 'prebuilds/ missing — run npm run build first');

    const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'go-mysql-js-pkg-test-'));
    try {
        console.log('1. Packing tarball...');
        const packRes = run('npm', ['pack', '--json', '--pack-destination', tmpDir], { cwd: ROOT });
        const packInfo = JSON.parse(packRes.stdout);
        assert.strictEqual(packInfo.length, 1, 'Expected exactly one packed tarball');

        const tarballName = packInfo[0].filename;
        const tarballPath = path.join(tmpDir, tarballName);
        const packedFiles = new Set(packInfo[0].files.map((f) => f.path));

        console.log(`   Packed ${tarballName} (${packedFiles.size} files)`);

        for (const requiredFile of ['dist/binding.js', 'dist/binding.d.ts', 'scripts/postinstall.js', 'package.json']) {
            assert.ok(packedFiles.has(requiredFile), `Tarball missing required file: ${requiredFile}`);
        }
        for (const binary of EXPECTED_PREBUILDS) {
            assert.ok(packedFiles.has(`prebuilds/${binary}`), `Tarball missing prebuild binary: prebuilds/${binary}`);
        }
        for (const forbiddenPrefix of ['golang/', 'tests/', 'src/']) {
            for (const file of packedFiles) {
                assert.ok(!file.startsWith(forbiddenPrefix), `Tarball unexpectedly includes ${file}`);
            }
        }

        console.log('2. Installing tarball into isolated consumer project...');
        const consumerDir = path.join(tmpDir, 'consumer');
        fs.mkdirSync(consumerDir);
        fs.writeFileSync(
            path.join(consumerDir, 'package.json'),
            JSON.stringify({ name: 'consumer-smoke-test', private: true, version: '1.0.0' }, null, 2)
        );
        run('npm', ['install', '--no-audit', '--no-fund', tarballPath], { cwd: consumerDir });

        const installedPkgDir = path.join(consumerDir, 'node_modules', 'go-mysql-js');
        const remainingPrebuilds = fs.readdirSync(path.join(installedPkgDir, 'prebuilds'));
        const expectedBinary = nativeGoBinaryName();
        assert.deepStrictEqual(
            remainingPrebuilds,
            [expectedBinary],
            `Expected postinstall to keep only [${expectedBinary}], found [${remainingPrebuilds.join(', ')}]`
        );

        if (process.platform !== 'win32') {
            const stat = fs.statSync(path.join(installedPkgDir, 'prebuilds', expectedBinary));
            assert.ok((stat.mode & 0o111) !== 0, `Expected ${expectedBinary} to be executable`);
        }

        console.log('3. Testing CJS require & Go binary spawn from installed package...');
        const cjsCheck = `
const { default: MysqlBinlog, ErrorWithBinLogPosition } = require('go-mysql-js');
if (typeof MysqlBinlog !== 'function') throw new Error('MysqlBinlog default export missing');
if (typeof ErrorWithBinLogPosition !== 'function') throw new Error('ErrorWithBinLogPosition export missing');
const err = new ErrorWithBinLogPosition('boom', { name: 'mysql-bin.000001', position: 42 });
if (err.binlogPosition.position !== 42) throw new Error('ErrorWithBinLogPosition mismatch');
MysqlBinlog.create({
    hostname: '127.0.0.1',
    port: 1,
    username: 'root',
    password: 'pw',
    tableRegexes: ['.*'],
}).then(
    () => { console.error('Expected connection failure'); process.exit(1); },
    (e) => {
        if (!/dial tcp/i.test(e.message)) {
            console.error('Unexpected error from Go binary:', e.message);
            process.exit(1);
        }
        console.log('   Go binary spawned and returned expected error:', e.message);
    }
);
`;
        run(process.execPath, ['-e', cjsCheck], { cwd: consumerDir });

        console.log('4. Type-checking TypeScript consumer against packed dist/binding.d.ts...');
        const consumerTs = path.join(consumerDir, 'consumer.ts');
        fs.writeFileSync(
            consumerTs,
            `import MysqlBinlog, { BinlogEvent, BinlogPosition, Config, ErrorWithBinLogPosition, TlsConfig } from 'go-mysql-js';

async function check(pos: BinlogPosition) {
    const tls: TlsConfig = { ca: '-----BEGIN CERTIFICATE-----', serverName: 'db.example.com' };
    const cfg: Config = {
        hostname: '127.0.0.1',
        port: 3306,
        username: 'root',
        password: 'pw',
        tableRegexes: ['app\\\\.users'],
        binlogPosition: pos,
        tls,
    };
    const syncer = await MysqlBinlog.create(cfg);
    syncer.on('event', (event: BinlogEvent) => {
        const _schema: string = event.table.schema;
        const _pos: number = event.binlogPosition.position;
        void _schema;
        void _pos;
    });
    syncer.on('error', (err: Error) => {
        if (err instanceof ErrorWithBinLogPosition) {
            const _name: string = err.binlogPosition.name;
            void _name;
        }
    });
    syncer.on('beforeClose', () => {});
    syncer.on('close', () => {});
    await syncer.close();
}
void check;
`
        );
        const tscBin = path.join(ROOT, 'node_modules', '.bin', process.platform === 'win32' ? 'tsc.cmd' : 'tsc');
        const typesDir = path.join(ROOT, 'node_modules', '@types');
        run(
            tscBin,
            [
                '--noEmit',
                '--strict',
                '--module', 'commonjs',
                '--target', 'es2020',
                '--esModuleInterop',
                '--typeRoots', typesDir,
                '--types', 'node',
                consumerTs,
            ],
            { cwd: consumerDir }
        );

        console.log('Package smoke test passed!');
    } finally {
        fs.rmSync(tmpDir, { recursive: true, force: true });
    }
}

main().catch((err) => {
    console.error(err);
    process.exit(1);
});
