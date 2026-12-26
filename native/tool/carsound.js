'use strict';
/**
 * carsound.js - plays a sound file through the car's own media player, so that the car switches its sound to JattTube
 * by itself, as it does for BMW's apps. Run by kk-tubed's root part (native/tubed/rootside.go) with the unit's Node 8.
 *
 * stdin, one JSON object per line:
 *   {"op":"warm"}                                      the car's player is looked up; nothing is taken from the car
 *   {"op":"take","ways":[...]}                         the car's sound is taken now, a file follows
 *   {"op":"play","n":1,"file":"...","ms":1000,"ways":["car","car2","car3"]}
 *   {"op":"pause"}                                     silent, the car's sound stays ours
 *   {"op":"release"}                                   the car's sound goes back
 * out (descriptor KK_CARSOUND_OUT, else stdout: the car's library writes there too): {"ev":"wait","n","ms"} (the car still starts), {"ev":"playing","n","way"}, {"ev":"time","n","ms"}, {"ev":"ended","n"}, {"ev":"failed","n","error"},
 *   {"ev":"volume","v","max","muted"} (the knob or the wheel's keys were used), {"ev":"volwatch"} (it starts to listen for that),
 *   {"ev":"lost","n"} (the driver chose another source), {"ev":"log","text"}
 *
 * iDrive 8: DynamicMediaPlayer over SOME/IP - audio focus, a heartbeat, a playlist of one file. Three instances of it are
 * for entertainment: the ways car, car2, car3. iDrive 7: the audio manager connects our source, MediaPlayer plays.
 */
const fs = require('fs');
const net = require('net');
const path = require('path');

const T = Object.assign({ beat: 1500, up: 5000, connect: 4000, start: 2500, settle: 150, quiet: 700, idle: 600000, volume: 3000 }, JSON.parse(process.env.KK_CARSOUND_TIMES || '{}'));
const ROOT = process.env.KK_CARSOUND_ROOT || '';
const BINDING = process.env.KK_CARSOUND_SOMEIP || '/usr/lib/someip.node';
const ID8 = ROOT + '/usr/lib/oap-mainapp21';
const DIRS = ['/usr/lib/oap-mainapp21/src-gen/someip', '/usr/lib/oap-mainapp21/src-gen', '/usr/lib/oap-mainapp/src-gen', '/usr/lib/oap-mainapp/src-gen/someip'].map((d) => ROOT + d);
const APPS = ROOT + '/var/opt/public/oap';
const INSTANCES = { car: ['DynamicMediaPlayerTempMedia', 3], car2: ['DynamicMediaPlayerMedia', 0], car3: ['DynamicMediaPlayerTempLumMedia', 4] };
const NUMBERS = [0xB8, 0xF0, 0xAF0];   // the app's part of a playlist item's id
const CLIENTS = ['kk_tube', 'JattTube'];

// started as a service of its own (rootside.go, startApart) it is a socket that both ways go through
const SOCK = process.env.KK_CARSOUND_SOCK ? net.connect(process.env.KK_CARSOUND_SOCK) : null;
const FD = Number(process.env.KK_CARSOUND_OUT) || 1;
const say = (m) => {
    const l = JSON.stringify(m) + '\n';
    if (SOCK) { SOCK.write(l); return; }
    try { fs.writeSync(FD, l); } catch (e) { if (e.code === 'EPIPE') process.exit(0); }
};
const text = (e) => { if (e && e.message) return String(e.message); try { return typeof e === 'string' ? e : JSON.stringify(e); } catch (x) { return String(e); } };
const log = (t) => say({ ev: 'log', text: String(t).slice(0, 400) });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const within = (p, ms, what) => new Promise((ok, no) => {
    const t = setTimeout(() => no(new Error(what + ': no answer')), ms);
    Promise.resolve(p).then((v) => { clearTimeout(t); ok(v); }, (e) => { clearTimeout(t); no(e instanceof Error ? e : new Error(what + ': ' + text(e))); });
});

/* ---------------- the car's services ---------------- */

