'use strict';
/** gate_test.js - when the car counts as parked. node tests/gate_test.js (the head unit's Node is 8.16.2) */
const assert = require('assert');
const { Gate } = require('../apps/kk_tube/gate');
let t = 1e6, n = 0;
const make = () => new Gate(() => t);
const kmh = (g, v) => g.speed({ speedVehicleCentreOfGravity: Math.round(v * 64) });
const is = (g, want, what) => { n++; assert.strictEqual(g.parked(), want, what); };

let g = make(); is(g, false, 'nothing heard');
kmh(g, 0); is(g, false, 'standing alone is not parked');
g.gearbox({ statusActualStageDrive: 'P' }); is(g, true, 'P, standing');
kmh(g, 42); is(g, false, 'P but moving');
kmh(g, 0); is(g, false, 'after moving, the old P does not count');
g.gearbox({ statusActualStageDrive: 1 }); is(g, true, 'P told again');
for (const s of ['D', 'R', 'N', 2, 3, 4, 'INVALID', undefined]) { g = make(); kmh(g, 0); g.gearbox({ statusActualStageDrive: s }); is(g, false, 'selector ' + s); }
g = make(); g.gearbox({ statusActualStageDrive: 'P' }); is(g, true, 'P, no speed told'); g.gearbox(null); is(g, false, 'an empty value');
g = make(); kmh(g, 30); g.gearbox({ statusActualStageDrive: 'P' }); is(g, false, 'P told at speed'); kmh(g, 0); is(g, false, '... and not kept');
for (const [v, want] of [[3, true], ['P', true], [1, false], [2, false], ['NP', false], ['_1', false], [5, false], [0, false], [255, false]]) { g = make(); kmh(g, 0); g.selection({ statusGearSelectionDrive: v }); is(g, want, 'selection ' + v); }
// a manual: the parking brake
const ON = { statusContactHandBrake: 'HANDBREMSE_ANGEZOGEN' }, OFF = { statusContactHandBrake: 'HANDBREMSE_GELOEST' };
g = make(); g.handbrake(ON); is(g, false, 'brake, speed not known');
kmh(g, 0); is(g, true, 'brake, standing'); kmh(g, 4); is(g, false, 'brake, rolling'); kmh(g, 0); is(g, true);
g.gearbox({ statusActualStageDrive: 'D' }); is(g, false, 'brake, but in D'); g.gearbox({ statusActualStageDrive: 'N' }); is(g, true, 'brake, N');
g.handbrake(OFF); is(g, false, 'released'); g.handbrake(ON); is(g, true); t += 12001; is(g, false, 'brake not heard of lately');
g = make(); kmh(g, 0); g.gearbox({ statusActualStageDrive: 'P' }); g.speed({ speedVehicleCentreOfGravity: 65535 }); is(g, true, 'invalid speed is no news');
for (const k in require('../apps/kk_tube/app.json').settings) assert(!/park|gate|driv/i.test(JSON.stringify(require('../apps/kk_tube/app.json').settings[k])), 'no setting for the gate');
console.log('gate: ' + n + ' checks passed');
