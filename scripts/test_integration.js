const { spawnSync } = require('child_process');
const net = require('net');
const path = require('path');

const ROOT = path.join(__dirname, '..');

function run(cmd, args, opts = {}) {
    const result = spawnSync(cmd, args, {
        encoding: 'utf8',
        shell: process.platform === 'win32' && (cmd === 'npm' || cmd === 'npx'),
        ...opts,
    });
    if (result.error) {
        throw result.error;
    }
    return result;
}

function getFreePort() {
    return new Promise((resolve, reject) => {
        const server = net.createServer();
        server.unref();
        server.on('error', reject);
        server.listen(0, '127.0.0.1', () => {
            const { port } = server.address();
            server.close(() => resolve(port));
        });
    });
}

function sleep(ms) {
    return new Promise((resolve) => setTimeout(resolve, ms));
}

async function waitForMysql(containerName, password, timeoutMs = 90000) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
        const res = run('docker', [
            'exec',
            containerName,
            'mysqladmin',
            'ping',
            '-h', '127.0.0.1',
            '-uroot',
            `-p${password}`,
            '--silent',
        ]);
        if (res.status === 0) {
            return;
        }
        await sleep(1000);
    }
    const logs = run('docker', ['logs', '--tail', '50', containerName]);
    throw new Error(`Timed out waiting for MySQL container ${containerName}.\n${logs.stdout}\n${logs.stderr}`);
}

async function main() {
    const jestBin = path.join(ROOT, 'node_modules', '.bin', process.platform === 'win32' ? 'jest.cmd' : 'jest');

    if (process.env.MYSQL_HOST) {
        const res = run(jestBin, ['tests/integration.test.js', '--runInBand'], {
            cwd: ROOT,
            stdio: 'inherit',
            env: process.env,
        });
        process.exit(res.status ?? 1);
    }

    const mysqlImage = process.env.MYSQL_IMAGE || 'mysql:8.4';
    const password = process.env.MYSQL_PASSWORD || 'testpassword';
    const database = process.env.MYSQL_DATABASE || 'testdb';
    const port = await getFreePort();
    const containerName = `go-mysql-js-test-${Date.now()}-${Math.floor(Math.random() * 10000)}`;

    console.log(`Starting disposable ${mysqlImage} container (${containerName}) on 127.0.0.1:${port}...`);
    const startRes = run('docker', [
        'run', '-d', '--rm',
        '--name', containerName,
        '-p', `127.0.0.1:${port}:3306`,
        '-e', `MYSQL_ROOT_PASSWORD=${password}`,
        '-e', `MYSQL_DATABASE=${database}`,
        mysqlImage,
        '--log-bin=mysql-bin',
        '--binlog-format=ROW',
        '--binlog-row-image=FULL',
        '--server-id=1',
    ]);
    if (startRes.status !== 0) {
        console.error(startRes.stderr || startRes.stdout);
        process.exit(startRes.status ?? 1);
    }

    try {
        await waitForMysql(containerName, password);
        console.log(`MySQL container ${containerName} is ready. Running integration tests...`);

        const testRes = run(jestBin, ['tests/integration.test.js', '--runInBand'], {
            cwd: ROOT,
            stdio: 'inherit',
            env: {
                ...process.env,
                MYSQL_HOST: '127.0.0.1',
                MYSQL_PORT: String(port),
                MYSQL_USER: 'root',
                MYSQL_PASSWORD: password,
                MYSQL_DATABASE: database,
            },
        });
        process.exitCode = testRes.status ?? 1;
    } finally {
        console.log(`Stopping container ${containerName}...`);
        run('docker', ['rm', '-f', containerName]);
    }
}

main().catch((err) => {
    console.error(err);
    process.exit(1);
});
