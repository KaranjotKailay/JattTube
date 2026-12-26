'use strict';
/**
 * JattTube - YouTube on the centre screen for passengers, parked or in motion.
 * JattTube was made by KKJatt.
 *
 * Pages: Player (the video over the whole screen, controls on a tap; USA + Yellow Hummer H2 JATTTUBE splash when idle),
 * Search (keyboard, results with previews), Queue, Phone (a QR code that opens JattTube's own page on a phone, and a TV
 * code for the YouTube app: either is then the remote). kk-tubed (native/tubed) finds, decodes and plays; this app shows its frames (renderer op VIDEO).
 */
const mgu = require('./kit/mgu');
const G = require('./kit/gauges');
const rec = require('./kit/record');
const qr = require('./kit/qr');
const { withAlpha } = require('./kit/canvas');
const { cardSheet } = require('./kit/sheet');
const gate = require('./gate');
const { Client } = require('./client');
const { clean: cleanText, time, wrap: wrapText } = require('./text');

const W = 1600, H = 520;
const VIDEO = 1, SHEET = 2;
const TABS = ['Player', 'Search', 'Queue', 'Phone'];
const PLAYER = 0, SEARCH = 1, QUEUE = 2, PHONE = 3;
const HUD_MS = 5000;
const TH = { w: 280, h: 158, px: 294, py: 220, rows: 2, k: 0.9, y: 120 };
const SIZES = ['fit', 'zoom', 'fill'], SIZE_NAMES = { fit: 'Fit', zoom: 'Zoom', fill: 'Fill' };
const KEYS = ['1234567890', 'qwertyuiop', 'asdfghjkl', 'zxcvbnm-\''];