/** the description of an interface: a file of the unit's app manager, else of an installed app */
function describe(re) {
    let apps = [];
    try { apps = fs.readdirSync(APPS).filter((n) => /^oap_\d+$/.test(n)).sort().map((n) => path.join(APPS, n, 'someipInterfaces')); } catch (e) { /* none */ }
    for (const d of DIRS.concat(apps)) {
        let names = [];
        try { names = fs.readdirSync(d); } catch (e) { continue; }
        for (const n of names.filter((x) => re.test(x)).sort()) {
            try { const cfg = JSON.parse(fs.readFileSync(path.join(d, n), 'utf8')); if (cfg && typeof cfg === 'object') return cfg; } catch (e) { /* the next */ }
        }
    }
    return null;
}
const instances = (cfg) => {
    const v = cfg && cfg.instances;
    if (Array.isArray(v)) return v.map((x) => String(x && typeof x === 'object' ? x.name || x.instance || x.id : x));
    return v && typeof v === 'object' ? Object.keys(v) : [];
};

// the car's library is called from a tick of its own, one call at a time, as BMW's code does: else it can hang or end us
let turn = Promise.resolve(), lib = null;
function fresh(fn) {
    const run = () => new Promise((ok, no) => setImmediate(() => { try { Promise.resolve(fn()).then(ok, no); } catch (e) { no(e); } }));
    const p = turn.then(run, run);
    turn = p.catch(() => {});
    return p;
}

class Service {
    constructor(name, cfg, inst) { this.name = name; this.cfg = cfg; this.inst = inst; this.px = null; }
    /** one proxy for as long as we run: the car does not like many */
    async open() {
        if (!this.making) {
            this.making = (async () => {
                if (!lib) { log('loading the car\'s library'); lib = require(BINDING); }
                log('asking for ' + this.inst);
                const px = await fresh(() => Promise.resolve(lib.buildProxy(this.cfg, this.inst)).then((x) => Promise.resolve(x.init()).then(() => x)));
                say({ ev: 'up' });
                setTimeout(watchVolume, T.volume);
                log(this.inst + ' is there');
                return px;
            })();
            this.making.catch(() => { this.making = null; });
        }
        this.px = await within(this.making, 8000, this.name);
    }
    async up(ms) {
        for (const end = Date.now() + ms; ;) {
            let ok = false;
            try { ok = await within(this.px.isAvailable(), 2000, this.name); } catch (e) { /* asked again */ }
            if (ok) return true;
            if (Date.now() >= end) return false;
            await sleep(150);
        }
    }
    call(m, args, ms) { return within(new Promise((r) => r(this.px.callMethod(m, args, ms || 4000))), (ms || 4000) + 1000, m); }
    async get(f) { try { return await within(new Promise((r) => r(this.px.getValue(f, 1500))), 2000, f); } catch (e) { return undefined; } }
    on(f, run) { try { this.px.subscribe({ name: f, onReceive: run }); } catch (e) { log(this.name + ' ' + f + ': ' + text(e)); } }
}

