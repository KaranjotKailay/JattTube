'use strict';
/**
 * client.js - the connection to kk-tubed (native/tubed/server.go): one JSON object per line, both ways.
 * Holds the newest state; connects again by itself.
 */
const net = require('net');
const EventEmitter = require('events');

const SOCKET = process.env.KK_TUBED_SOCKET || '/dev/shm/kk-tubed/tubed.sock';

class Client extends EventEmitter {
    constructor(log) {
        super();
        this.log = log; this.up = false; this.p = null; this.queue = []; this.info = {}; this.at = 0;
        this.engine = ''; this.version = ''; this.downT = Date.now();
        this._connect();
    }
    _connect() {
        const s = this.sock = net.createConnection(SOCKET);
        let buf = '';
        s.setEncoding('utf8');
        s.on('connect', () => { this.up = true; this.said = false; this.log.info('kk-tubed: connected'); this.emit('up'); });
        s.on('data', (d) => {
            buf += d;
            for (let i = buf.indexOf('\n'); i >= 0; i = buf.indexOf('\n')) {
                const line = buf.slice(0, i);
                buf = buf.slice(i + 1);
                let m = null;
                try { m = JSON.parse(line); } catch (e) { continue; }
                try { this._got(m); } catch (e) { this.log.error('kk-tubed', e); }
            }
        });
        s.on('error', (e) => { if (!this.said) { this.said = true; this.log.warn('kk-tubed: ' + e.message); } });
        s.on('close', () => {
            if (this.up) { this.downT = Date.now(); this.log.warn('kk-tubed: connection closed'); }
            this.up = false; this.p = null; this.queue = [];
            this.emit('change');
            setTimeout(() => this._connect(), 2000);
        });
    }
    _got(m) {
        if (m.ev === 'state') { this.p = m.p; this.info = m; this.at = Date.now(); } else if (m.ev === 'queue') this.queue = m.items || [];
        else if (m.ev === 'hello') { this.engine = m.engine; this.version = m.version; }
        this.emit(m.ev, m);
        this.emit('change');
    }
    send(op, more) { if (this.up) this.sock.write(JSON.stringify(Object.assign({ op }, more)) + '\n'); }
    /** the position now: the last one told, moved on while playing */
    pos() {
        const p = this.p;
        if (!p || !p.item) return 0;
        const x = p.pos + (p.state === 'playing' ? (Date.now() - this.at) / 1000 : 0);
        return p.duration > 0 ? Math.min(x, p.duration) : x;
    }
}

module.exports = { Client };
