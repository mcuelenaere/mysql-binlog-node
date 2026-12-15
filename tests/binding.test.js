const { default: MysqlBinlog, ErrorWithBinLogPosition } = require('../dist/binding.js');

describe('MysqlBinlog (unit)', () => {
    test('should export MysqlBinlog and ErrorWithBinLogPosition', () => {
        expect(MysqlBinlog).toBeDefined();
        expect(typeof MysqlBinlog.create).toBe('function');
        expect(ErrorWithBinLogPosition).toBeDefined();
    });

    test('ErrorWithBinLogPosition should preserve message, name, and binlogPosition', () => {
        const position = { name: 'mysql-bin.000004', position: 9876 };
        const err = new ErrorWithBinLogPosition('failed to parse row', position);

        expect(err).toBeInstanceOf(Error);
        expect(err).toBeInstanceOf(ErrorWithBinLogPosition);
        expect(err.name).toBe('ErrorWithBinLogPosition');
        expect(err.message).toBe('failed to parse row');
        expect(err.binlogPosition).toEqual(position);
    });

    test('should throw error when creating instance with invalid parameters', async () => {
        await expect(MysqlBinlog.create()).rejects.toThrow();
    });

    test('should throw connection error when connecting to invalid host', async () => {
        await expect(MysqlBinlog.create({
            hostname: '127.0.0.1',
            port: 1,
            username: 'root',
            password: 'password',
            tableRegexes: ['Users'],
        })).rejects.toThrow(/dial tcp 127\.0\.0\.1:1: (connect|connectex).*refused/i);
    });

    test('should reject a tls.ca without PEM certificates', async () => {
        await expect(MysqlBinlog.create({
            hostname: '127.0.0.1',
            port: 1,
            username: 'root',
            password: 'password',
            tableRegexes: ['Users'],
            tls: { ca: 'not a pem' },
        })).rejects.toThrow('tls.ca contains no valid PEM certificate');
    });
});
