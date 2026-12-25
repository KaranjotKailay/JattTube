'use strict';
/**
 * app_test.js - the built app on a stubbed head unit with a stand-in kk-tubed: what it asks the player for, and that
 * no picture is ever drawn unless the car is parked.  node tests/app_test.js (after kit/tools/build.py kk_tube)
 */
const assert = require('assert'), net = require('net'), fs = require('fs'), os = require('os'), path = require('path');
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'kkapp-'));
process.env.MGU_RENDERD_FILE = path.join(tmp, 'stream');
process.env.MGU_RENDERD_SCREEN = process.env.MGU_RENDERD_SCREEN || '2880x960';
process.env.KK_TUBED_SOCKET = path.join(tmp, 's.sock');
const got = []; let sock = null;
const say = (m) => sock.write(JSON.stringify(m) + '\n');
const last = (op) => got.filter((m) => m.op === op).pop();
net.createServer((s) => { sock = s; s.setEncoding('utf8'); let b = ''; s.on('data', (d) => { b += d; const l = b.split('\n'); b = l.pop(); l.forEach((x) => got.push(JSON.parse(x))); }); }).listen(process.env.KK_TUBED_SOCKET);
const { headUnit } = require('../kit/tools/hu-stub');
const errors = [];
const hu = headUnit(path.join(__dirname, '..', 'dist', 'kk_tube'), { dataDir: tmp, fresh: true, image: () => Promise.resolve(),
    log: { info() {}, debug() {}, warn() {}, error(...a) { errors.push(a); } } });