/** What a player of the car says, the same for both kinds: turned into our events for the file that plays. */
class Out {
    constructor(svc) { this.svc = svc; this.state = ''; this.el = null; this.tot = 0; this.err = ''; this.unit = 0; this.n = 0; this.ms = 0; this.live = false; }
    begin(n, ms) { this.n = n; this.ms = ms; this.state = ''; this.err = ''; this.el = null; this.first = null; this.moved = false; this.live = false; this.last = 0; }
    onState(v) {
        this.state = String(v);
        if (!this.live || this.state === 'PLAYER_STATE_PLAY') return;
        const n = this.n, still = () => this.live && this.n === n && this.state !== 'PLAYER_STATE_PLAY';
        setTimeout(async () => {                // it stopped: at the end, or somebody stopped it. Else it is asked: a state passing by is no stop
            if (!still()) return;
            if (/STOP/.test(this.state) && this.atEnd()) { this.over(); return; }
            await sleep(T.quiet);
            if (!still()) return;
            const s = await this.svc.get('playerState');
            if (!still()) return;
            if (s === 'PLAYER_STATE_PLAY') { this.state = s; return; }
            if (/STOP|PAUSE/.test(String(s === undefined ? this.state : s))) this.over();
        }, 60);
    }
    at() { return this.last ? this.last + (Date.now() - this.lastT) : 0; }
    atEnd() { return this.at() > this.ms - 4000 || (!this.last && Date.now() - this.t0 > this.ms - 4000); }
    over() {
        const end = this.atEnd();
        this.live = false;
        say(end ? { ev: 'ended', n: this.n } : { ev: 'lost', n: this.n, state: this.state });
    }
    onTime(v) {
        if (!v || typeof v.elapsed !== 'number') return;
        const now = Date.now();
        if (!this.unit && v.total > 1) {
            if (Math.abs(v.total - this.ms) < this.ms * 0.05 + 50) this.unit = 1;
            else if (Math.abs(v.total * 1000 - this.ms) < this.ms * 0.05 + 1500) this.unit = 1000;
        }
        if (this.first === null || v.elapsed < this.first.e) this.first = { e: v.elapsed, t: now };
        else if (v.elapsed > this.first.e) {
            this.moved = true;
            if (!this.unit && now - this.first.t > 1200) this.unit = (v.elapsed - this.first.e) / (now - this.first.t) > 0.05 ? 1 : 1000;
        }
        const ch = v.elapsed !== this.el;
        this.el = v.elapsed;
        if (!ch || !this.unit) return;
        this.last = v.elapsed * this.unit; this.lastT = now;
        if (this.live) say({ ev: 'time', n: this.n, ms: Math.round(this.last) });
    }
    onError(v) {
        const e = String((v && v.event) || '');
        if (!e || /^(NO_ERROR|ITEM_CHANGE_DELAYED|ITEM_BUFFER_UNDERRUN)$/.test(e)) return;
        this.err = e;
        if (this.live) { this.live = false; say({ ev: 'failed', n: this.n, error: e }); }
    }
    get playing() { return this.state === 'PLAYER_STATE_PLAY' || this.moved; }
    async wait(svc, ms) {
        for (const end = Date.now() + ms; !this.playing && !this.err && Date.now() < end;) {
            await sleep(80);
            if (!this.playing) { const s = await svc.get('playerState'); if (s === 'PLAYER_STATE_PLAY') this.state = s; }
        }
        return this.playing && !this.err;
    }
    start() { this.live = true; this.t0 = Date.now(); if (this.last) say({ ev: 'time', n: this.n, ms: Math.round(this.last) }); }
}

/** who may reach the file: every folder's mode and owner on the way to it (the car's player is another user) */
function where(file) {
    const out = [];
    for (let p = file; p !== path.dirname(p); p = path.dirname(p)) {
        try { const s = fs.statSync(p); out.unshift(path.basename(p).slice(-14) + ' ' + (s.mode & 0o777).toString(8) + '/' + s.uid); } catch (e) { out.unshift(path.basename(p) + ' ' + e.code); }
    }
    return out.join(' > ');
}

/* ---------------- iDrive 8 ---------------- */

