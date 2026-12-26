'use strict';
/**
 * screen.js - one picture of the app as the car's renderer draws it: the built app (dist/kk_tube) on a stubbed head
 * unit, a real kk-tubed, and mgu-render's offline mode.  node tests/screen.js <scenario> <out.pam> <mgu-render>
 */
const path = require('path'), fs = require('fs'), os = require('os');
const { execFile } = require('child_process');
const [, , scenario, out, renderer] = process.argv;
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'kk-')), stream = path.join(tmp, 'stream');
process.env.MGU_RENDERD_FILE = stream;
process.env.MGU_RENDERD_SCREEN = process.env.MGU_RENDERD_SCREEN || '2880x960';
const { headUnit } = require('../kit/tools/hu-stub');
const log = { info() {}, debug() {}, warn: console.warn, error: console.error };
const hu = headUnit(path.join(__dirname, '..', 'dist', 'kk_tube'), { dataDir: tmp, fresh: true, log, image: () => Promise.resolve(), sets: JSON.parse(process.env.KK_SETS || '{}') });
const subs = {};
hu.ctx.signals.watch = async (iface, n, h) => { subs[iface] = h; return {}; };
const V = 'de.bmw.infotainment.vehicle.Vehicle2', I = 'de.bmw.infrastructure.VehicleInformation';
const drive = (kmh, stage) => { if (!subs[V] || !subs[I]) return; subs[V].statusCarSpeed2({ speedVehicleCentreOfGravity: Math.round(kmh * 64) }); subs[I].statusGearboxDrive({ statusActualStageDrive: stage }); };
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const tap = async (x, y) => { hu.display._touch(1, x, y); hu.display._touch(3, x, y); await wait(60); };
const tabTo = async (i) => { hu.display.onTab(i); await wait(100); };
hu.start();
const draw = setInterval(() => hu.loopFn(), 50);
const target = async (key) => { const t = (hu.display.pageTargets || []).find((q) => q.key === key); if (!t) throw new Error('no target ' + key); await tap(t.x + t.w / 2, t.y + t.h * 0.8); };
const search = async () => { await tabTo(1); for (const k of 'road trip') { await target('key ' + (k === ' ' ? 'Space' : k)); } await target('key Search'); await wait(2500); };
const S = {
    async idle() { drive(0, 'P'); await wait(600); },
    async keyboard() { drive(0, 'P'); await wait(400); await tabTo(1); for (const k of 'road') await target('key ' + k); },
    async results() { drive(0, 'P'); await wait(600); await search(); },
    async playing() { await S.results(); await target('res0'); await wait(3800); },
    async clean() { await S.results(); await target('res0'); await wait(9500); },
    async driving() { await S.playing(); drive(42, 'D'); await wait(1200); },
    async queue() { await S.results(); for (const i of [0, 1, 5, 6]) await target('res' + i).then(() => tabTo(1)); await wait(1500); await tabTo(2); await wait(500); },
    async nosound() { await S.playing(); await wait(9000); },
    async knob() { await S.playing(); await wait(6500); fs.writeFileSync(process.env.KNOB, JSON.stringify({ event: 'mainSinkSoundPropertyChanged', body: { sinkID: 1, soundProperty: { type: 44, value: 42 } } })); await wait(700); },
    async report() { await S.settings(); const i = hu.display.sheet.rows().findIndex((x) => x.label === 'Sound check'); hu.display.sheet.focus = i; hu.display.sheet.choose(); await wait(900); },
    async whole() { await S.playing(); hu.ctx.settings.set('hidebars', true); await wait(6500); },
    async wholefill() { await S.playing(); hu.ctx.settings.set('size', 'fill'); hu.ctx.settings.set('hidebars', true); await wait(6500); },
    async wholetap() { await S.whole(); await tap(700, 200); await wait(1500); },
    async sound() { await S.playing(); await target('sound'); await wait(400); },
    async settings() { drive(0, 'P'); await wait(600); hu.display.openSheet(require('../kit/runtime/sheet').listSheet(hu.ctx.settings, 'Settings', { version: hu.ctx.spec.version, note: hu.ctx.versionNote, extra: () => hu.settingsRows })); await wait(900); },
    async help() { await S.settings(); const q = hu.display.sheetTargets.filter((x) => x.help)[0]; await tap(q.x + 32, q.y + 20); await wait(300); },
    async phone() { drive(0, 'P'); await wait(600); await tabTo(3); await wait(1200); },
    async searchdriving() { drive(42, 'D'); await wait(600); await tabTo(1); await wait(200); },
};
(async () => {
    await wait(700);
    await S[scenario]();
    await hu.loopFn();
    clearInterval(draw);
    await new Promise((res, rej) => execFile(renderer, ['--replay', stream, '--out', out], { env: Object.assign({ LIBGL_ALWAYS_SOFTWARE: '1' }, process.env) }, (e, so, se) => { console.log(se.trim().split('\n').pop()); e ? rej(e) : res(); }));
    process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