mgu.run({
    async start(ctx) {
        const { ui, log, settings, display } = ctx;
        rec.setVideo(VIDEO, process.env.KK_VIDEO || '/dev/shm/mgu-video-kktube');
        rec.setVideo(SHEET, (process.env.KK_VIDEO || '/dev/shm/mgu-video-kktube') + '-sheet');

        const c = new Client(log);
        let tab = PLAYER, hudT = 0, scrub = null, seekRect = null, volT = 0;
        let cols = 5, gridX = 20;
        let query = '', keyboard = true, busy = false, busyT = 0, results = [], resPage = 0, resError = '', asked = 0, sheetFor = '', added = {};
        let queueY = 0, queueShow = false;
        let code = '', codeT = 0, codeError = '', codeBusy = false;
        let calmOf = '', calmT = 0;
        let dirty = true, drawnT = 0, moving = false, placeWas = null;   // see the loop: a page is drawn again when something changed
        let skipTo = null, skipT = null, skipId = '', skipBy = 0, tapT = 0;
        let quietT = 0, page = { urls: [], why: '' }, pageT = 0, pageAt = 0, qrOf = '', qrCode = null;

        // the screen was touched just now (never for longer, should the car's clock be set back meanwhile)
        const redraw = () => { dirty = true; };
        c.on('change', redraw);
        const touched = () => { const d = Date.now() - hudT; return d >= 0 && d < HUD_MS; };

        const parkedNow = gate.watch(ctx, () => { beat(); });
        const parked = () => parkedNow.parked();
        const viewing = () => tab === PLAYER && !display.sheet && display.active('MAIN');
        const beat = () => c.send('hb', { parked: parked(), view: viewing() });
        setInterval(beat, 1000);

        const push = () => {
            c.send('set', { height: Number(settings.get('quality')) || 1080, lip: -(Number(settings.get('lip')) || 0), sound: settings.get('soundon') === false ? 'off' : 'auto', auto: settings.get('autoplay') || 'on' });
        };
        c.on('up', () => {
            if (display.gpu && display.gpu.renewVideos) display.gpu.renewVideos();
            sheetFor = '';
            push(); beat();
            if (busy) { busyT = Date.now(); askSearch(++asked); }
            codeBusy = false; codeT = 0; // an answer on its way was lost with the connection
            if (tab === PHONE) { wantCode(); wantPage(); }
        });
        settings.onChange((k) => { redraw(); if (k === 'quality' || k === 'soundon' || k === 'autoplay' || k === 'lip') push(); });

        const go = (i) => {
            if (i === QUEUE && tab !== QUEUE) queueShow = true;
            tab = i; hudT = Date.now(); scrub = null; redraw();
            if (i === PHONE) { wantCode(); wantPage(); }
            beat();
        };
        ctx.onTab((i) => go(i));

        /* ---------------- drawing helpers ---------------- */
        const B = { font: 'bold' }, L = { font: 'label' };
        const spinner = (cv, t, x, y, r) => { moving = true; const a = (Date.now() / 3) % 360; cv.arc(x, y, r - 5, r, a, a + 260, t.sel || t.accent, { round: true }); };
        const icon = (cv, kind, x, y, s, col) => {
            const tri = (d) => cv.quad([[x - d * s * 0.7, y - s], [x + d * s * 0.9, y], [x + d * s * 0.9, y], [x - d * s * 0.7, y + s]], col);
            if (kind === 'play') tri(1);
            else if (kind === 'pause') { cv.fillRect(x - s * 0.75, y - s, s * 0.5, s * 2, col); cv.fillRect(x + s * 0.25, y - s, s * 0.5, s * 2, col); }
            else if (kind === 'next' || kind === 'prev') { const d = kind === 'next' ? 1 : -1; tri(d); cv.fillRect(x + d * s * 1.05 - s * 0.12, y - s, s * 0.28, s * 2, col); }
        };
        /** ten seconds back or on: an open ring with its arrow, and the number in it */
        const jump = (cv, t, d, x, y, r) => {
            const col = t.text, q = r * 0.6, s = r * 0.26;
            cv.circle(x, y, r, '#ffffff1f');
            cv.arc(x, y, q - 1.5, q + 1.5, d > 0 ? 55 : 0, d > 0 ? 360 : 305, col, {});
            cv.fill([[x + d * s * 1.5, y - q], [x - d * s * 0.2, y - q - s], [x - d * s * 0.2, y - q + s]], col);
            cv.text('10', x, y + r * 0.2, r * 0.56, col, { align: 'center', font: 'bold', literal: true });
            cv.target(x - r, y - r, 2 * r, 2 * r, () => skip(d * 10), d > 0 ? 'on10' : 'back10', r);
        };
        /** taps add up and are sent as one jump: each jump loads anew */
        const skip = (by) => {
            const p = c.p;
            hudT = Date.now(); redraw();
            if (!p || !p.item || !(p.duration > 0)) return;
            if (skipTo === null || skipId !== p.item.id) { skipTo = c.pos(); skipId = p.item.id; skipBy = 0; }
            skipBy += by;
            skipTo = Math.max(0, Math.min(p.duration - 1, skipTo + by));
            clearTimeout(skipT);
            skipT = setTimeout(() => {
                const at = skipTo;
                skipTo = null; redraw();
                if (c.p && c.p.item && c.p.item.id === skipId) seekTo(at);
            }, 450);
        };
        const seekTo = (at) => { c.send('seek', { t: at }); c.p.pos = at; c.p.state = 'loading'; c.at = Date.now(); };
        const round = (cv, t, kind, x, y, r, run, off) => {
            cv.circle(x, y, r, off ? '#ffffff0a' : '#ffffff1f');
            icon(cv, kind, x, y, r * 0.36, off ? withAlpha(t.text, 0.3) : t.text);
            if (!off) cv.target(x - r, y - r, 2 * r, 2 * r, () => { hudT = Date.now(); run(); }, kind, r);
        };
        const pill = (cv, t, x, y, w, h, label, run, key) => {
            cv.roundRect(x, y, w, h, 8, '#ffffff1f');
            cv.text(label, x + w / 2, y + h / 2 + h * 0.15, Math.min(26, h * 0.42), t.text, { align: 'center', font: 'label' });
            cv.target(x, y, w, h, () => { hudT = Date.now(); run(); }, key || label, 8);
        };
        // what the last frames had is not worked out again
        const memo = new Map();
        const keep = (key, make) => {
            let v = memo.get(key);
            if (v === undefined) { if (memo.size > 600) memo.clear(); v = make(); memo.set(key, v); }
            return v;
        };
        const clean = (s, other) => keep('c' + (other || '') + '\n' + (s || ''), () => cleanText(s, other));
        const wrap = (cv, s, size, w, n, opt) => keep([cv.textScale || 1, size, Math.round(w), n, opt && opt.font, s].join('\n'), () => wrapText(cv, s, size, w, n, opt));
        const titleOf = (it) => clean(it.title, clean(it.channel, it.title ? 'Untitled video' : 'Loading title'));

        const star = (cv, cx, cy, r, col) => {
            const pts = [];
            for (let i = 0; i < 10; i++) {
                const a = -Math.PI / 2 + i * Math.PI / 5, rad = i % 2 === 0 ? r : r * 0.39;
                pts.push([cx + Math.cos(a) * rad, cy + Math.sin(a) * rad]);
            }
            cv.fill(pts, col);
        };

        /** Opening splash logo: USA Stars & Stripes + Yellow Hummer H2 + JATTTUBE emblem */
        const drawHero = (cv) => {
            const bx = 220, by = 52, bw = 1160, bh = 316, cx = W / 2;
            const fx = bx + 8, fy = by + 8, fw = bw - 16, sh = 26;
            cv.roundRect(bx, by, bw, bh, 20, '#081020');

            // USA stripes & navy blue canton with 18 white 5-point stars
            for (let i = 0; i < 9; i++) cv.fillRect(fx, fy + i * sh, fw, sh + 0.5, i % 2 === 0 ? '#a61932' : '#d8e0ee');
            cv.fillRect(fx, fy, 420, sh * 5, '#0a2e5c');
            for (let r = 0; r < 3; r++) for (let k = 0; k < 6; k++) star(cv, fx + 38 + k * 68, fy + 24 + r * 41, 10, '#f4f7fc');
            cv.gradientRect(fx, fy, fw, sh * 9, [[0, '#050a162e'], [0.65, '#050a1678'], [1, '#070b16dc']]);

            // Asphalt road & yellow highway lane dashes
            cv.fillRect(fx, fy + 234, fw, 66, '#0b0f18');
            cv.fillRect(fx, fy + 234, fw, 2, '#ffffff24');
            for (let dx = fx + 36; dx < fx + fw - 70; dx += 110) {
                if (Math.abs(dx + 24 - cx) > 250) cv.roundRect(dx, fy + 266, 52, 5, 2, '#ffd00080');
            }

            // Top-right creator tag
            cv.roundRect(bx + bw - 252, fy + 12, 232, 34, 10, '#080d1acc');
            cv.strokeRoundRect(bx + bw - 252, fy + 12, 232, 34, 10, 1.5, '#ffd00088');
            cv.text('USA  ·  BY KKJATT', bx + bw - 136, fy + 36, 18, '#ffd000', { align: 'center', font: 'bold', spacing: 1.5, literal: true });

            // Yellow Hummer H2: wide mud-terrain tires & square tow mirrors
            cv.roundRect(cx - 210, 200, 68, 96, 12, '#12151c');
            cv.roundRect(cx + 142, 200, 68, 96, 12, '#12151c');
            for (let ty = 212; ty < 284; ty += 16) {
                cv.fillRect(cx - 212, ty, 10, 7, '#262c38');
                cv.fillRect(cx + 202, ty, 10, 7, '#262c38');
            }
            cv.roundRect(cx - 210, 122, 42, 24, 5, '#181c26'); cv.fillRect(cx - 170, 131, 22, 8, '#181c26');
            cv.roundRect(cx + 168, 122, 42, 24, 5, '#181c26'); cv.fillRect(cx + 148, 131, 22, 8, '#181c26');

            // Black fender flares, boxy Yellow H2 cabin, roof bar & 5 amber roof clearance lights
            cv.roundRect(cx - 198, 166, 396, 78, 18, '#171b24');
            cv.quad([[cx - 138, 84], [cx + 138, 84], [cx + 156, 148], [cx - 156, 148]], '#ffd000');
            cv.roundRect(cx - 144, 74, 288, 13, 5, '#171b24');
            [-106, -40, 0, 40, 106].forEach((lx) => {
                cv.circle(cx + lx, 80, 5.5, '#ff9500');
                cv.circle(cx + lx, 80, 2.5, '#fff0a0');
            });

            // Flat upright tinted windshield + glass reflection + hood & black H2 hood louver
            cv.quad([[cx - 124, 94], [cx + 124, 94], [cx + 138, 142], [cx - 138, 142]], '#0d1626');
            cv.quad([[cx - 98, 96], [cx - 56, 96], [cx - 80, 140], [cx - 116, 140]], '#ffffff29');
            cv.fillRect(cx - 1.5, 94, 3, 48, '#171b24');
            cv.quad([[cx - 158, 145], [cx + 158, 145], [cx + 182, 176], [cx - 182, 176]], '#ffd000');
            cv.line(cx - 156, 146, cx + 156, 146, 2.5, '#fff078');
            cv.quad([[cx - 70, 150], [cx + 70, 150], [cx + 80, 167], [cx - 80, 167]], '#181c24');

            // Chrome 7-slot Hummer H2 grille & round xenon headlights
            cv.roundRect(cx - 182, 171, 364, 54, 10, '#ffd000');
            cv.roundRect(cx - 162, 176, 324, 44, 8, '#dce4f0');
            for (let s = -3; s <= 3; s++) cv.roundRect(cx + s * 24 - 8, 182, 16, 32, 3, '#12161f');
            [-1, 1].forEach((d) => {
                cv.circle(cx + d * 122, 198, 16, '#1c2230');
                cv.circle(cx + d * 122, 198, 13, '#bfe3ff');
                cv.circle(cx + d * 122, 198, 8, '#ffffff');
                cv.circle(cx + d * 149, 198, 4.5, '#ffa600');
            });

            // Steel front bumper, bull bar, silver skid plate & red tow hooks
            cv.roundRect(cx - 190, 222, 380, 38, 10, '#1a1f28');
            cv.strokeRoundRect(cx - 94, 178, 188, 54, 10, 5, '#222834');
            cv.quad([[cx - 92, 236], [cx + 92, 236], [cx + 74, 268], [cx - 74, 268]], '#aeb8c8');
            [-108, 108].forEach((hx) => cv.roundRect(cx + hx - 7, 232, 14, 20, 3, '#e5192a'));

            // Bold "JATTTUBE" front logo plaque
            const pw = 510, ph = 78, px = cx - pw / 2, py = 272;
            cv.roundRect(px, py, pw, ph, 16, '#070b16f0');
            cv.strokeRoundRect(px, py, pw, ph, 16, 2.5, '#ffd000cc');
            const opt = { font: 'bold', spacing: 3, literal: true };
            const wJ = cv.textWidth('JATT', 52, opt), wT = cv.textWidth('TUBE', 52, opt);
            const padT = 18, gap = 14, playW = 46;
            let tx = cx - (playW + 14 + wJ + gap + wT + padT * 2) / 2;
            cv.roundRect(tx, py + 17, playW, 44, 10, '#e5192a');
            cv.fill([[tx + 17, py + 28], [tx + 17, py + 50], [tx + 34, py + 39]], '#ffffff');
            tx += playW + 14;
            cv.text('JATT', tx, py + 57, 52, '#ffffff', opt);
            tx += wJ + gap;
            cv.roundRect(tx, py + 13, wT + padT * 2, 52, 12, '#e5192a');
            cv.text('TUBE', tx + padT, py + 57, 52, '#ffffff', opt);
            cv.strokeRoundRect(bx, by, bw, bh, 20, 2, '#ffffff38');
        };

        const seekBar = (cv, t, x, y, w) => {
            const p = c.p, d = p.duration, at = scrub !== null ? scrub : skipTo !== null ? skipTo : c.pos(), f = d > 0 ? Math.max(0, Math.min(1, at / d)) : 0;
            const S = t.sel || t.accent, h = scrub !== null ? 12 : 8;
            cv.roundRect(x, y - h / 2, w, h, h / 2, '#ffffff33');
            if (f > 0) cv.roundRect(x, y - h / 2, Math.max(h, w * f), h, h / 2, S);
            cv.circle(x + w * f, y, scrub !== null ? 17 : 12, '#ffffff');
            cv.text(time(at), x, y + 38, 22, t.text, L);
            cv.text(d > 0 ? time(d) : '', x + w, y + 38, 22, t.dim, { align: 'right', font: 'label' });
            seekRect = d > 0 ? { x, y: y - 34, w, h: 68, d } : null;
        };
        const transport = (cv, t, x, y, r) => {
            const p = c.p, on = p.state === 'playing' || (p.state === 'loading' && p.want !== false);
            round(cv, t, 'prev', x - r * 5, y, r * 0.8, () => c.send('prev'));
            if (p.duration > 0) { jump(cv, t, -1, x - r * 2.5, y, r * 0.9); jump(cv, t, 1, x + r * 2.5, y, r * 0.9); }
            round(cv, t, on ? 'pause' : 'play', x, y, r, () => { p.want = !on; c.send(on ? 'pause' : 'play'); });
            round(cv, t, 'next', x + r * 5, y, r * 0.8, () => c.send('next'), !p.more && p.index >= p.count - 1);
        };
        const volume = (cv, t, x, y) => {
            const v = c.p.volume, set = (n) => { volT = Date.now(); c.send('volume', { v: Math.max(0, Math.min(100, n)) }); };
            pill(cv, t, x, y, 58, 50, '-', () => set(v - 5), 'vol-');
            cv.text(v + '%', x + 100, y + 33, 22, t.text, { align: 'center', font: 'label' });
            pill(cv, t, x + 142, y, 58, 50, '+', () => set(v + 5), 'vol+');
        };
        // the car's own knob counts while its player plays: no second volume then
        const sounds = (cv, t, x, y) => {
            const on = settings.get('soundon') !== false;
            pill(cv, t, x, y, 160, 50, on ? 'Sound: On' : 'Sound: Off', () => settings.set('soundon', !on), 'sound');
            if (!c.p.car) volume(cv, t, x + 178, y);
        };
        // a video without sound says why, so that one photo tells it
        const quiet = (cv, t, x, y) => {
            const why = c.p.state === 'playing' && settings.get('soundon') !== false ? clean(c.info.quiet) : '';
            if (!why) { quietT = 0; return; }
            if (!quietT) quietT = Date.now();
            if (Date.now() - quietT < 4000 && !/just started/.test(why)) return;       // (gone with the next try, most often)
            const s = wrap(cv, 'No sound yet: ' + why, 22, 1240, 1, L)[0], sw = cv.textWidth(s, 22, L) + 44;
            cv.roundRect(x - sw / 2, y - 30, sw, 44, 22, '#000000b8');
            cv.text(s, x, y, 22, t.text, { align: 'center', font: 'label' });
        };
        // the car's volume while its knob or the wheel's keys are used: the car's own pop-up is behind this page
        let knob = null;
        c.on('knob', (m) => { knob = { v: Math.max(0, Math.min(100, Number(m.v) || 0)), muted: !!m.muted, t: Date.now() }; });
        const drawKnob = (cv, t) => {
            const d = knob ? Date.now() - knob.t : -1;
            if (d < 0 || d > 2200) return;
            const pl = cv.place, over = !!(pl && pl.full), top = over ? -pl.oy / pl.scale : 0, S = t.sel || t.accent;
            const w = 270, h = 40, x = W / 2 - w / 2, y = top + (over ? 18 : 56), my = y + h / 2, bx = x + 46, bw = 166, f = knob.muted ? 0 : knob.v / 100;
            cv.roundRect(x, y, w, h, h / 2, '#12151ce6');
            cv.roundRect(x + 16, my - 4, 6, 8, 1, '#ffffff');
            cv.fill([[x + 20, my - 4], [x + 28, my - 10], [x + 28, my + 10], [x + 20, my + 4]], '#ffffff');
            if (knob.muted) cv.line(x + 14, my + 11, x + 32, my - 11, 3, '#ff4d4d');
            cv.roundRect(bx, my - 3, bw, 6, 3, '#ffffff38');
            if (f > 0) cv.roundRect(bx, my - 3, Math.max(6, bw * f), 6, 3, S);
            cv.text(knob.muted ? 'Mute' : String(knob.v), x + w - 29, my + 7, knob.muted ? 17 : 20, '#ffffff', { align: 'center', font: 'bold' });
        };
        const sides = (cv) => {
            const pl = cv.place;
            return pl && pl.full && pl.w > 2400 ? { l: -pl.ox / pl.scale + 30, r: (pl.w - pl.ox) / pl.scale - 30 } : { l: 20, r: 1580 };
        };
        const note = (cv, t, y, head, lines) => {
            cv.text(head, W / 2, y, 38, t.text, { align: 'center', font: 'bold' });
            lines.forEach((l, i) => cv.text(l, W / 2, y + 48 + i * 34, 24, t.dim, { align: 'center', font: 'label' }));
        };

        /* ---------------- pages ---------------- */
        const drawVideo = (cv, t) => {
            const pl = cv.place, p = c.p, k = pl.scale;
            const x0 = -pl.ox / k, y0 = -pl.oy / k, w = pl.w / k, h = pl.h / k, x1 = x0 + w, y1 = y0 + h;
            cv.fillRect(x0, y0, w, h, '#000000');
            if (p.picture) {
                const size = settings.get('size'), a = p.w > 0 && p.h > 0 ? p.w / p.h : 16 / 9, full = Math.max(1, w / (h * a));
                const z = size === 'fill' ? full : size === 'zoom' ? Math.min(4 / 3, full) : 1;
                const vh = Math.min(h, w / a) * z, vw = vh * a;
                cv.video(VIDEO, x0 + (w - vw) / 2, y0 + (h - vh) / 2, vw, vh, 0);
            }
            quiet(cv, t, x0 + w / 2, y0 + 112);
            if (p.state === 'loading') spinner(cv, t, x0 + w / 2, y0 + h / 2, 34);
            const hud = !hiding() && (p.state !== 'playing' || scrub !== null || skipTo !== null || touched());
            if (!hud) { seekRect = null; return; }
            cv.gradientRect(x0, y0, w, 130, [[0, '#000000d9'], [1, '#00000000']]);
            cv.gradientRect(x0, y1 - 240, w, 240, [[0, '#00000000'], [0.55, '#000000c0'], [1, '#000000f0']]);
            pill(cv, t, x0 + 28, y0 + 22, 130, 52, 'Search', () => go(SEARCH));
            pill(cv, t, x0 + 170, y0 + 22, 130, 52, 'Queue', () => go(QUEUE));
            pill(cv, t, x0 + 312, y0 + 22, 130, 52, 'Phone', () => go(PHONE));
            const size = SIZES.indexOf(settings.get('size')) >= 0 ? settings.get('size') : 'fill';
            pill(cv, t, x0 + 454, y0 + 22, 170, 52, 'Size: ' + SIZE_NAMES[size], () => settings.set('size', SIZES[(SIZES.indexOf(size) + 1) % 3]), 'size');
            const phones = c.info.phones || [];
            if (phones.length) cv.text('Linked: ' + clean(phones[0], 'phone'), x1 - 30, y0 + 55, 22, t.dim, { align: 'right', font: 'label' });
            const tw = w - 60 - 240;
            cv.text(wrap(cv, titleOf(p.item), 30, tw, 1, B)[0], x0 + 30, y1 - 176, 30, t.text, B);
            const sub = p.state === 'error' ? clean(p.error, 'This video does not play') : clean(p.item.channel) + (p.slow ? '   Playing slowly on this head unit' : '');
            cv.text(wrap(cv, sub, 22, tw, 1, L)[0] || '', x0 + 30, y1 - 144, 22, p.state === 'error' ? t.warn : t.dim, L);
            seekBar(cv, t, x0 + 30, y1 - 112, w - 60);
            transport(cv, t, x0 + w / 2, y1 - 42, 34);
            if (skipTo !== null) cv.text((skipBy > 0 ? '+' : '') + skipBy + ' s', x0 + w * (skipBy > 0 ? 0.75 : 0.25), y0 + h / 2 + 10, 44, '#ffffff', { align: 'center', font: 'bold', literal: true });
            sounds(cv, t, x1 - (p.car ? 190 : 408), y1 - 66);
        };

        const drawSound = (cv, t) => {
            const p = c.p;
            quiet(cv, t, W / 2, 50);
            cv.text('JattTube  ·  Now playing', W / 2, 96, 24, t.dim, { align: 'center', font: 'label' });
            const lines = wrap(cv, titleOf(p.item), 44, 1300, 2, B);
            lines.forEach((l, i) => cv.text(l, W / 2, 176 + i * 54, 44, t.text, { align: 'center', font: 'bold' }));
            const sub = p.state === 'error' ? clean(p.error, 'This video does not play') : clean(p.item.channel);
            cv.text(sub, W / 2, 176 + lines.length * 54, 26, p.state === 'error' ? t.warn : t.dim, { align: 'center', font: 'label' });
            seekBar(cv, t, 200, 330, 1200);
            transport(cv, t, W / 2, 440, 50);
            if (p.state === 'loading') spinner(cv, t, W / 2 + 330, 376, 18);
            sounds(cv, t, p.car ? 1200 : 1100, 415);
        };

        const drawSearch = (cv, t) => {
            searchLate();
            const S = t.sel || t.accent, k = TH.k, side = sides(cv);
            cols = Math.min(7, Math.floor((side.r - side.l + (TH.px - TH.w) * k) / (TH.px * k)));
            const per = cols * TH.rows, sw = ((cols - 1) * TH.px + TH.w) * k, sh = ((TH.rows - 1) * TH.py + TH.h) * k;
            gridX = (side.l + side.r - sw) / 2;
            const pages = Math.max(1, Math.ceil(results.length / per)), left = gridX, right = gridX + sw;
            resPage = Math.min(resPage, pages - 1);
            const paged = !keyboard && !busy && pages > 1, fw = keyboard ? sw : sw - 210 - (paged ? 330 : 0);
            cv.roundRect(left, 54, fw, 54, 10, '#ffffff14');
            cv.strokeRoundRect(left, 54, fw, 54, 10, 1.5, keyboard ? S : '#ffffff33');
            let q = query;
            while (q && cv.textWidth(q, 28, L) > fw - 50) q = q.slice(1);
            cv.text(q || 'Search YouTube', left + 20, 91, 28, query ? t.text : t.dim, L);
            if (keyboard && query && Date.now() % 1000 < 550) cv.fillRect(left + 24 + cv.textWidth(q, 28, L), 66, 3, 32, S);
            cv.target(left, 54, fw, 54, () => { keyboard = true; }, 'field', 10);
            if (keyboard) return drawKeys(cv, t);
            pill(cv, t, left + fw + 15, 54, 195, 54, 'New search', () => { query = ''; keyboard = true; }, 'new');
            if (paged) {
                const turn = (d) => { resPage = Math.max(0, Math.min(pages - 1, resPage + d)); };
                pill(cv, t, right - 315, 54, 120, 54, 'Back', () => turn(-1), 'pageup');
                cv.text((resPage + 1) + ' / ' + pages, right - 157, 90, 24, t.dim, { align: 'center', font: 'label' });
                pill(cv, t, right - 120, 54, 120, 54, 'More', () => turn(1), 'pagedown');
            }
            if (busy) { spinner(cv, t, W / 2, 290, 36); return undefined; }
            if (resError || !results.length) { note(cv, t, 270, resError ? 'The search did not work' : 'Nothing found', [resError || 'Try other words.']); return undefined; }
            const list = results.slice(resPage * per, (resPage + 1) * per);
            const ids = cols + ':' + list.map((x) => x.id).join();
            if (sheetFor !== ids) { sheetFor = ids; c.send('thumbs', { ids: list.map((x) => x.id), cols, next: results.slice((resPage + 1) * per, (resPage + 2) * per).map((x) => x.id) }); }
            cv.video(SHEET, gridX, TH.y, sw, sh, 0);
            for (let i = 1; i < cols; i++) cv.fillRect(gridX + (i * TH.px - (TH.px - TH.w)) * k - 1, TH.y - 1, (TH.px - TH.w) * k + 2, sh + 2, t.bg);
            cv.fillRect(gridX - 1, TH.y + TH.h * k - 1, sw + 2, (TH.py - TH.h) * k + 2, t.bg);
            for (let i = 0; i < per; i++) {
                const x = gridX + (i % cols) * TH.px * k, y = TH.y + Math.floor(i / cols) * TH.py * k, w = TH.w * k, h = TH.h * k, it = list[i];
                if (!it) { cv.fillRect(x - 1, y - 1, w + 2, h + 2, t.bg); continue; }
                const dur = it.live ? 'LIVE' : it.duration ? time(it.duration) : '';
                if (dur) {
                    const dw = cv.textWidth(dur, 18, L) + 14;
                    cv.roundRect(x + w - dw - 6, y + h - 32, dw, 26, 5, it.live ? '#c4001acc' : '#000000cc');
                    cv.text(dur, x + w - 13, y + h - 13, 18, '#ffffff', { align: 'right', font: 'label' });
                }
                wrap(cv, titleOf(it), 18, w - 4, 2, L).forEach((l, j) => cv.text(l, x + 2, y + h + 20 + j * 20, 18, t.text, L));
                cv.target(x, y, w, h + 44, () => { c.send('open', { item: it }); go(PLAYER); }, 'res' + i, 6);
                const inq = added[it.id];
                cv.circle(x + w - 24, y + 24, 19, inq ? withAlpha(S, 0.95) : '#000000b3');
                if (inq) cv.polyline([[x + w - 33, y + 24], [x + w - 26, y + 31], [x + w - 15, y + 17]], 3, '#ffffff');
                else { cv.fillRect(x + w - 33, y + 22.5, 18, 3, '#ffffff'); cv.fillRect(x + w - 25.5, y + 15, 3, 18, '#ffffff'); }
            }
            return undefined;
        };
        const drawKeys = (cv, t) => {
            const y0 = 124, ph = 78, kh = 68, type = (ch) => { if (query.length < 80) query += ch; };
            const key = (x, y, w, label, run, lit) => {
                cv.roundRect(x, y, w, kh, 10, lit ? withAlpha(t.sel || t.accent, 0.85) : '#ffffff17');
                cv.text(label, x + w / 2, y + 44, 28, '#ffffff', { align: 'center', font: 'label', literal: true });
                cv.target(x, y, w, kh, run, 'key ' + label, 10);
            };
            KEYS.forEach((row, r) => {
                const w = 128, p = 138, x0 = (W - (row.length * p - 10)) / 2;
                row.split('').forEach((ch, i) => key(x0 + i * p, y0 + r * ph, w, ch, () => type(ch)));
            });
            const y = y0 + 4 * ph;
            key(115, y, 196, 'Clear', () => { query = ''; });
            key(321, y, 196, 'Delete', () => { query = query.slice(0, -1); });
            key(527, y, 546, 'Space', () => { if (query) type(' '); });
            if (results.length) key(1083, y, 146, 'Back', () => { keyboard = false; });
            const sx = results.length ? 1239 : 1083;
            key(sx, y, 1485 - sx, 'Search', search, true);
        };
        const search = () => {
            const q = query.trim();
            if (!q) return;
            keyboard = false; busy = true; busyT = Date.now(); resError = ''; results = []; resPage = 0; sheetFor = ''; added = {};
            askSearch(++asked);
        };
        const askSearch = (n) => c.send('search', { q: query.trim(), n }); // when the player is away: asked once it is back

        c.on('results', (m) => {
            if (m.n !== asked || (!busy && m.items.length <= results.length)) return; // the first ones come at once, the rest after
            busy = false; results = m.items; resError = m.error ? clean(m.error, 'YouTube did not answer.') : '';
        });

        const searchLate = () => { // never a spinner for ever
            if (busy && Date.now() - busyT > 95000) { busy = false; resError = 'YouTube did not answer. Try again.'; }
        };

        const ROW = 62, STEP = 70;
        const queueMax = (cv) => Math.max(0, c.queue.length * STEP - (G.pageBottom(cv) - 112));
        let qMax = 0;
        ctx.onScroll((dy) => {
            if (tab !== QUEUE) return false;
            const y = Math.max(0, Math.min(qMax, queueY + dy)), moved = y !== queueY;
            redraw();
            queueY = y;
            return moved;
        });
        const drawQueue = (cv, t) => {
            const p = c.p, S = t.sel || t.accent;
            if (!c.queue.length) { note(cv, t, 250, 'Nothing in the queue', ['Add videos from Search, or from the YouTube app on a linked phone.']); return; }
            const side = sides(cv), lx = side.l, rx = side.r;
            cv.text(c.queue.length + (c.queue.length === 1 ? ' video' : ' videos'), lx + 4, 88, 26, t.dim, L);
            pill(cv, t, rx - 180, 56, 180, 48, 'Clear all', () => { c.send('stop'); queueY = 0; }, 'clear');
            const top = 112, bottom = G.pageBottom(cv);
            qMax = queueMax(cv);
            if (queueShow) { queueShow = false; queueY = Math.max(0, (p.index - 1) * STEP); } // opens where it plays
            queueY = Math.min(queueY, qMax);
            cv.clip(lx - 10, top, rx - lx + 20, bottom - top);
            c.queue.forEach((it, i) => {
                const y = top + i * STEP - queueY, on = i === p.index;
                if (y + ROW < top || y > bottom) return;
                cv.roundRect(lx, y, rx - lx, ROW, 10, on ? withAlpha(S, 0.28) : '#ffffff0d');
                if (on) icon(cv, p.state === 'playing' ? 'play' : 'pause', lx + 36, y + ROW / 2, 12, t.text);
                else cv.text(String(i + 1), lx + 36, y + 39, 24, t.dim, { align: 'center', font: 'label' });
                cv.text(wrap(cv, titleOf(it), 25, rx - lx - 620, 1, L)[0], lx + 80, y + 40, 25, t.text, L);
                cv.text(wrap(cv, clean(it.channel), 21, 250, 1, L)[0], rx - 510, y + 39, 21, t.dim, L);
                cv.text(it.duration ? time(it.duration) : '', rx - 135, y + 39, 21, t.dim, { align: 'right', font: 'label' });
                if (y >= top && y + ROW <= bottom + 1) {
                    cv.target(lx, y, rx - lx - 120, ROW, () => { if (on && p.state !== 'error') c.send('play'); else c.send('jump', { i }); go(PLAYER); }, 'q' + i, 10);
                    cv.line(rx - 70, y + 22, rx - 52, y + 40, 3, t.dim); cv.line(rx - 52, y + 22, rx - 70, y + 40, 3, t.dim);
                    cv.target(rx - 104, y, 100, ROW, () => c.send('remove', { i }), 'x' + i, 10);
                }
            });
            cv.noclip();
            if (qMax > 0) {
                const h = bottom - top, bh = Math.max(40, h * h / (h + qMax)), bar = { x: rx + 9, y: top + (h - bh) * queueY / qMax, w: 6, h: bh };
                cv.roundRect(bar.x, bar.y, bar.w, bar.h, 3, '#ffffff4d');
                cv.scroll = { y: top, bar };
            }
        };

        /** the car's own bars covered too ("Hide car bars"): while a video runs and nobody touched the screen just now */
        const hiding = () => !!settings.get('hidebars') && !!c.p && (c.p.state === 'playing' || c.p.state === 'loading')
            && scrub === null && !touched();
        display.onOutside = () => { hudT = Date.now(); }; // the car's own strips were touched: they show, and the app comes back

        const wantCode = () => {
            if (codeBusy || !c.up || (code && Date.now() - codeT < 4.5 * 60000)) return;
            codeBusy = true; codeT = Date.now();
            c.send('code');
        };
        c.on('code', (m) => { codeBusy = false; code = m.code || ''; codeT = Date.now(); codeError = m.error || ''; });
        c.on('state', () => {
            if (codeBusy && Date.now() - codeT > 95000) codeBusy = false;
            if (tab === PHONE && c.info.online && Date.now() - codeT > (code ? 4.5 * 60000 : 8000)) wantCode();
        });
        // the phone's page: the player says where it answers, once asked for
        const wantPage = () => { pageT = Date.now(); c.send('page'); };
        c.on('page', (m) => { page = { urls: m.urls || [], why: m.why || '' }; pageAt = 0; });
        c.on('state', () => { if (tab === PHONE && !page.urls.length && Date.now() - pageT > 5000) wantPage(); });
        c.on('show', () => { if (tab === PHONE) go(PLAYER); }); // started from the phone: here it is
        const drawQR = (cv, url, x, y, box) => {
            if (qrOf !== url) { qrOf = url; qrCode = qr.encode(Buffer.from(url), { ecl: 'M' }); }
            const q = qrCode, sc = cv.textScale || 1, n = q.size + 8, dev = Math.max(1, Math.floor(box * sc / n)), side = dev * n / sc;
            const ox = Math.round((x + (box - side) / 2) * sc), oy = Math.round((y + (box - side) / 2) * sc), at = (o, k) => (o + k * dev) / sc;
            cv.fillRect(at(ox, 0), at(oy, 0), side, side, '#ffffff');
            for (let j = 0; j < q.size; j++) {
                for (let i = 0; i < q.size;) {
                    if (!q.get(i, j)) { i++; continue; }
                    let e = i;
                    while (e < q.size && q.get(e, j)) e++;
                    cv.fillRect(at(ox, i + 4), at(oy, j + 4), (e - i) * dev / sc, dev / sc, '#000000');
                    i = e;
                }
            }
        };
        const drawPhone = (cv, t) => {
            const phones = c.info.phones || [], off = !c.info.online, url = page.urls[pageAt % Math.max(1, page.urls.length)], wifi = /:8472\//.test(url || '');
            const C = { align: 'center', font: 'label' };
            const head = (x, title, sub) => { cv.text(title, x, 98, 32, t.text, B); cv.text(sub, x, 130, 21, t.dim, L); };
            // the phone that gives the car its internet: the code is all it takes
            G.panel(cv, t, 20, 56, 860, 440);
            head(44, 'Control it from your phone', 'Scan with the camera. No app needed.');
            if (url) drawQR(cv, url, 44, 152, 324);
            else {
                cv.roundRect(44, 152, 324, 324, 12, '#ffffff0d');
                if (page.why || off) wrap(cv, off ? 'No internet' : 'Not possible right now', 26, 290, 2, B).forEach((l, i) => cv.text(l, 206, 310 + i * 32, 26, t.dim, { align: 'center', font: 'bold' }));
                else spinner(cv, t, 206, 314, 30);
            }
            if (url) {
                wrap(cv, wifi ? "On the car's Wi-Fi? Scan this to open the JattTube site." : 'Car connected to your hotspot? Scan this to open the JattTube site.', 28, 440, 3, B).forEach((l, i) => cv.text(l, 400, 186 + i * 36, 28, t.text, B));
                wrap(cv, 'It is the easy way to use the app: search with your own keyboard, paste a YouTube link, and play, skip or pause from your seat.', 23, 440, 4, L).forEach((l, i) => cv.text(l, 400, 300 + i * 31, 23, t.dim, L));
                if (page.urls.length > 1) pill(cv, t, 400, 420, 440, 52, wifi ? 'My phone gives the hotspot' : "My phone is on the car's Wi-Fi", () => { pageAt++; }, 'other');
            } else {
                const say = off || page.why ? page.why || "Connect the car to the phone's hotspot in MGU Store settings." : Date.now() - pageT > 4000 ? 'No phone network found yet. Connect the car to the phone in MGU Store settings.' : '';
                wrap(cv, say, 24, 440, 5, L).forEach((l, i) => cv.text(l, 400, 196 + i * 34, 24, off || page.why ? t.warn : t.dim, L));
            }
            // any other phone, wherever it has its internet from
            G.panel(cv, t, 900, 56, 680, 440);
            head(924, 'Use the YouTube app', 'For anyone in the car, on their own data. This is the TV code:');
            const cx = 1240, y = 200;
            if (off) cv.text('No internet', cx, y, 34, t.text, { align: 'center', font: 'bold' });
            else if (code) cv.text(code.replace(/(\d{3})(?=\d)/g, '$1 '), cx, y, 52, t.text, { align: 'center', font: 'bold' });
            else if (codeError && !codeBusy) wrap(cv, clean(codeError, 'YouTube did not answer.'), 22, 620, 2, L).forEach((l, i) => cv.text(l, cx, y - 16 + i * 28, 22, t.warn, C));
            else spinner(cv, t, cx, y - 14, 24);
            [['Open the YouTube app and go to Settings >', 'Watch on TV > Enter TV code.'], ['After that one time, the car shows up as BMW', 'when you tap Cast.']].forEach((q, i) => {
                const sy = 262 + i * 74;
                cv.circle(940, sy - 8, 16, '#ffffff1f');
                cv.text(String(i + 1), 940, sy - 1, 20, t.text, { align: 'center', font: 'bold' });
                q.forEach((l, k) => cv.text(l, 970, sy + k * 30, 24, t.text, L));
            });
            if (phones.length) cv.text('Linked: ' + wrap(cv, phones.map((x) => clean(x, 'Phone')).join(', '), 21, 600, 1, L)[0], cx, 410, 21, t.dim, C);
            G.button(cv, t, 1080, 428, 320, 52, 'Disconnect all phones', () => { c.send('unlink'); code = ''; codeT = 0; wantPage(); }, { confirm: true });
        };

        /* ---------------- the frame ---------------- */
        let scrubId = '';
        ctx.onTouch((phase, x, y) => {
            const s = seekRect;
            redraw();
            if (phase === 1) {
                if (!s || tab !== PLAYER || !c.p || !c.p.item || x < s.x - 12 || x > s.x + s.w + 12 || y < s.y || y > s.y + s.h) return false;
                scrub = 0; scrubId = c.p.item.id; clearTimeout(skipT); skipTo = null;
            }
            // another video since, or none: this finger is about nothing any more
            if (scrub !== null && (!s || !c.p || !c.p.item || c.p.item.id !== scrubId)) scrub = null;
            if (scrub === null) return false;
            scrub = Math.max(0, Math.min(1, (x - s.x) / s.w)) * s.d;
            hudT = Date.now();
            if (phase === 3) { const at = scrub; scrub = null; seekTo(at); }
            return true;
        });
        // one tap: the controls, or away with them; two on the left or right side: ten seconds back or on
        ctx.onTap((x) => {
            redraw();
            if (tab !== PLAYER) return;
            const now = Date.now(), side = x < W * 0.33 ? -1 : x > W * 0.67 ? 1 : 0, d = now - tapT;
            tapT = now;
            if (side && c.p && c.p.item && ((d >= 0 && d < 380) || skipTo !== null)) skip(side * 10);
            else hudT = touched() ? 0 : now;
        });
        const plainTouch = display.onTouch;
        display.onTouch = (phase, x, y) => {
            redraw();
            if (phase === 1 && tab === SEARCH && !keyboard && !busy && parked()) {
                const k = TH.k, i = Math.floor((x - gridX) / (TH.px * k)), j = Math.floor((y - TH.y) / (TH.py * k)), n = j * cols + i;
                const it = i >= 0 && i < cols && j >= 0 && j < TH.rows ? results[resPage * cols * TH.rows + n] : null;
                if (it) {
                    const px = gridX + i * TH.px * k + TH.w * k - 24, py = TH.y + j * TH.py * k + 24;
                    if (Math.abs(x - px) < 32 && Math.abs(y - py) < 32) {
                        if (!added[it.id]) { added[it.id] = true; c.send('add', { item: it }); }
                        return true;
                    }
                }
            }
            return plainTouch(phase, x, y);
        };

        ctx.loop('MAIN', 20, async () => {
            if (scrub !== null && !(c.p && c.p.item && c.p.item.id === scrubId)) scrub = null;
            const p = c.p, playing = !!(p && p.item), full = tab === PLAYER && playing && parked() && display.own() && !display.sheet;
            display.fullscreen(full, full && hiding());
            // a video with nothing over it: the renderer shows each new picture by itself, there is little to say
            const calm = full && display.active('MAIN') && c.p.state === 'playing' && c.p.picture && scrub === null && skipTo === null && !touched() && !quietT && !clean(c.info.quiet) && !(knob && Date.now() - knob.t < 2600);
            const look = calm ? [settings.get('size'), c.p.item.id, c.p.w, c.p.h, hiding()].join() : '';
            if (calm && look === calmOf && Date.now() - calmT < 400) return undefined;
            const other = look !== calmOf;
            calmOf = look; calmT = Date.now();
            // any other page: at once when something changed, 30 times a second while something turns on it, else seldom
            const now = Date.now(), gap = now - drawnT, on = display.active('MAIN');
            if (on && display.place === placeWas && !dirty && !calm && !other && gap >= 0 && gap < (moving || (knob && now - knob.t < 2600) ? 30 : 125)) return undefined;
            dirty = false; moving = false; drawnT = now; placeWas = on ? display.place : null;
            const cv = ctx.canvas(W, H), t = ctx.theme();
            if (tab !== PLAYER) seekRect = null;
            if (full && cv.place) { drawVideo(cv, t); drawKnob(cv, t); return ui.image('MAIN_GFX', cv); }
            cv.clear(t.bg);
            G.frame(cv, t, TABS, tab, []);
            if (!display.own()) note(cv, t, 250, 'JattTube needs the GPU renderer', ['Install the Renderer in the MGU Store, then restart the head unit.']);
            else if (!c.up) {
                if (Date.now() - c.downT > 4000) note(cv, t, 250, 'The player is not running', ['Restart the head unit once after installing JattTube.']);
                else spinner(cv, t, W / 2, 270, 36);
            } else if (tab === SEARCH) drawSearch(cv, t);
            else if (tab === QUEUE) drawQueue(cv, t);
            else if (tab === PHONE) drawPhone(cv, t);
            else if (playing) drawSound(cv, t);
            else {
                seekRect = null;
                drawHero(cv);
                const last = c.info.last, x = last ? 220 : W / 2 - 320; // what was watched last, also after the car was off
                if (last) pill(cv, t, x, 388, 490, 64, wrap(cv, 'Continue: ' + titleOf(last), 26, 450, 1, L)[0], () => c.send('resume'), 'resume');
                pill(cv, t, last ? x + 520 : x, 388, 305, 64, 'Search YouTube', () => go(SEARCH));
                pill(cv, t, last ? x + 855 : x + 335, 388, 305, 64, 'Scan with your phone', () => go(PHONE));
                cv.text('JattTube ' + (ctx.spec.version || '') + '  ·  Player ' + (c.version || '?'), 1560, 508, 16, t.dim, { align: 'right', font: 'label', literal: true });
                if (!c.info.online) cv.text("No internet. Connect the car to the phone's hotspot in MGU Store settings.", W / 2, 488, 22, t.warn, { align: 'center', font: 'label' });
            }
            drawKnob(cv, t);
            return ui.image('MAIN_GFX', cv);
        });

        /* ---------------- rows of our own in Settings ---------------- */
        ctx.versionNote = () => (c.version ? 'Player ' + c.version : '');
        ctx.settingsRow({
            label: 'About JattTube',
            value: 'Version ' + (ctx.spec.version || '0.2.0'),
            open: () => cardSheet({
                title: 'About JattTube',
                heading: 'JattTube was made by KKJatt',
                subtitle: 'USA Hummer H2 Edition  ·  Full-screen passenger YouTube for BMW MGU',
                rows: [['CREATOR', 'KKJatt'], ['APP', 'JattTube'], ['VERSION', ctx.spec.version || '0.2.0'], ['PLAYER', c.version || 'not running']],
                note: 'JattTube was made by KKJatt. Works parked or in motion with phone remote support.',
                actions: [],
            }),
        });

        /** a page of lines the player sends, newest text last asked for */
        const reportRow = (label, op, value) => {
            let report = '';
            c.on(op, (m) => { report = m.text; });
            ctx.settingsRow({
                label, value,
                open: () => {
                    report = ''; c.send(op);
                    let y = 0;
                    return {
                        title: label,
                        draw(r, t) {
                            r.clear(t.bg);
                            const lines = [];
                            (report || (c.up ? 'Checking...' : 'The player is not running. Restart the head unit.')).split('\n')
                                .forEach((l) => wrap(r, clean(l, l), 21, 1500, 3, L).forEach((q) => lines.push([q, /^FAILED/.test(l)])));
                            y = Math.max(0, Math.min(y, Math.max(0, lines.length - 13)));
                            r.text(label, 44, 90, 32, t.text, B);
                            lines.slice(y, y + 13).forEach((l, i) => r.text(l[0], 44, 140 + i * 29, 21, l[1] ? t.warn : t.text, L));
                            return [];
                        },
                        move(d) { y += d; }, scroll(dy) { y += dy > 0 ? 1 : -1; }, press: () => 'close', back: () => 'close',
                    };
                },
            });
        };
        reportRow('Connection check', 'netcheck', () => (c.info.online ? 'online' : 'no internet'));
        reportRow('Sound check', 'soundcheck', () => (c.info.sound ? 'playing' : c.info.quiet ? 'no sound: tap to see why' : 'nothing playing'));
        let updating = '';
        c.on('updated', (m) => { updating = m.error ? 'Failed: ' + clean(m.error) : ''; if (m.engine) c.engine = m.engine; });
        ctx.settingsRow({
            label: 'Update YouTube support', value: () => updating || c.engine || '',
            open: () => {
                if (updating !== 'Updating') { updating = 'Updating'; c.send('update'); }
                return {
                    title: 'Update YouTube support',
                    draw(r, t) {
                        r.clear(t.bg);
                        const done = updating !== 'Updating';
                        note(r, t, 240, done ? (updating ? 'The update did not work' : 'Up to date') : 'Updating', [updating && done ? updating : 'Version ' + c.engine]);
                        return [];
                    },
                    move() {}, press: () => 'close', back: () => 'close',
                };
            },
        });
        log.info('started');
    },
});