const made = {};
class Dynamic {
    constructor(way, cfg) { this.way = way; this.type = INSTANCES[way][1]; this.s = new Service(way, cfg, INSTANCES[way][0]); this.o = new Out(this.s); this.token = null; this.count = 0; this.num = 0; }
    async open(quick) {
        await this.s.open();
        if (!this.heard) {
            // (listened to once it answers, as BMW's apps do: before, the car may drop the wish to listen)
            if (!(await this.s.up(quick ? 0 : T.up))) { if (quick) return; throw new Error('the car\'s player does not answer'); }
            this.heard = true;
            this.s.on('playerState', (v) => this.o.onState(v));
            this.s.on('currentItemTime', (v) => this.o.onTime(v));
            this.s.on('playbackErrorEvent', (v) => this.o.onError(v));
            this.s.on('connectionState', (v) => { const was = this.conn; this.conn = v; if (was === 'CS_CONNECTED' && v !== was) this.check(); });
            this.s.on('currentAudioFocus', (v) => { if (this.token && v && v.token && v.token !== this.token) this.check(); });
        }
    }
    /** is the car's sound still ours? asked a moment later: it flickers while a list is changed */
    check() {
        clearTimeout(this.checkT);
        this.checkT = setTimeout(async () => {
            const tok = this.token;
            if (!tok) return;
            const f = await this.s.get('currentAudioFocus'), c = await this.s.get('connectionState');
            if (tok !== this.token) return;
            if ((f && f.token && f.token !== tok) || (c !== undefined && c !== 'CS_CONNECTED' && this.was)) this.lost('another source plays (' + text(c) + ')');
        }, T.quiet);
    }
    lost(why) {
        log(this.way + ': ' + why);
        const live = this.o.live;
        this.o.live = false;
        this.drop();
        if (live) say({ ev: 'lost', n: this.o.n, state: 'focus' });
    }
    drop() { clearInterval(this.beat); this.beat = null; this.token = null; this.was = false; }
    async take() {
        if (this.token) return;
        await this.open();
        let said = '';
        for (const id of CLIENTS) for (const hb of [0, 10000, 5000]) {
            const r = await this.s.call('getAudioFocus', { clientId: id, clientName: 'JattTube', timeOutHeartBeatTimer: hb });
            if (r && r.dynMediaPlayerError === 'OK' && r.token) {
                const tok = this.token = r.token;
                this.beat = setInterval(() => {
                    this.s.call('heartBeat', { token: tok }, 2000).then((a) => { if (a && a.dynMediaPlayerError === 'TOKEN_NOT_VALID' && tok === this.token) this.lost('the car took its sound back'); }, () => {});
                }, T.beat);
                for (const end = Date.now() + T.connect; ;) {
                    this.conn = await this.s.get('connectionState') || this.conn;
                    if (this.conn === 'CS_CONNECTED' || Date.now() > end) break;
                    await sleep(100);
                }
                this.was = this.conn === 'CS_CONNECTED';
                log(this.way + ': the car gave its sound (' + text(this.conn) + ')');
                return;
            }
            said = text(r && r.dynMediaPlayerError);
        }
        throw new Error('the car does not give its sound (' + said + ')');
    }
    item(file, size) {
        const id = Buffer.alloc(4), num = NUMBERS[this.num];
        this.count = (this.count + 1) & 0xffff;
        id[0] = ((num >> 8) & 15) << 4 | this.type; id[1] = num & 255; id.writeUInt16BE(this.count, 2);
        return [{ id, metadata: [{ key: 'FILE_SIZE', value: { numeric: size } }, { key: 'ITEM_ID', value: { id: Buffer.from(id) } }, { key: 'FILE_NAME', value: { stringValue: file } }], pos: 1 }];
    }
    async play(n, file, ms) {
        const size = fs.statSync(file).size;
        let why = '';
        for (let k = 0, again = false; k < NUMBERS.length; k++) {
            await this.take();
            this.o.begin(n, ms);
            const r = await this.s.call('createPlaylist', { token: this.token, newPlaylist: this.item(file, size) });
            const e = String(r && r.dynMediaPlayerError);
            if (/^(TOKEN_NOT_VALID|CONNECTION_STATE_NOT_VALID)$/.test(e) && !again) { again = true; k--; this.drop(); continue; }
            if (e === 'OK') {
                // (an event of the list before may still come in: what counts is said from here on)
                this.o.begin(n, ms);
                const p = await this.s.call('setCurrentItemPositionAndTime', { token: this.token, newPosition: 1, newTimeElapsed: 0 }).catch((x) => ({ dynMediaPlayerError: text(x) }));
                if (await this.o.wait(this.s, T.start)) return;
                if (!this.o.err) { await this.button('PLAY'); if (await this.o.wait(this.s, T.start)) return; }
                why = this.o.err || 'it took the file and did not play it (' + text(p && p.dynMediaPlayerError) + ', ' + text(this.conn) + ')';
            } else why = e;
            log(this.way + ' [' + NUMBERS[this.num].toString(16) + ']: ' + why + (k ? '' : ' | ' + where(file)));
            if (this.ok) break;                 // it has played before: the file is at fault, not the way of asking
            this.num = (this.num + 1) % NUMBERS.length;
        }
        throw new Error(why);
    }
    async button(b) {
        for (const action of ['PRESS', 'RELEASE']) {
            try { await this.s.call('sendButtonEventDirect', { token: this.token, button: b, action }, 2500); } catch (e) { log(this.way + ' ' + b + ': ' + text(e)); }
            if (action === 'PRESS') await sleep(80);
        }
    }
    async pause() { this.o.live = false; if (this.token) await this.button('STOP'); }
    async release() {
        this.o.live = false;
        const token = this.token;
        this.drop();
        if (!token) return;
        try { await this.s.call('createPlaylist', { token, newPlaylist: [] }, 2000); } catch (e) { /* it goes with the focus */ }
        try { await this.s.call('releaseAudioFocus', { token }, 2500); log(this.way + ': the car has its sound back'); } catch (e) { log(this.way + ' release: ' + text(e)); }
    }
}

