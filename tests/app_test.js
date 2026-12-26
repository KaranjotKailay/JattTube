'use strict';
/**
 * app_test.js - the built app on a stubbed head unit with a stand-in kk-tubed: verifies controls, search, queue,
 * and that video playback and search continue working both parked and in motion.
 *   node tests/app_test.js (after kit/tools/build.py kk_tube)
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
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
/** the ops of the newest frame: [op, args...] of the videos */
const draw = async () => {
    const cvs = []; const image = hu.ctx.ui.image;
    hu.ctx.ui.image = (id, cv) => { cvs.push(cv); return image.call(hu.ctx.ui, id, cv); };
    // (a video with nothing over it is not drawn again every time)
    for (let i = 0; i < 12 && !cvs.length; i++) { await hu.loopFn(); if (!cvs.length) await wait(45); }
    hu.ctx.ui.image = image;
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
    state(); for (let i = 0; i < 30 && !(hb() && hb().view); i++) await wait(50); // told once a second, the first perhaps before the page is up
    await wait(100); // the state, on its way
    ok(last('set') && last('set').auto === 'on', 'autoplay is on from the start');
    ok(hb() && hb().parked === true && hb().view === true, 'heartbeat immediately reports active video in motion');
    let v = await draw(); ok(v.length === 1 && v[0].id === 1, 'video shown without needing Park signal');
    ok(hu.ctx.settings.get('hidebars') === true && hu.ctx.settings.get('size') === 'fill', 'both on from the start'); hu.ctx.settings.set('hidebars', false); hu.ctx.settings.set('size', 'fit'); v = await draw();
    ok(Math.abs(v[0].w / v[0].h - 16 / 9) < 0.01, 'its own shape'); const fit = v[0].w;
    const sz = hu.ctx.settings;
    sz.set('size', 'fill'); v = await draw(); ok(v[0].w > fit * 2 && Math.abs(v[0].w / v[0].h - 16 / 9) < 0.01, 'fill: wider, not stretched');
    sz.set('size', 'zoom'); v = await draw(); ok(Math.abs(v[0].w / fit - 4 / 3) < 0.01, 'zoom: a third larger'); sz.set('size', 'fit');
    // the controls
    state({ state: 'paused' }); await wait(20); await draw(); await tap('play'); ok(last('play'), 'play');
    state(); await wait(20); hu.display._touch(1, 700, -30); hu.display._touch(3, 700, -30); await draw(); ok(keys().indexOf('pause') >= 0, 'controls are up');
    await tap('pause'); ok(last('pause'), 'pause');
    // the last in the queue: next works when autoplay has one
    state({ state: 'paused', index: 1, more: false }); await wait(20); await draw(); ok(keys().indexOf('next') < 0, 'nothing after the last');
    state({ state: 'paused', index: 1, more: true }); await wait(20); await draw(); await tap('next'); ok(last('next'), 'next: autoplay');
    hu.ctx.settings.set('autoplay', 'off'); await wait(20); ok(last('set').auto === 'off', 'autoplay off'); hu.ctx.settings.set('autoplay', 'on');
    // the seek bar: dragged to its right end
    state({ state: 'paused' }); await wait(20); await draw(); { const b = hu.display.pageTargets.find((t) => t.key === 'vol+'), y = b.y - 46, x = b.x + 40;
        hu.display._touch(1, x - 300, y); hu.display._touch(2, x - 100, y); hu.display._touch(3, x - 100, y); await wait(20);
        ok(last('seek') && last('seek').t > 200 && last('seek').t < 300, 'seek ' + JSON.stringify(last('seek'))); state(); await wait(20); await draw(); }
    // search: typed, sent, previews available in motion too
    hu.display.onTab(1); await draw(); for (const k of ['key c', 'key a', 'key r', 'key Search']) await tap(k);
    ok(last('search').q === 'car', 'search'); say({ ev: 'results', n: last('search').n, q: 'car', items: Array.from({ length: 28 }, (_, i) => Object.assign({}, item, { id: 'vid' + (10000000 + i) })) });
    await wait(30); v = await draw(); await wait(20); ok(v.length === 1 && v[0].id === 2, 'previews'); ok(last('thumbs').ids.length === last('thumbs').cols * 2, 'one page of previews');
    await tap('pagedown'); await wait(20); ok(last('thumbs').ids[0] === 'vid' + (10000000 + last('thumbs').cols * 2), 'the next page'); ok(Array.isArray(last('thumbs').next), 'and the one after it');
    await tap('res0'); ok(last('open').item.id === last('thumbs').ids[0], 'a result opens');
    // the player goes away during a search: asked again by itself once it is back
    hu.display.onTab(1); await draw(); await tap('new'); for (const k of ['key d', 'key Search']) await tap(k);
    { const n1 = last('search').n; got.length = 0; sock.destroy(); for (let i = 0; i < 60 && !last('search'); i++) await wait(100);
        ok(last('search') && last('search').q === 'd' && last('search').n > n1, 'the search is asked again'); }
    say({ ev: 'results', n: last('search').n, q: 'd', items: [], error: 'YouTube cannot be reached' }); state(); await wait(20); await draw();
    await tap('new'); ok(keys().indexOf('key q') >= 0, 'and typing works on');
    // more results after the first ones; an old answer changes nothing
    { const s = async () => { hu.display.onTab(1); await draw(); if (keys().indexOf('new') >= 0) await tap('new'); for (const k of ['key e', 'key Search']) await tap(k); return last('search').n; };
        const n1 = await s(), l = (k) => Array.from({ length: k }, (_, i) => Object.assign({}, item, { id: 'mor' + (10000000 + i) }));
        say({ ev: 'results', n: n1, q: 'e', items: l(12), more: true }); await wait(20); await draw(); ok(keys().indexOf('res0') >= 0, 'the first results are there at once');
        say({ ev: 'results', n: n1, q: 'e', items: l(28) }); await wait(20); await draw(); await tap('pagedown'); await wait(20); ok(last('thumbs').ids[0] === 'mor' + (10000000 + last('thumbs').cols * 2), 'and the rest after'); }
    // sound: a tap in the player, at once, no way through the car's settings
    state(); hu.display.onTab(0); await wait(20); await draw(); if (keys().indexOf('sound') < 0) { hu.display._touch(1, 700, -30); hu.display._touch(3, 700, -30); await draw(); }
    await tap('sound'); await wait(20); ok(last('set').sound === 'off', 'off'); await tap('sound'); await wait(20); ok(last('set').sound === 'auto', 'and on'); ok(keys().indexOf('vol+') >= 0, 'the volume without the car');
    state({ car: true, state: 'paused' }); await wait(20); await draw(); ok(keys().indexOf('sound') >= 0 && keys().indexOf('vol+') < 0, "the car's knob is the volume");
    // Hide car bars: off by default; on: the whole screen while a video runs, back on a tap, a pause, a touch on the car's own strips
    { const box = () => { const p = hu.display.place; return [p.x, p.y, p.w, p.h].join(); }, BARS = '0,76,2880,764', ALL = '0,0,2880,960', real = Date.now; let skip = 0;
        const later = async (ms) => { skip += ms; Date.now = () => real() + skip; state(); await wait(20); await draw(); return draw(); }; // the controls go after 5 s
        sz.set('hidebars', false); sz.set('size', 'fit');
        state(); await wait(20); await draw(); await later(6000); ok(box() === BARS, 'off ' + box());
        sz.set('hidebars', true); let w = await later(6000); ok(box() === ALL && w.length === 1, 'on: all of the screen ' + box());
        ok(Math.abs(w[0].h * hu.display.place.scale - 960) < 2, 'the video from top to bottom'); ok(keys().length === 0, 'nothing else on it');
        state({ state: 'loading' }); await wait(20); await draw(); await draw(); ok(box() === ALL, 'and between two videos');
        hu.display._touch(1, 700, 200); hu.display._touch(3, 700, 200); await wait(20); await draw(); await draw(); ok(box() === BARS && keys().indexOf('sound') >= 0, 'a tap: the bars and the controls are back');
        await later(6000); ok(box() === ALL, 'and go again'); state({ state: 'paused' }); await wait(20); await draw(); await draw(); ok(box() === BARS, 'paused: back');
        await later(6000); ok(box() === ALL, 'playing on'); hu.display.gpu.emit('closed'); await draw(); await draw(); ok(box() === BARS, "the car's own strip touched: back");
        await later(6000); hu.display.onTab(1); await draw(); await draw(); ok(box() === BARS, 'other pages keep the bars'); hu.display.onTab(0); await later(6000);
        // the question mark in Settings
        hu.display.openSheet(hu.settingsSheet ? hu.settingsSheet() : require('../kit/runtime/sheet').listSheet(sz, 'Settings')); await wait(20); await draw(); ok(box() === BARS, 'Settings keep the bars');
        const q = hu.display.sheetTargets.filter((x) => x.help); ok(q.length === 4, 'question marks'); hu.display._touch(1, q[2].x + 32, q[2].y + 20); hu.display._touch(3, q[2].x + 32, q[2].y + 20); await wait(40);
        ok(sz.get('hidebars') === true && hu.display.sheet.child && hu.display.sheet.child.title === 'Hide car bars (iDrive 8 only)', 'it explains and changes nothing'); hu.display._touch(1, 1480, 76); hu.display._touch(3, 1480, 76); await wait(40); ok(hu.display.sheet && !hu.display.sheet.child, 'Back closes it');
        say({ ev: 'knob', v: 42, muted: false }); await wait(20); await draw(); say({ ev: 'knob', v: 42, muted: true }); await wait(20); await draw();
        const row = hu.display.sheetTargets.filter((x) => !x.help && x.i === q[2].i)[0]; hu.display._touch(1, 1000, row.y + 20); hu.display._touch(3, 1000, row.y + 20); await wait(40); ok(sz.get('hidebars') === false, 'the row switches it');
        // every page a row opens goes back with a tap on Back, top right
        hu.display.openSheet(require('../kit/runtime/sheet').listSheet(sz, 'Settings', { extra: () => hu.settingsRows.concat([{ label: 'Settings history', open: () => require('../kit/runtime/kitpages').historySheet(sz) }]) })); await wait(20);
        { const sh = hu.display.sheet, n = sh.rows().length; let pages = 0;
            for (let i = 0; i < n; i++) { sh.focus = i; const before = JSON.stringify(sz.values); await sh.choose(); await wait(40); if (!sh.child && !sh.open) { sz.values = JSON.parse(before); continue; } pages++;
                hu.display._touch(1, 1480, 76); hu.display._touch(3, 1480, 76); await wait(40); ok(hu.display.sheet === sh && !sh.child && !sh.open, 'Back from ' + sh.rows()[i].label); }
            ok(pages >= 7, 'pages with Back: ' + pages); }
        hu.display.closeSheet(); Date.now = real; state({ state: 'paused' }); await wait(20); await draw(); }
    // the QR code: asked for, drawn, and the video comes up when it is started from the phone
    got.length = 0; hu.display.onTab(3); await wait(20); await draw(); ok(last('page'), 'the page is asked for');
    say({ ev: 'page', urls: ['http://192.168.43.7:8470/#0123456789abcdef0123456789abcdef', 'http://172.16.222.97:8472/#0123456789abcdef0123456789abcdef'], why: '' }); await wait(20); await draw(); await tap('other');
    say({ ev: 'show' }); await wait(20); await draw(); ok(keys().indexOf('play') >= 0, 'started from the phone: the player shows');
    hu.display.onTab(3); say({ ev: 'page', urls: [], why: "The MGU Store's own phone page is on." }); await wait(20); await draw(); ok(keys().indexOf('other') < 0, 'no code, and why');
    // ten seconds back and on: taps add up to one jump
    { const seeks = () => got.filter((m) => m.op === 'seek'); hu.display.onTab(0); state({ state: 'paused', pos: 100 }); await wait(20); await draw(); got.length = 0;
        await tap('on10'); await tap('on10'); await tap('on10'); ok(seeks().length === 0, 'not yet'); await wait(500); ok(seeks().length === 1 && Math.round(seeks()[0].t) === 130, 'on ' + JSON.stringify(seeks()));
        state({ state: 'paused', pos: 4 }); await wait(20); await draw(); got.length = 0; await tap('back10'); await wait(500); ok(seeks().length === 1 && seeks()[0].t === 0, 'not before the start');
        // two taps on the picture's right side
        state({ state: 'playing', pos: 50 }); await wait(20); hu.display.onTab(1); hu.display.onTab(0); await draw(); got.length = 0; const T = (x) => { hu.display._touch(1, x, 200); hu.display._touch(3, x, 200); };
        T(1400); await wait(60); T(1400); await wait(600); ok(seeks().length === 1 && seeks()[0].t > 59 && seeks()[0].t < 62, 'double tap ' + JSON.stringify(seeks()));
        state({ state: 'playing', pos: 50 }); await wait(20); got.length = 0; T(800); await wait(60); T(800); await wait(600); ok(seeks().length === 0, 'the middle: only the controls');
        // the finger still on the bar when the next video begins, or the player goes: nothing hangs
        const bar = async () => { state({ state: 'paused' }); await wait(20); await draw(); const b = hu.display.pageTargets.find((t) => t.key === 'vol+'); return [b.x + 40, b.y - 46]; };
        let [x, y] = await bar(); got.length = 0; hu.display._touch(1, x - 300, y); state({ item: Object.assign({}, item, { id: 'otherother1' }), duration: 0, state: 'loading' }); await wait(20); await draw(); hu.display._touch(3, x - 300, y); await wait(20);
        ok(seeks().length === 0, 'not in another video'); const real = Date.now; Date.now = () => real() + 9000; state(); await wait(20); await draw(); await draw(); ok(keys().length === 0, 'and the controls go away again ' + keys()); Date.now = real;
        // a pause while it loads shows at once
        state({ state: 'loading', want: true }); await wait(20); hu.display.onTab(0); await draw(); if (keys().indexOf('pause') < 0) { T(800); await draw(); } ok(keys().indexOf('pause') >= 0, 'loading: pause'); state({ state: 'loading', want: false }); await wait(20); await draw(); ok(keys().indexOf('play') >= 0, 'paused meanwhile: play'); }
    // the start page goes on with the last video
    say({ ev: 'state', p: { state: 'idle', item: null, index: -1, count: 0 }, phones: [], online: true, last: { title: 'A long drive through the mountains with a title that does not fit at all', channel: 'C', at: 300 } }); await wait(20); hu.display.onTab(0); await draw(); await tap('resume'); ok(last('resume'), 'continue');
    state({ item: null, state: 'idle' }); await wait(20); await draw(); ok(keys().indexOf('resume') < 0, 'nothing to go on with');
    // the queue opens where it plays; the one that plays is not begun again
    say({ ev: 'queue', items: Array.from({ length: 30 }, () => item) }); state({ index: 20, count: 30 }); await wait(20); hu.display.onTab(2); await draw(); ok(keys().indexOf('q20') >= 0 && keys().indexOf('q0') < 0, 'the queue at 20: ' + keys());
    got.length = 0; await tap('q20'); ok(!last('jump'), 'it plays on'); hu.display.onTab(2); await draw(); await tap('q21'); ok(last('jump').i === 21, 'another one is begun');
    // a page that stands still is not drawn all the time
    { state({ state: 'paused' }); hu.display.onTab(3); await wait(150); await draw(); let k = 0; const image = hu.ctx.ui.image; hu.ctx.ui.image = (a, b) => { k++; return image.call(hu.ctx.ui, a, b); };
        for (const end = Date.now() + 1000; Date.now() < end;) { await hu.loopFn(); await wait(10); } hu.ctx.ui.image = image; ok(k >= 4 && k < 40, 'drawn ' + k + ' times a second'); }
    // every page draws cleanly
    say({ ev: 'queue', items: Array.from({ length: 30 }, () => item) }); state(); await wait(20);
    for (const i of [0, 1, 2, 3]) { hu.display.onTab(i); await draw(); n++; }
    say({ ev: 'code', code: '123456789012' }); hu.display.onTab(3); await wait(20); await draw();
    state({ item: null, state: 'idle' }); await wait(20); hu.display.onTab(0); await draw();
    sock.destroy(); await wait(50); for (const i of [0, 1, 2, 3]) { hu.display.onTab(i); await draw(); }
    ok(errors.length === 0, 'errors: ' + errors.join());
    console.log('app: ' + n + ' checks passed'); process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
