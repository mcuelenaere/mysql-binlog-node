const fs = require('fs');
const mysql = require('mysql2/promise');
const tls = require('tls');
const { default: MysqlBinlog } = require('../dist/binding.js');

const MYSQL_CONFIG = {
    hostname: process.env.MYSQL_HOST || '127.0.0.1',
    port: Number(process.env.MYSQL_PORT || '3306'),
    username: process.env.MYSQL_USER || 'root',
    password: process.env.MYSQL_PASSWORD || 'testpassword',
    database: process.env.MYSQL_DATABASE || 'testdb',
};

function createEventQueue(syncer) {
    const events = [];
    const errors = [];
    const waiters = [];

    syncer.on('event', (event) => {
        for (let i = 0; i < waiters.length; i++) {
            const waiter = waiters[i];
            if (!waiter.predicate || waiter.predicate(event)) {
                waiters.splice(i, 1);
                clearTimeout(waiter.timer);
                waiter.resolve(event);
                return;
            }
        }
        events.push(event);
    });

    syncer.on('error', (err) => {
        errors.push(err);
        while (waiters.length > 0) {
            const waiter = waiters.shift();
            clearTimeout(waiter.timer);
            waiter.reject(err);
        }
    });

    function nextEvent(predicate = null, timeoutMs = 15000) {
        if (errors.length > 0) {
            return Promise.reject(errors[0]);
        }
        for (let i = 0; i < events.length; i++) {
            if (!predicate || predicate(events[i])) {
                return Promise.resolve(events.splice(i, 1)[0]);
            }
        }
        return new Promise((resolve, reject) => {
            const timer = setTimeout(() => {
                const idx = waiters.findIndex((w) => w.timer === timer);
                if (idx !== -1) {
                    waiters.splice(idx, 1);
                }
                reject(new Error(`Timed out after ${timeoutMs}ms waiting for binlog event (buffered: ${events.length})`));
            }, timeoutMs);
            waiters.push({ predicate, resolve, reject, timer });
        });
    }

    return { nextEvent, events, errors };
}