/* ---------------- iDrive 7 ---------------- */

const SOURCE = 1046, SINK = 1024;
class Classic {
    constructor(cc, mp) { this.way = 'car'; this.cc = new Service('CommandControl', cc, '1'); this.s = new Service('MediaPlayer', mp, 'OapGenericMedia'); this.o = new Out(this.s); this.id = null; }
    async open() {
        await this.cc.open(); await this.s.open();
        if (this.heard) return;
        this.heard = true;
        this.s.on('playerState', (v) => this.o.onState(v));
        this.s.on('currentItemTime', (v) => this.o.onTime(v));
        this.s.on('playbackErrorEvent', (v) => this.o.onError(v));
    }
    async take() {
        if (this.id !== null) return;
        await this.open();
        if (!(await this.cc.up(T.up))) throw new Error('the car\'s audio manager does not answer');
        const r = await this.cc.call('connect', { sourceID: SOURCE, sinkID: SINK });
        if (!r || !/^E_(OK|ALREADY_EXISTS)$/.test(r.amError)) throw new Error('the audio manager said ' + text(r && r.amError));
        this.id = r.mainConnectionID === undefined || r.mainConnectionID === null ? -1 : r.mainConnectionID;
        log('car: the car gave its sound');
    }
    async play(n, file, ms) {
        await this.take();
        if (!(await this.s.up(T.up))) throw new Error('the car\'s player does not answer');
        this.o.begin(n, ms);
        const r = await this.s.call('playFile', { path: file, languageCode: 7695972 });
        if (!r || r.EntError !== 'OK') throw new Error('playFile: ' + text(r && r.EntError));
        if (!(await this.o.wait(this.s, 2 * T.start))) throw new Error(this.o.err || 'it did not play the file');
    }
    async stop() { try { await this.s.call('sendButtonEvent', { button: 'STOP', action: 'PRESS' }, 2500); } catch (e) { log('STOP: ' + text(e)); } }
    async pause() { this.o.live = false; if (this.id !== null) await this.stop(); }
    async release() {
        this.o.live = false;
        const id = this.id;
        this.id = null;
        if (id === null) return;
        await this.stop();
        const ids = id !== -1 ? [id] : ((await this.cc.get('listOfMainConnections')) || []).filter((c) => c && c.sourceID === SOURCE).map((c) => c.mainConnectionID);
        for (const x of ids) { try { await this.cc.call('disconnect', { mainConnectionID: x }, 2500); } catch (e) { log('disconnect: ' + text(e)); } }
        log('car: the car has its sound back');
    }
}

/* ---------------- the volume, to show it: the car's own pop-up is behind the video ---------------- */

