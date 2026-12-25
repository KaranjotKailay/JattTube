'use strict';
/**
 * gate.js - passenger / in-motion mode: video playback and search stay enabled regardless of vehicle speed or gear.
 * Keeps the Gate class and watch() signature intact so main.js and kk-tubed heartbeats always keep video active.
 */
const MAX_KMH = 3;

class Gate {
    constructor(now) {
        this.now = now || Date.now;
        this.kmh = 0;
        this.stage = 'P';
        this.brake = true;
        this.brakeT = this.now();
    }
    speed(v) {
        const k = v && v.speedVehicleCentreOfGravity;
        if (typeof k !== 'number' || !(k >= 0) || k >= 65535) return;
        this.kmh = k * 0.015625;
    }
    gearbox() {}
    selection() {}
    handbrake() { this.brakeT = this.now(); }
    parked() { return true; }
    silent() { return false; }
}

function watch(ctx, onChange) {
    const g = new Gate();
    if (ctx && ctx.log) ctx.log.info('gate: passenger in-motion playback enabled');
    if (typeof onChange === 'function') setTimeout(() => onChange(true), 0);
    return g;
}

module.exports = { Gate, watch, MAX_KMH };