const subs = {}; hu.ctx.signals.watch = async (iface, n, h) => { subs[iface] = h; return {}; };
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const speed = (v) => subs['de.bmw.infotainment.vehicle.Vehicle2'].statusCarSpeed2({ speedVehicleCentreOfGravity: v * 64 });
const stage = (s) => subs['de.bmw.infrastructure.VehicleInformation'].statusGearboxDrive({ statusActualStageDrive: s });
/** the ops of the newest frame: [op, args...] of the videos and the texts */
const draw = async () => {
    const cvs = []; const image = hu.ctx.ui.image;
    hu.ctx.ui.image = (id, cv) => { cvs.push(cv); return image.call(hu.ctx.ui, id, cv); };
    await hu.loopFn(); hu.ctx.ui.image = image;
    const cv = cvs.pop(), v = []; const orig = cv.n;
    for (let i = 0; i < orig; i++) if (cv.u[i] === 19 && (cv.u[i + 6] === 1 || cv.u[i + 6] === 2) && cv.f[i + 3] > 100) v.push({ id: cv.u[i + 6], x: cv.f[i + 1], y: cv.f[i + 2], w: cv.f[i + 3], h: cv.f[i + 4] });
    return v;
};
const keys = () => (hu.display.pageTargets || []).map((t) => t.key);
const tap = async (key) => { const t = hu.display.pageTargets.find((q) => q.key === key); assert(t, 'no target ' + key + ' in ' + keys()); hu.display._touch(1, t.x + t.w / 2, t.y + t.h * 0.8); hu.display._touch(3, t.x + t.w / 2, t.y + t.h * 0.8); await wait(20); await draw(); };
const item = { id: 'abcdefghijk', title: 'Caf\u00e9 \ud83d\ude00 \u201cone\u201d', channel: 'C', duration: 300 };
const state = (more) => say({ ev: 'state', p: Object.assign({ state: 'playing', item, index: 0, count: 2, pos: 10, duration: 300, volume: 80, picture: true, parked: true, w: 1280, h: 720 }, more), link: 'up', phones: [], online: true, sound: 'x' });
let n = 0; const ok = (c, m) => { n++; assert(c, m); };
hu.start();
(async () => {
    await wait(300);
    const hb = () => last('hb');
    ok((await draw()).length === 0, 'no picture before anything is known');
    state(); await wait(30);
    ok((await draw()).length === 0, 'playing, car silent: no picture'); await wait(1100); ok(hb().parked === false, 'silent car: told not parked');
    speed(0); stage('P'); await wait(30);
    ok(hb().parked === true && hb().view === true, 'told parked at once');
    let v = await draw(); ok(v.length === 1 && v[0].id === 1, 'P: the picture');
    ok(Math.abs(v[0].w / v[0].h - 16 / 9) < 0.01, 'its own shape'); const fit = v[0].w;
    const sz = hu.ctx.settings;
    sz.set('size', 'fill'); v = await draw(); ok(v[0].w > fit * 2 && Math.abs(v[0].w / v[0].h - 16 / 9) < 0.01, 'fill: wider, not stretched');
    sz.set('size', 'zoom'); v = await draw(); ok(Math.abs(v[0].w / fit - 4 / 3) < 0.01, 'zoom: a third larger'); sz.set('size', 'fit');
    speed(20); await wait(30);
    ok(hb().parked === false, 'moving: told at once'); ok((await draw()).length === 0, 'moving: no picture');
    speed(0); await wait(30); ok((await draw()).length === 0, 'stopped at a light: no picture');
    stage('D'); ok((await draw()).length === 0, 'D: no picture');
    stage('P'); ok((await draw()).length === 1, 'P again: the picture');
    // the controls
    state({ state: 'paused' }); await wait(20); await draw(); await tap('play'); ok(last('play'), 'play');
    state(); await wait(20); hu.display._touch(1, 700, -30); hu.display._touch(3, 700, -30); await draw(); ok(keys().indexOf('pause') >= 0, 'controls are up');
    await tap('pause'); ok(last('pause'), 'pause');
    // the seek bar: dragged to its right end
    state({ state: 'paused' }); await wait(20); await draw(); { const b = hu.display.pageTargets.find((t) => t.key === 'vol+'), y = b.y - 46, x = b.x + 40;
        hu.display._touch(1, x - 300, y); hu.display._touch(2, x - 100, y); hu.display._touch(3, x - 100, y); await wait(20);
        ok(last('seek') && last('seek').t > 200 && last('seek').t < 300, 'seek ' + JSON.stringify(last('seek'))); state(); await wait(20); await draw(); }
    // search: typed, sent, previews only in Park
    hu.display.onTab(1); await draw(); for (const k of ['key c', 'key a', 'key r', 'key Search']) await tap(k);
    ok(last('search').q === 'car', 'search'); say({ ev: 'results', n: last('search').n, q: 'car', items: Array.from({ length: 28 }, (_, i) => Object.assign({}, item, { id: 'vid' + (10000000 + i) })) });
    await wait(30); v = await draw(); await wait(20); ok(v.length === 1 && v[0].id === 2, 'previews'); ok(last('thumbs').ids.length === last('thumbs').cols * 2, 'one page of previews');
    await tap('pagedown'); await wait(20); ok(last('thumbs').ids[0] === 'vid' + (10000000 + last('thumbs').cols * 2), 'the next page');
    stage('D'); ok((await draw()).length === 0 && !keys().some((k) => /^(key|res)/.test(k)), 'driving: no search, no previews');
    stage('P'); await draw(); await tap('res0'); ok(last('open').item.id === last('thumbs').ids[0], 'a result opens');
    // every page draws, parked and driving, connected or not
    say({ ev: 'queue', items: Array.from({ length: 30 }, () => item) }); state(); await wait(20);
    for (const s of ['P', 'D']) for (const i of [0, 1, 2, 3]) { stage(s); hu.display.onTab(i); await draw(); n++; }
    say({ ev: 'code', code: '123456789012' }); hu.display.onTab(3); await wait(20); await draw();
    state({ item: null, state: 'idle' }); await wait(20); hu.display.onTab(0); await draw();
    sock.destroy(); await wait(50); for (const i of [0, 1, 2, 3]) { hu.display.onTab(i); await draw(); }
    ok(errors.length === 0, 'errors: ' + errors.join());
    console.log('app: ' + n + ' checks passed'); process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
