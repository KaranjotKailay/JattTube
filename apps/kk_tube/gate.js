'use strict';
/**
 * gate.js - is the car parked? Pictures show only while parked() is true, and it is true only on what the car says:
 *
 *   - the selector is in P and the car is not known to move, or
 *   - (a manual has no P) the car stands, its parking brake is on, and no driving gear is engaged.
 *
 * Nothing heard yet, an invalid value or a parking brake not heard of lately all count as driving. Once the car has
 * moved, an old "P" no longer counts: the selector has to say P again. No setting changes any of this. kk-tubed
 * closes by itself as well when this app stops telling it "parked" (native/tubed/gate.go).
 */
const MAX_KMH = 3, BRAKE_MS = 12000;
const VEHICLE = 'de.bmw.infotainment.vehicle.Vehicle2', CDS = 'de.bmw.infotainment.vehicle.CDS', INFO = 'de.bmw.infrastructure.VehicleInformation';
const STAGE = { P: 'P', R: 'R', N: 'N', D: 'D', 1: 'P', 2: 'R', 3: 'N', 4: 'D' };

class Gate {
    constructor(now) {
        this.now = now || Date.now;
        this.kmh = null;                    // last valid speed
        this.stage = null;                  // 'P' 'R' 'N' 'D', null: not told
        this.brake = false; this.brakeT = -Infinity;
    }
    speed(v) {
        const k = v && v.speedVehicleCentreOfGravity;
        if (typeof k !== 'number' || !(k >= 0) || k >= 65535) return;
        this.kmh = k * 0.015625;
        if (this.kmh > MAX_KMH && this.stage === 'P') this.stage = null;
    }
    gearbox(v) { this._stage(v && STAGE[v.statusActualStageDrive]); }
    selection(v) {
        const x = v && v.statusGearSelectionDrive;
        const n = typeof x === 'number' ? x : { N: 1, R: 2, P: 3, NP: 4 }[x] || (/^_\d$/.test(String(x)) ? 5 : 0);
        this._stage(n === 1 ? 'N' : n === 2 ? 'R' : n === 3 ? 'P' : n >= 5 && n <= 13 ? 'D' : null);
    }
    _stage(s) {
        if (s === 'P' && this.kmh !== null && this.kmh > MAX_KMH) return;
        this.stage = s || null;
    }
    handbrake(v) {
        const x = v && v.statusContactHandBrake;
        this.brake = x === 'HANDBREMSE_ANGEZOGEN';
        this.brakeT = this.now();
    }
    parked() {
        const moving = this.kmh !== null && this.kmh > MAX_KMH;
        if (moving) return false;
        if (this.stage === 'P') return true;
        return this.kmh !== null && this.brake && this.now() - this.brakeT < BRAKE_MS && this.stage !== 'D' && this.stage !== 'R';
    }
    /** nothing heard from the car at all */
    silent() { return this.kmh === null && this.stage === null && this.brakeT === -Infinity; }
}

function watch(ctx, onChange) {
    const g = new Gate(), log = ctx.log;
    let was = null;
    const check = () => { const p = g.parked(); if (p !== was) { was = p; log.info('gate: ' + (p ? 'parked' : 'not parked') + ' (speed ' + g.kmh + ', selector ' + g.stage + ', brake ' + g.brake + ')'); onChange(p); } };
    const on = (fn) => (v) => { fn.call(g, v); check(); };
    const s = ctx.signals;
    s.watch(VEHICLE, '1', { statusCarSpeed2: on(g.speed) }, log, { pollMs: 1000 });
    s.watch(CDS, '1', { statusHandBrake: on(g.handbrake) }, log, { pollMs: 3000 });
    s.watch(INFO, '1', { statusGearboxDrive: on(g.gearbox), DataPowerTrain2: on(g.selection) }, log);
    setInterval(check, 500);
    return g;
}

module.exports = { Gate, watch, MAX_KMH };