describe('MysqlBinlog (MySQL integration)', () => {
    jest.setTimeout(60000);

    let conn;
    const activeSyncers = [];

    async function createSyncer(overrides = {}) {
        const syncer = await MysqlBinlog.create({
            hostname: MYSQL_CONFIG.hostname,
            port: MYSQL_CONFIG.port,
            username: MYSQL_CONFIG.username,
            password: MYSQL_CONFIG.password,
            tableRegexes: [`${MYSQL_CONFIG.database}\\..*`],
            ...overrides,
        });
        activeSyncers.push(syncer);
        return syncer;
    }

    beforeAll(async () => {
        conn = await mysql.createConnection({
            host: MYSQL_CONFIG.hostname,
            port: MYSQL_CONFIG.port,
            user: MYSQL_CONFIG.username,
            password: MYSQL_CONFIG.password,
            database: MYSQL_CONFIG.database,
            multipleStatements: true,
        });
    });

    afterEach(async () => {
        while (activeSyncers.length > 0) {
            const syncer = activeSyncers.pop();
            await syncer.close();
        }
    });

    afterAll(async () => {
        if (conn) {
            await conn.end();
        }
    });

    test('rejects with authentication error on wrong password', async () => {
        await expect(
            MysqlBinlog.create({
                hostname: MYSQL_CONFIG.hostname,
                port: MYSQL_CONFIG.port,
                username: MYSQL_CONFIG.username,
                password: 'definitely-wrong-password',
                tableRegexes: [`${MYSQL_CONFIG.database}\\..*`],
            })
        ).rejects.toThrow(/Access denied/i);
    });

    test('connects over TLS and rejects a server certificate it cannot verify', async () => {
        await expect(
            createSyncer({ tls: { ca: tls.rootCertificates[0] } })
        ).rejects.toThrow(/tls: failed to verify certificate/);
    });

    // Needs a server certificate the client can verify: scripts/test_integration.js
    // starts MySQL with one and passes its CA in MYSQL_TLS_CA.
    (process.env.MYSQL_TLS_CA ? test : test.skip)('streams events over a verified TLS binlog connection', async () => {
        await conn.query('DROP TABLE IF EXISTS tls_tbl');
        await conn.query('CREATE TABLE tls_tbl (id INT PRIMARY KEY, note VARCHAR(50))');

        const syncer = await createSyncer({
            tableRegexes: [`${MYSQL_CONFIG.database}\\.tls_tbl$`],
            tls: { ca: fs.readFileSync(process.env.MYSQL_TLS_CA, 'utf8') },
        });
        const queue = createEventQueue(syncer);

        await conn.query('INSERT INTO tls_tbl (id, note) VALUES (1, "over-tls")');
        const ev = await queue.nextEvent();
        expect(ev.insert).toEqual({ id: 1, note: 'over-tls' });

        // The server sees the replication connection itself as encrypted.
        const [rows] = await conn.query(
            "SELECT CONNECTION_TYPE FROM performance_schema.threads WHERE PROCESSLIST_COMMAND LIKE 'Binlog Dump%'"
        );
        expect(rows.map((r) => r.CONNECTION_TYPE)).toContain('SSL/TLS');
        expect(queue.errors).toEqual([]);
    });

    test('streams INSERT, UPDATE, and DELETE events with table metadata and binlogPosition', async () => {
        await conn.query('DROP TABLE IF EXISTS crud_users');
        await conn.query(`
            CREATE TABLE crud_users (
                id INT PRIMARY KEY AUTO_INCREMENT,
                name VARCHAR(100) NOT NULL,
                email VARCHAR(100) NULL
            )
        `);

        const syncer = await createSyncer({ tableRegexes: [`${MYSQL_CONFIG.database}\\.crud_users$`] });
        const queue = createEventQueue(syncer);

        await conn.query('INSERT INTO crud_users (name, email) VALUES (?, ?)', ['Alice', 'alice@example.com']);
        const insertEvent = await queue.nextEvent();
        expect(insertEvent.table).toEqual({ schema: MYSQL_CONFIG.database, name: 'crud_users' });
        expect(insertEvent.binlogPosition.name).toBeTruthy();
        expect(typeof insertEvent.binlogPosition.position).toBe('number');
        expect(insertEvent.binlogPosition.position).toBeGreaterThan(0);
        expect(insertEvent.insert).toEqual({ id: 1, name: 'Alice', email: 'alice@example.com' });
        expect(insertEvent.update).toBeUndefined();
        expect(insertEvent.delete).toBeUndefined();

        await conn.query('UPDATE crud_users SET name = ?, email = NULL WHERE id = 1', ['Alicia']);
        const updateEvent = await queue.nextEvent();
        expect(updateEvent.table).toEqual({ schema: MYSQL_CONFIG.database, name: 'crud_users' });
        expect(updateEvent.binlogPosition.position).toBeGreaterThanOrEqual(insertEvent.binlogPosition.position);
        expect(updateEvent.update).toEqual({
            old: { id: 1, name: 'Alice', email: 'alice@example.com' },
            new: { id: 1, name: 'Alicia', email: null },
        });
        expect(updateEvent.insert).toBeUndefined();
        expect(updateEvent.delete).toBeUndefined();

        await conn.query('DELETE FROM crud_users WHERE id = 1');
        const deleteEvent = await queue.nextEvent();
        expect(deleteEvent.table).toEqual({ schema: MYSQL_CONFIG.database, name: 'crud_users' });
        expect(deleteEvent.delete).toEqual({ id: 1, name: 'Alicia', email: null });
        expect(deleteEvent.insert).toBeUndefined();
        expect(deleteEvent.update).toBeUndefined();

        expect(queue.errors).toEqual([]);
    });

    test('parses rich MySQL data types including ENUM, SET, UTF-8MB4, JSON, DECIMAL, and NULL', async () => {
        await conn.query('DROP TABLE IF EXISTS rich_types');
        await conn.query(`
            CREATE TABLE rich_types (
                id INT PRIMARY KEY AUTO_INCREMENT,
                big_num BIGINT UNSIGNED NOT NULL,
                price DECIMAL(10, 2) NOT NULL,
                ratio DOUBLE NOT NULL,
                flag TINYINT(1) NOT NULL,
                label VARCHAR(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL,
                payload JSON NULL,
                created_at DATETIME NOT NULL,
                status ENUM('pending', 'active', 'archived') NULL,
                roles SET('read', 'write', 'admin') NULL
            )
        `);

        const syncer = await createSyncer({ tableRegexes: [`${MYSQL_CONFIG.database}\\.rich_types$`] });
        const queue = createEventQueue(syncer);

        await conn.query(
            `INSERT INTO rich_types (big_num, price, ratio, flag, label, payload, created_at, status, roles)
             VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
            [9007199254740991, '123.45', 3.5, 1, 'héllo 🚀 日本語', JSON.stringify({ ok: true, n: 2 }), '2026-12-12 09:30:00', 'active', 'read,admin']
        );

        const ev1 = await queue.nextEvent();
        expect(ev1.insert.id).toBe(1);
        expect(ev1.insert.big_num).toBe(9007199254740991);
        expect(Number(ev1.insert.price)).toBeCloseTo(123.45, 2);
        expect(ev1.insert.ratio).toBeCloseTo(3.5, 5);
        expect(ev1.insert.flag).toBe(1);
        expect(ev1.insert.label).toBe('héllo 🚀 日本語');
        expect(ev1.insert.payload).toBeDefined();
        expect(String(ev1.insert.created_at)).toContain('2026-12-12');
        expect(ev1.insert.status).toBe('active');
        expect(ev1.insert.roles).toEqual(['read', 'admin']);

        // Empty SET and NULL ENUM/SET/JSON
        await conn.query(
            `INSERT INTO rich_types (big_num, price, ratio, flag, label, payload, created_at, status, roles)
             VALUES (?, ?, ?, ?, ?, NULL, ?, NULL, ?)`,
            [42, '0.00', 0, 0, 'empty-set', '2026-12-12 10:00:00', '']
        );
        const ev2 = await queue.nextEvent();
        expect(ev2.insert.payload).toBeNull();
        expect(ev2.insert.status).toBeNull();
        expect(ev2.insert.roles).toEqual([]);

        await conn.query(
            `INSERT INTO rich_types (big_num, price, ratio, flag, label, payload, created_at, status, roles)
             VALUES (?, ?, ?, ?, ?, NULL, ?, 'pending', NULL)`,
            [43, '1.50', 1.25, 1, 'null-set', '2026-12-12 10:05:00']
        );
        const ev3 = await queue.nextEvent();
        expect(ev3.insert.status).toBe('pending');
        expect(ev3.insert.roles).toBeNull();

        expect(queue.errors).toEqual([]);
    });

    test('filters tables using tableRegexes', async () => {
        await conn.query('DROP TABLE IF EXISTS filtered_in, filtered_out');
        await conn.query('CREATE TABLE filtered_in (id INT PRIMARY KEY, val VARCHAR(50))');
        await conn.query('CREATE TABLE filtered_out (id INT PRIMARY KEY, val VARCHAR(50))');

        const syncer = await createSyncer({ tableRegexes: [`${MYSQL_CONFIG.database}\\.filtered_in$`] });
        const queue = createEventQueue(syncer);

        // Write to excluded table first, then included table; first event received must be filtered_in.
        await conn.query('INSERT INTO filtered_out (id, val) VALUES (1, "should-not-appear")');
        await conn.query('INSERT INTO filtered_in (id, val) VALUES (2, "should-appear")');

        const ev = await queue.nextEvent();
        expect(ev.table.name).toBe('filtered_in');
        expect(ev.insert).toEqual({ id: 2, val: 'should-appear' });
        expect(queue.errors).toEqual([]);
    });

    test('resumes streaming missed events from a saved binlogPosition', async () => {
        await conn.query('DROP TABLE IF EXISTS resume_tbl');
        await conn.query('CREATE TABLE resume_tbl (id INT PRIMARY KEY, note VARCHAR(50))');

        const syncer1 = await createSyncer({ tableRegexes: [`${MYSQL_CONFIG.database}\\.resume_tbl$`] });
        const queue1 = createEventQueue(syncer1);

        await conn.query('INSERT INTO resume_tbl (id, note) VALUES (1, "before-disconnect")');
        const ev1 = await queue1.nextEvent();
        expect(ev1.insert).toEqual({ id: 1, note: 'before-disconnect' });

        // Capture server binlog position right after row 1 committed, then disconnect.
        let savedPos;
        try {
            const [rows] = await conn.query('SHOW BINARY LOG STATUS');
            savedPos = { name: rows[0].File, position: Number(rows[0].Position) };
        } catch {
            const [rows] = await conn.query('SHOW MASTER STATUS');
            savedPos = { name: rows[0].File, position: Number(rows[0].Position) };
        }

        await syncer1.close();

        // Perform writes while disconnected.
        await conn.query('INSERT INTO resume_tbl (id, note) VALUES (2, "while-disconnected-1")');
        await conn.query('INSERT INTO resume_tbl (id, note) VALUES (3, "while-disconnected-2")');

        // Reconnect from saved binlogPosition and verify both missed rows replay in order.
        const syncer2 = await createSyncer({
            tableRegexes: [`${MYSQL_CONFIG.database}\\.resume_tbl$`],
            binlogPosition: savedPos,
        });
        const queue2 = createEventQueue(syncer2);

        const ev2 = await queue2.nextEvent();
        const ev3 = await queue2.nextEvent();
        expect(ev2.insert).toEqual({ id: 2, note: 'while-disconnected-1' });
        expect(ev3.insert).toEqual({ id: 3, note: 'while-disconnected-2' });
        expect(queue2.errors).toEqual([]);
    });

    test('handles ALTER TABLE schema evolution and table drops', async () => {
        await conn.query('DROP TABLE IF EXISTS ddl_tbl, drop_tbl');
        await conn.query('CREATE TABLE ddl_tbl (id INT PRIMARY KEY, name VARCHAR(50))');
        await conn.query('CREATE TABLE drop_tbl (id INT PRIMARY KEY)');

        const syncer = await createSyncer({ tableRegexes: [`${MYSQL_CONFIG.database}\\.(ddl_tbl|drop_tbl)$`] });
        const queue = createEventQueue(syncer);

        await conn.query('INSERT INTO ddl_tbl (id, name) VALUES (1, "v1")');
        const ev1 = await queue.nextEvent();
        expect(ev1.insert).toEqual({ id: 1, name: 'v1' });

        await conn.query('ALTER TABLE ddl_tbl ADD COLUMN extra VARCHAR(50) NULL');
        await conn.query('INSERT INTO ddl_tbl (id, name, extra) VALUES (2, "v2", "new-col")');
        const ev2 = await queue.nextEvent();
        expect(ev2.insert).toEqual({ id: 2, name: 'v2', extra: 'new-col' });

        await conn.query('INSERT INTO drop_tbl (id) VALUES (10)');
        const dropInsert = await queue.nextEvent();
        expect(dropInsert.table.name).toBe('drop_tbl');
        await conn.query('DROP TABLE drop_tbl');

        // Stream should remain healthy after dropping another watched table.
        await conn.query('INSERT INTO ddl_tbl (id, name, extra) VALUES (3, "v3", "still-alive")');
        const ev3 = await queue.nextEvent();
        expect(ev3.insert).toEqual({ id: 3, name: 'v3', extra: 'still-alive' });
        expect(queue.errors).toEqual([]);
    });

    test('emits beforeClose before close and supports idempotent close()', async () => {
        const syncer = await createSyncer();
        const lifecycle = [];
        syncer.on('beforeClose', () => lifecycle.push('beforeClose'));
        syncer.on('close', () => lifecycle.push('close'));

        await syncer.close();
        expect(lifecycle).toEqual(['beforeClose', 'close']);

        // Calling close() a second time should resolve cleanly without re-emitting.
        await expect(syncer.close()).resolves.toBeUndefined();
        expect(lifecycle).toEqual(['beforeClose', 'close']);
    });
});