const CC = /commandinterface\d*_CommandControl\d*\.json$/i;
const volume = { asked: false, v: null, exact: false, max: 0, muted: false };
/**
 * The audio manager tells each change of the cabin's sink (id 1): the level people see, 0 to 100, as sound property 44 or
 * notification 91 or 1; else the raw level, whose top is not told (the highest seen). Only what the car's description
 * has is listened to.
 */
async function watchVolume() {
    if (volume.asked || process.env.KK_CARSOUND_NOVOLUME) return;
    volume.asked = true;
    try {
        const cfg = describe(CC);
        if (!cfg) { log('volume: no description of the audio manager'); return; }
        const all = JSON.stringify(cfg), told = (n) => all.indexOf('"' + n + '"') >= 0;
        const old = ways().car instanceof Classic ? ways().car.cc : null, s = old || new Service('CommandControl', cfg, '1');
        say({ ev: 'volwatch' });
        await s.open();
        if (!(await s.up(T.up))) { log('volume: the audio manager does not answer'); return; }
        const show = () => { if (volume.v !== null) say({ ev: 'volume', v: volume.v, max: volume.max, muted: volume.muted }); };
        const seen = (sink, v) => { if (sink !== 1 || typeof v !== 'number' || v < 0 || v > 100) return; volume.exact = true; volume.max = 100; volume.v = v; show(); };
        const on = {
            mainSinkSoundPropertyChanged: (m) => { if (m && m.soundProperty && m.soundProperty.type === 44) seen(m.sinkID, m.soundProperty.value); },
            sinkNotification: (m) => { if (m && m.notification && (m.notification.type === 91 || m.notification.type === 1)) seen(m.sinkID, m.notification.value); },
            volumeChanged: (m) => {
                if (!m || m.sinkID !== 1 || volume.exact || typeof m.volume !== 'number' || m.volume < 0) return;
                volume.max = Math.max(volume.max, 60, m.volume); volume.v = m.volume; show();
            },
            sinkMuteStateChanged: (m) => { if (m && m.sinkID === 1) { volume.muted = m.muteState === 'MS_MUTED' || m.muteState === 1; if (volume.v === null) { volume.v = 0; volume.max = 100; } show(); } },
        };
        const got = Object.keys(on).filter(told);
        got.forEach((n) => s.on(n, on[n]));
        log('volume: listens to ' + (got.join(', ') || 'nothing: the car describes no event for it'));
    } catch (e) { log('volume: ' + text(e)); }
}

/* ---------------- what kk-tubed asks ---------------- */

/** the ways this car has, by name; {} when it has none */
function ways() {
    if (made.all) return made.all;
    const all = {};
    if (fs.existsSync(ID8)) {
        const cfg = describe(/dynamicmediaplayer\w*\.json$/i);
        const has = instances(cfg);
        if (cfg) Object.keys(INSTANCES).forEach((w) => { if (!has.length || has.indexOf(INSTANCES[w][0]) >= 0) all[w] = new Dynamic(w, cfg); });
        log(cfg ? 'iDrive 8, the car\'s player has: ' + (has.join(', ') || 'no list') : 'iDrive 8 without a description of its player');
    } else {
        const cc = describe(CC), mp = describe(/(^|_)mediaplayer\d*_MediaPlayer\d*\.json$/i);
        if (cc && mp) all.car = new Classic(cc, mp);
        log('iDrive 7' + (cc && mp ? '' : ' without a description of its player'));
    }
    if (Object.keys(all).length) made.all = all;
    return all;
}
/** a head unit that has just started is left alone: its own apps look for their services then */
async function settled(n, stale) {
    if (!fs.existsSync(ID8)) return;
    for (let first = true; ; first = false) {
        let up = Infinity;
        try { up = parseFloat(fs.readFileSync(process.env.KK_CARSOUND_UPTIME || '/proc/uptime', 'utf8')); } catch (e) { /* no matter */ }
        if (!(up < T.settle) || (stale && stale())) return;      // (a video asked for meanwhile says itself how long it waits)
        if (first) log('the car is still starting: its sound comes in ' + Math.ceil(T.settle - up) + ' s');
        if (n) say({ ev: 'wait', n, ms: Math.round((T.settle - up) * 1000) });
        await sleep(Math.min(1000, (T.settle - up) * 1000));
    }
}

