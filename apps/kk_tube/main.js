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
const { clean, time, wrap } = require('./text');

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
        let queueY = 0;
        let code = '', codeT = 0, codeError = '', codeBusy = false;
        let quietT = 0, page = { urls: [], why: '' }, pageT = 0, pageAt = 0, qrOf = '', qrCode = null;

        // the screen was touched just now (never for longer, should the car's clock be set back meanwhile)
        const touched = () => { const d = Date.now() - hudT; return d >= 0 && d < HUD_MS; };

        const parkedNow = gate.watch(ctx, () => { beat(); });
        const parked = () => parkedNow.parked();
        const viewing = () => tab === PLAYER && !display.sheet && display.active('MAIN');
        const beat = () => c.send('hb', { parked: parked(), view: viewing() });
        setInterval(beat, 1000);

        const push = () => {
            c.send('set', { height: Number(settings.get('quality')) || 720, sound: settings.get('soundon') === false ? 'off' : 'auto', auto: settings.get('autoplay') || 'on' });
        };
        c.on('up', () => {
            if (display.gpu && display.gpu.renewVideos) display.gpu.renewVideos();
            sheetFor = '';
            push(); beat();
            if (busy) { busyT = Date.now(); askSearch(++asked); }
            codeBusy = false; codeT = 0; // an answer on its way was lost with the connection
            if (tab === PHONE) { wantCode(); wantPage(); }
        });
        settings.onChange((k) => { if (k === 'quality' || k === 'soundon' || k === 'autoplay') push(); });

        const go = (i) => {
            tab = i; hudT = Date.now();
            if (i === PHONE) { wantCode(); wantPage(); }
            beat();
        };
        ctx.onTab((i) => go(i));

        /* ---------------- drawing helpers ---------------- */
        const B = { font: 'bold' }, L = { font: 'label' };
        const spinner = (cv, t, x, y, r) => { const a = (Date.now() / 3) % 360; cv.arc(x, y, r - 5, r, a, a + 260, t.sel || t.accent, { round: true }); };
        const icon = (cv, kind, x, y, s, col) => {
            const tri = (d) => cv.quad([[x - d * s * 0.7, y - s], [x + d * s * 0.9, y], [x + d * s * 0.9, y], [x - d * s * 0.7, y + s]], col);
            if (kind === 'play') tri(1);
            else if (kind === 'pause') { cv.fillRect(x - s * 0.75, y - s, s * 0.5, s * 2, col); cv.fillRect(x + s * 0.25, y - s, s * 0.5, s * 2, col); }
            else if (kind === 'next' || kind === 'prev') { const d = kind === 'next' ? 1 : -1; tri(d); cv.fillRect(x + d * s * 1.05 - s * 0.12, y - s, s * 0.28, s * 2, col); }
        };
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
            const p = c.p, d = p.duration, at = scrub !== null ? scrub : c.pos(), f = d > 0 ? Math.max(0, Math.min(1, at / d)) : 0;
            const S = t.sel || t.accent, h = scrub !== null ? 12 : 8;
            cv.roundRect(x, y - h / 2, w, h, h / 2, '#ffffff33');
            if (f > 0) cv.roundRect(x, y - h / 2, Math.max(h, w * f), h, h / 2, S);
            cv.circle(x + w * f, y, scrub !== null ? 17 : 12, '#ffffff');
            cv.text(time(at), x, y + 38, 22, t.text, L);
            cv.text(d > 0 ? time(d) : '', x + w, y + 38, 22, t.dim, { align: 'right', font: 'label' });
            seekRect = d > 0 ? { x, y: y - 34, w, h: 68, d } : null;
        };
        const transport = (cv, t, x, y, r) => {
            const p = c.p, on = p.state === 'playing' || p.state === 'loading';
            round(cv, t, 'prev', x - r * 2.9, y, r * 0.8, () => c.send('prev'));
            round(cv, t, on ? 'pause' : 'play', x, y, r, () => c.send(on ? 'pause' : 'play'));
            round(cv, t, 'next', x + r * 2.9, y, r * 0.8, () => c.send('next'), !p.more && p.index >= p.count - 1);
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
            const w = 560, h = 88, x = W / 2 - w / 2, y = top + (over ? 26 : 62), my = y + h / 2, bx = x + 104, bw = 336, f = knob.muted ? 0 : knob.v / 100;
            cv.roundRect(x, y, w, h, 22, '#12151cf2');
            cv.strokeRoundRect(x, y, w, h, 22, 1.5, '#ffffff33');
            cv.roundRect(x + 32, my - 9, 14, 18, 3, '#ffffff');
            cv.fill([[x + 42, my - 9], [x + 60, my - 22], [x + 60, my + 22], [x + 42, my + 9]], '#ffffff');
            if (knob.muted) { cv.line(x + 68, my - 10, x + 86, my + 10, 4, '#ff4d4d'); cv.line(x + 86, my - 10, x + 68, my + 10, 4, '#ff4d4d'); }
            else [0, 1, 2].forEach((i) => cv.roundRect(x + 68 + i * 9, my - 6 - i * 5, 4, 12 + i * 10, 2, knob.v > i * 33 ? '#ffffff' : '#ffffff40'));
            cv.roundRect(bx, my - 7, bw, 14, 7, '#ffffff2e');
            if (f > 0) cv.roundRect(bx, my - 7, Math.max(14, bw * f), 14, 7, S);
            if (f > 0) cv.circle(bx + Math.max(7, bw * f - 4), my, 13, '#ffffff');
            cv.text(knob.muted ? 'Mute' : String(knob.v), x + w - 56, my + 12, knob.muted ? 26 : 34, '#ffffff', { align: 'center', font: 'bold' });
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
            const hud = !hiding() && (p.state !== 'playing' || scrub !== null || touched());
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
            const sub = p.state === 'error' ? clean(p.error, 'This video does not play') : clean(p.item.channel) + (p.slow ? '   Playing slowly: try a lower picture quality in Settings' : '');
            cv.text(wrap(cv, sub, 22, tw, 1, L)[0] || '', x0 + 30, y1 - 144, 22, p.state === 'error' ? t.warn : t.dim, L);
            seekBar(cv, t, x0 + 30, y1 - 112, w - 60);
            transport(cv, t, x0 + w / 2, y1 - 42, 34);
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
            if (p.state === 'loading') spinner(cv, t, W / 2 + 330, 440, 24);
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
            if (sheetFor !== ids) { sheetFor = ids; c.send('thumbs', { ids: list.map((x) => x.id), cols }); }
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
            qMax = queueMax(cv); queueY = Math.min(queueY, qMax);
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
                    cv.target(lx, y, rx - lx - 120, ROW, () => { c.send('jump', { i }); go(PLAYER); }, 'q' + i, 10);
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
            const phones = c.info.phones || [], off = !c.info.online, url = page.urls[pageAt % Math.max(1, page.urls.length)];
            G.panel(cv, t, 20, 56, 980, 440);
            const tx = 470, say = (l, y, col) => cv.text(l, tx, y, 25, col || t.text, L);
            if (url) drawQR(cv, url, 40, 76, 400);
            else {
                cv.roundRect(40, 76, 400, 400, 12, '#ffffff0d');
                if (page.why || off) wrap(cv, off ? 'No internet' : 'Not possible right now', 28, 360, 2, B).forEach((l, i) => cv.text(l, 240, 270 + i * 34, 28, t.dim, { align: 'center', font: 'bold' }));
                else spinner(cv, t, 240, 276, 34);
            }
            cv.text('Scan with your phone', tx, 116, 36, t.text, B);
            if (url) {
                const wifi = /:8472\//.test(url);
                say('1.  Open the camera and point it at the code.', 176);
                say('2.  Tap the link.', 216);
                say('3.  Search and tap a video. It plays here.', 256);
                wrap(cv, wifi ? "The phone has to be on the car's own Wi-Fi for this code." : 'Use the phone that gives the car its internet. No code to type, no app to install.' + (page.urls.length > 1 ? '' : ' Any other phone: the YouTube app and the code on the right.'), 22, 500, 4, L)
                    .forEach((l, i) => cv.text(l, tx, 312 + i * 30, 22, t.dim, L));
                if (page.urls.length > 1) pill(cv, t, tx, 408, 380, 56, wifi ? "Use the phone's hotspot" : "Use the car's own Wi-Fi", () => { pageAt++; }, 'other');
            } else if (off || page.why) {
                wrap(cv, page.why || "Connect the car to the phone's hotspot in MGU Store settings.", 25, 500, 4, L).forEach((l, i) => say(l, 176 + i * 36, t.warn));
            } else if (Date.now() - pageT > 4000) {
                wrap(cv, 'No phone network found yet. Connect the car to the phone in MGU Store settings.', 25, 500, 4, L).forEach((l, i) => say(l, 176 + i * 36, t.dim));
            }
            G.panel(cv, t, 1020, 56, 560, 440);
            const cx = 1300;
            cv.text('Or the YouTube app', cx, 108, 28, t.text, { align: 'center', font: 'bold' });
            ['Settings, Watch on TV, Enter TV code', 'Needed once per phone'].forEach((l, i) => cv.text(l, cx, 146 + i * 30, 21, t.dim, { align: 'center', font: 'label' }));
            if (off) cv.text('No internet', cx, 256, 36, t.text, { align: 'center', font: 'bold' });
            else if (code) cv.text(code.replace(/(\d{3})(?=\d)/g, '$1 '), cx, 258, 48, t.text, { align: 'center', font: 'bold' });
            else if (codeError && !codeBusy) wrap(cv, clean(codeError, 'YouTube did not answer.'), 22, 500, 2, L).forEach((l, i) => cv.text(l, cx, 240 + i * 30, 22, t.warn, { align: 'center', font: 'label' }));
            else spinner(cv, t, cx, 246, 28);
            cv.fillRect(1050, 306, 500, 1, '#ffffff26');
            cv.text(phones.length ? 'Linked: ' + wrap(cv, phones.map((x) => clean(x, 'Phone')).join(', '), 22, 400, 1, L)[0] : 'No YouTube app linked right now', cx, 352, 22, t.dim, { align: 'center', font: 'label' });
            G.button(cv, t, 1140, 408, 320, 56, 'Disconnect all phones', () => { c.send('unlink'); code = ''; codeT = 0; wantPage(); }, { confirm: true });
        };

        /* ---------------- the frame ---------------- */
        ctx.onTouch((phase, x, y) => {
            const s = seekRect;
            if (phase === 1) {
                if (!s || tab !== PLAYER || !c.p || !c.p.item || x < s.x - 12 || x > s.x + s.w + 12 || y < s.y || y > s.y + s.h) return false;
                scrub = 0;
            }
            if (scrub === null || !s) return false;
            scrub = Math.max(0, Math.min(1, (x - s.x) / s.w)) * s.d;
            hudT = Date.now();
            if (phase === 3) { c.send('seek', { t: scrub }); c.p.pos = scrub; c.p.state = 'loading'; c.at = Date.now(); scrub = null; }
            return true;
        });
        ctx.onTap(() => { if (tab === PLAYER) hudT = touched() ? 0 : Date.now(); });
        const plainTouch = display.onTouch;
        display.onTouch = (phase, x, y) => {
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
            const p = c.p, playing = !!(p && p.item), full = tab === PLAYER && playing && parked() && display.own() && !display.sheet;
            display.fullscreen(full, full && hiding());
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
                pill(cv, t, W / 2 - 320, 388, 305, 64, 'Search YouTube', () => go(SEARCH));
                pill(cv, t, W / 2 + 15, 388, 305, 64, 'Scan with your phone', () => go(PHONE));
                cv.text('JattTube ' + (ctx.spec.version || '') + '  ·  Player ' + (c.version || '?'), 1560, 508, 16, t.dim, { align: 'right', font: 'label', literal: true });
                if (!c.info.online) cv.text("No internet. Connect the car to the phone's hotspot in MGU Store settings.", W / 2, 488, 22, t.warn, { align: 'center', font: 'label' });
            }
            drawKnob(cv, t);
            return ui.image('MAIN_GFX', cv);
        });

        /* ---------------- rows of our own in Settings ---------------- */
        ctx.settingsRow({
            label: 'About JattTube',
            value: 'JattTube was made by KKJatt',
            open: () => cardSheet({
                title: 'About JattTube',
                heading: 'JattTube was made by KKJatt',
                subtitle: 'USA Hummer H2 Edition  ·  Full-screen passenger YouTube for BMW MGU',
                rows: [['CREATOR', 'KKJatt'], ['APP', 'JattTube'], ['VERSION', ctx.spec.version || '0.1.7']],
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
