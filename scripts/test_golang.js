const { spawnSync } = require('child_process');
const path = require('path');
const fs = require('fs');

function discoverGoVersion() {
    const goModPath = path.join(__dirname, '..', 'golang', 'go.mod');
    const goMod = fs.readFileSync(goModPath, 'utf8');
    const goVersionMatch = goMod.match(/^go\s+([\d.]+)/m);
    if (goVersionMatch === null) {
        throw new Error('failed to discover Go version');
    }
    return goVersionMatch[1];
}

const goVersion = discoverGoVersion();
const golangDir = path.join(__dirname, '..', 'golang');

const result = spawnSync(
    'docker',
    [
        'run', '--rm',
        '-v', `${golangDir}:/go/src:ro`,
        '-w', '/go/src',
        `golang:${goVersion}`,
        'go', 'test', '-v', '-race', './...',
    ],
    { stdio: 'inherit' }
);

if (result.error) {
    throw result.error;
}
if (result.status !== 0) {
    process.exit(result.status);
}