let cur = null, idle = null;
const failed = {};
const order = (want) => (want && want.length ? want : Object.keys(INSTANCES)).filter((w) => ways()[w]);
async function swap(to) { if (cur && cur !== to) { const c = cur; cur = null; await c.release(); } cur = to; }

const ops = {
    async warm() { await settled(); const w = order()[0]; if (w) await ways()[w].open(true); },
    async take(m, stale) {
        await settled(0, stale);
        const w = order(m.ways).filter((x, i) => !failed[x] || (m.pick && !i))[0];
        if (!w || stale()) return;
        await swap(ways()[w]);
        await cur.take();
    },
    async play(m, stale) {
        await settled(m.n);
        const list = order(m.ways);
        if (!list.length) throw new Error(fs.existsSync(ID8) || fs.existsSync(ROOT + '/usr/lib/oap-mainapp') ? 'the description of the car\'s player was not found' : 'this is no car: it shows no player to apps');
        let why = '';
        if (m.pick) failed[list[0]] = false;          // chosen in the app: this one first, whatever it did before
        for (const w of list.filter((x) => !failed[x]).concat(list.filter((x) => failed[x]))) {
            if (stale()) return;
            const x = ways()[w];
            try {
                await swap(x);
                await x.play(m.n, m.file, m.ms);
                x.ok = true; failed[w] = false;
                if (stale()) return;
                say({ ev: 'playing', n: m.n, way: w });
                x.o.start();
                return;
            } catch (e) {
                why += (why ? '; ' : '') + w + ': ' + text(e);
                log('not through ' + w + ': ' + text(e));
                failed[w] = true;
                if (cur === x) cur = null;
                await x.release();
            }
        }
        throw new Error(why);
    },
    async pause() { if (cur) await cur.pause(); },
    async release() { await swap(null); },
};

// one thing at a time, in order; what a newer request makes pointless ends early
let chain = Promise.resolve(), newest = 0;
function run(m) {
    if (!Object.prototype.hasOwnProperty.call(ops, m.op)) return chain;
    const my = m.op === 'warm' ? newest : ++newest;
    if (cur && m.op !== 'warm' && m.op !== 'take') cur.o.live = false;   // nothing more about the file before
    clearTimeout(idle);
    if (m.op === 'pause') idle = setTimeout(() => run({ op: 'release' }), T.idle);
    chain = chain.then(() => {
        if (my !== newest && (m.op === 'play' || m.op === 'take')) return undefined;
        return ops[m.op](m, () => my !== newest);
    }).catch((e) => { if (m.op === 'play') { if (my === newest) say({ ev: 'failed', n: m.n, error: text(e) }); } else log(m.op + ': ' + text(e)); });
    return chain;
}

let buf = '';
const IN = SOCK || process.stdin;
IN.setEncoding('utf8');
IN.on('data', (d) => {
    buf += d;
    for (let i = buf.indexOf('\n'); i >= 0; i = buf.indexOf('\n')) {
        const l = buf.slice(0, i);
        buf = buf.slice(i + 1);
        let m = null;
        try { m = JSON.parse(l); } catch (e) { continue; }
        if (m && typeof m === 'object') run(m);
    }
});
// kk-tubed went away: the car gets its sound back
let going = false;
const bye = () => {
    if (going) return;
    going = true;
    setTimeout(() => process.exit(0), 4000);
    run({ op: 'release' }).then(() => process.exit(0));
};
IN.on('end', bye);
if (SOCK) SOCK.on('error', bye);
process.on('uncaughtException', (e) => log('fault: ' + (e && e.stack || e)));
process.on('SIGTERM', bye);
process.stdout.on('error', bye);
process.on('unhandledRejection', (e) => log('unhandled: ' + text(e)));
