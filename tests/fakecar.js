'use strict';
/**
 * fakecar.js - stands in for the unit's someip.node in the tests: a DynamicMediaPlayer (iDrive 8) or a MediaPlayer with
 * its audio manager (iDrive 7) that "plays" m4a files by their own length. FAKECAR (a JSON file, read at each call)
 * says how it behaves; what it was asked goes to <file>.log, one JSON per line.
 */
const fs = require('fs');
const F = process.env.KK_CARSOUND_FAKE;
const how = () => { try { return JSON.parse(fs.readFileSync(F, 'utf8')) || {}; } catch (e) { return {}; } };
const note = (o) => fs.appendFileSync(F + '.log', JSON.stringify(Object.assign({ t: Date.now() }, o)) + '\n');
/** milliseconds of a plain m4a, 0 when it is none (moov before mdat, no fragments) */
function length(file) {
    const b = fs.readFileSync(file);
    let ms = 0;
    for (let p = 0; p + 8 <= b.length;) {
        const n = b.readUInt32BE(p), k = b.toString('latin1', p + 4, p + 8);
        if (k === 'moof' || (k === 'mdat' && !ms) || n < 8 || p + n > b.length) return 0;
        if (k === 'moov') { const m = b.indexOf('mvhd', p); ms = b.readUInt32BE(m + 20) * 1000 / b.readUInt32BE(m + 16); }
        p += n;
    }
    return ms;
}
const players = {};
let focus = null, serial = 0;       // one source plays in a car
class Player {
    constructor(inst) { this.inst = inst; this.subs = {}; this.state = 'PLAYER_STATE_STOP'; this.token = ''; this.conn = 'CS_DISCONNECTED'; this.list = null; }
    emit(n, v) { (this.subs[n] || []).forEach((f) => setImmediate(() => f(v))); }
    set(s) { if (s !== this.state) { this.state = s; if (!how().mute) this.emit('playerState', s); } }
    pos() { return this.state === 'PLAYER_STATE_PLAY' ? Date.now() - this.t0 : 0; }
    time() { const k = how().seconds ? 1000 : 1; return { elapsed: Math.floor(this.pos() / k), total: Math.round(this.ms / k) }; }
    run(file) {
        this.stop();
        this.ms = length(file); this.file = file;
        const h = how();
        if (!this.ms) { this.emit('playbackErrorEvent', { event: 'ITEM_UNPLAYABLE' }); return; }
        if (h.deaf && h.deaf.indexOf(this.inst) >= 0) return;
        setTimeout(() => {
            if (this.file !== file) return;
            this.t0 = Date.now();
            this.set('PLAYER_STATE_PLAY');
            note({ inst: this.inst, plays: file, ms: this.ms });
            this.tick = setInterval(() => {
                if (this.pos() >= this.ms) { const f = this.file; this.stop(); note({ inst: this.inst, end: f }); return; }
                this.emit('currentItemTime', this.time());
            }, 250);
        }, h.slow || 120);
    }
    stop() { clearInterval(this.tick); this.file = null; this.set('PLAYER_STATE_STOP'); }
    lose() { this.token = ''; this.conn = 'CS_DISCONNECTED'; this.stop(); this.emit('connectionState', this.conn); this.emit('currentAudioFocus', { token: 'radio', status: 'HAS_FOCUS' }); note({ inst: this.inst, lost: true }); }
}
class Proxy {
    constructor(p) { this.p = p; this.h = p.inst; }
    init() { return Promise.resolve(); }
    isAvailable() { return Promise.resolve(true); }
    subscribe(o) { (this.p.subs[o.name] = this.p.subs[o.name] || []).push(o.onReceive); }
    getValue(n) {
        const p = this.p;
        return Promise.resolve({ playerState: p.state, connectionState: p.conn, currentAudioFocus: { token: focus === p ? p.token : focus ? 'x' : '', status: 'HAS_FOCUS' }, currentItemTime: p.time(), listOfMainConnections: [] }[n]);
    }
    callMethod(m, a) {
        const p = this.p, h = how(), ok = { dynMediaPlayerError: 'OK' }, bad = { dynMediaPlayerError: 'TOKEN_NOT_VALID' };
        if (h.die && m === 'createPlaylist') { note({ died: true }); process.exit(3); }
        if (m !== 'heartBeat') note({ inst: p.inst, m, a: m === 'createPlaylist' ? { file: a.newPlaylist.length ? a.newPlaylist[0].metadata[2].value.stringValue : '', id: a.newPlaylist.length ? a.newPlaylist[0].id.toString('hex') : '' } : a });
        switch (m) {
        case 'getAudioFocus':
            if ((h.nofocus || []).indexOf(p.inst) >= 0) return Promise.resolve({ dynMediaPlayerError: 'NOT_ALLOWED' });
            if (a.timeOutHeartBeatTimer !== 0) return Promise.resolve({ dynMediaPlayerError: 'BAD_ARGUMENT' });
            if (focus && focus !== p) focus.lose();
            focus = p; p.token = 'tok' + (++serial);
            setTimeout(() => { p.conn = 'CS_CONNECTED'; p.emit('connectionState', p.conn); }, 100);
            return Promise.resolve({ dynMediaPlayerError: 'OK', token: p.token });
        case 'heartBeat': return Promise.resolve(a.token === p.token ? ok : bad);
        case 'createPlaylist':
            if (a.token !== p.token) return Promise.resolve(bad);
            p.stop(); p.list = null;
            if (a.newPlaylist.length) {
                const i = a.newPlaylist[0], want = h.id === undefined ? 0xB8 : h.id;
                if (i.id[1] !== want) return Promise.resolve(ok);          // taken, and never played
                p.list = i.metadata.filter((x) => x.key === 'FILE_NAME')[0].value.stringValue;
            }
            return Promise.resolve(ok);
        case 'setCurrentItemPositionAndTime':
            if (a.token !== p.token) return Promise.resolve(bad);
            if (p.list) p.run(p.list);
            return Promise.resolve(ok);
        case 'sendButtonEventDirect': if (a.action === 'PRESS' && a.button === 'STOP') p.stop(); return Promise.resolve(a.token === p.token ? ok : bad);
        case 'releaseAudioFocus': if (focus === p) focus = null; p.token = ''; p.conn = 'CS_DISCONNECTED'; p.stop(); return Promise.resolve(ok);
        case 'connect': focus = players.OapGenericMedia; return Promise.resolve({ amError: 'E_OK', mainConnectionID: 7 });
        case 'disconnect': focus = null; return Promise.resolve({ amError: 'E_OK' });
        case 'playFile': if (!focus) return Promise.resolve({ EntError: 'NOT_CONNECTED' }); p.run(a.path); return Promise.resolve({ EntError: 'OK' });
        case 'sendButtonEvent': if (a.button === 'STOP') p.stop(); return Promise.resolve({ EntError: 'OK' });
        default: return Promise.reject(new Error('no method ' + m));
        }
    }
}
// the driver turns to the radio: a file "<F>.radio" appears
setInterval(() => { if (focus && fs.existsSync(F + '.radio')) { fs.unlinkSync(F + '.radio'); const p = focus; focus = null; p.lose(); } }, 50);
// the volume knob: a file "<F>.volume" appears with { event, body }
setInterval(() => { const p = players['1']; if (p && Object.keys(p.subs).length && fs.existsSync(F + '.volume')) { const m = JSON.parse(fs.readFileSync(F + '.volume', 'utf8')); fs.unlinkSync(F + '.volume'); p.emit(m.event, m.body); } }, 30);
module.exports = { buildProxy: (cfg, inst) => Promise.resolve(new Proxy(players[inst] = players[inst] || new Player(inst))) };
