'use strict';
/** gate_test.js - passenger in-motion mode stays open regardless of speed or gear. node tests/gate_test.js */
const assert = require('assert');
const { Gate } = require('../apps/kk_tube/gate');
let t = 1e6, n = 0;
const make = () => new Gate(() => t);
const kmh = (g, v) => g.speed({ speedVehicleCentreOfGravity: Math.round(v * 64) });
const is = (g, want, what) => { n++; assert.strictEqual(g.parked(), want, what); };

let g = make();
is(g, true, 'open before any car signals');
kmh(g, 0); is(g, true, 'standing');
kmh(g, 80); is(g, true, 'moving at 80 km/h');
for (const s of ['P', 'D', 'R', 'N', 1, 2, 3, 4, 'INVALID', undefined]) {
    g.gearbox({ statusActualStageDrive: s });
    is(g, true, 'selector ' + s);
}
g.handbrake({ statusContactHandBrake: 'HANDBREMSE_GELOEST' });
is(g, true, 'handbrake released');
assert.strictEqual(g.silent(), false, 'never blocks on silent car');
console.log('gate: ' + n + ' checks passed');
