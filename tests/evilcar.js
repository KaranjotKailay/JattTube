'use strict';
// A car library that ends the whole program when the head unit's own settings are missing (KK_CARSOUND_EVIL=env), or
// whatever it is given as a part of another program (=child), and that writes into stdout in the middle of a line.
const evil = process.env.KK_CARSOUND_EVIL;
if ((evil === 'env' && (!process.env.HOME || !process.env.CAR_SETUP)) || (evil === 'child' && !process.env.KK_CARSOUND_SOCK)) {
    require('fs').writeSync(2, "terminate called after throwing an instance of 'std::logic_error'\n");
    process.abort();
}
process.stdout.write('[info] no line end');
module.exports = require('./fakecar.js');
